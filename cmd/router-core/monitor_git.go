package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const monitorGitOutputLimit = 4 << 20

var monitorGitRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)
var monitorGitSCP = regexp.MustCompile(`^(git@github\.com):([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(?:\.git)?)$`)
var monitorGitSensitivePath = regexp.MustCompile(`(?i)(^|/)(\.env($|\.)|auth\.json$|\.ssh/|id_(rsa|ed25519)|credentials[^/]*|.*\.(pem|key|p12)$)`)

func monitorOrigin(root string) (string, error) {
	if _, err := monitorGit(root, 10*time.Second, "rev-parse", "--show-toplevel"); err != nil {
		return "", errors.New("项目不是可读的 Git 仓库")
	}
	keys, err := monitorGitConfigNames(root)
	if err != nil {
		return "", err
	}
	for _, key := range keys {
		if monitorDangerousConfigKey(key) {
			return "", errors.New("远程仓库配置包含不安全的地址重写或辅助命令")
		}
	}
	if _, err = monitorCredentialHelpers(root); err != nil {
		return "", err
	}
	fetch, err := monitorGitConfigValues(root, "remote.origin.url")
	if err != nil || len(fetch) != 1 {
		return "", errors.New("远程仓库必须只有一个拉取地址")
	}
	push, err := monitorGitConfigValues(root, "remote.origin.pushurl")
	if err != nil || len(push) > 1 {
		return "", errors.New("远程仓库必须只有一个推送地址")
	}
	if err = monitorValidateOrigin(fetch[0]); err != nil {
		return "", err
	}
	effectivePush := fetch[0]
	if len(push) == 1 {
		effectivePush = push[0]
	}
	if err = monitorValidateOrigin(effectivePush); err != nil || effectivePush != fetch[0] {
		return "", errors.New("远程仓库拉取地址与推送地址不一致")
	}
	return fetch[0], nil
}

func monitorGitConfigNames(root string) ([]string, error) {
	out, err := monitorGit(root, 10*time.Second, "config", "--local", "--null", "--name-only", "--list")
	if err != nil {
		return nil, errors.New("无法读取远程仓库配置")
	}
	var keys []string
	for _, key := range bytes.Split(out, []byte{0}) {
		if len(key) != 0 {
			keys = append(keys, strings.ToLower(string(key)))
		}
	}
	return keys, nil
}

func monitorGitConfigValues(root, key string) ([]string, error) {
	out, err := monitorGit(root, 10*time.Second, "config", "--local", "--null", "--get-all", key)
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 && len(out) == 0 {
			return nil, nil
		}
		return nil, err
	}
	values := bytes.Split(out, []byte{0})
	if len(values) > 0 && len(values[len(values)-1]) == 0 {
		values = values[:len(values)-1]
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, string(value))
	}
	return result, nil
}

func monitorDangerousConfigKey(key string) bool {
	if key == "core.sshcommand" || key == "core.gitproxy" || key == "remote.origin.vcs" || key == "remote.origin.uploadpack" || key == "remote.origin.receivepack" || key == "remote.origin.proxy" {
		return true
	}
	if strings.HasPrefix(key, "url.") && (strings.HasSuffix(key, ".insteadof") || strings.HasSuffix(key, ".pushinsteadof")) {
		return true
	}
	return strings.HasPrefix(key, "protocol.") && strings.HasSuffix(key, ".allow")
}

