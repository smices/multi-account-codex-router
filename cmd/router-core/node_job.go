package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var nodeSecretPattern = regexp.MustCompile(`(?i)-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|(?:sk-|ghp_|github_pat_|AKIA)[A-Za-z0-9_-]{16,}|(?:password|api[_-]?key|access[_-]?token)\s*[:=]\s*["']?[A-Za-z0-9_+/.-]{12,}`)
var nodeProtectedPaths = []string{
	"scripts/verify", "scripts/agent-setup",
	"package.json", ":(glob)**/package.json", "package-lock.json", ":(glob)**/package-lock.json", ":(glob)**/pnpm-lock.yaml", ":(glob)**/yarn.lock",
	"uv.lock", ":(glob)**/uv.lock", "pyproject.toml", ":(glob)**/pyproject.toml", "requirements.txt", ":(glob)**/requirements.txt",
	"Pipfile.lock", ":(glob)**/Pipfile.lock", "poetry.lock", ":(glob)**/poetry.lock",
	"go.mod", ":(glob)**/go.mod", "go.sum", ":(glob)**/go.sum", "Cargo.toml", ":(glob)**/Cargo.toml", "Cargo.lock", ":(glob)**/Cargo.lock",
}

func nodeGit(repo string, args ...string) ([]byte, error) {
	full := []string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false", "-c", "user.name=Router Worker", "-c", "user.email=worker@localhost"}
	full = append(full, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = repo
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Env = nodeSafeEnv()
	if err := cmd.Run(); err != nil {
		return nil, errors.New("Git 操作失败，请检查候选包和节点环境")
	}
	return bytes.TrimSpace(stdout.Bytes()), nil
}

func nodeGitRaw(repo string, args ...string) ([]byte, error) {
	full := []string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false", "-c", "user.name=Router Worker", "-c", "user.email=worker@localhost"}
	full = append(full, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir, cmd.Env = repo, nodeSafeEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New("Git 操作失败，请检查候选包和节点环境")
	}
	return stdout.Bytes(), nil
}

func nodeSafeEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "LANG", "LC_ALL"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return append(env, "HOME="+nodeHome(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
}

func nodeGitText(repo string, args ...string) (string, error) {
	b, err := nodeGit(repo, args...)
	return string(b), err
}

func nodeCheckout(repo string, bundle []byte, sha string) error {
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) || len(bundle) > nodePacketLimit {
		return errors.New("无效提交或代码包过大")
	}
	parent := filepath.Dir(repo)
	if err := nodeEnsureDir(parent); err != nil {
		return err
	}
	archive, err := os.CreateTemp(parent, ".job-*.bundle")
	if err != nil {
		return err
	}
	archivePath := archive.Name()
	defer os.Remove(archivePath)
	if err = archive.Chmod(0600); err == nil {
		_, err = archive.Write(bundle)
	}
	if closeErr := archive.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Mkdir(repo, 0700); err != nil {
		return err
	}
	if _, err = nodeGit(repo, "init", "-q"); err != nil {
		return err
	}
	if _, err = nodeGit(repo, "bundle", "verify", archivePath); err != nil {
		return err
	}
	if _, err = nodeGit(repo, "fetch", "--no-tags", archivePath, "HEAD"); err != nil {
		return err
	}
	got, err := nodeGitText(repo, "rev-parse", "FETCH_HEAD")
	if err != nil || got != sha {
		return errors.New("检出版本不符")
	}
	_, err = nodeGit(repo, "checkout", "--detach", sha)
	return err
}

func nodeProjectCommand(repo string, args []string, timeout time.Duration, network bool) error {
	tmp, err := os.MkdirTemp("", "router-project-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	env := []string{}
	for _, key := range []string{"PATH", "LANG", "LC_ALL"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	env = append(env, "HOME="+tmp, "TMPDIR="+tmp, "CI=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
	command := append([]string(nil), args...)
	if runtime.GOOS == "darwin" {
		env = append(env, "ROUTER_NODE_SANDBOX=1")
		profile := "(version 1)\n(allow default)\n" +
			"(deny file-write* (require-not (subpath (param \"WORK\"))) (with no-log))\n" +
			"(allow file-write* (subpath (param \"TEMP\")) (literal \"/dev/null\"))\n" +
			"(deny file-read* (subpath (param \"USER\")))\n" +
			"(allow file-read* (subpath (param \"WORK\")) (subpath (param \"TEMP\")))\n" +
			"(deny process-exec (subpath \"/usr/bin/osascript\"))\n" +
			"(deny mach-lookup (global-name \"com.apple.securityd\"))"
		if !network {
			profile += "\n(deny network*)"
		}
		command = append([]string{"/usr/bin/sandbox-exec", "-D", "WORK=" + repo, "-D", "TEMP=" + tmp,
			"-D", "USER=" + nodeHome(), "-p", profile}, command...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir, cmd.Env = repo, env
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return errors.New("项目命令超时或失败")
		}
		return errors.New("项目命令失败")
	}
	return nil
}

func nodeFingerprint(repo string) (string, error) {
	h := sha256.New()
	for _, args := range [][]string{
		{"rev-parse", "HEAD"},
		{"diff", "--no-ext-diff", "--no-textconv", "--binary"},
		{"diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary"},
	} {
		b, err := nodeGit(repo, args...)
		if err != nil {
			return "", err
		}
		v := sha256.Sum256(b)
		_, _ = h.Write(v[:])
	}
	b, err := nodeGitRaw(repo, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	for _, raw := range bytes.Split(b, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		name := string(raw)
		path := filepath.Join(repo, filepath.FromSlash(name))
		if !within(repo, path) {
			return "", errors.New("工作区包含越界路径")
		}
		st, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		_, _ = h.Write(raw)
		_, _ = io.WriteString(h, "\x00"+fmt.Sprint(st.Mode())+"\x00")
		if st.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return "", err
			}
			v := sha256.Sum256([]byte(link))
			_, _ = h.Write(v[:])
			continue
		}
		if !st.Mode().IsRegular() {
			return "", errors.New("存在特殊文件，无法验证")
		}
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		v := sha256.New()
		_, err = io.Copy(v, f)
		_ = f.Close()
		if err != nil {
			return "", err
		}
		_, _ = h.Write(v.Sum(nil))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func within(root, path string) bool {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		r, err = filepath.Abs(root)
	}
	if err != nil {
		return false
	}
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		p, err = filepath.Abs(path)
	}
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(r, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func nodePrepare(repo string, offline bool) (string, error) {
	if offline {
		return "fixture", nil
	}
	entry := filepath.Join(repo, "scripts", "agent-setup")
	if st, err := os.Lstat(entry); err == nil {
		resolved, e := filepath.EvalSymlinks(entry)
		if e != nil || !within(repo, resolved) || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() || st.Mode()&0111 == 0 {
			return "", errors.New("项目准备脚本不可用")
		}
		if err = nodeProjectCommand(repo, []string{entry}, 5*time.Minute, true); err != nil {
			return "", errors.New("项目准备失败")
		}
		return "agent-setup", nodeRequireClean(repo)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var methods []string
	if regular(filepath.Join(repo, "uv.lock")) {
		if err := nodeProjectCommand(repo, []string{"uv", "sync", "--locked"}, 5*time.Minute, true); err != nil {
			return "", errors.New("uv 依赖准备失败")
		}
		methods = append(methods, "uv")
	}
	for _, dir := range []string{".", "frontend", "web", "backend", "api", "server"} {
		child := filepath.Join(repo, dir)
		if dir != "." {
			if st, err := os.Lstat(child); err == nil && st.Mode()&os.ModeSymlink != 0 {
				continue
			}
		}
		if !regular(filepath.Join(child, "package-lock.json")) {
			continue
		}
		args := []string{"npm", "ci"}
		if dir != "." {
			args = append(args, "--prefix", dir)
		}
		args = append(args, "--ignore-scripts", "--no-audit", "--no-fund")
		if err := nodeProjectCommand(repo, args, 5*time.Minute, true); err != nil {
			return "", errors.New("npm 依赖准备失败")
		}
		if dir == "." {
			methods = append(methods, "npm")
		} else {
			methods = append(methods, "npm/"+dir)
		}
	}
	if len(methods) == 0 {
		return "none", nodeRequireClean(repo)
	}
	return strings.Join(methods, "+"), nodeRequireClean(repo)
}

func nodeRequireClean(repo string) error {
	status, err := nodeGit(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return errors.New("安装依赖改变源码或生成未忽略文件，已停止")
	}
	return nil
}

func nodeVerify(repo, level string) error {
	entry := filepath.Join(repo, "scripts", "verify")
	st, err := os.Lstat(entry)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 || st.Mode()&0111 == 0 {
		return errors.New("缺少可执行的 scripts/verify")
	}
	resolved, err := filepath.EvalSymlinks(entry)
	if err != nil || !within(repo, resolved) {
		return errors.New("验证入口路径无效")
	}
	if _, err := nodeGit(repo, "diff", "--check", "HEAD"); err != nil {
		return errors.New("diff 检查失败")
	}
	if err = nodeProjectCommand(repo, []string{entry, level}, 10*time.Minute, false); err != nil {
		return errors.New(level + " 验证失败")
	}
	return nil
}

func nodeInspectChanges(repo string) error {
	names, err := nodeGitRaw(repo, "diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil || len(names) == 0 {
		return errors.New("未生成改动")
	}
	pathPattern := regexp.MustCompile(`(?i)(^|/)(\.env($|\.)|auth\.json$|\.ssh/|id_(rsa|ed25519)|credentials[^/]*|.*\.(pem|key|p12)$)`)
	for _, name := range bytes.Split(names, []byte{0}) {
		if len(name) > 0 && pathPattern.Match(name) {
			return errors.New("候选提交含潜在敏感文件，拒绝传输")
		}
	}
	changes, err := nodeGit(repo, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0")
	if err != nil {
		return err
	}
	for _, line := range bytes.Split(changes, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("+")) && nodeSecretPattern.Match(line) {
			return errors.New("候选内容疑似包含凭据，拒绝传输")
		}
	}
	return nil
}

func nodeProtectedChanged(repo, from string) (bool, error) {
	args := []string{"diff", "--name-only", from}
	args = append(args, "--")
	args = append(args, nodeProtectedPaths...)
	b, err := nodeGit(repo, args...)
	return len(b) != 0, err
}

func nodeBundle(repo string) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "router-bundle-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "job.bundle")
	if _, err = nodeGit(repo, "bundle", "create", path, "HEAD"); err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil || st.Size() > nodePacketLimit {
		return nil, errors.New("代码包超过 512 MiB")
	}
	return os.ReadFile(path)
}

func nodeJob(req M, blob []byte) (M, []byte, error) {
	defer keepAwake()()
	return nodeJobAt(req, blob, nodeWorkspace())
}

func nodeJobAt(req M, blob []byte, workspace string) (M, []byte, error) {
	return nodeJobAs(req, blob, workspace, "")
}

// The local dispatcher selects the account. Incoming node requests never
// supply an account path.
func nodeJobAs(req M, blob []byte, workspace, account string) (M, []byte, error) {
	token := str(req["job"])
	op := str(req["op"])
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(token) || (op != "develop" && op != "review") {
		return nil, nil, errors.New("任务编号或操作错误")
	}
	st, err := os.Lstat(workspace)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, nil, errors.New("工作区不可用")
	}
	root := filepath.Join(workspace, "RouterTasks")
	if st, err := os.Lstat(root); err == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
		return nil, nil, errors.New("拒绝符号链接工作区")
	}
	if err = nodeEnsureDir(root); err != nil {
		return nil, nil, err
	}
	repo := filepath.Join(root, token+"-"+op)
	if _, err = os.Lstat(repo); err == nil || !errors.Is(err, os.ErrNotExist) {
		return nil, nil, errors.New("任务目录已占用")
	}
	sha := str(req["sha"])
	if err = nodeCheckout(repo, blob, sha); err != nil {
		return nil, nil, err
	}
	base := str(req["base"])
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(base) {
		return nil, nil, errors.New("无效基准")
	}
	offline := req["offline"] == true
	if op == "develop" {
		var usage M
		revision := req["revision"] == true
		if revision {
			parent, e := nodeGitText(repo, "rev-parse", "HEAD^")
			if e != nil || parent != base {
				return nil, nil, errors.New("整改基准不一致")
			}
		} else if base != sha {
			return nil, nil, errors.New("开发基准不一致")
		}
		method, e := nodePrepare(repo, offline)
		if e != nil {
			return nil, nil, e
		}
		deps, e := nodeEnvironmentFingerprint(repo, offline, method)
		if e != nil {
			return nil, nil, e
		}
		if revision {
			if _, e = nodeGit(repo, "reset", "--soft", base); e != nil {
				return nil, nil, e
			}
		}
		if offline {
			if e = os.WriteFile(filepath.Join(repo, "fixture.txt"), []byte("ready\n"), 0600); e != nil {
				return nil, nil, e
			}
			if req["chain"] == true || revision {
				if e = os.WriteFile(filepath.Join(repo, "step-"+token), []byte("ready\n"), 0600); e != nil {
					return nil, nil, e
				}
			}
		} else {
			goal := "仅修改当前任务项目文件，保留验证入口。禁止提交、部署、推送和访问凭据。\n" + str(req["goal"])
			if usage, e = nodeRunModel(repo, goal, false, time.Now().Add(20*time.Minute), account); e != nil {
				return nil, nil, e
			}
		}
		head, e := nodeGitText(repo, "rev-parse", "HEAD")
		if e != nil || head != base {
			return nil, nil, errors.New("基准已改变")
		}
		changed, e := nodeProtectedChanged(repo, "HEAD")
		if e != nil || changed {
			return nil, nil, errors.New("验证入口已修改")
		}
		if _, e = nodeGit(repo, "add", "-A"); e != nil {
			return nil, nil, e
		}
		changed, e = nodeProtectedChanged(repo, "--cached")
		if e != nil || changed {
			return nil, nil, errors.New("依赖或验证入口已修改，需人工审核")
		}
		if e = nodeInspectChanges(repo); e != nil {
			return nil, nil, e
		}
		before, e := nodeFingerprint(repo)
		if e != nil {
			return nil, nil, e
		}
		if e = nodeVerify(repo, "quick"); e != nil {
			return nil, nil, e
		}
		after, e := nodeFingerprint(repo)
		if e != nil || before != after {
			return nil, nil, errors.New("验证改变了文件")
		}
		if _, e = nodeGit(repo, "commit", "-qm", "Candidate "+token); e != nil {
			return nil, nil, e
		}
		candidate, e := nodeGitText(repo, "rev-parse", "HEAD")
		if e != nil || candidate == base {
			return nil, nil, errors.New("候选提交无效")
		}
		bundle, e := nodeBundle(repo)
		if e != nil {
			return nil, nil, e
		}
		return addNodeUsage(nil, usage, M{"sha": candidate, "quick": true, "deps": deps}), bundle, nil
	}
	parent, err := nodeGitText(repo, "rev-parse", "HEAD^")
	if err != nil || parent != base {
		return nil, nil, errors.New("候选提交的父版本不符")
	}
	changed, err := nodeProtectedChanged(repo, base)
	if err != nil || changed {
		return nil, nil, errors.New("依赖或验证入口已变化")
	}
	method, err := nodePrepare(repo, offline)
	if err != nil {
		return nil, nil, err
	}
	deps, err := nodeEnvironmentFingerprint(repo, offline, method)
	if err != nil {
		return nil, nil, err
	}
	head, err := nodeGitText(repo, "rev-parse", "HEAD")
	if err != nil || head != sha {
		return nil, nil, errors.New("项目准备改变审核版本")
	}
	if _, err = nodeGit(repo, "diff", "--check", base, sha); err != nil {
		return nil, nil, errors.New("候选 diff 检查失败")
	}
	tree, err := nodeGitText(repo, "write-tree")
	if err != nil {
		return nil, nil, err
	}
	commitTree, err := nodeGitText(repo, "rev-parse", sha+"^{tree}")
	if err != nil || tree != commitTree {
		return nil, nil, errors.New("候选树不一致")
	}
	before, err := nodeFingerprint(repo)
	if err != nil {
		return nil, nil, err
	}
	if err = nodeVerify(repo, "full"); err != nil {
		return nil, nil, err
	}
	var report M
	if offline {
		data, e := os.ReadFile(filepath.Join(repo, "fixture.txt"))
		if e != nil || string(data) != "ready\n" {
			return nil, nil, errors.New("演练断言失败")
		}
		report = M{"pass": true, "findings": []any{}}
	} else {
		criteria := workflowCriteria(req["criteria"])
		prompt := nodeWorkflowReviewPrompt(str(req["goal"]), criteria)
		deadline := time.Now().Add(20 * time.Minute)
		reviewer := str(req["reviewer"])
		if account == "" {
			report, err = nodeAuditCriteria(repo, prompt, reviewer, deadline, criteria)
		} else if reviewer == "" || reviewer == "codex" {
			report, err = nodeRunModelCriteria(repo, prompt, true, deadline, account, criteria)
		} else {
			return nil, nil, errors.New("本机指定账号仅支持 Codex 审核")
		}
		if err != nil {
			return nil, nil, err
		}
	}
	after, err := nodeFingerprint(repo)
	if err != nil || before != after {
		return nil, nil, errors.New("审查或验证改变了被审内容")
	}
	criteria := workflowCriteria(req["criteria"])
	passed, findings, checks, err := nodeWorkflowReview(report, criteria, sha, true)
	if err != nil {
		return nil, nil, err
	}
	if offline && len(criteria) > 0 {
		checks = nodeWorkflowSyntheticChecks(criteria, sha, "离线演练 fixture.txt 为 ready，候选完整验证成功")
		passed = true
	}
	details := nodeSanitized(findings)
	return addNodeUsage(nil, report, M{"sha": sha, "full": true, "deps": deps, "passed": passed,
		"findings": len(findings), "details": details, "checks": checks}), nil, nil
}

func nodeAudit(repo, prompt, reviewer string, deadline time.Time) (M, error) {
	return nodeAuditCriteria(repo, prompt, reviewer, deadline, nil)
}

func nodeAuditCriteria(repo, prompt, reviewer string, deadline time.Time, criteria []string) (M, error) {
	if reviewer == "" || reviewer == "codex" {
		return nodeRunModelCriteria(repo, prompt, true, deadline, "", criteria)
	}
	if !regexp.MustCompile(`^deepseek/[A-Za-z0-9._-]+$`).MatchString(reviewer) {
		return nil, errors.New("不支持的审核模型")
	}
	if nodeDoctor(false)["deepseek_auth"] != true {
		return nil, errors.New("DeepSeek 尚未配置")
	}
	schema := nodeWorkflowReviewSchema(criteria)
	encoded, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	payload := prompt + "\n仅输出符合下列 schema 的 JSON：" + string(encoded)
	exe, err := exec.LookPath("opencode")
	if err != nil {
		return nil, errors.New("OpenCode CLI 不可用")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "run", "--agent", "plan", "--model", reviewer, payload)
	cmd.Dir = repo
	cmd.Stderr = io.Discard
	var stdout cappedBuffer
	stdout.limit = 512000
	cmd.Stdout = &stdout
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("审核模型超时")
		}
		return nil, errors.New("审核模型执行失败")
	}
	var report M
	if json.Unmarshal(stdout.Bytes(), &report) != nil || report == nil {
		return nil, errors.New("审查格式异常")
	}
	return report, nil
}

func nodeValidateReview(report M) (bool, []any, error) {
	passed, ok := report["pass"].(bool)
	findings, okFindings := report["findings"].([]any)
	if !ok || !okFindings {
		return false, nil, errors.New("审查格式异常")
	}
	for _, raw := range findings {
		f := obj(raw)
		severity, detail := str(f["severity"]), str(f["detail"])
		if f == nil || (severity != "critical" && severity != "high" && severity != "medium" && severity != "low") || strings.TrimSpace(detail) == "" {
			return false, nil, errors.New("审查问题格式异常")
		}
	}
	return passed && !nodeHasHigh(findings), findings, nil
}

func nodeHasHigh(findings []any) bool {
	for _, raw := range findings {
		sev := str(obj(raw)["severity"])
		if sev == "critical" || sev == "high" {
			return true
		}
	}
	return false
}

func nodeSanitized(findings []any) []any {
	if len(findings) > 10 {
		findings = findings[:10]
	}
	result := make([]any, 0, len(findings))
	for _, raw := range findings {
		f := obj(raw)
		detail := strings.Join(strings.Fields(str(f["detail"])), " ")
		if nodeSecretPattern.MatchString(detail) || regexp.MustCompile(`(?i)(/Users/|/home/|bearer |://[^ ]+@|[\w-]{40,})`).MatchString(detail) {
			detail = "内容可能敏感，请人工检查"
		}
		var clean strings.Builder
		for _, r := range detail {
			if r >= 0x20 && r != 0x7f {
				clean.WriteRune(r)
			}
			if clean.Len() >= 240 {
				break
			}
		}
		result = append(result, M{"severity": str(f["severity"]), "detail": clean.String()})
	}
	return result
}

func nodeRunModel(repo, prompt string, review bool, deadline time.Time, account string) (M, error) {
	return nodeRunModelCriteria(repo, prompt, review, deadline, account, nil)
}

func nodeRunModelCriteria(repo, prompt string, review bool, deadline time.Time, account string, criteria []string) (M, error) {
	if time.Now().After(deadline) {
		return nil, errors.New("超出任务时限")
	}
	exe, err := exec.LookPath("codex")
	if err != nil {
		return nil, errors.New("Codex CLI 不可用")
	}
	tmp, err := os.MkdirTemp("", "router-model-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	args := []string{"-a", "never", "exec", "--ephemeral", "--json", "--sandbox", "workspace-write"}
	if review {
		args[len(args)-1] = "read-only"
		schema := nodeWorkflowReviewSchema(criteria)
		schemaBytes, _ := json.Marshal(schema)
		schemaPath := filepath.Join(tmp, "schema.json")
		resultPath := filepath.Join(tmp, "result.json")
		if err = os.WriteFile(schemaPath, schemaBytes, 0600); err != nil {
			return nil, err
		}
		args = append(args, "--output-schema", schemaPath, "-o", resultPath)
	}
	if account != "" {
		args = append([]string{"-c", `cli_auth_credentials_store="file"`}, args...)
	}
	args = append(args, "-")
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = repo
	if account != "" {
		cmd.Env = setEnv(os.Environ(), "CODEX_HOME", account)
	}
	cmd.Stdin = strings.NewReader(prompt)
	usage := new(nodeUsageWriter)
	cmd.Stdout, cmd.Stderr = usage, io.Discard
	started := time.Now()
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("Codex 任务超时")
		}
		return nil, errors.New("Codex 进程失败，请检查授权、沙箱和模型可用性")
	}
	counts := usage.result()
	counts["codexStartedMs"], counts["codexEndedMs"] = started.UnixMilli(), time.Now().UnixMilli()
	if !review {
		return counts, nil
	}
	resultPath := filepath.Join(tmp, "result.json")
	st, err := os.Stat(resultPath)
	if err != nil || st.Size() >= 512000 {
		return nil, errors.New("未收到有效的审查报告")
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, err
	}
	var result M
	if json.Unmarshal(data, &result) != nil || result == nil {
		return nil, errors.New("审查格式异常")
	}
	delete(result, "tokens")
	delete(result, "input")
	delete(result, "output")
	return addNodeUsage(nil, counts, result), nil
}
