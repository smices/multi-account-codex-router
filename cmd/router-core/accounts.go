package main

import (
	"bufio"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

const presetTOMLMarker = "# codex-router:sol-luna managed"

var (
	presetAgentNames        = []string{"luna-worker", "sol-general"}
	retiredPresetAgentNames = []string{"terra-worker", "terra-explorer", "terra-docs"}
	presetProfileNames      = []string{"efficient", "quality"}
	defaultSharedPaths      = []string{
		"AGENTS.md", ".personality_migration", "ambient-suggestions", "agents", "browser",
		"CODEX_CAPABILITY_PROFILE.md", "computer-use", "config.toml", "efficient.config.toml",
		"quality.config.toml", "models_cache.json", "plugins", "realtime-voice-continuity.json",
		"RTK.md", "rules", "skills", "vendor_imports", "visualizations",
	}
	legacySharedPaths = []string{"ultra.config.toml", "SOUL.md", "sub.AGENTS.md", "chrome-native-hosts-v2.json"}
	accountIDPattern  = regexp.MustCompile(`^[1-9][0-9]*$`)
	sessionIDPattern  = regexp.MustCompile(`^[0-9A-Fa-f-]{8,}$`)
)

type routerAccount struct {
	ID     int
	Name   string
	Home   string
	Paused bool
}

func accountConfigPath() string { return dataPath("config.json") }
func accountHome(id int) string { return dataPath(fmt.Sprintf("account-%d", id)) }
func sharedHome() string        { return dataPath("shared") }
func defaultCodexHome() string  { return filepath.Join(homeDir(), ".codex") }

func defaultAccountConfig() M { return M{"accounts": []any{}, "last_used": 0, "sessions": M{}} }

func readAccountConfig() (M, []routerAccount, error) {
	cfg, err := readMap(accountConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		cfg = defaultAccountConfig()
	} else if err != nil {
		return nil, nil, fmt.Errorf("无法读取配置 %s: %w", accountConfigPath(), err)
	}
	accountsRaw, ok := cfg["accounts"].([]any)
	if !ok {
		return nil, nil, fmt.Errorf("配置中的 accounts 必须是列表: %s", accountConfigPath())
	}
	seen := map[int]bool{}
	accounts := make([]routerAccount, 0, len(accountsRaw))
	normalized := make([]any, 0, len(accountsRaw))
	for _, raw := range accountsRaw {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("配置中存在无效账号记录: %s", accountConfigPath())
		}
		id, ok := exactJSONInt(m["id"])
		home, homeOK := m["home"].(string)
		if !ok || id < 1 || seen[id] {
			return nil, nil, fmt.Errorf("配置中存在无效或重复的账号 ID: %s", accountConfigPath())
		}
		if !homeOK || home == "" {
			return nil, nil, fmt.Errorf("账号 %d 缺少有效目录: %s", id, accountConfigPath())
		}
		if filepath.Clean(home) != filepath.Clean(accountHome(id)) {
			return nil, nil, fmt.Errorf("账号 %d 的目录不受路由器管理: %s", id, accountConfigPath())
		}
		paused := false
		if v, exists := m["paused"]; exists {
			b, ok := v.(bool)
			if !ok {
				return nil, nil, errors.New("账号路由状态无效")
			}
			paused = b
		}
		name := strings.TrimSpace(str(m["name"]))
		if name == "" {
			name = fmt.Sprintf("account-%d", id)
		}
		a := routerAccount{ID: id, Name: name, Home: home, Paused: paused}
		accounts = append(accounts, a)
		row := M{"id": id, "name": name, "home": home}
		if paused {
			row["paused"] = true
		}
		normalized = append(normalized, row)
		seen[id] = true
	}
	cfg["accounts"] = normalized
	if last, ok := exactJSONInt(cfg["last_used"]); !ok || last < 0 {
		cfg["last_used"] = 0
	}
	sessions := M{}
	if raw, ok := cfg["sessions"].(map[string]any); ok {
		for session, value := range raw {
			id, validID := exactJSONInt(value)
			if sessionIDPattern.MatchString(session) && validID && id >= 1 {
				sessions[session] = id
			}
		}
	}
	cfg["sessions"] = sessions
	return cfg, accounts, nil
}

func exactJSONInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), int64(int(n)) == n
	case float64:
		if n != float64(int(n)) || n > float64(int(^uint(0)>>1)) || n < float64(-int(^uint(0)>>1)-1) {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func saveAccountConfig(cfg M) error { return writeMap(accountConfigPath(), cfg) }

func accountByID(accounts []routerAccount, id int) (routerAccount, bool) {
	for _, account := range accounts {
		if account.ID == id {
			return account, true
		}
	}
	return routerAccount{}, false
}

func usableRouterAccounts(accounts []routerAccount) []routerAccount {
	var out []routerAccount
	for _, account := range accounts {
		if st, err := os.Stat(account.Home); err == nil && st.IsDir() {
			out = append(out, account)
		}
	}
	return out
}

func routingRouterAccounts(accounts []routerAccount) []routerAccount {
	var out []routerAccount
	for _, account := range usableRouterAccounts(accounts) {
		if !account.Paused {
			out = append(out, account)
		}
	}
	return out
}

func routerSharedDisabled() bool {
	v := strings.ToLower(os.Getenv("CODEX_ROUTER_DISABLE_SHARED"))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func routerSharedItems() ([]string, error) {
	raw := os.Getenv("CODEX_ROUTER_SHARED_PATHS")
	if raw == "" {
		return append([]string(nil), defaultSharedPaths...), nil
	}
	items := []string{}
	seen := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if filepath.IsAbs(item) {
			return nil, errors.New("CODEX_ROUTER_SHARED_PATHS 只能包含相对于 CODEX_HOME 的安全路径")
		}
		for _, part := range strings.Split(filepath.ToSlash(item), "/") {
			if part == "" || part == "." || part == ".." {
				return nil, errors.New("CODEX_ROUTER_SHARED_PATHS 只能包含相对于 CODEX_HOME 的安全路径")
			}
		}
		if !seen[item] {
			items = append(items, item)
			seen[item] = true
		}
	}
	if len(items) == 0 {
		return append([]string(nil), defaultSharedPaths...), nil
	}
	return items, nil
}

func ensureSharedHome() error {
	if routerSharedDisabled() {
		return nil
	}
	return os.MkdirAll(sharedHome(), 0700)
}

func lexists(path string) bool { _, err := os.Lstat(path); return err == nil }

func resolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	if target, err := os.Readlink(path); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		return filepath.Clean(target)
	}
	return filepath.Clean(path)
}

func sameResolvedPath(a, b string) bool { return resolvedPath(a) == resolvedPath(b) }

func sharedBackupPath(path string) string {
	base := filepath.Base(path) + ".shared-backup"
	candidate := filepath.Join(filepath.Dir(path), base)
	for i := 1; lexists(candidate); i++ {
		candidate = filepath.Join(filepath.Dir(path), fmt.Sprintf("%s-%d", base, i))
	}
	return candidate
}

func safeReplaceWithSharedLink(accountPath, sharedPath string) error {
	if st, err := os.Lstat(accountPath); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			if sameResolvedPath(accountPath, sharedPath) {
				return nil
			}
			if err = os.Remove(accountPath); err != nil {
				return err
			}
		} else {
			backup := sharedBackupPath(accountPath)
			fmt.Fprintf(os.Stderr, "⚠️ 共享配置冲突，已备份: %s -> %s\n", accountPath, backup)
			if err = os.Rename(accountPath, backup); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(accountPath), 0700); err != nil {
		return err
	}
	return os.Symlink(sharedPath, accountPath)
}