func monitorValidateOrigin(origin string) error {
	if origin == "" || strings.TrimSpace(origin) != origin || strings.HasPrefix(origin, "-") || strings.ContainsAny(origin, "\x00\r\n\\") {
		return errors.New("远程仓库地址格式无效")
	}
	for _, r := range origin {
		if r < 0x20 || r == 0x7f {
			return errors.New("远程仓库地址格式无效")
		}
	}
	if filepath.IsAbs(origin) {
		return nil
	}
	if monitorGitSCP.MatchString(origin) {
		return nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("远程仓库地址格式无效")
	}
	switch strings.ToLower(u.Scheme) {
	case "file":
		if (u.Host == "" || strings.EqualFold(u.Host, "localhost")) && u.User == nil && filepath.IsAbs(u.Path) {
			return nil
		}
	case "ssh":
		if u.Hostname() == "" {
			return errors.New("远程仓库地址格式无效")
		}
		if u.User != nil {
			if _, hasPassword := u.User.Password(); hasPassword {
				return errors.New("不得在远程仓库地址中嵌入凭据")
			}
			if strings.HasPrefix(u.User.Username(), "-") || strings.ContainsAny(u.User.Username(), " \t\r\n") {
				return errors.New("远程仓库地址格式无效")
			}
		}
		if !strings.HasPrefix(u.Path, "/") || u.Path == "/" || strings.HasPrefix(u.Hostname(), "-") {
			return errors.New("远程仓库地址格式无效")
		}
		return nil
	case "https":
		if u.Hostname() == "" {
			return errors.New("远程仓库地址格式无效")
		}
		if u.User != nil {
			return errors.New("不得在远程仓库地址中嵌入凭据")
		}
		if u.Path != "" && u.Path != "/" && !strings.HasPrefix(u.Hostname(), "-") {
			return nil
		}
	}
	return errors.New("远程仓库仅支持绝对本地路径、SSH、HTTPS 或 GitHub SCP 地址")
}

func monitorValidateBranch(root, branch string) error {
	if branch == "" || strings.Contains(branch, "@{") || strings.HasPrefix(branch, "-") || branch == "HEAD" {
		return errors.New("分支名称无效")
	}
	if _, err := monitorGit(root, 5*time.Second, "check-ref-format", "refs/heads/"+branch); err != nil {
		return errors.New("分支名称无效")
	}
	return nil
}

func monitorTip(root, origin, branch string) (string, error) {
	if err := monitorValidateOrigin(origin); err != nil {
		return "", err
	}
	if err := monitorValidateBranch(root, branch); err != nil {
		return "", err
	}
	out, err := monitorGit(root, 20*time.Second, "ls-remote", "--heads", "--refs", "--exit-code", origin, "refs/heads/"+branch)
	if err != nil {
		return "", errors.New("无法读取远程分支最新提交")
	}
	rows := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(rows) != 1 {
		return "", errors.New("远程分支响应无效")
	}
	sha, ref, ok := strings.Cut(rows[0], "\t")
	if !ok || !monitorGitRevision.MatchString(sha) || ref != "refs/heads/"+branch {
		return "", errors.New("远程分支响应无效")
	}
	return sha, nil
}

func monitorSource(root, origin, branch, expected string) ([]byte, error) {
	actual, err := monitorOrigin(root)
	if err != nil || actual != origin {
		return nil, errors.New("远程仓库地址已变化，请重新检查")
	}
	if !monitorGitRevision.MatchString(expected) {
		return nil, errors.New("代码版本编号无效")
	}
	if err = monitorValidateBranch(root, branch); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "router-monitor-source-*")
	if err != nil {
		return nil, errors.New("无法创建隔离的代码副本")
	}
	defer os.RemoveAll(tmp)
	repo := filepath.Join(tmp, "repo")
	if _, err = monitorGit(tmp, 30*time.Second, "init", "-q", repo); err != nil {
		return nil, errors.New("无法初始化隔离的代码副本")
	}
	helpers, err := monitorCredentialHelpers(root)
	if err != nil {
		return nil, err
	}
	if _, err = monitorGitWithHelpers(repo, 2*time.Minute, helpers, "fetch", "--no-tags", "--no-recurse-submodules", origin, "refs/heads/"+branch); err != nil {
		return nil, errors.New("无法获取远程代码")
	}
	got, err := monitorGit(repo, 10*time.Second, "rev-parse", "FETCH_HEAD")
	if err != nil || strings.TrimSpace(string(got)) != expected {
		return nil, errors.New("远程分支最新提交与预期版本不一致")
	}
	if _, err = monitorGit(repo, 30*time.Second, "checkout", "--detach", "--force", expected); err != nil {
		return nil, errors.New("无法检出远程代码")
	}
	if err = monitorVerifyEntry(repo, expected); err != nil {
		return nil, err
	}
	return nodeBundle(repo)
}

