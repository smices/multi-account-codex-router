package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func keepAwake() func() {
	if runtime.GOOS != "darwin" {
		return func() {}
	}
	cmd := exec.Command("/usr/bin/caffeinate", "-is", "-w", strconv.Itoa(os.Getpid()))
	if cmd.Start() != nil {
		return func() {}
	}
	return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
}
func launchDomain() string               { return "gui/" + strconv.Itoa(os.Getuid()) }
func launchService(args ...string) error { return exec.Command("/bin/launchctl", args...).Run() }

// launchd may run before an external checkout is mounted or authorized.
// Keep a private copy of the same executable for the background queue.
func localWorker() string { return privatePath("worker") }
func stageLocalWorker(source string) error {
	if err := privateRoot(); err != nil {
		return err
	}
	dest := localWorker()
	body, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if existsEntry(dest) {
		if err := owned(dest, 0); err != nil {
			return err
		}
		prior, e := os.ReadFile(dest)
		if e != nil {
			return e
		}
		if bytes.Equal(prior, body) {
			return nil
		}
		if err = atomicWrite(privatePath("worker.previous"), prior, 0700); err != nil {
			return err
		}
	}
	return atomicWrite(dest, body, 0700)
}

func installService(label, binary, mode string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("自动安装只支持 macOS，其他系统可直接 serve")
	}
	path := filepath.Join(homeDir(), "Library", "LaunchAgents", label+".plist")
	if st, e := os.Lstat(path); e == nil && !st.Mode().IsRegular() {
		return errors.New("启动项路径异常")
	}
	old, e := os.ReadFile(path)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	args := []string{binary, mode, "serve"}
	if len(old) > 0 {
		read := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", path)
		b, e := read.Output()
		var current struct {
			Label            string
			ProgramArguments []string
		}
		if e != nil || json.Unmarshal(b, &current) != nil || current.Label != label {
			return errors.New("同名启动项冲突")
		}
		a := current.ProgramArguments
		known := len(a) == 3 && (a[0] == binary || mode == "local" && a[0] == selfPath()) && a[1] == mode && a[2] == "serve"
		if len(a) == 5 && a[1] == "-E" && a[2] == "-s" && a[4] == "serve" && filepath.Base(a[3]) == "router_"+mode+".py" {
			known = true
		}
		if !known {
			return errors.New("已有其他同名服务，不覆盖")
		}
	}
	paths := []string{filepath.Join(homeDir(), ".local/bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	if mode == "fleet" {
		paths = append([]string{filepath.Join(homeDir(), ".local/share/router-cluster/bin")}, paths...)
	}
	for _, tool := range []string{"codex", "go", "rtk", "node"} {
		if exe, e := exec.LookPath(tool); e == nil && filepath.IsAbs(exe) {
			paths = append(paths, filepath.Dir(exe))
		}
	}
	data, e := json.Marshal(M{"Label": label, "ProgramArguments": args, "RunAtLoad": true, "KeepAlive": true, "ThrottleInterval": 10, "Umask": 63, "EnvironmentVariables": M{"PATH": strings.Join(paths, ":")}})
	if e != nil {
		return e
	}
	cmd := exec.Command("/usr/bin/plutil", "-convert", "xml1", "-o", "-", "-")
	cmd.Stdin = bytes.NewReader(data)
	plist, e := cmd.Output()
	if e != nil {
		return errors.New("生成启动项失败")
	}
	domain, target := launchDomain(), launchDomain()+"/"+label
	loaded := launchService("print", target) == nil
	if mode == "local" {
		if e = stageLocalWorker(selfPath()); e != nil {
			return e
		}
	}
	if bytes.Equal(old, plist) && loaded {
		return nil
	}
	if len(old) > 0 {
		if e = atomicWrite(filepath.Join(filepath.Dir(binary), "backups", label+".before-"+randomHex(6)), old, 0600); e != nil {
			return e
		}
	}
	if e = atomicWrite(path, plist, 0600); e != nil {
		return e
	}
	if loaded {
		if e = launchService("bootout", target); e != nil {
			_ = atomicWrite(path, old, 0600)
			return errors.New("无法停用旧服务")
		}
	}
	if e = launchService("bootstrap", domain, path); e != nil {
		if len(old) > 0 {
			_ = atomicWrite(path, old, 0600)
			if loaded {
				_ = launchService("bootstrap", domain, path)
			}
		} else {
			_ = os.Remove(path)
		}
		return errors.New("新服务未能启动，请检查登录会话")
	}
	return nil
}
func serviceReady(path string) error {
	deadline := time.Now().Add(16 * time.Second)
	for time.Now().Before(deadline) {
		if held(path) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("服务锁尚未建立，请检查启动项")
}
