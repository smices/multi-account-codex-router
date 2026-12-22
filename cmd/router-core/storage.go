package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/term"
	"io"
	_ "modernc.org/sqlite"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

func privatePath(n string) string { return dataPath("private", n) }
func existsEntry(p string) bool   { _, e := os.Lstat(p); return !os.IsNotExist(e) }
func enabledVault() bool {
	return existsEntry(privatePath(".vault-required")) || existsEntry(privatePath("tasks.sqlite3"))
}
func protected() bool { return enabledVault() || existsEntry(privatePath(".setup")) }
func owned(p string, typ os.FileMode) error {
	st, e := os.Lstat(p)
	if e != nil || st.Mode().Type() != typ || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("任务库文件缺失或权限异常")
	}
	return nil
}
func privateRoot() error {
	if e := os.MkdirAll(privatePath(""), 0700); e != nil {
		return e
	}
	return owned(privatePath(""), os.ModeDir)
}
func vaultCall(op, id string, data []byte) ([]byte, error) {
	if e := owned(privatePath(""), os.ModeDir); e != nil {
		return nil, e
	}
	if e := owned(privatePath(".vault.sock"), os.ModeSocket); e != nil {
		return nil, errLocked
	}
	c, e := net.DialTimeout("unix", privatePath(".vault.sock"), time.Second)
	if e != nil {
		return nil, errLocked
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(12 * time.Second))
	if e = json.NewEncoder(c).Encode(vaultRequest{op, id, data}); e != nil {
		return nil, errLocked
	}
	d := json.NewDecoder(io.LimitReader(c, 64<<20))
	if op == "lock" {
		var ok bool
		if d.Decode(&ok) != nil || !ok {
			return nil, errLocked
		}
		return nil, nil
	}
	var result []byte
	if d.Decode(&result) != nil || result == nil {
		return nil, errors.New("加密记录认证失败，已停止读写")
	}
	return result, nil
}

type vaultHeader struct{ salt, proof, test []byte }

func openVault(path string, init bool) (*sql.DB, vaultHeader, error) {
	var h vaultHeader
	if e := privateRoot(); e != nil {
		return nil, h, e
	}
	if e := owned(path, 0); e != nil {
		return nil, h, e
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=trusted_schema(OFF)&_pragma=busy_timeout(5000)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, h, e
	}
	db.SetMaxOpenConns(1)
	if !init {
		e = db.QueryRow("SELECT salt,proof,test FROM header WHERE version=1").Scan(&h.salt, &h.proof, &h.test)
		if e != nil || len(h.salt) != 32 || len(h.proof) != 28 {
			db.Close()
			return nil, h, errors.New("加密库头异常")
		}
	}
	return db, h, nil
}
func checkedDB() (*sql.DB, error) {
	db, h, e := openVault(privatePath("tasks.sqlite3"), false)
	if e != nil {
		return nil, e
	}
	got, e := vaultCall("open", "header", h.test)
	if e != nil || !bytes.Equal(got, append(h.salt, h.proof...)) {
		db.Close()
		if e != nil {
			return nil, e
		}
		return nil, errLocked
	}
	return db, nil
}
func isUnlocked() bool {
	if !enabledVault() {
		return false
	}
	db, e := checkedDB()
	if e != nil {
		return false
	}
	db.Close()
	return true
}
func createVault(salt, proof []byte) error {
	test, e := vaultCall("seal", "header", append(salt, proof...))
	if e != nil {
		return e
	}
	temp, e := os.CreateTemp(privatePath(""), ".new-*")
	if e != nil {
		return e
	}
	temp.Close()
	defer os.Remove(temp.Name())
	db, _, e := openVault(temp.Name(), true)
	if e != nil {
		return e
	}
	defer db.Close()
	if _, e = db.Exec("CREATE TABLE header(version INTEGER PRIMARY KEY,salt BLOB,proof BLOB,test BLOB); CREATE TABLE records(name TEXT PRIMARY KEY,value BLOB NOT NULL)"); e != nil {
		return e
	}
	if _, e = db.Exec("INSERT INTO header VALUES(1,?,?,?)", salt, proof, test); e != nil {
		return e
	}
	if e = db.Close(); e != nil {
		return e
	}
	check, e := vaultCall("open", "header", test)
	if e != nil || !bytes.Equal(check, append(salt, proof...)) {
		return errLocked
	}
	return os.Link(temp.Name(), privatePath("tasks.sqlite3"))
}