func monitorVerifyEntry(repo, sha string) error {
	rows, err := monitorGit(repo, 10*time.Second, "ls-tree", "-z", sha, "--", "scripts/verify")
	if err != nil {
		return errors.New("无法核对 scripts/verify")
	}
	entry := strings.TrimSuffix(string(rows), "\x00")
	meta, path, ok := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if !ok || path != "scripts/verify" || len(fields) != 3 || fields[0] != "100755" || fields[1] != "blob" || !monitorGitRevision.MatchString(fields[2]) {
		return errors.New("远程代码必须跟踪可执行的 scripts/verify")
	}
	for _, name := range []string{"scripts", "scripts/verify"} {
		st, statErr := os.Lstat(filepath.Join(repo, name))
		if statErr != nil || st.Mode()&os.ModeSymlink != 0 || (name == "scripts" && !st.IsDir()) || (name == "scripts/verify" && (!st.Mode().IsRegular() || st.Mode()&0111 == 0)) {
			return errors.New("远程代码的 scripts/verify 路径无效")
		}
	}
	return nil
}

func monitorPublish(root, origin, branch, base, sha string, bundle []byte, push bool) (string, error) {
	actual, err := monitorOrigin(root)
	if err != nil || actual != origin {
		return "", errors.New("远程仓库地址已变化，请重新检查")
	}
	if !monitorGitRevision.MatchString(base) || !monitorGitRevision.MatchString(sha) || len(bundle) == 0 || len(bundle) > nodePacketLimit {
		return "", errors.New("候选代码包无效")
	}
	if err = monitorValidateBranch(root, branch); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "router-monitor-publish-*")
	if err != nil {
		return "", errors.New("无法创建隔离的候选代码副本")
	}
	defer os.RemoveAll(tmp)
	repo := filepath.Join(tmp, "repo")
	if err = nodeCheckout(repo, bundle, sha); err != nil {
		return "", errors.New("候选代码包校验失败")
	}
	head, err := nodeGitText(repo, "rev-parse", "HEAD")
	if err != nil || head != sha {
		return "", errors.New("候选代码版本不一致")
	}
	parents, err := nodeGitText(repo, "show", "-s", "--format=%P", sha)
	parentList := strings.Fields(parents)
	if err != nil || len(parentList) != 1 || parentList[0] != base {
		return "", errors.New("候选代码必须是远程分支最新提交的单步子提交")
	}
	if _, err = nodeGit(repo, "merge-base", "--is-ancestor", base, sha); err != nil {
		return "", errors.New("候选代码不是远程分支的快进后继")
	}
	changed, err := monitorCandidateFiles(repo, base, sha)
	if err != nil {
		return "", err
	}
	if !changed {
		return "unchanged", nil
	}
	if !push {
		return "candidate", nil
	}
	currentOrigin, err := monitorOrigin(root)
	if err != nil || currentOrigin != origin {
		return "", errors.New("远程仓库地址已变化，请重新检查")
	}
	tip, err := monitorTip(root, origin, branch)
	if err != nil {
		return "", err
	}
	if tip == sha {
		return "pushed", nil
	}
	if tip != base {
		return "", errors.New("远程分支已变化，候选代码未推送")
	}
	ref := "refs/heads/" + branch
	lease := "--force-with-lease=" + ref + ":" + base
	helpers, helperErr := monitorCredentialHelpers(root)
	if helperErr != nil {
		return "", helperErr
	}
	if _, err = monitorGitWithHelpers(repo, 2*time.Minute, helpers, "push", "--porcelain", lease, origin, sha+":"+ref); err != nil {
		if current, tipErr := monitorTip(root, origin, branch); tipErr == nil && current == sha {
			return "pushed", nil
		}
		return "", errors.New("候选代码推送失败，尚未确认远程分支")
	}
	tip, err = monitorTip(root, origin, branch)
	if err != nil || tip != sha {
		return "", errors.New("推送完成后尚未确认远程分支")
	}
	return "pushed", nil
}

