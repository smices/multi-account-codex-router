package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	resources "router.local/core"
	"strconv"
	"strings"
	"syscall"
)

type M = map[string]any

func homeDir() string {
	h, e := os.UserHomeDir()
	if e != nil || !filepath.IsAbs(h) {
		panic("无法确定用户目录")
	}
	return h
}
func routerRoot() string { return filepath.Join(homeDir(), ".codex-router") }
func dataPath(parts ...string) string {
	return filepath.Join(append([]string{routerRoot()}, parts...)...)
}
func selfPath() string {
	p, e := os.Executable()
	if e != nil {
		panic("无法确定程序入口")
	}
	return p
}
func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func randomHex(n int) string {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func num(v any) int {
	if x, ok := v.(float64); ok {
		return int(x)
	}
	n, _ := strconv.Atoi(str(v))
	return n
}
func obj(v any) M      { m, _ := v.(M); return m }
func list(v any) []any { a, _ := v.([]any); return a }
func atomicWrite(path string, b []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, ".write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(mode); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
func lockFile(path string, nonblock bool) (func(), error) {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	flags := syscall.LOCK_EX
	if nonblock {
		flags |= syscall.LOCK_NB
	}
	if e = syscall.Flock(int(f.Fd()), flags); e != nil {
		f.Close()
		return nil, e
	}
	return func() { f.Close() }, nil
}
func withConfigLock(fn func() error) error {
	release, e := lockFile(dataPath("config.lock"), false)
	if e != nil {
		return e
	}
	defer release()
	return fn()
}

const encryptedMarker = "Router encrypted task v1\n"

func isBatchState(path string) bool {
	return filepath.Base(path) == "state.json" && filepath.Dir(filepath.Dir(path)) == dataPath("cluster", "batches")
}
func readMap(path string) (M, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	if isBatchState(path) && strings.HasPrefix(string(b), "Router encrypted") {
		return vaultRead(path, nil)
	}
	var m M
	if e = json.Unmarshal(b, &m); e != nil || m == nil {
		return nil, errors.New("无效的 JSON 对象")
	}
	return m, nil
}
func writeMap(path string, m M) error {
	if isBatchState(path) {
		old, e := os.ReadFile(path)
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		if e == nil && string(old) != encryptedMarker {
			var previous M
			if json.Unmarshal(old, &previous) != nil || previous == nil {
				return errors.New("批次记录损坏，已停止写入")
			}
		}
		if string(old) == encryptedMarker || (os.IsNotExist(e) && protected()) {
			if e = vaultWrite(path, m); e != nil {
				return e
			}
			return atomicWrite(path, []byte(encryptedMarker), 0600)
		}
	}
	b, e := json.MarshalIndent(m, "", "  ")
	if e != nil {
		return e
	}
	return atomicWrite(path, append(b, '\n'), 0600)
}
func presetData(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, errors.New("非法预设名")
	}
	return resources.Files.ReadFile("presets/sol-luna/" + name)
}

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func readOwnedFile(path string, max int64, private bool) ([]byte, error) {
	bad := errors.New("文件不存在、类型或权限异常")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > max || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || private && st.Mode().Perm()&0077 != 0 {
		return nil, bad
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, bad
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !os.SameFile(st, now) {
		return nil, bad
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) != st.Size() || int64(len(b)) > max {
		return nil, bad
	}
	return b, nil
}