func openSession(pass []byte, create bool) error {
	if utf8.RuneCount(pass) < 6 || len(pass) > 4096 {
		return errors.New("独立密码至少 6 个字符")
	}
	if e := privateRoot(); e != nil {
		return e
	}
	if create == enabledVault() {
		return errors.New("已有密码请使用 vault unlock，首次请使用 vault enable")
	}
	req := unlockRequest{Password: string(pass), Create: create}
	if create {
		req.Salt = make([]byte, 32)
		if _, e := rand.Read(req.Salt); e != nil {
			return e
		}
	} else {
		db, h, e := openVault(privatePath("tasks.sqlite3"), false)
		if e != nil {
			return e
		}
		db.Close()
		req.Salt = h.salt
		req.Check = h.proof
	}
	sock := privatePath(".vault.sock")
	if existsEntry(sock) {
		if e := owned(sock, os.ModeSocket); e != nil {
			return e
		}
		c, e := net.DialTimeout("unix", sock, time.Second)
		if e == nil {
			c.Close()
			return errors.New("解锁服务正在运行，请先检查 vault status")
		}
		if !errors.Is(e, syscall.ECONNREFUSED) {
			return e
		}
		if e = os.Remove(sock); e != nil {
			return e
		}
	}
	raw, e := json.Marshal(req)
	if e != nil {
		return e
	}
	defer clear(raw)
	cmd := exec.Command(selfPath(), "vault-agent")
	cmd.Dir = privatePath("")
	cmd.Env = []string{"HOME=" + homeDir(), "PATH=/usr/bin:/bin"}
	cmd.Stdin = bytes.NewReader(raw)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}
	defer stdout.Close()
	if e = cmd.Start(); e != nil {
		return e
	}
	success := false
	defer func() {
		if !success {
			cmd.Process.Kill()
			cmd.Wait()
		} else {
			go cmd.Wait()
		}
	}()
	var proof []byte
	if json.NewDecoder(io.LimitReader(stdout, 512)).Decode(&proof) != nil || len(proof) != 28 {
		return errLocked
	}
	if create {
		if e = createVault(req.Salt, proof); e != nil {
			return e
		}
	}
	if !isUnlocked() {
		return errLocked
	}
	if e = atomicWrite(privatePath(".vault-required"), nil, 0600); e != nil {
		return e
	}
	_ = os.Remove(privatePath(".setup"))
	success = true
	return nil
}

func recordName(path string) (string, error) {
	rel, e := filepath.Rel(routerRoot(), path)
	if e != nil || !filepath.IsLocal(rel) {
		return "", errors.New("任务路径超出存储范围")
	}
	return digest(filepath.ToSlash(rel)), nil
}
func decodeRecord(id string, b []byte) (M, error) {
	data, e := vaultCall("open", id, b)
	if e != nil {
		return nil, e
	}
	defer clear(data)
	var out M
	if json.Unmarshal(data, &out) != nil || out == nil {
		return nil, errors.New("加密记录格式错误")
	}
	return out, nil
}
func vaultRead(file string, fallback M) (M, error) {
	id, e := recordName(file)
	if e != nil {
		return nil, e
	}
	db, e := checkedDB()
	if e != nil {
		return nil, e
	}
	defer db.Close()
	var value []byte
	e = db.QueryRow("SELECT value FROM records WHERE name=?", id).Scan(&value)
	if errors.Is(e, sql.ErrNoRows) && fallback != nil {
		return fallback, nil
	}
	if e != nil {
		return nil, e
	}
	return decodeRecord(id, value)
}
func vaultWrite(file string, m M) error {
	id, e := recordName(file)
	if e != nil {
		return e
	}
	db, e := checkedDB()
	if e != nil {
		return e
	}
	defer db.Close()
	plain, e := json.Marshal(m)
	if e != nil {
		return e
	}
	defer clear(plain)
	if len(plain) >= 40<<20 {
		return errors.New("任务记录过大")
	}
	b, e := vaultCall("seal", id, plain)
	if e != nil {
		return e
	}
	_, e = db.Exec("INSERT OR REPLACE INTO records VALUES(?,?)", id, b)
	return e
}
func eachRecord(fn func(string, M) error) error {
	db, e := checkedDB()
	if e != nil {
		return e
	}
	defer db.Close()
	rows, e := db.Query("SELECT name,value FROM records")
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		if e = rows.Scan(&id, &b); e != nil {
			return e
		}
		m, e := decodeRecord(id, b)
		if e != nil {
			return e
		}
		if e = fn(id, m); e != nil {
			return e
		}
	}
	return rows.Err()
}
func legacyProject(file string) (M, error) {
	m, e := readMap(file)
	if os.IsNotExist(e) {
		return M{"tasks": M{}, "metrics": M{}}, nil
	}
	if e != nil {
		return nil, e
	}
	if obj(m["tasks"]) == nil {
		return nil, errors.New("原有任务数据异常")
	}
	return m, nil
}
func loadProject(file string) (M, error) {
	m, e := legacyProject(file)
	if e != nil || !protected() {
		return m, e
	}
	data, e := vaultRead(file, M{})
	if e != nil {
		return nil, e
	}
	for k, v := range data {
		if k != "tasks" {
			m[k] = v
		}
	}
	tasks := obj(m["tasks"])
	for k, v := range obj(data["tasks"]) {
		if _, ok := tasks[k]; ok {
			return nil, errors.New("任务编号冲突")
		}
		tasks[k] = v
	}
	return m, nil
}