func removeLegacySharedLinks(accountPath string) error {
	for _, item := range legacySharedPaths {
		local := filepath.Join(accountPath, item)
		shared := filepath.Join(sharedHome(), item)
		if st, err := os.Lstat(local); err == nil && st.Mode()&os.ModeSymlink != 0 && sameResolvedPath(local, shared) {
			if err := os.Remove(local); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func syncSharedForAccount(accountPath string, missingOnly bool) error {
	if routerSharedDisabled() {
		return nil
	}
	if err := ensureSharedHome(); err != nil {
		return err
	}
	st, err := os.Stat(accountPath)
	if err != nil || !st.IsDir() {
		if err == nil {
			err = errors.New("不是目录")
		}
		return fmt.Errorf("账号目录不存在: %s", accountPath)
	}
	if !missingOnly {
		if err := removeLegacySharedLinks(accountPath); err != nil {
			return err
		}
	}
	items, err := routerSharedItems()
	if err != nil {
		return err
	}
	for _, item := range items {
		local := filepath.Join(accountPath, item)
		shared := filepath.Join(sharedHome(), item)
		if (missingOnly || item == "AGENTS.md") && lexists(local) {
			continue
		}
		if _, err := os.Stat(shared); err == nil {
			if err := safeReplaceWithSharedLink(local, shared); err != nil {
				return err
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		localInfo, err := os.Lstat(local)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if localInfo.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(local); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(shared), 0700); err != nil {
			return err
		}
		if err := os.Rename(local, shared); err != nil {
			return err
		}
		if err := safeReplaceWithSharedLink(local, shared); err != nil {
			return err
		}
	}
	return nil
}

func seedSharedFromAccounts(accounts []routerAccount) error {
	if routerSharedDisabled() || len(accounts) == 0 {
		return nil
	}
	if err := ensureSharedHome(); err != nil {
		return err
	}
	items, err := routerSharedItems()
	if err != nil {
		return err
	}
	for _, account := range accounts {
		st, err := os.Stat(account.Home)
		if err != nil || !st.IsDir() {
			continue
		}
		for _, item := range items {
			if item == "AGENTS.md" {
				continue
			}
			shared := filepath.Join(sharedHome(), item)
			if _, err := os.Stat(shared); err == nil {
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			local := filepath.Join(account.Home, item)
			info, err := os.Lstat(local)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(shared), 0700); err != nil {
				return err
			}
			if err := os.Rename(local, shared); err != nil {
				return err
			}
		}
	}
	return nil
}

func requireCodex() (string, error) {
	path, err := exec.LookPath("codex")
	if err != nil {
		return "", errors.New("未找到 codex CLI 可执行命令")
	}
	return path, nil
}

func defaultAccountID(accounts []routerAccount) int {
	defaultAuth := filepath.Join(defaultCodexHome(), "auth.json")
	if st, err := os.Lstat(defaultAuth); err != nil || st.Mode()&os.ModeSymlink == 0 {
		return 0
	}
	for _, account := range accounts {
		if sameResolvedPath(defaultAuth, filepath.Join(account.Home, "auth.json")) {
			return account.ID
		}
	}
	return 0
}

func printAccountList(accounts []routerAccount) {
	fmt.Println("\nCodex Accounts\n================")
	if len(accounts) == 0 {
		fmt.Println("(none)")
		return
	}
	defaultID := defaultAccountID(accounts)
	for _, account := range accounts {
		status := "ok"
		if st, err := os.Stat(account.Home); err != nil || !st.IsDir() {
			status = "missing"
		}
		if account.ID == defaultID {
			status += "; default"
		}
		if account.Paused {
			status += "; paused"
		}
		fmt.Printf("%d: %s [%s]\n", account.ID, account.Name, status)
		fmt.Printf("    %s\n", account.Home)
		if status == "missing" {
			fmt.Println("    账号目录缺失，请先恢复目录")
		} else {
			fmt.Printf("    relogin: ~/codex.sh account retry %d\n", account.ID)
		}
	}
}

func accountList() error {
	return withConfigLock(func() error {
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		printAccountList(accounts)
		return nil
	})
}

func nextRouterAccountID(accounts []routerAccount) int {
	used := map[int]bool{}
	for _, account := range accounts {
		used[account.ID] = true
	}
	for id := 1; ; id++ {
		if !used[id] && !lexists(accountHome(id)) {
			return id
		}
	}
}

func runCodexLogin(home string) error {
	codex, err := requireCodex()
	if err != nil {
		return err
	}
	cmd := exec.Command(codex, "-c", `cli_auth_credentials_store="file"`, "login", "--device-auth")
	cmd.Env = setEnv(os.Environ(), "CODEX_HOME", home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return &commandExitError{code: exitErr.ExitCode(), err: err}
		}
		return err
	}
	if !regular(filepath.Join(home, "auth.json")) {
		return errors.New("登录结束但未生成文件认证；路由器需要 file 认证存储，请检查管理员认证策略")
	}
	return nil
}

type commandExitError struct {
	code int
	err  error
}

func (e *commandExitError) Error() string { return e.err.Error() }
func (e *commandExitError) Unwrap() error { return e.err }
func (e *commandExitError) ExitCode() int { return e.code }

type routerCommandError struct {
	code int
	err  string
}

func (e *routerCommandError) Error() string { return e.err }
func (e *routerCommandError) ExitCode() int { return e.code }

func commandError(code int, message string) error {
	return &routerCommandError{code: code, err: message}
}

var codexProcessExec = syscall.Exec

func copyAccountTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.Mkdir(to, info.Mode().Perm()); err != nil {
				return err
			}
			if err := copyAccountTree(from, to); err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(from)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, to); err != nil {
				return err
			}
		default:
			if err := copyFileContents(from, to, info.Mode().Perm()); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFileContents(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func loginFirst() error {
	bootstrap := false
	err := withConfigLock(func() error {
		cfg, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		if len(accounts) > 0 {
			fmt.Println("已有账号:")
			printAccountList(accounts)
			return nil
		}
		source := defaultCodexHome()
		if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
			bootstrap = true
			return nil
		} else if err != nil {
			return fmt.Errorf("默认 Codex 目录异常: %s 不是目录", source)
		}
		if !regular(filepath.Join(source, "auth.json")) {
			bootstrap = true
			return nil
		}
		target := accountHome(1)
		if st, err := os.Stat(target); err == nil && !st.IsDir() {
			return fmt.Errorf("账号目录异常: %s 不是目录", target)
		}
		if st, err := os.Stat(target); err == nil && st.IsDir() {
			entries, readErr := os.ReadDir(target)
			if readErr != nil {
				return readErr
			}
			if len(entries) > 0 {
				return fmt.Errorf("account-1 目录已存在且不为空: %s，请先清理或迁移后再初始化", target)
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(target, 0700); err != nil {
			return err
		}
		fmt.Println("复制当前 Codex 登录状态...")
		if err := copyAccountTree(source, target); err != nil {
			return err
		}
		if err := syncSharedForAccount(target, false); err != nil {
			return err
		}
		cfg["accounts"] = []any{M{"id": 1, "name": "current", "home": target}}
		if err := saveAccountConfig(cfg); err != nil {
			return err
		}
		return nil
	})
	if err != nil || bootstrap {
		if err == nil {
			fmt.Println("未发现可迁移的文件认证，将创建新账号并开始设备登录...")
			return loginAdd()
		}
		return err
	}
	if err := loginSetDefault(1); err != nil {
		return err
	}
	fmt.Println("✅ account-1 created")
	return nil
}

func loginAdd() error {
	var id int
	var first bool
	err := withConfigLock(func() error {
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		first = len(accounts) == 0
		id = nextRouterAccountID(accounts)
		return os.Mkdir(accountHome(id), 0700)
	})
	if err != nil {
		return err
	}
	home := accountHome(id)
	fmt.Printf("Add account %d\n\nStarting:\n\ncodex -c 'cli_auth_credentials_store=\"file\"' login --device-auth\n\n", id)
	if err := runCodexLogin(home); err != nil {
		var exitErr *commandExitError
		if errors.As(err, &exitErr) {
			fmt.Fprintf(os.Stderr, "❌ login failed\nDirectory removed:\n%s\n", home)
			_ = os.RemoveAll(home)
			return exitErr
		}
		return err
	}
	if err := withConfigLock(func() error {
		cfg, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		if err := seedSharedFromAccounts(accounts); err != nil {
			return err
		}
		if err := syncSharedForAccount(home, false); err != nil {
			return err
		}
		if _, exists := accountByID(accounts, id); exists {
			return fmt.Errorf("账号 ID %d 已存在，未重复写入配置", id)
		}
		rows := list(cfg["accounts"])
		rows = append(rows, M{"id": id, "name": fmt.Sprintf("account-%d", id), "home": home})
		sort.Slice(rows, func(i, j int) bool { return num(obj(rows[i])["id"]) < num(obj(rows[j])["id"]) })
		cfg["accounts"] = rows
		return saveAccountConfig(cfg)
	}); err != nil {
		return err
	}
	if first {
		if err := loginSetDefault(id); err != nil {
			return err
		}
		fmt.Println("✅ 首个账号已设为默认 codex 账号")
	}
	fmt.Println("✅ account added")
	return nil
}

func loginRetry(id int) error {
	var account routerAccount
	if err := withConfigLock(func() error {
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		var ok bool
		account, ok = accountByID(accounts, id)
		if !ok {
			return fmt.Errorf("账号不存在: %d", id)
		}
		return nil
	}); err != nil {
		return err
	}
	if st, err := os.Stat(account.Home); err != nil || !st.IsDir() {
		return fmt.Errorf("账号目录不存在: %s", account.Home)
	}
	if err := syncSharedForAccount(account.Home, false); err != nil {
		return err
	}
	if err := runCodexLogin(account.Home); err != nil {
		return err
	}
	if err := withConfigLock(func() error {
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		current, ok := accountByID(accounts, id)
		if !ok {
			return fmt.Errorf("账号不存在: %d", id)
		}
		return syncSharedForAccount(current.Home, false)
	}); err != nil {
		return err
	}
	fmt.Println("✅ 登录成功，已同步共享配置")
	return nil
}

func loginRename(id int, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 || strings.ContainsAny(name, "\r\n") {
		return errors.New("账号名称需为 1-80 个非换行字符")
	}
	if err := withConfigLock(func() error {
		cfg, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		if _, ok := accountByID(accounts, id); !ok {
			return fmt.Errorf("账号不存在: %d", id)
		}
		for _, raw := range list(cfg["accounts"]) {
			row := obj(raw)
			if num(row["id"]) == id {
				row["name"] = name
			}
		}
		return saveAccountConfig(cfg)
	}); err != nil {
		return err
	}
	fmt.Printf("✅ account-%d 已命名为: %s\n", id, name)
	return nil
}

func loginRemove(id int) error {
	return withConfigLock(func() error {
		cfg, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		account, ok := accountByID(accounts, id)
		if !ok {
			return fmt.Errorf("账号不存在: %d", id)
		}
		var next []any
		for _, raw := range list(cfg["accounts"]) {
			if num(obj(raw)["id"]) != id {
				next = append(next, raw)
			}
		}
		cfg["accounts"] = next
		sessions := obj(cfg["sessions"])
		for session, rawID := range sessions {
			if num(rawID) == id {
				delete(sessions, session)
			}
		}
		type removedLink struct{ path, target string }
		var removed []removedLink
		for _, item := range []string{"auth.json", "sessions"} {
			link := filepath.Join(defaultCodexHome(), item)
			target := filepath.Join(account.Home, item)
			if st, err := os.Lstat(link); err == nil && st.Mode()&os.ModeSymlink != 0 && sameResolvedPath(link, target) {
				original, err := os.Readlink(link)
				if err != nil {
					return err
				}
				if err := os.Remove(link); err != nil {
					return err
				}
				removed = append(removed, removedLink{link, original})
			}
		}
		if err := saveAccountConfig(cfg); err != nil {
			for _, link := range removed {
				_ = os.Symlink(link.target, link.path)
			}
			return fmt.Errorf("无法移除账号 %d: %w", id, err)
		}
		fmt.Printf("✅ 已移除账号 %d，本地认证和会话仍保留在: %s\n", id, account.Home)
		return nil
	})
}

func replaceDefaultWithSymlink(path, target string) error {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			if sameResolvedPath(path, target) {
				return nil
			}
			if err := os.Remove(path); err != nil {
				return err
			}
		} else {
			base := filepath.Base(path) + ".default-backup"
			backup := filepath.Join(filepath.Dir(path), base)
			for i := 1; lexists(backup); i++ {
				backup = filepath.Join(filepath.Dir(path), fmt.Sprintf("%s-%d", base, i))
			}
			if err := os.Rename(path, backup); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "⚠️ 原默认状态已备份: %s -> %s\n", path, backup)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.Symlink(target, path)
}

func loginSetDefault(id int) error {
	var account routerAccount
	if err := withConfigLock(func() error {
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		var ok bool
		account, ok = accountByID(accounts, id)
		if !ok {
			return fmt.Errorf("账号不存在: %d", id)
		}
		if account.Paused {
			return errors.New("请先恢复该账号的路由")
		}
		if !regular(filepath.Join(account.Home, "auth.json")) {
			return fmt.Errorf("账号 %d 没有有效的本地认证文件，请先重新登录", id)
		}
		if err := os.MkdirAll(defaultCodexHome(), 0700); err != nil {
			return err
		}
		if err := syncSharedForAccount(defaultCodexHome(), false); err != nil {
			return err
		}
		if err := replaceDefaultWithSymlink(filepath.Join(defaultCodexHome(), "auth.json"), filepath.Join(account.Home, "auth.json")); err != nil {
			return err
		}
		return replaceDefaultWithSymlink(filepath.Join(defaultCodexHome(), "sessions"), filepath.Join(account.Home, "sessions"))
	}); err != nil {
		return err
	}
	fmt.Printf("✅ 默认 codex 账号已切换为 %d: %s\n", id, account.Name)
	return nil
}

func setAccountPaused(id int, paused bool) error {
	if err := withConfigLock(func() error {
		cfg, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		if _, ok := accountByID(accounts, id); !ok {
			return errors.New("账号不存在")
		}
		for _, raw := range list(cfg["accounts"]) {
			row := obj(raw)
			if num(row["id"]) == id {
				if paused {
					row["paused"] = true
				} else {
					delete(row, "paused")
				}
			}
		}
		return saveAccountConfig(cfg)
	}); err != nil {
		return err
	}
	action := "恢复"
	if paused {
		action = "暂停"
	}
	fmt.Printf("账号 #%d 已%s Router 路由\n", id, action)
	return nil
}

func syncShared() error {
	return withConfigLock(func() error {
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		accounts = usableRouterAccounts(accounts)
		if len(accounts) == 0 {
			return errors.New("没有可用账号")
		}
		for _, account := range accounts {
			if err := syncSharedForAccount(account.Home, false); err != nil {
				return err
			}
		}
		fmt.Println("✅ shared config synced")
		return nil
	})
}

func sessionIDFromArgs(args []string) string {
	for len(args) > 0 {
		if args[0] == "-p" || args[0] == "--profile" {
			if len(args) < 2 {
				return ""
			}
			args = args[2:]
		} else if strings.HasPrefix(args[0], "--profile=") || strings.HasPrefix(args[0], "-p") {
			args = args[1:]
		} else {
			break
		}
	}
	if len(args) < 2 || args[0] != "resume" || strings.HasPrefix(args[1], "-") || !sessionIDPattern.MatchString(args[1]) {
		return ""
	}
	return args[1]
}

func accountForSession(cfg M, accounts []routerAccount, session string) (routerAccount, bool) {
	sessions := obj(cfg["sessions"])
	if id, ok := exactJSONInt(sessions[session]); ok {
		if account, found := accountByID(accounts, id); found {
			if st, err := os.Stat(account.Home); err == nil && st.IsDir() {
				return account, true
			}
		}
		delete(sessions, session)
	}
	for _, account := range accounts {
		base := filepath.Join(account.Home, "sessions")
		st, err := os.Stat(base)
		if err != nil || !st.IsDir() {
			continue
		}
		found := false
		err = filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") && strings.Contains(entry.Name(), session) {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		if err == nil && found {
			sessions[session] = account.ID
			return account, true
		}
	}
	return routerAccount{}, false
}

func chooseAccount(args []string, emitRouteInfo bool) (routerAccount, string, error) {
	var routeInfo bool
	if len(args) > 0 && args[0] == "--route-info" {
		routeInfo = true
		args = args[1:]
	}
	var selected routerAccount
	var mode string
	err := withConfigLock(func() error {
		cfg, registered, err := readAccountConfig()
		if err != nil {
			return err
		}
		accounts := routingRouterAccounts(registered)
		if len(accounts) == 0 {
			return errors.New("没有可参与路由的账号，请检查目录或恢复暂停的账号")
		}
		if err := seedSharedFromAccounts(registered); err != nil {
			return err
		}
		if len(args) > 0 && args[0] == "--account" {
			if len(args) < 2 {
				return errors.New("--account 缺少账号 ID")
			}
			id, err := parseAccountID(args[1], "账号 ID")
			if err != nil {
				return err
			}
			var ok bool
			selected, ok = accountByID(accounts, id)
			if !ok {
				return fmt.Errorf("账号不存在、目录无效或已暂停: %d", id)
			}
			if err := syncSharedForAccount(selected.Home, false); err != nil {
				return err
			}
			mode = "forced"
			return nil
		}
		if session := sessionIDFromArgs(args); session != "" {
			rememberedID, hasRemembered := exactJSONInt(obj(cfg["sessions"])[session])
			if hasRemembered {
				if remembered, ok := accountByID(registered, rememberedID); ok && remembered.Paused {
					return errors.New("会话所属账号已暂停，请先恢复该账号")
				}
			}
			account, found := accountForSession(cfg, registered, session)
			if found {
				if account.Paused {
					return errors.New("会话所属账号已暂停，请先恢复该账号")
				}
				selected, mode = account, "resume"
				if err := saveAccountConfig(cfg); err != nil {
					return err
				}
				return syncSharedForAccount(selected.Home, false)
			}
		}
		if id := defaultAccountID(registered); id > 0 {
			if account, ok := accountByID(accounts, id); ok {
				selected, mode = account, "default"
				if err := syncSharedForAccount(selected.Home, false); err != nil {
					return err
				}
				return saveAccountConfig(cfg)
			}
		}
		position, ok := exactJSONInt(cfg["last_used"])
		if !ok || position < 0 {
			position = 0
		}
		selected = accounts[position%len(accounts)]
		mode = "rotate"
		if err := syncSharedForAccount(selected.Home, false); err != nil {
			return err
		}
		cfg["last_used"] = position + 1
		return saveAccountConfig(cfg)
	})
	if err != nil {
		return routerAccount{}, "", err
	}
	if emitRouteInfo {
		if routeInfo {
			fmt.Printf("%s\t%s\n", selected.Home, mode)
		} else {
			fmt.Println(selected.Home)
		}
	}
	return selected, mode, nil
}

func choose(args []string) error {
	_, _, err := chooseAccount(args, true)
	return err
}

type appServerDetails struct {
	Account M
	Limits  M
}

type appServerRead struct {
	Message M
	Err     error
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	result := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			result = append(result, item)
		}
	}
	return append(result, prefix+value)
}

