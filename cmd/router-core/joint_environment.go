package main

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Setup and verification use different ephemeral homes. Cache downloads in
// the disposable Git metadata, outside the candidate and the user's caches.
const jointCacheEnvironment = `export GOMODCACHE="$PWD/.git/joint-cache/go" GOTOOLCHAIN=local
export CARGO_HOME="$PWD/.git/joint-cache/cargo" CARGO_TARGET_DIR="$PWD/.git/joint-cache/target"
export PYTHONDONTWRITEBYTECODE=1
`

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