func monitorCandidateFiles(repo, base, sha string) (bool, error) {
	args := []string{"diff", "--name-only", "--no-renames", "-z", base, sha}
	names, err := nodeGitRaw(repo, args...)
	if err != nil {
		return false, errors.New("无法核对候选代码差异")
	}
	if len(names) == 0 {
		return false, nil
	}
	for _, path := range bytes.Split(names, []byte{0}) {
		if len(path) == 0 {
			continue
		}
		if monitorGitSensitivePath.Match(path) {
			return false, errors.New("候选代码包含潜在敏感文件")
		}
	}
	protected := append([]string(nil), nodeProtectedPaths...)
	protected = append(protected, ".github/workflows", ":(glob).github/workflows/**")
	protectedArgs := []string{"diff", "--name-only", "--no-renames", "-z", base, sha, "--"}
	protectedArgs = append(protectedArgs, protected...)
	protectedNames, err := nodeGitRaw(repo, protectedArgs...)
	if err != nil || len(protectedNames) != 0 {
		return false, errors.New("候选代码修改了受保护的依赖、验证或自动化文件")
	}
	raw, err := nodeGit(repo, "diff", "--raw", "--no-abbrev", "--no-renames", base, sha)
	if err != nil {
		return false, errors.New("无法核对候选代码文件类型")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || line[0] != ':' {
			continue
		}
		meta, _, ok := strings.Cut(line, "\t")
		if !ok {
			return false, errors.New("候选代码差异格式无效")
		}
		fields := strings.Fields(meta)
		if len(fields) < 2 {
			return false, errors.New("候选代码差异格式无效")
		}
		oldMode := strings.TrimPrefix(fields[0], ":")
		if oldMode == "120000" || oldMode == "160000" || fields[1] == "120000" || fields[1] == "160000" {
			return false, errors.New("候选代码不得新增或改动符号链接及子模块")
		}
	}
	diff, err := nodeGit(repo, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0", base, sha)
	if err != nil {
		return false, errors.New("无法核对候选代码内容")
	}
	for _, line := range bytes.Split(diff, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("+")) && !bytes.HasPrefix(line, []byte("+++")) && nodeSecretPattern.Match(line) {
			return false, errors.New("候选代码内容疑似包含凭据")
		}
	}
	return true, nil
}

func monitorGit(root string, timeout time.Duration, args ...string) ([]byte, error) {
	helpers, err := monitorCredentialHelpers(root)
	if err != nil {
		return nil, err
	}
	return monitorGitWithHelpers(root, timeout, helpers, args...)
}

func monitorGitWithHelpers(root string, timeout time.Duration, helpers monitorCredentialConfig, args ...string) ([]byte, error) {
	full := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "gc.auto=0",
		"-c", "maintenance.auto=false",
		"-c", "commit.gpgsign=false",
		"-c", "core.sshCommand=ssh -oBatchMode=yes -oStrictHostKeyChecking=yes -oProxyCommand=none -oProxyJump=none -oPermitLocalCommand=no -oRemoteCommand=none -oClearAllForwardings=yes",
		"-c", "credential.helper=",
		"-c", "credential.https://github.com.helper=",
	}
	for _, action := range helpers.actions {
		full = append(full, "-c", action.key+"="+action.value)
	}
	full = append(full, args...)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", full...)
	if root != "" {
		cmd.Dir = root
	}
	cmd.Env = monitorGitEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var stdout cappedBuffer
	stdout.limit = monitorGitOutputLimit
	cmd.Stdout, cmd.Stderr = &stdout, io.Discard
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func monitorGitEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "LANG", "LC_ALL", "SSH_AUTH_SOCK"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	env = append(env,
		"HOME="+homeDir(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=router-disabled-askpass",
		"SSH_ASKPASS=router-disabled-askpass",
		"SSH_ASKPASS_REQUIRE=never",
		"GCM_INTERACTIVE=never",
	)
	return env
}