var errAccountExpired = errors.New("认证已失效，请重新登录")

func appServerRequest(home string) (appServerDetails, error) {
	return appServerRequestContext(context.Background(), home)
}

func appServerRequestContext(parent context.Context, home string) (appServerDetails, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	codex, err := requireCodex()
	if err != nil {
		return appServerDetails{}, errors.New("无法启动额度服务")
	}
	cmd := exec.CommandContext(ctx, codex, "app-server", "-c", `cli_auth_credentials_store="file"`)
	cmd.Env = setEnv(os.Environ(), "CODEX_HOME", home)
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return appServerDetails{}, errors.New("无法启动额度服务")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return appServerDetails{}, errors.New("无法启动额度服务")
	}
	if err := cmd.Start(); err != nil {
		return appServerDetails{}, errors.New("无法启动额度服务")
	}
	lines := make(chan appServerRead, 16)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 8<<20)
		for scanner.Scan() {
			var message M
			if json.Unmarshal(scanner.Bytes(), &message) == nil {
				select {
				case lines <- appServerRead{Message: message}:
				case <-ctx.Done():
					return
				}
			}
		}
		select {
		case lines <- appServerRead{Err: scanner.Err()}:
		case <-ctx.Done():
			return
		}
		close(lines)
	}()
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	send := func(message M) error {
		data, err := json.Marshal(message)
		if err != nil {
			return err
		}
		data = append(data, '\n')
		_, err = stdin.Write(data)
		return err
	}
	deadline := time.Now().Add(20 * time.Second)
	if err := send(M{"method": "initialize", "id": 1, "params": M{"clientInfo": M{"name": "codex-router", "version": "1.0"}}}); err != nil {
		return appServerDetails{}, errors.New("额度服务通信失败")
	}
	responses := map[int]M{}
	readResponses := func(wanted map[int]bool) error {
		received := func() int {
			count := 0
			for id := range wanted {
				if _, ok := responses[id]; ok {
					count++
				}
			}
			return count
		}
		for received() < len(wanted) {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return errors.New("读取超时")
			}
			timer := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case response, ok := <-lines:
				timer.Stop()
				if !ok || response.Err != nil {
					return errors.New("服务端已关闭连接")
				}
				if id, valid := exactJSONInt(response.Message["id"]); valid && wanted[id] {
					responses[id] = response.Message
				}
			case <-timer.C:
				return errors.New("读取超时")
			}
		}
		return nil
	}
	if err := readResponses(map[int]bool{1: true}); err != nil {
		return appServerDetails{}, err
	}
	if _, failed := responses[1]["error"]; failed {
		return appServerDetails{}, errors.New("额度服务初始化失败")
	}
	for _, request := range []M{
		{"method": "initialized", "params": M{}},
		{"method": "account/read", "id": 2, "params": M{"refreshToken": false}},
		{"method": "account/rateLimits/read", "id": 3, "params": M{}},
	} {
		if err := send(request); err != nil {
			return appServerDetails{}, errors.New("额度服务通信失败")
		}
	}
	if err := readResponses(map[int]bool{2: true, 3: true}); err != nil {
		return appServerDetails{}, err
	}
	accountResult := obj(responses[2]["result"])
	account := obj(accountResult["account"])
	if account != nil && str(account["type"]) == "apiKey" {
		return appServerDetails{Account: account}, nil
	}
	if account == nil && accountResult["requiresOpenaiAuth"] == true {
		return appServerDetails{}, errAccountExpired
	}
	for _, response := range []M{responses[2], responses[3]} {
		if raw, exists := response["error"]; exists {
			message := str(obj(raw)["message"])
			if message == "" {
				message = str(raw)
			}
			normalized := strings.ToLower(message)
			if strings.Contains(normalized, "authentication required") || strings.Contains(normalized, "not authenticated") || strings.Contains(normalized, "authorization required") || strings.Contains(normalized, "token expired") || strings.Contains(normalized, "invalid token") {
				return appServerDetails{}, errAccountExpired
			}
			if message == "" {
				message = "服务端返回错误"
			}
			return appServerDetails{}, fmt.Errorf("额度读取失败: %s", message)
		}
	}
	return appServerDetails{Account: account, Limits: obj(responses[3]["result"])}, nil
}

