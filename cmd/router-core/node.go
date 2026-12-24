package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const nodePacketLimit = 512 << 20

var nodeToolNames = []string{"git", "rtk", "codex", "opencode", "hapi", "uv"}
var nodeRequiredTools = []string{"git", "codex"}
var nodeSyncOptionalTools = map[string]bool{"rtk": true, "opencode": true, "hapi": true, "uv": true}

func nodeHome() string { return homeDir() }

func nodeBase() string { return filepath.Join(nodeHome(), ".local", "share", "router-cluster") }

func nodeWorkspace() string { return filepath.Join(nodeHome(), "HAPI-Work") }

func nodeEnsureDir(path string) error {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return errors.New("节点目录不安全")
		}
		if st.Mode().Perm()&0077 != 0 {
			return errors.New("节点目录权限不安全")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	return os.Chmod(path, 0700)
}

func nodeReadHeader(r *bufio.Reader) ([]byte, error) {
	line := make([]byte, 0, 1024)
	for len(line) <= 32768 {
		b, err := r.ReadByte()
		if err != nil {
			return nil, errors.New("请求头不完整")
		}
		if b == '\n' {
			return line, nil
		}
		line = append(line, b)
	}
	return nil, errors.New("请求过长")
}

func nodeFrameResponse(out io.Writer, info M, body []byte) error {
	if len(body) > nodePacketLimit {
		return errors.New("响应数据包过大")
	}
	sum := sha256.Sum256(body)
	info["size"] = len(body)
	info["sum"] = hex.EncodeToString(sum[:])
	header, err := json.Marshal(info)
	if err != nil || len(header) >= 32768 {
		return errors.New("响应头无效")
	}
	if _, err = out.Write(append(header, '\n')); err != nil {
		return err
	}
	_, err = out.Write(body)
	return err
}