func numericTaskID(key string) int {
	n, err := strconv.Atoi(key)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func storedTaskHighWater(value any) int {
	switch n := value.(type) {
	case int:
		if n > 0 {
			return n
		}
	case int64:
		if n > 0 && int64(int(n)) == n {
			return int(n)
		}
	case float64:
		if n > 0 && n <= float64(int(^uint(0)>>1)) && n == float64(int(n)) {
			return int(n)
		}
	case json.Number:
		if parsed, err := strconv.Atoi(n.String()); err == nil && parsed > 0 {
			return parsed
		}
	case string:
		if parsed, err := strconv.Atoi(n); err == nil && parsed > 0 {
			return parsed
		}
	}
	return 0
}

func projectTaskHighWater(states ...M) int {
	max := 0
	for _, state := range states {
		if state == nil {
			continue
		}
		if n := storedTaskHighWater(state["task_high_water"]); n > max {
			max = n
		}
		for key := range obj(state["tasks"]) {
			if n := numericTaskID(key); n > max {
				max = n
			}
		}
	}
	return max
}

func encodeProjectMap(data M) ([]byte, error) {
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// saveTaskDeletion applies only the explicitly selected task keys. The caller
// holds the config and flow locks and has already validated the task phases.
func saveTaskDeletion(file string, data M, ids []string) error {
	selected := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		selected[id] = struct{}{}
	}
	if len(selected) == 0 {
		return nil
	}

	old, err := legacyProject(file)
	if err != nil {
		return err
	}
	if !protected() {
		tasks := obj(old["tasks"])
		for id := range selected {
			delete(tasks, id)
		}
		old["task_high_water"] = projectTaskHighWater(data, old)
		encoded, err := encodeProjectMap(old)
		if err != nil {
			return err
		}
		return atomicWrite(file, encoded, 0600)
	}

	// Keep the encrypted record as the source of vault-only tasks and metadata.
	// Preparing its replacement in a transaction lets a failed plaintext write
	// roll back without changing the vault record.
	vaultData, err := vaultRead(file, M{})
	if err != nil {
		return err
	}
	legacyTasks := obj(old["tasks"])
	vaultTasks := obj(vaultData["tasks"])
	highWater := projectTaskHighWater(data, old, vaultData)
	legacyChanged := false
	for id := range selected {
		if _, ok := legacyTasks[id]; ok {
			delete(legacyTasks, id)
			legacyChanged = true
		}
		delete(vaultTasks, id)
	}
	if _, exists := old["task_high_water"]; exists && storedTaskHighWater(old["task_high_water"]) != highWater {
		old["task_high_water"] = highWater
		legacyChanged = true
	}
	vaultData["tasks"] = vaultTasks
	vaultData["task_high_water"] = highWater

	id, err := recordName(file)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(vaultData)
	if err != nil {
		return err
	}
	defer clear(plain)
	if len(plain) >= 40<<20 {
		return errors.New("任务记录过大")
	}
	sealed, err := vaultCall("seal", id, plain)
	if err != nil {
		return err
	}
	db, err := checkedDB()
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT OR REPLACE INTO records VALUES(?,?)", id, sealed); err != nil {
		return err
	}

	var original []byte
	var originalMode os.FileMode = 0600
	originalExists := true
	if info, statErr := os.Stat(file); statErr == nil {
		originalMode = info.Mode().Perm()
		original, err = os.ReadFile(file)
		if err != nil {
			return err
		}
	} else if os.IsNotExist(statErr) {
		originalExists = false
	} else {
		return statErr
	}
	if legacyChanged {
		encoded, encodeErr := encodeProjectMap(old)
		if encodeErr != nil {
			return encodeErr
		}
		if err = atomicWrite(file, encoded, originalMode); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		if legacyChanged {
			var restoreErr error
			if originalExists {
				restoreErr = atomicWrite(file, original, originalMode)
			} else {
				restoreErr = os.Remove(file)
				if os.IsNotExist(restoreErr) {
					restoreErr = nil
				}
			}
			if restoreErr != nil {
				return errors.Join(fmt.Errorf("vault 删除提交失败: %w", err), fmt.Errorf("原有任务文件恢复失败: %w", restoreErr))
			}
		}
		return fmt.Errorf("vault 删除提交失败: %w", err)
	}
	return nil
}