func codexQuotaBucket(limits M) M {
	buckets := obj(limits["rateLimitsByLimitId"])
	bucket := obj(buckets["codex"])
	if bucket == nil || len(bucket) == 0 {
		bucket = obj(limits["rateLimits"])
	}
	return bucket
}

func remainingQuota(limits M) float64 {
	bucket := codexQuotaBucket(limits)
	remaining := 101.0
	for _, windowName := range []string{"primary", "secondary"} {
		window := obj(bucket[windowName])
		if window == nil {
			continue
		}
		used, ok := window["usedPercent"].(float64)
		if !ok {
			continue
		}
		value := mathClamp(100 - used)
		if value < remaining {
			remaining = value
		}
	}
	if remaining > 100 {
		return -1
	}
	return remaining
}

func mathClamp(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

func accountQuota(home string) (float64, error) {
	details, err := appServerRequest(home)
	if err != nil {
		return -1, err
	}
	if str(details.Account["type"]) == "apiKey" {
		return -1, nil
	}
	return remainingQuota(details.Limits), nil
}

func formatResetTime(timestamp any) string {
	value, ok := timestamp.(float64)
	if !ok {
		return "重置时间未知"
	}
	return time.Unix(int64(value), 0).In(time.Local).Format("01-02 15:04")
}

func formatLimit(bucket M) string {
	primary := obj(bucket["primary"])
	used, ok := primary["usedPercent"].(float64)
	if !ok {
		return ""
	}
	name := str(bucket["limitName"])
	if name == "" {
		name = str(bucket["limitId"])
	}
	if name == "" {
		name = "Codex"
	}
	duration, hasDuration := exactJSONInt(primary["windowDurationMins"])
	window := "额度窗口"
	if hasDuration {
		window = fmt.Sprintf("%d 分钟窗口", duration)
	}
	return fmt.Sprintf("%s: 剩余 %g%%（%s，%s 重置）", name, mathClamp(100-used), window, formatResetTime(primary["resetsAt"]))
}

func statusAccounts(id *int) error {
	if _, err := requireCodex(); err != nil {
		return err
	}
	var accounts []routerAccount
	if err := withConfigLock(func() error {
		_, registered, err := readAccountConfig()
		if err != nil {
			return err
		}
		if id == nil {
			accounts = usableRouterAccounts(registered)
		} else {
			account, ok := accountByID(registered, *id)
			if !ok {
				return fmt.Errorf("账号 %d 不存在", *id)
			}
			accounts = []routerAccount{account}
		}
		if len(accounts) == 0 {
			return errors.New("没有可用账号")
		}
		return nil
	}); err != nil {
		return err
	}
	type result struct {
		details appServerDetails
		err     error
	}
	results := make(map[int]result, len(accounts))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, account := range accounts {
		account := account
		wg.Add(1)
		go func() {
			defer wg.Done()
			if st, err := os.Stat(account.Home); err != nil || !st.IsDir() {
				mu.Lock()
				results[account.ID] = result{err: errors.New("账号目录不存在")}
				mu.Unlock()
				return
			}
			sem <- struct{}{}
			details, err := appServerRequest(account.Home)
			<-sem
			if err == nil && str(details.Account["type"]) == "apiKey" {
				err = errors.New("API key 模式不支持 ChatGPT 额度查询")
			}
			mu.Lock()
			results[account.ID] = result{details: details, err: err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	fmt.Println("\nCodex Account Status\n====================")
	for _, account := range accounts {
		res := results[account.ID]
		fmt.Printf("%d: %s\n", account.ID, account.Name)
		if res.err != nil {
			fmt.Printf("    额度: %s\n", res.err)
			if res.err.Error() == "认证已失效，请重新登录" {
				fmt.Printf("    处理: ~/codex.sh account retry %d\n", account.ID)
			}
			continue
		}
		email := str(res.details.Account["email"])
		if email == "" {
			email = "未知"
		}
		plan := str(res.details.Account["planType"])
		if plan == "" {
			plan = "未知"
		}
		fmt.Printf("    账号: %s (%s)\n", email, plan)
		buckets := obj(res.details.Limits["rateLimitsByLimitId"])
		if len(buckets) == 0 {
			if fallback := obj(res.details.Limits["rateLimits"]); fallback != nil {
				buckets = M{"codex": fallback}
			}
		}
		keys := make([]string, 0, len(buckets))
		for key := range buckets {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		printed := 0
		for _, key := range keys {
			if line := formatLimit(obj(buckets[key])); line != "" {
				fmt.Printf("    额度: %s\n", line)
				printed++
			}
		}
		if printed == 0 {
			fmt.Println("    额度: 服务端未提供")
		}
	}
	return nil
}

func presetAgentFiles() []string { return append([]string(nil), presetAgentNames...) }

func presetConfigKeys() []string {
	keys := []string{"model", "model_reasoning_effort", "agents.default_subagent_model", "agents.default_subagent_reasoning_effort"}
	for _, name := range presetAgentNames {
		keys = append(keys, "agents."+name+".description", "agents."+name+".config_file")
	}
	return keys
}

func retiredPresetAgentFiles() []string {
	return append(append([]string(nil), retiredPresetAgentNames...), "luna-worker-high")
}

func presetText(name string) (string, error) {
	data, err := presetData(name)
	if err != nil {
		return "", fmt.Errorf("无法读取内置 Astra/Sol/Luna preset: %w", err)
	}
	return string(data), nil
}

func parseTOML(text string) (map[string]any, error) {
	var parsed map[string]any
	if err := toml.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, err
	}
	if parsed == nil {
		parsed = map[string]any{}
	}
	return parsed, nil
}

func dottedValue(parsed map[string]any, dotted string) any {
	var current any = parsed
	for _, component := range strings.Split(dotted, ".") {
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = m[component]
	}
	return current
}

func presetConfigValues() (map[string]string, error) {
	text, err := presetText("config.toml")
	if err != nil {
		return nil, err
	}
	parsed, err := parseTOML(text)
	if err != nil {
		return nil, fmt.Errorf("内置 Astra/Sol/Luna config.toml 无效: %w", err)
	}
	values := map[string]string{}
	for _, key := range presetConfigKeys() {
		value, exists := dottedValue(parsed, key).(string)
		if !exists {
			return nil, fmt.Errorf("内置 Astra/Sol/Luna config.toml 缺少字符串字段 %s", key)
		}
		values[key] = value
	}
	return values, nil
}

var (
	tomlSectionPattern = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*(?:#.*)?$`)
	tomlKeyPattern     = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)\s*=`)
)

func tomlSection(line string) string {
	match := tomlSectionPattern.FindStringSubmatch(line)
	if len(match) < 2 {
		return ""
	}
	return strings.TrimSpace(match[1])
}

func tomlKey(line string) string {
	match := tomlKeyPattern.FindStringSubmatch(line)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func stripPresetTOML(content string) ([]string, []string) {
	var output, legacyExtras []string
	managedAgents := append(presetAgentNames, retiredPresetAgentNames...)
	managedSections := map[string]bool{}
	retiredKeys := map[string]bool{}
	for _, name := range managedAgents {
		managedSections["agents."+name] = true
	}
	for _, name := range retiredPresetAgentNames {
		retiredKeys["agents."+name+".description"] = true
		retiredKeys["agents."+name+".config_file"] = true
	}
	section, legacyPrefix := "", ""
	dropRootSpacing := false
	lines := strings.SplitAfter(content, "\n")
	if content == "" {
		lines = nil
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == presetTOMLMarker {
			continue
		}
		if header := tomlSection(line); header != "" {
			section = header
			dropRootSpacing = false
			legacyPrefix = ""
			if header == "agents" || managedSections[header] {
				legacyPrefix = header
			}
			if legacyPrefix == "" {
				output = append(output, line)
			}
			continue
		}
		key := tomlKey(line)
		managed := (section == "" && (containsString(presetConfigKeys(), key) || retiredKeys[key])) ||
			(section == "agents" && (key == "default_subagent_model" || key == "default_subagent_reasoning_effort")) ||
			(managedSections[section] && (key == "description" || key == "config_file"))
		if section == "" && dropRootSpacing && strings.TrimSpace(line) == "" {
			continue
		}
		if section == "" && managed {
			dropRootSpacing = true
		}
		if managed {
			continue
		}
		dropRootSpacing = false
		if legacyPrefix != "" {
			if key != "" {
				if match := tomlKeyPattern.FindStringSubmatchIndex(line); len(match) >= 4 {
					line = line[:match[2]] + legacyPrefix + "." + key + line[match[3]:]
				}
			}
			legacyExtras = append(legacyExtras, line)
		} else {
			output = append(output, line)
		}
	}
	for len(legacyExtras) > 0 && strings.TrimSpace(legacyExtras[0]) == "" {
		legacyExtras = legacyExtras[1:]
	}
	for len(legacyExtras) > 0 && strings.TrimSpace(legacyExtras[len(legacyExtras)-1]) == "" {
		legacyExtras = legacyExtras[:len(legacyExtras)-1]
	}
	return output, legacyExtras
}

func mergeSolLunaConfig(content string) (string, error) {
	lines, legacyExtras := stripPresetTOML(content)
	values, err := presetConfigValues()
	if err != nil {
		return "", err
	}
	root := []string{presetTOMLMarker + "\n"}
	for _, key := range presetConfigKeys() {
		value, err := json.Marshal(values[key])
		if err != nil {
			return "", err
		}
		root = append(root, key+" = "+string(value)+"\n")
	}
	root = append(root, "\n")
	firstTable := len(lines)
	for index, line := range lines {
		if tomlSection(line) != "" {
			firstTable = index
			break
		}
	}
	if len(legacyExtras) > 0 && strings.TrimSpace(legacyExtras[len(legacyExtras)-1]) != "" {
		legacyExtras = append(legacyExtras, "\n")
	}
	combined := make([]string, 0, len(lines)+len(legacyExtras)+len(root))
	combined = append(combined, lines[:firstTable]...)
	combined = append(combined, legacyExtras...)
	combined = append(combined, root...)
	combined = append(combined, lines[firstTable:]...)
	return strings.Join(combined, ""), nil
}

func presetFiles() []string {
	files := []string{"AGENTS.md", "config.toml", "RTK.md"}
	for _, name := range presetAgentFiles() {
		files = append(files, "agents/"+name+".toml")
	}
	for _, name := range presetProfileNames {
		files = append(files, name+".config.toml")
	}
	return files
}

func presetBackupRoot(prefix string) string {
	return filepath.Join(routerRoot(), "backups", prefix+time.Now().Format("20060102150405.000000000"))
}

func copyBackup(path, backupRoot string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(routerRoot(), path)
	if err != nil || strings.HasPrefix(relative, "..") {
		return "", errors.New("备份路径不受路由器管理")
	}
	destination := filepath.Join(backupRoot, relative)
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return "", err
	}
	if err := copyFileContents(path, destination, info.Mode().Perm()); err != nil {
		return "", err
	}
	return destination, nil
}

func writeAccountText(path, text string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := atomicWrite(path, []byte(text), mode); err != nil {
		return fmt.Errorf("无法写入 %s: %w", path, err)
	}
	return nil
}

func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func presetChange(name string, restore bool) ([]byte, []byte, string, error) {
	if !containsString(presetFiles(), name) {
		return nil, nil, "", errors.New("未知预设文件")
	}
	path := filepath.Join(sharedHome(), filepath.FromSlash(name))
	parentInfo, parentErr := os.Lstat(filepath.Dir(path))
	fileInfo, fileErr := os.Lstat(path)
	if lexists(sharedHome()) {
		if rootInfo, err := os.Lstat(sharedHome()); err == nil && rootInfo.Mode()&os.ModeSymlink != 0 {
			return nil, nil, "", errors.New("保留外部链接，拒绝替换")
		}
	}
	if (parentErr == nil && parentInfo.Mode()&os.ModeSymlink != 0) || (fileErr == nil && fileInfo.Mode()&os.ModeSymlink != 0) {
		return nil, nil, "", errors.New("保留外部链接，拒绝替换")
	}
	var current []byte
	if fileErr == nil {
		current, fileErr = os.ReadFile(path)
	}
	if fileErr != nil && !errors.Is(fileErr, os.ErrNotExist) {
		return nil, nil, "", fileErr
	}
	var target []byte
	if restore {
		if current == nil {
			return nil, nil, "", errors.New("没有可恢复的版本")
		}
		matches, err := filepath.Glob(filepath.Join(routerRoot(), "backups", "choice-*", "shared", filepath.FromSlash(name)))
		if err != nil {
			return nil, nil, "", err
		}
		sort.Strings(matches)
		if len(matches) == 0 {
			return nil, nil, "", errors.New("没有可恢复的版本")
		}
		copyPath := matches[len(matches)-1]
		backup, err := os.ReadFile(copyPath)
		if err != nil {
			return nil, nil, "", err
		}
		ext := filepath.Ext(copyPath)
		digestPath := strings.TrimSuffix(copyPath, ext) + ".digest"
		storedDigest, err := os.ReadFile(digestPath)
		if err != nil || strings.TrimSpace(string(storedDigest)) != digestBytes(append(append(append([]byte(nil), backup...), 0), current...)) {
			return nil, nil, "", errors.New("文件已变化，拒绝覆盖")
		}
		target = backup
	} else if name == "config.toml" {
		merged, err := mergeSolLunaConfig(string(current))
		if err != nil {
			return nil, nil, "", err
		}
		target = []byte(merged)
	} else {
		text, err := presetText(name)
		if err != nil {
			return nil, nil, "", err
		}
		target = []byte(text)
	}
	input := append([]byte(name), 0)
	input = append(input, current...)
	input = append(input, 0)
	input = append(input, target...)
	return current, target, digestBytes(input), nil
}

func configChoice(action, name, token string) error {
	return withConfigLock(func() error {
		old, target, expected, err := presetChange(name, action == "restore")
		if err != nil {
			return err
		}
		if old == nil || bytes.Equal(old, target) || token != expected {
			return errors.New("请先预览已有文件的差异并确认当前校验码")
		}
		path := filepath.Join(sharedHome(), filepath.FromSlash(name))
		backupRoot := presetBackupRoot("choice-")
		backup, err := copyBackup(path, backupRoot)
		if err != nil {
			return err
		}
		digest := digestBytes(append(append(append([]byte(nil), old...), 0), target...))
		ext := filepath.Ext(backup)
		if err := writeAccountText(strings.TrimSuffix(backup, ext)+".digest", digest, 0600); err != nil {
			return err
		}
		latest, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(latest, old) {
			return errors.New("本地文件发生变化")
		}
		if err := writeAccountText(path, string(target), 0600); err != nil {
			return err
		}
		fmt.Println("已备份并更新", name)
		return nil
	})
}

func previewConfig() error {
	for _, name := range presetFiles() {
		old, target, token, err := presetChange(name, false)
		if err != nil {
			return err
		}
		if old == nil {
			fmt.Println(name, "缺失")
			continue
		}
		if bytes.Equal(old, target) {
			fmt.Println(name, "一致")
			continue
		}
		fmt.Println(name, "保留本机版本 · 采纳仓库版本需确认", token)
		if name == "config.toml" {
			before, err := parseTOML(string(old))
			if err != nil {
				return fmt.Errorf("无法解析本机 config.toml: %w", err)
			}
			after, err := parseTOML(string(target))
			if err != nil {
				return fmt.Errorf("无法解析预设 config.toml: %w", err)
			}
			var changed []string
			for _, key := range presetConfigKeys() {
				if fmt.Sprint(dottedValue(before, key)) != fmt.Sprint(dottedValue(after, key)) {
					changed = append(changed, key)
				}
			}
			fmt.Println("  差异字段", strings.Join(changed, ", "))
		}
	}
	return nil
}

func applySolLunaPreset(initialize bool) error {
	if err := withConfigLock(func() error {
		if routerSharedDisabled() {
			return errors.New("共享目录关闭或指向外部，未写入")
		}
		for _, path := range []string{sharedHome(), filepath.Join(sharedHome(), "agents")} {
			if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return errors.New("共享目录关闭或指向外部，未写入")
			}
		}
		if err := ensureSharedHome(); err != nil {
			return err
		}
		for _, directory := range []string{"agents", "skills", "plugins", "rules"} {
			if err := os.MkdirAll(filepath.Join(sharedHome(), directory), 0700); err != nil {
				return err
			}
		}
		configPath := filepath.Join(sharedHome(), "config.toml")
		agentsPath := filepath.Join(sharedHome(), "AGENTS.md")
		rtkPath := filepath.Join(sharedHome(), "RTK.md")
		configContent := ""
		if !initialize {
			if data, err := os.ReadFile(configPath); err == nil {
				configContent = string(data)
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		merged, err := mergeSolLunaConfig(configContent)
		if err != nil {
			return err
		}
		agents, err := presetText("AGENTS.md")
		if err != nil {
			return err
		}
		rtk, err := presetText("RTK.md")
		if err != nil {
			return err
		}
		desired := map[string]string{configPath: merged, agentsPath: agents, rtkPath: rtk}
		for _, name := range presetAgentFiles() {
			text, err := presetText("agents/" + name + ".toml")
			if err != nil {
				return err
			}
			desired[filepath.Join(sharedHome(), "agents", name+".toml")] = text
		}
		for _, name := range presetProfileNames {
			text, err := presetText(name + ".config.toml")
			if err != nil {
				return err
			}
			desired[filepath.Join(sharedHome(), name+".config.toml")] = text
		}
		legacy := []string{}
		for _, name := range legacySharedPaths {
			path := filepath.Join(sharedHome(), name)
			if lexists(path) {
				legacy = append(legacy, path)
			}
		}
		for _, name := range retiredPresetAgentFiles() {
			path := filepath.Join(sharedHome(), "agents", name+".toml")
			if lexists(path) {
				legacy = append(legacy, path)
			}
		}
		for _, path := range legacy {
			if info, err := os.Lstat(path); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				return fmt.Errorf("旧共享配置应为文件，无法自动归档: %s", filepath.Base(path))
			}
		}
		changed := map[string]string{}
		for path, text := range desired {
			if initialize {
				if !lexists(path) {
					changed[path] = text
				}
			} else if !lexists(path) || (path != agentsPath && func() bool { b, err := os.ReadFile(path); return err != nil || string(b) != text }()) {
				changed[path] = text
			}
		}
		if initialize {
			legacy = nil
		}
		needsBackup := len(legacy) > 0
		for path := range changed {
			if _, err := os.Stat(path); err == nil {
				needsBackup = true
			}
		}
		backupRoot := ""
		if needsBackup {
			backupRoot = presetBackupRoot("sol-luna-preset-")
		}
		for path, text := range changed {
			if backupRoot != "" {
				if _, err := os.Stat(path); err == nil {
					backup, err := copyBackup(path, backupRoot)
					if err != nil {
						return err
					}
					fmt.Printf("已备份: %s -> %s\n", mustRelative(routerRoot(), path), mustRelative(routerRoot(), backup))
				}
			}
			mode := os.FileMode(0644)
			if path == configPath {
				mode = 0600
			}
			if err := writeAccountText(path, text, mode); err != nil {
				return err
			}
		}
		for _, path := range legacy {
			if backupRoot != "" {
				if _, err := os.Stat(path); err == nil {
					backup, err := copyBackup(path, backupRoot)
					if err != nil {
						return err
					}
					fmt.Printf("已归档: %s -> %s\n", mustRelative(routerRoot(), path), mustRelative(routerRoot(), backup))
				}
			}
			if err := os.Remove(path); err != nil {
				return err
			}
		}
		if !initialize {
			if info, err := os.Stat(configPath); err == nil && info.Mode().Perm()&0077 != 0 {
				if err := os.Chmod(configPath, 0600); err != nil {
					return err
				}
			}
		}
		_, accounts, err := readAccountConfig()
		if err != nil {
			return err
		}
		if info, err := os.Stat(defaultCodexHome()); err == nil && info.IsDir() {
			if err := syncSharedForAccount(defaultCodexHome(), initialize); err != nil {
				return err
			}
		}
		for _, account := range usableRouterAccounts(accounts) {
			if err := syncSharedForAccount(account.Home, initialize); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if initialize {
		fmt.Println("已补齐缺失文件，保留本机配置")
	} else {
		fmt.Println("已迁移受管配置")
	}
	return nil
}

func mustRelative(base, path string) string {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return path
	}
	return rel
}

func configStatus() error {
	var problems []string
	for _, item := range legacySharedPaths {
		path := filepath.Join(sharedHome(), item)
		if lexists(path) {
			problems = append(problems, "shared/"+item+" 仍在旧共享加载链")
		}
	}
	for _, name := range retiredPresetAgentFiles() {
		path := filepath.Join(sharedHome(), "agents", name+".toml")
		if lexists(path) {
			problems = append(problems, "shared/agents/"+name+".toml 仍在旧共享加载链")
		}
	}
	configPath := filepath.Join(sharedHome(), "config.toml")
	if data, err := os.ReadFile(configPath); err != nil {
		problems = append(problems, "shared/config.toml 缺失或无效: "+err.Error())
	} else if merged, err := mergeSolLunaConfig(string(data)); err != nil {
		problems = append(problems, "shared/config.toml 缺失或无效: "+err.Error())
	} else if string(data) != merged {
		problems = append(problems, "shared/config.toml 已漂移")
	}
	for _, check := range []struct{ file, label string }{{"AGENTS.md", "AGENTS.md"}, {"RTK.md", "RTK.md"}} {
		actual, err := os.ReadFile(filepath.Join(sharedHome(), check.file))
		if err != nil {
			problems = append(problems, "shared/"+check.file+" 缺失")
			continue
		}
		want, err := presetText(check.file)
		if err != nil {
			return err
		}
		if string(actual) != want {
			if check.label == "AGENTS.md" {
				fmt.Println("AGENTS.md 使用本机个性化规则")
			} else {
				problems = append(problems, "shared/"+check.file+" 已漂移")
			}
		}
	}
	for _, name := range presetAgentFiles() {
		path := filepath.Join(sharedHome(), "agents", name+".toml")
		actual, err := os.ReadFile(path)
		want, presetErr := presetText("agents/" + name + ".toml")
		if presetErr != nil {
			return presetErr
		}
		if err != nil {
			problems = append(problems, "shared/agents/"+name+".toml 缺失")
		} else if string(actual) != want {
			problems = append(problems, "shared/agents/"+name+".toml 已漂移")
		}
	}
	for _, name := range presetProfileNames {
		path := filepath.Join(sharedHome(), name+".config.toml")
		actual, err := os.ReadFile(path)
		want, presetErr := presetText(name + ".config.toml")
		if presetErr != nil {
			return presetErr
		}
		if err != nil {
			problems = append(problems, "shared/"+name+".config.toml 缺失")
		} else if string(actual) != want {
			problems = append(problems, "shared/"+name+".config.toml 已漂移")
		}
	}
	var cfg M
	var accounts []routerAccount
	if lexists(accountConfigPath()) {
		var err error
		cfg, accounts, err = readAccountConfig()
		if err != nil {
			problems = append(problems, "router config 缺失或无效: "+err.Error())
			cfg, accounts = defaultAccountConfig(), nil
		}
	} else {
		cfg, accounts = defaultAccountConfig(), nil
	}
	_ = cfg
	var homes []struct{ label, path string }
	for _, account := range usableRouterAccounts(accounts) {
		homes = append(homes, struct{ label, path string }{fmt.Sprintf("account-%d", account.ID), account.Home})
	}
	if info, err := os.Stat(defaultCodexHome()); err == nil && info.IsDir() {
		homes = append(homes, struct{ label, path string }{"default", defaultCodexHome()})
	}
	statusItems := []string{"config.toml", "AGENTS.md", "agents", "efficient.config.toml", "quality.config.toml"}
	for _, item := range []string{"RTK.md", "skills", "plugins", "rules"} {
		if _, err := os.Stat(filepath.Join(sharedHome(), item)); err == nil {
			statusItems = append(statusItems, item)
		}
	}
	for _, home := range homes {
		for _, item := range statusItems {
			local := filepath.Join(home.path, item)
			shared := filepath.Join(sharedHome(), item)
			if item == "AGENTS.md" {
				if info, err := os.Lstat(local); err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
					fmt.Println("保留账号独立 AGENTS.md")
					continue
				}
			}
			info, err := os.Lstat(local)
			if err != nil || info.Mode()&os.ModeSymlink == 0 || !sameResolvedPath(local, shared) {
				problems = append(problems, home.label+"/"+item+" 未同步")
			}
		}
		for _, item := range legacySharedPaths {
			local := filepath.Join(home.path, item)
			if info, err := os.Lstat(local); err == nil && info.Mode()&os.ModeSymlink != 0 && sameResolvedPath(local, filepath.Join(sharedHome(), item)) {
				problems = append(problems, home.label+"/"+item+" 仍链接旧共享配置")
			}
		}
	}
	if len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintln(os.Stderr, "❌", problem)
		}
		return errors.New("preset 或共享链接检查失败")
	}
	fmt.Println("✅ 受管配置和共享链接检查通过")
	return nil
}

func parseAccountID(value, label string) (int, error) {
	if !accountIDPattern.MatchString(value) {
		return 0, commandError(2, label+" 必须是正整数")
	}
	id, err := strconv.Atoi(value)
	if err != nil || id < 1 {
		return 0, commandError(2, label+" 必须是正整数")
	}
	return id, nil
}

type parsedRouterArgs struct {
	gemini    bool
	accountID int
	quiet     bool
	verbose   bool
	native    bool
	codexArgs []string
}

func parseAccountRouterArgs(args []string) (parsedRouterArgs, error) {
	parsed := parsedRouterArgs{}
	index := 0
	for index < len(args) {
		switch args[index] {
		case "-a":
			if index+1 >= len(args) {
				return parsed, commandError(2, "-a 缺少账号 ID")
			}
			id, err := parseAccountID(args[index+1], "-a")
			if err != nil {
				return parsed, err
			}
			parsed.accountID = id
			index += 2
		case "--gemini":
			parsed.gemini = true
			index++
		case "-q":
			parsed.quiet = true
			index++
		case "--verbose", "-v":
			parsed.verbose = true
			index++
		case "--":
			parsed.native = true
			parsed.codexArgs = append([]string(nil), args[index+1:]...)
			return parsed, nil
		default:
			parsed.codexArgs = append([]string(nil), args[index:]...)
			return parsed, nil
		}
	}
	return parsed, nil
}

func accountCommand(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "account":
			return accountManagementCommand(args[1:])
		case "config":
			return configCommand(args[1:])
		case "status":
			if len(args) == 1 {
				return statusAccounts(nil)
			}
			if len(args) != 2 {
				return commandError(2, "status 不接受位置参数，请使用 -a <id> status 指定账号")
			}
			id, err := parseAccountID(args[1], "账号 ID")
			if err != nil {
				return err
			}
			return statusAccounts(&id)
		case "choose":
			return choose(args[1:])
		}
	}
	parsed, err := parseAccountRouterArgs(args)
	if err != nil {
		return err
	}
	if !parsed.native && len(parsed.codexArgs) > 0 {
		switch parsed.codexArgs[0] {
		case "account":
			if parsed.accountID != 0 {
				return commandError(2, "-a 不能与管理命令一起使用")
			}
			return accountManagementCommand(parsed.codexArgs[1:])
		case "config":
			if parsed.accountID != 0 {
				return commandError(2, "-a 不能与管理命令一起使用")
			}
			return configCommand(parsed.codexArgs[1:])
		case "status":
			if len(parsed.codexArgs) == 1 {
				return statusAccounts(accountIDPointer(parsed.accountID))
			}
			return commandError(2, "status 不接受位置参数，请使用 -a <id> status 指定账号")
		}
	}
	return runRoutedCodex(parsed)
}

func accountIDPointer(id int) *int {
	if id < 1 {
		return nil
	}
	return &id
}

func accountManagementCommand(args []string) error {
	if len(args) == 0 {
		return commandError(2, "account 子命令不能为空")
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return commandError(2, "account list 不接受额外参数")
		}
		return accountList()
	case "add":
		if len(args) != 1 {
			return commandError(2, "account add 不接受额外参数")
		}
		var hasAccounts bool
		if err := withConfigLock(func() error {
			_, accounts, err := readAccountConfig()
			if err != nil {
				return err
			}
			hasAccounts = len(accounts) > 0
			return nil
		}); err != nil {
			return err
		}
		if hasAccounts {
			return loginAdd()
		}
		return loginFirst()
	case "pause", "enable":
		if len(args) != 2 {
			return commandError(2, "用法: account pause|enable <id>")
		}
		id, err := parseAccountID(args[1], "账号 ID")
		if err != nil {
			return err
		}
		return setAccountPaused(id, args[0] == "pause")
	case "sync-shared":
		if len(args) != 1 {
			return commandError(2, "account sync-shared 不接受额外参数")
		}
		return syncShared()
	case "default", "retry", "remove":
		if len(args) != 2 {
			return commandError(2, "用法: account "+args[0]+" <id>")
		}
		id, err := parseAccountID(args[1], "账号 ID")
		if err != nil {
			return err
		}
		switch args[0] {
		case "default":
			return loginSetDefault(id)
		case "retry":
			return loginRetry(id)
		default:
			return loginRemove(id)
		}
	case "rename":
		if len(args) < 3 {
			return commandError(2, "用法: account rename <id> <name>")
		}
		id, err := parseAccountID(args[1], "账号 ID")
		if err != nil {
			return err
		}
		return loginRename(id, strings.Join(args[2:], " "))
	default:
		return commandError(2, "未知 account 子命令: "+args[0])
	}
}

func configCommand(args []string) error {
	if len(args) == 1 {
		switch args[0] {
		case "apply":
			return applySolLunaPreset(true)
		case "status":
			return configStatus()
		case "preview":
			return previewConfig()
		}
	}
	if len(args) == 2 && args[0] == "restore" {
		_, _, token, err := presetChange(args[1], true)
		if err != nil {
			return err
		}
		fmt.Println("确认恢复校验码", token)
		return nil
	}
	if len(args) == 3 && (args[0] == "adopt" || args[0] == "restore") {
		return configChoice(args[0], args[1], args[2])
	}
	return commandError(2, "config 支持 apply/status/preview/adopt/restore；adopt 和 restore 需要文件和确认码")
}

func runRoutedCodex(parsed parsedRouterArgs) error {
	routeArgs := []string{}
	if parsed.accountID > 0 {
		routeArgs = append(routeArgs, "--account", strconv.Itoa(parsed.accountID))
	}
	routeArgs = append(routeArgs, parsed.codexArgs...)
	account, mode, err := chooseAccount(routeArgs, false)
	if err != nil {
		return err
	}
	codex, err := requireCodex()
	if err != nil {
		return err
	}
	if !parsed.quiet {
		switch mode {
		case "forced":
			fmt.Printf("🚀 Using account %d (forced):\n   %s\n", account.ID, account.Home)
		case "default":
			fmt.Printf("🚀 Using default account %d:\n   %s\n", account.ID, account.Home)
		case "resume":
			fmt.Printf("🚀 Using session account %d:\n   %s\n", account.ID, account.Home)
		default:
			fmt.Printf("🚀 Using account (round-robin): %d:\n   %s\n", account.ID, account.Home)
		}
	}
	if parsed.verbose {
		fmt.Fprintf(os.Stderr, "🔎 route_mode=%s account_id=%d\n", mode, account.ID)
	}
	args := []string{"-c", `cli_auth_credentials_store="file"`}
	if parsed.gemini {
		if !geminiReady() {
			return errors.New("未找到本机 agy，可去掉 --gemini 后启动 Codex")
		}
		args = append(args, geminiSessionArgs(selfPath())...)
	}
	args = append(args, parsed.codexArgs...)
	argv := append([]string{codex}, args...)
	return codexProcessExec(codex, argv, setEnv(os.Environ(), "CODEX_HOME", account.Home))
}
