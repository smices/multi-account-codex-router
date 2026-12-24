package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Setup and verification use different ephemeral homes. Cache downloads in
// the disposable Git metadata, outside the candidate and the user's caches.
const jointCacheEnvironment = `export GOMODCACHE="$PWD/.git/joint-cache/go" GOTOOLCHAIN=local
export CARGO_HOME="$PWD/.git/joint-cache/cargo" CARGO_TARGET_DIR="$PWD/.git/joint-cache/target"
export PYTHONDONTWRITEBYTECODE=1
`

// A successful full script may skip its race branch inside the sandbox.
// Recognize only a standalone, whole-module check. Never evaluate script text.
var jointGoRaceCommand = regexp.MustCompile(`(?m)^[ \t]*(CGO_ENABLED=1[ \t]+)?go[ \t]+test[ \t]+-race([ \t]+(-mod=readonly|-count=1))*[ \t]+\./\.\.\.[ \t]*$`)

func jointVerifyGoRace(repo, sha string, plan *jointPlan, emit consoleEmit) (string, error) {
	if plan == nil || plan.Aggregate || len(plan.Repos) != 1 || plan.Repos[0].ReadOnly {
		return "", nil
	}
	name := plan.Repos[0].Name
	if !jointNamePattern.MatchString(name) || !gitRevision.MatchString(sha) {
		return "", errors.New("联合验证目标无效")
	}
	if !regular(filepath.Join(repo, name, "go.mod")) || !regular(filepath.Join(repo, name, "scripts/verify")) {
		return "", nil
	}
	script, err := nodeGitRaw(repo, "show", sha+":"+name+"/scripts/verify")
	if err != nil {
		return "", err
	}
	if !strings.Contains(string(script), "ROUTER_NODE_SANDBOX") || !jointGoRaceCommand.Match(script) {
		return "", nil
	}
	const check = "go test -race -mod=readonly -count=1 ./..."
	cmd := jointCacheEnvironment + "cd " + jointShellQuote(name) + "\nCGO_ENABLED=1 GOWORK=off GOPROXY=off " + check
	consoleSend(emit, M{"kind": "check", "text": "Go race verification started"})
	if err = nodeProjectCommandWithConsole(repo, []string{"/bin/sh", "-ec", cmd}, 10*time.Minute, false, emit); err != nil {
		return "", fmt.Errorf("Go 竞态检测失败：%w", err)
	}
	proof := fmt.Sprintf("Router 已在候选 %.12s 的隔离环境中单独执行 %s，退出码为 0。", sha, check)
	consoleSend(emit, M{"kind": "check", "text": proof})
	return proof, nil
}

func jointWriteSetup(root string, repos []jointRepo) error {
	var script strings.Builder
	for _, r := range repos {
		if r.ReadOnly {
			continue
		}
		tree, e := jointTree(r.Path, r.Base)
		if e != nil {
			return e
		}
		files := map[string]string{}
		for _, item := range tree {
			files[item.Name] = item.Mode
		}
		if mode, ok := files["scripts/agent-setup"]; ok {
			if mode != "100755" {
				return errors.New("仓库依赖准备入口必须可执行")
			}
			script.WriteString("(cd " + jointShellQuote(r.Name) + " && ./scripts/agent-setup)\n")
			continue
		}
		checks, e := jointChecks(r.Path, tree)
		if e != nil {
			return e
		}
		for _, c := range checks {
			command := ""
			switch c.Cmd {
			case "go test ./...":
				if files[path.Join(c.Dir, "vendor/modules.txt")] == "" {
					command = "go mod download"
				}
			case "npm test":
				if files[path.Join(c.Dir, "package-lock.json")] != "" || files[path.Join(c.Dir, "npm-shrinkwrap.json")] != "" {
					command = "npm ci --ignore-scripts --no-audit --no-fund"
				}
			case "pnpm test":
				command = "pnpm install --frozen-lockfile --ignore-scripts"
			case "yarn test":
				command = "yarn install --frozen-lockfile --ignore-scripts"
			case "cargo test --locked":
				command = "cargo fetch --locked"
			case "vendor/bin/phpunit":
				if files[path.Join(c.Dir, "composer.lock")] != "" {
					command = "composer install --no-scripts --no-plugins --no-interaction --no-progress"
				}
			}
			if command != "" {
				script.WriteString("(cd " + jointShellQuote(path.Join(r.Name, c.Dir)) + " && " + command + ")\n")
			}
		}
	}
	if script.Len() == 0 {
		return nil
	}
	return os.WriteFile(filepath.Join(root, "scripts", "agent-setup"), []byte("#!/bin/sh\nset -eu\n"+jointCacheEnvironment+script.String()), 0755)
}

func jointFingerprint(repo string, offline bool, method string, p *jointPlan) (string, error) {
	base, e := nodeEnvironmentFingerprint(repo, offline, method)
	if e != nil || p == nil {
		return base, e
	}
	head, e := nodeGitText(repo, "rev-parse", "HEAD")
	if e != nil {
		return "", e
	}
	tree, e := jointTree(repo, head)
	if e != nil {
		return "", e
	}
	var proofs []string
	tools := map[string]bool{}
	for _, item := range tree {
		name := path.Base(item.Name)
		var names []string
		switch name {
		case "go.mod", "go.sum":
			names = []string{"go"}
		case "package.json", "package-lock.json", "npm-shrinkwrap.json":
			names = []string{"node", "npm"}
		case "pnpm-lock.yaml":
			names = []string{"pnpm"}
		case "yarn.lock":
			names = []string{"yarn"}
		case "Cargo.toml", "Cargo.lock":
			names = []string{"cargo", "rustc"}
		case "pyproject.toml", "uv.lock", "requirements.txt":
			names = []string{"python3"}
		case "composer.json", "composer.lock":
			names = []string{"php"}
		case "pom.xml":
			names = []string{"java"}
		case "Makefile", "Gemfile", "Gemfile.lock", "verify", "verify-integration", "agent-setup":
		default:
			continue
		}
		proofs = append(proofs, item.Name+" "+item.OID)
		for _, tool := range names {
			tools[tool] = true
		}
	}
	for tool := range tools {
		proofs = append(proofs, tool+" "+nodeEnvironmentToolVersion(tool))
	}
	sort.Strings(proofs)
	return "env-v1:" + digest(base+"\n"+strings.Join(proofs, "\n")), nil
}