func saveProject(file string, data M) error {
	if !protected() {
		if previous, readErr := readMap(file); readErr == nil {
			data["task_high_water"] = projectTaskHighWater(data, previous)
		} else if !os.IsNotExist(readErr) {
			return readErr
		} else {
			data["task_high_water"] = projectTaskHighWater(data)
		}
		return writeMap(file, data)
	}
	old, e := legacyProject(file)
	if e != nil {
		return e
	}
	vaultData, e := vaultRead(file, M{})
	if e != nil {
		return e
	}
	highWater := projectTaskHighWater(data, old, vaultData)
	data["task_high_water"] = highWater
	oldTasks, items := obj(old["tasks"]), obj(data["tasks"])
	changed := false
	if _, exists := old["task_high_water"]; exists && storedTaskHighWater(old["task_high_water"]) != highWater {
		old["task_high_water"] = highWater
		changed = true
	}
	for k, prev := range oldTasks {
		item, ok := items[k]
		if !ok {
			return errors.New("原任务丢失，停止保存")
		}
		if !reflect.DeepEqual(prev, item) {
			oldTasks[k] = item
			changed = true
		}
	}
	fresh := M{}
	for k, v := range items {
		if _, exists := oldTasks[k]; !exists {
			fresh[k] = v
		}
	}
	delta := M{"tasks": fresh}
	for k, v := range data {
		if k != "tasks" && !reflect.DeepEqual(v, old[k]) {
			delta[k] = v
		}
	}
	delta["task_high_water"] = highWater
	if e = vaultWrite(file, delta); e != nil {
		return e
	}
	if changed {
		return writeMap(file, old)
	}
	return nil
}

// Enter raw mode before exposing the prompt, so even an immediate paste
// cannot be echoed by the terminal. ReadPassword handles Ctrl-C and editing.
func passwordPrompt(fd int, prompt string) (value []byte, err error) {
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer func() {
		if restore := term.Restore(fd, state); restore != nil && err == nil {
			clear(value)
			value = nil
			err = restore
		}
	}()
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}, "")
	line, err := terminal.ReadPassword(prompt)
	if err != nil {
		return nil, err
	}
	return []byte(line), nil
}
func vaultCommand(args []string) error {
	if len(args) != 1 {
		return errors.New("vault enable | unlock | lock | status | check")
	}
	switch args[0] {
	case "status":
		label := "未启用"
		if protected() {
			label = "待设置密码"
		}
		if enabledVault() {
			label = "已锁定"
		}
		if isUnlocked() {
			label = "已解锁"
		}
		fmt.Println("新任务加密 ·", label)
		return nil
	case "check":
		db, e := checkedDB()
		if e != nil {
			return e
		}
		var result string
		e = db.QueryRow("PRAGMA integrity_check").Scan(&result)
		db.Close()
		if e != nil || result != "ok" {
			return errors.New("加密库完整性校验失败")
		}
		n := 0
		if e = eachRecord(func(_ string, _ M) error { n++; return nil }); e != nil {
			return e
		}
		fmt.Println("加密记录校验通过", n)
		return nil
	case "lock":
		return withConfigLock(func() error {
			if existsEntry(privatePath(".vault.sock")) {
				if _, e := vaultCall("lock", "", nil); e != nil {
					return e
				}
				for i := 0; i < 50 && existsEntry(privatePath(".vault.sock")); i++ {
					time.Sleep(20 * time.Millisecond)
				}
				if existsEntry(privatePath(".vault.sock")) {
					return errors.New("尚未完成锁定")
				}
			}
			fmt.Println("已锁定")
			return nil
		})
	case "enable", "unlock":
		if isUnlocked() {
			fmt.Println("本机已解锁")
			return nil
		}
		create := args[0] == "enable" || (!enabledVault() && existsEntry(privatePath(".setup")))
		if create == enabledVault() {
			return errors.New("已有密码请使用 vault unlock，首次请使用 vault enable")
		}
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) {
			return errors.New("请在终端输入独立密码")
		}
		if create {
			fmt.Println("仅加密新任务，旧数据不迁移。密码至少 6 个字符，遗失无法恢复。")
		}
		password, e := passwordPrompt(fd, "独立密码（输入不回显）: ")
		if e != nil {
			return e
		}
		defer clear(password)
		if create {
			second, e := passwordPrompt(fd, "再次输入独立密码: ")
			defer clear(second)
			if e != nil || !bytes.Equal(password, second) {
				return errors.New("两次密码不一致")
			}
		}
		if e = withConfigLock(func() error { return openSession(password, create) }); e != nil {
			return e
		}
		fmt.Println("已解锁，本机各终端共享")
		return nil
	default:
		return fmt.Errorf("未知密码操作 %s", strings.Join(args, " "))
	}
}