func monitorCredentialHelpers(roots ...string) (monitorCredentialConfig, error) {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + homeDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	global, err := monitorReadCredentialValues(ctx, env, "--global", "", "credential.helper")
	if err != nil {
		return monitorCredentialConfig{}, errors.New("无法验证 Git 凭据辅助程序配置")
	}
	globalScoped, err := monitorReadCredentialValues(ctx, env, "--global", "", "credential.https://github.com.helper")
	if err != nil {
		return monitorCredentialConfig{}, errors.New("无法验证 GitHub 凭据辅助程序配置")
	}
	var local, localScoped []string
	if len(roots) > 0 && roots[0] != "" && existsEntry(filepath.Join(roots[0], ".git")) {
		local, err = monitorReadCredentialValues(ctx, env, "--local", roots[0], "credential.helper")
		if err != nil {
			return monitorCredentialConfig{}, errors.New("无法验证项目 Git 凭据辅助程序配置")
		}
		localScoped, err = monitorReadCredentialValues(ctx, env, "--local", roots[0], "credential.https://github.com.helper")
		if err != nil {
			return monitorCredentialConfig{}, errors.New("无法验证项目 GitHub 凭据辅助程序配置")
		}
	}
	var result monitorCredentialConfig
	for _, set := range []struct {
		key    string
		values []string
		github bool
	}{{"credential.helper", global, false}, {"credential.https://github.com.helper", globalScoped, true}, {"credential.helper", local, false}, {"credential.https://github.com.helper", localScoped, true}} {
		for _, helper := range set.values {
			value := helper
			if helper != "" && set.github {
				var ok bool
				value, ok = monitorGHCredentialHelper(helper)
				if !ok {
					return monitorCredentialConfig{}, errors.New("GitHub 凭据辅助程序不在安全允许清单")
				}
			} else if helper != "" && !monitorCredentialHelperAllowed(helper) {
				return monitorCredentialConfig{}, errors.New("Git 凭据辅助程序不在安全允许清单")
			}
			result.actions = append(result.actions, monitorCredentialAction{key: set.key, value: value})
		}
	}
	return result, nil
}

type monitorCredentialConfig struct {
	actions []monitorCredentialAction
}

type monitorCredentialAction struct {
	key, value string
}

func monitorReadCredentialValues(ctx context.Context, env []string, scope, root, key string) ([]string, error) {
	args := []string{"config", scope, "--null", "--get-all", key}
	if root != "" {
		args = append([]string{"-C", root}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 && len(out) == 0 {
			return nil, nil
		}
		return nil, err
	}
	rows := bytes.Split(out, []byte{0})
	if len(rows) != 0 && len(rows[len(rows)-1]) == 0 {
		rows = rows[:len(rows)-1]
	}
	values := make([]string, 0, len(rows))
	for _, row := range rows {
		values = append(values, string(row))
	}
	return values, nil
}

func monitorGHCredentialHelper(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "!") {
		return "", false
	}
	command := strings.TrimPrefix(raw, "!")
	path, rest, ok := monitorShellCommandToken(command)
	if !ok {
		return "", false
	}
	args := strings.Fields(rest)
	if len(args) != 2 || args[0] != "auth" || args[1] != "git-credential" || strings.ContainsAny(rest, "'\"`$;&|<>\\") {
		return "", false
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	trusted, err := exec.LookPath("gh")
	if err != nil {
		return "", false
	}
	trusted, err = filepath.EvalSymlinks(trusted)
	if err != nil {
		return "", false
	}
	trusted, err = filepath.Abs(trusted)
	if err != nil {
		return "", false
	}
	if path != "gh" {
		if !filepath.IsAbs(path) {
			return "", false
		}
		resolved, resolveErr := filepath.EvalSymlinks(path)
		if resolveErr != nil {
			return "", false
		}
		resolved, resolveErr = filepath.Abs(resolved)
		if resolveErr != nil || resolved != trusted {
			return "", false
		}
	}
	if strings.ContainsAny(trusted, "'\r\n") {
		return "", false
	}
	return "!'" + trusted + "' auth git-credential", true
}

func monitorShellCommandToken(raw string) (string, string, bool) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", "", false
	}
	quote := byte(0)
	start, end := 0, 0
	if raw[0] == '\'' || raw[0] == '"' {
		quote = raw[0]
		start = 1
		for end = start; end < len(raw) && raw[end] != quote; end++ {
		}
		if end >= len(raw) {
			return "", "", false
		}
		path := raw[start:end]
		rest := raw[end+1:]
		if rest != "" && rest[0] != ' ' {
			return "", "", false
		}
		if strings.ContainsAny(path, "`$;&|<>\\") {
			return "", "", false
		}
		return path, strings.TrimSpace(rest), true
	}
	for end = 0; end < len(raw) && raw[end] != ' '; end++ {
	}
	path := raw[:end]
	rest := strings.TrimSpace(raw[end:])
	if path == "" || strings.ContainsAny(path, "'\"`$;&|<>\\") || strings.ContainsAny(rest, "'\"`$;&|<>\\") {
		return "", "", false
	}
	return path, rest, true
}

func monitorCredentialHelperAllowed(helper string) bool {
	switch helper {
	case "cache", "store", "osxkeychain", "manager", "manager-core", "libsecret", "wincred":
		return true
	default:
		return false
	}
}