func nodeCommand(args []string) error {
	peer := false
	if len(args) == 1 && args[0] == "--peer" {
		peer = true
	} else if len(args) != 0 {
		return errors.New("未知节点参数")
	}
	oldUmask := syscallUmask(0077)
	defer syscallUmask(oldUmask)
	if err := nodeEnsureDir(nodeBase()); err != nil {
		return nodeFrameResponse(os.Stdout, M{"error": "节点目录不可用"}, nil)
	}
	paths := []string{filepath.Join(nodeBase(), "bin"), filepath.Join(nodeHome(), ".local", "bin"),
		"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	os.Setenv("PATH", strings.Join(paths, string(os.PathListSeparator)))
	r := bufio.NewReader(os.Stdin)
	line, err := nodeReadHeader(r)
	if err != nil {
		return nodeFrameResponse(os.Stdout, M{"error": err.Error()}, nil)
	}
	var req M
	if json.Unmarshal(line, &req) != nil || req == nil {
		return nodeFrameResponse(os.Stdout, M{"error": "请求头无效"}, nil)
	}
	if n, ok := req["size"].(float64); !ok || n < 0 || n > nodePacketLimit || n != float64(int64(n)) {
		return nodeFrameResponse(os.Stdout, M{"error": "传输大小无效"}, nil)
	}
	size := int64(req["size"].(float64))
	want := str(req["sum"])
	if !sha256Pattern.MatchString(want) {
		return nodeFrameResponse(os.Stdout, M{"error": "传输校验失败"}, nil)
	}
	body := make([]byte, int(size))
	if _, err = io.ReadFull(r, body); err != nil {
		return nodeFrameResponse(os.Stdout, M{"error": "传输大小无效"}, nil)
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != want {
		return nodeFrameResponse(os.Stdout, M{"error": "传输校验失败"}, nil)
	}
	op := str(req["op"])
	streamConsole := req["console_stream"] == true && (op == "develop" || op == "review")
	delete(req, "console_stream")
	delete(req, "_console")
	var consoleMu sync.Mutex
	if streamConsole {
		consoleBytes := 0
		consoleTruncated := false
		req["_console"] = consoleEmit(func(event M) {
			consoleMu.Lock()
			defer consoleMu.Unlock()
			frame, frameErr := consoleEventFrame(event)
			if frameErr != nil || frame == nil {
				return
			}
			if consoleBytes+len(frame) > consoleFrameTotalLimit {
				if !consoleTruncated {
					consoleTruncated = true
					truncated, _ := consoleEventFrame(M{"kind": "output", "text": "Console output truncated", "truncated": true})
					if len(truncated) > 0 && consoleBytes+len(truncated) <= consoleFrameTotalLimit {
						if _, writeErr := os.Stdout.Write(truncated); writeErr == nil {
							consoleBytes += len(truncated)
						}
					}
				}
				return
			}
			if _, writeErr := os.Stdout.Write(frame); writeErr == nil {
				consoleBytes += len(frame)
			}
		})
	}
	if !nodeReadOnlyOperation(op) {
		release, lockErr := lockFile(filepath.Join(nodeBase(), "node.lock"), true)
		if lockErr != nil {
			return nodeFrameResponse(os.Stdout, M{"error": "节点忙，请稍后重试"}, nil)
		}
		defer release()
	}
	info, payload, callErr := nodeHandle(req, body, peer)
	if callErr != nil {
		metrics := M{"error": nodeError(callErr)}
		if op == "develop" || op == "review" {
			for k, v := range nodeFailedUsage(info) {
				metrics[k] = v
			}
		}
		info = metrics
		payload = nil
	}
	if streamConsole {
		consoleMu.Lock()
		defer consoleMu.Unlock()
	}
	return nodeFrameResponse(os.Stdout, info, payload)
}

func nodeReadOnlyOperation(op string) bool {
	switch op {
	case "fleet-service":
		return true
	case "doctor", "fleet-probe", "fleet-status", "fleet-result", "fleet-enqueue", "fleet-workflow-status", "fleet-workflow-result", "fleet-workflow-submit", "fleet-workflow-retry", "fleet-workflow-control", "fleet-workflow-console", "fleet-workflow-heartbeat", "fleet-workflow-claim", "fleet-workflow-report":
		return true
	default:
		return false
	}
}

func syscallUmask(mask int) int {
	return syscall.Umask(mask)
}

func nodeHandle(req M, body []byte, peer bool) (M, []byte, error) {
	op := str(req["op"])
	if op == "" {
		return nil, nil, errors.New("未知操作")
	}
	if peer && op != "fleet-probe" && op != "develop" && op != "review" {
		return nil, nil, errors.New("连接仅限任务执行")
	}
	if strings.HasPrefix(op, "fleet-") {
		return fleetControl(req, body)
	}
	switch op {
	case "doctor":
		info := nodeDoctor(numBool(req["live"]))
		if numBool(req["build"]) {
			versions := M{}
			for _, name := range []string{"go", "node", "npm"} {
				versions[name] = nodeEnvironmentToolVersion(name)
			}
			info["build"] = versions
		}
		return info, nil, nil
	case "install-go-cache":
		return installModulePackage(str(req["key"]), body)
	case "install":
		return nodeInstall(req, body)
	case "develop", "review":
		if req["jointAccount"] != nil && (!peer || req["jointScope"] == nil || req["op"] != "review") || req["jointModel"] != nil && req["jointAccount"] == nil {
			return nil, nil, errors.New("仅常驻调度器可申请独立终审账号")
		}
		if str(req["release"]) != clusterRelease() {
			return nil, nil, errors.New("节点版本已变化")
		}
		if req["offline"] != true {
			d := nodeDoctor(false)
			if str(d["account"]) == "paused" || str(d["account"]) == "invalid" || str(d["account"]) == "unknown" {
				return nil, nil, errors.New("默认账号不可用")
			}
		}
		if req["receipt"] == true {
			return fleetRecorded(req, body)
		}
		return nodeJob(req, body)
	default:
		return nil, nil, errors.New("未知操作")
	}
}

func numBool(v any) bool { return v == true }

func nodeError(err error) string {
	if err == nil {
		return "节点执行失败"
	}
	return err.Error()
}

func nodeInstall(req M, body []byte) (M, []byte, error) {
	if len(body) == 0 || len(body) > nodePacketLimit {
		return nil, nil, errors.New("安装包大小无效")
	}
	d := sha256.Sum256(body)
	release := hex.EncodeToString(d[:])
	tools := obj(req["tools"])
	if len(tools) != 0 {
		return nodeInstallTool(tools, body)
	}
	if claimed := str(req["release"]); claimed != "" && claimed != release {
		return nil, nil, errors.New("安装包校验失败")
	}
	// The coordinator and workers use the same macOS architecture. Reject files
	// that are not native executable images before they can become current.
	if runtime.GOOS != "darwin" {
		return nil, nil, errors.New("执行节点必须运行 macOS")
	}
	if !nodeValidMachO(body) {
		return nil, nil, errors.New("安装包不是当前架构的 macOS 程序")
	}
	base := nodeBase()
	if err := nodeEnsureDir(base); err != nil {
		return nil, nil, err
	}
	releases := filepath.Join(base, "releases")
	if err := nodeEnsureDir(releases); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(releases, release)
	if err := nodeEnsureDir(dir); err != nil {
		return nil, nil, err
	}
	bin := filepath.Join(dir, "router")
	if st, err := os.Lstat(bin); err == nil && (!st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0) {
		return nil, nil, errors.New("已安装程序入口不安全")
	}
	if old, err := os.ReadFile(bin); err == nil {
		oldSum := sha256.Sum256(old)
		if oldSum != d {
			return nil, nil, errors.New("已安装版本内容不一致")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	} else if err = atomicWrite(bin, body, 0700); err != nil {
		return nil, nil, err
	}
	tmp := filepath.Join(base, ".current-"+randomHex(8))
	current := filepath.Join(base, "current")
	if st, err := os.Lstat(current); err == nil && st.Mode()&os.ModeSymlink == 0 {
		return nil, nil, errors.New("当前版本入口不是安全符号链接")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if err := os.Symlink(filepath.Join("releases", release), tmp); err != nil {
		return nil, nil, err
	}
	if err := os.Rename(tmp, current); err != nil {
		_ = os.Remove(tmp)
		return nil, nil, err
	}
	return M{"installed": release}, nil, nil
}

func nodeValidMachO(body []byte) bool {
	want := macho.CpuAmd64
	if runtime.GOARCH == "arm64" {
		want = macho.CpuArm64
	}
	if file, err := macho.NewFile(bytes.NewReader(body)); err == nil {
		return file.Cpu == want
	}
	fat, err := macho.NewFatFile(bytes.NewReader(body))
	if err != nil {
		return false
	}
	for _, arch := range fat.Arches {
		if arch.Cpu == want {
			return true
		}
	}
	return false
}

func nodeInstallTool(tools M, body []byte) (M, []byte, error) {
	if len(tools) != 1 {
		return nil, nil, errors.New("一次只允许同步一个工具")
	}
	var name, version string
	for k, v := range tools {
		name, version = k, str(v)
	}
	if !nodeSyncOptionalTools[name] || version == "" {
		return nil, nil, errors.New("工具不受管")
	}
	if runtime.GOOS != "darwin" || !nodeValidMachO(body) {
		return nil, nil, errors.New("安装工具不是当前架构的 macOS 程序")
	}
	base := nodeBase()
	if err := nodeEnsureDir(base); err != nil {
		return nil, nil, err
	}
	tmp, err := os.CreateTemp(base, ".tool-*")
	if err != nil {
		return nil, nil, err
	}
	stage := tmp.Name()
	defer os.Remove(stage)
	if err = tmp.Chmod(0700); err == nil {
		_, err = tmp.Write(body)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := contextWithTimeout(15 * time.Second)
	codesign := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", stage)
	codesign.Stdout, codesign.Stderr = io.Discard, io.Discard
	err = codesign.Run()
	cancel()
	if err != nil {
		return nil, nil, errors.New("工具签名验证失败")
	}
	if got := nodeVersionAt(stage); got == "" || got != version {
		return nil, nil, errors.New("工具版本不匹配")
	}
	binDir := filepath.Join(base, "bin")
	if err = nodeEnsureDir(binDir); err != nil {
		return nil, nil, err
	}
	dest := filepath.Join(binDir, name)
	if st, e := os.Lstat(dest); e == nil && (!st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0) {
		return nil, nil, errors.New("已有工具入口不安全")
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, nil, e
	}
	if err = atomicWrite(dest, body, 0700); err != nil {
		return nil, nil, err
	}
	return M{"installed": name, "version": version}, nil, nil
}

func nodeDoctor(live bool) M {
	versions := M{}
	for _, name := range nodeToolNames {
		versions[name] = nodeVersion(name)
	}
	account := "unmanaged"
	defaultAuth := filepath.Join(nodeHome(), ".codex", "auth.json")
	defaultLink := false
	if st, err := os.Lstat(defaultAuth); err == nil && st.Mode()&os.ModeSymlink != 0 {
		defaultLink = true
	}
	configPath := dataPath("config.json")
	if b, err := os.ReadFile(configPath); err == nil {
		account = "unknown"
		var cfg M
		if json.Unmarshal(b, &cfg) != nil {
			account = "invalid"
		} else if accounts, ok := cfg["accounts"].([]any); !ok {
			account = "invalid"
		} else {
			link := ""
			if defaultLink {
				link, _ = filepath.EvalSymlinks(defaultAuth)
			}
			seen := map[int]bool{}
			for _, raw := range accounts {
				a := obj(raw)
				id, h := num(a["id"]), str(a["home"])
				if a == nil || id < 1 || seen[id] || h != dataPath("account-"+strconv.Itoa(id)) {
					account = "invalid"
					break
				}
				seen[id] = true
				if _, hasPaused := a["paused"]; hasPaused {
					if _, ok := a["paused"].(bool); !ok {
						account = "invalid"
						break
					}
				}
				if link == filepath.Clean(filepath.Join(h, "auth.json")) {
					if a["paused"] == true {
						account = "paused"
					} else {
						account = "ready"
						if live {
							if quota, err := accountQuota(h); err != nil {
								account = "auth-error"
							} else if quota == 0 {
								account = "exhausted"
							}
						}
					}
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		account = "invalid"
	}
	logged := false
	if exe, err := exec.LookPath("codex"); err == nil {
		ctx, cancel := contextWithTimeout(10 * time.Second)
		cmd := exec.CommandContext(ctx, exe, "login", "status")
		cmd.Stdin = nil
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		logged = cmd.Run() == nil
		cancel()
	}
	deepseek := false
	if b, err := os.ReadFile(filepath.Join(nodeHome(), ".local", "share", "opencode", "auth.json")); err == nil {
		var auth M
		deepseek = json.Unmarshal(b, &auth) == nil && auth["deepseek"] != nil
	}
	release := clusterRelease()
	workspace := false
	if st, err := os.Lstat(nodeWorkspace()); err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
		workspace = true
	}
	return M{"fleet_protocol": 1, "versions": versions, "arch": runtime.GOARCH,
		"os":      map[string]string{"darwin": "Darwin", "linux": "Linux"}[runtime.GOOS],
		"release": release, "account": account, "codex_auth": logged,
		"deepseek_auth": deepseek, "default": defaultLink, "workspace": workspace}
}

func nodeVersion(name string) string {
	exe, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return nodeVersionAt(exe)
}

func nodeVersionAt(exe string) string {
	ctx, cancel := contextWithTimeout(10 * time.Second)
	defer cancel()
	for _, arg := range []string{"--version", "-v"} {
		cmd := exec.CommandContext(ctx, exe, arg)
		cmd.Env = nodeSafeEnv()
		cmd.Stdin = nil
		out, err := cmd.CombinedOutput()
		if err == nil {
			if match := regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`).FindString(string(out)); match != "" {
				return match
			}
		}
	}
	return ""
}

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
