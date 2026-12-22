package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"strings"
	"time"
)

const maxDeleteSessions = 100

func webDeleteDisabled(phase string, detection error) string {
	switch {
	case phase == "managed":
		return "请先停止本轮，等待进程退出"
	case phase == "open":
		return "请先在原终端退出会话，再刷新列表"
	case phase == "unknown":
		return "无法确认会话结果，暂不允许删除"
	case detection != nil:
		return "无法确认会话占用，请恢复进程检测后刷新"
	}
	return ""
}

type deletionFile struct {
	path     string
	updated  int64
	archived bool
	file     os.FileInfo
}
type sessionDeletion struct {
	account             routerAccount
	id, thread, project string
	files               map[string]deletionFile
}

var errDeleteChanged = errors.New("会话、子会话或活动文件已变化，请刷新并重新选择")
var errDeleteBusy = errors.New("所选会话或子会话仍在使用，请先退出原会话再刷新")

// Codex also deletes spawned descendants. Bind the complete tree to the
// preview and check every file under the account, including archived children.
func (d *sessionDeletion) inspect(open map[string]bool) error {
	db, err := webCodexDB(d.account)
	if err != nil {
		return errDeleteChanged
	}
	defer db.Close()
	rows, err := db.Query(`WITH RECURSIVE family(id) AS (
 SELECT ? UNION SELECT child_thread_id FROM thread_spawn_edges JOIN family ON parent_thread_id=family.id
 ) SELECT threads.id,rollout_path,updated_at,archived FROM threads JOIN family USING(id) LIMIT 4097`, d.thread)
	if err != nil {
		return errors.New("无法核对 Codex 子会话，请检查本机 CLI 版本和会话索引")
	}
	defer rows.Close()
	files := map[string]deletionFile{}
	home, err := filepath.EvalSymlinks(d.account.Home)
	if err != nil {
		return errDeleteChanged
	}
	for rows.Next() {
		var thread, path string
		var updated int64
		var archived bool
		if rows.Scan(&thread, &path, &updated, &archived) != nil || !webThreadID.MatchString(thread) || len(files) >= 4096 || thread == d.thread && archived {
			return errDeleteChanged
		}
		clean := filepath.Clean(path)
		if !filepath.IsAbs(path) || clean != path || !strings.HasSuffix(path, ".jsonl") {
			return errDeleteChanged
		}
		relative, err := filepath.Rel(d.account.Home, path)
		if err != nil || !filepath.IsLocal(relative) {
			return errDeleteChanged
		}
		root, _, ok := strings.Cut(relative, string(os.PathSeparator))
		if !ok || root != "sessions" && root != "archived_sessions" {
			return errDeleteChanged
		}
		// Missing rollouts are valid stale index entries. Reject symlink escapes
		// even when only an ancestor still exists.
		canonical := filepath.Join(home, relative)
		for parent := canonical; parent != home; parent = filepath.Dir(parent) {
			st, e := os.Lstat(parent)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil || st.Mode()&os.ModeSymlink != 0 {
				return errDeleteChanged
			}
		}
		info, err := os.Lstat(canonical)
		if err != nil && !os.IsNotExist(err) || info != nil && !info.Mode().IsRegular() {
			return errDeleteChanged
		}
		if open[canonical] || open[path] || webCodexManaged(webCodexOpaqueID(d.account.Home, thread)) {
			return errDeleteBusy
		}
		files[thread] = deletionFile{canonical, updated, archived, info}
	}
	if rows.Err() != nil || files[d.thread].path == "" {
		return errDeleteChanged
	}
	if d.files != nil && !d.sameFiles(files) {
		return errDeleteChanged
	}
	d.files = files
	return nil
}

func (d sessionDeletion) sameFiles(files map[string]deletionFile) bool {
	if len(files) != len(d.files) {
		return false
	}
	for id, file := range files {
		prev := d.files[id]
		if file.path != prev.path || file.updated != prev.updated || file.archived != prev.archived || (file.file == nil) != (prev.file == nil) {
			return false
		}
		if file.file != nil && (!os.SameFile(prev.file, file.file) || prev.file.Size() != file.file.Size() || !prev.file.ModTime().Equal(file.file.ModTime())) {
			return false
		}
	}
	return true
}

func webCodexDeleteSelection(ids []string) ([]sessionDeletion, error) {
	if len(ids) == 0 || len(ids) > maxDeleteSessions {
		return nil, errors.New("一次请选择 1 至 100 个会话")
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		if !webCodexValidOpaqueID(id) || wanted[id] {
			return nil, errors.New("会话编号无效或重复")
		}
		wanted[id] = true
	}
	open, err := webCodexOpenFileDetector()
	if err != nil {
		return nil, errors.New("无法核对本机进程，未删除任何会话")
	}
	_, accounts, err := readAccountConfig()
	if err != nil {
		return nil, errDeleteChanged
	}
	found := map[string]sessionDeletion{}
	seen := map[string]bool{}
	for _, account := range accounts[:min(len(accounts), webCodexAccountLimit)] {
		records, e := webCodexReadAccount(account, open)
		if e != nil {
			continue
		}
		for _, record := range records {
			id := webCodexOpaqueID(account.Home, record.thread)
			if !wanted[id] {
				continue
			}
			rollout, rolloutErr := webCodexReadRolloutFresh(account.Home, record.rollout)
			if rolloutErr != nil || !rollout.summary.finished {
				return nil, errors.New("无法确认会话是否已结束，未删除任何会话")
			}
			d := sessionDeletion{account: account, id: id, thread: record.thread, project: cleanUI(filepath.Base(record.cwd))}
			if e = d.inspect(open); e != nil {
				return nil, e
			}
			for child := range d.files {
				key := webCodexOpaqueID(account.Home, child)
				if seen[key] {
					return nil, errors.New("所选会话的子会话重复，请重新选择")
				}
				seen[key] = true
			}
			found[id] = d
		}
	}
	if len(found) != len(wanted) {
		return nil, errDeleteChanged
	}
	ordered := make([]sessionDeletion, 0, len(ids))
	for _, id := range ids {
		ordered = append(ordered, found[id])
	}
	return ordered, nil
}

func webReserveDeletion(group []sessionDeletion) (func(), error) {
	webCodexRuns.Lock()
	defer webCodexRuns.Unlock()
	var keys []string
	for _, d := range group {
		for thread := range d.files {
			id := webCodexOpaqueID(d.account.Home, thread)
			if webCodexRuns.byID[id] != nil || webCodexRuns.deleting[id] || webCodexRuns.queueing[id] {
				return nil, errDeleteBusy
			}
			keys = append(keys, id)
		}
	}
	for _, id := range keys {
		webCodexRuns.deleting[id] = true
	}
	return func() {
		webCodexRuns.Lock()
		defer webCodexRuns.Unlock()
		for _, id := range keys {
			delete(webCodexRuns.deleting, id)
		}
	}, nil
}

func webCodexDeletePlan(ids []string) (string, func() (string, error), error) {
	selected, err := webCodexDeleteSelection(ids)
	if err != nil {
		return "", nil, err
	}
	if _, err = requireCodex(); err != nil {
		return "", nil, err
	}
	var items []string
	children := 0
	for _, d := range selected {
		children += len(d.files) - 1
		items = append(items, fmt.Sprintf("账号 #%d · %s · %s（子会话 %d）", d.account.ID, d.project, d.id[:8], len(d.files)-1))
	}
	summary := fmt.Sprintf("永久删除 %d 个本机会话和关联的 %d 个子会话，包括已归档的子会话。删除会话文件及索引，无法撤销。不会删除项目文件或 Router 任务。\n%s", len(selected), children, strings.Join(items, "\n"))
	return summary, func() (string, error) {
		release, err := webReserveDeletion(selected)
		if err != nil {
			return "", err
		}
		defer release()
		// Check the entire batch before the first irreversible call.
		fresh, err := webCodexDeleteSelection(ids)
		if err != nil {
			return "", err
		}
		for i, prev := range selected {
			next := fresh[i]
			if prev.id != next.id || prev.thread != next.thread || prev.project != next.project || prev.account.ID != next.account.ID || prev.account.Home != next.account.Home || !prev.sameFiles(next.files) {
				return "", errDeleteChanged
			}
		}
		for i, d := range selected {
			if err = d.remove(); err != nil {
				return fmt.Sprintf("已确认删除 %d 个，剩余 %d 个未尝试。请刷新核对会话 %s。", i, len(selected)-i-1, d.id[:8]), err
			}
		}
		return fmt.Sprintf("已删除 %d 个本机会话及 %d 个关联子会话。", len(selected), children), nil
	}, nil
}

func (d sessionDeletion) remove() error {
	open, err := webCodexOpenFileDetector()
	if err != nil {
		return errDeleteBusy
	}
	if err = d.inspect(open); err != nil {
		return err
	}
	exe, err := requireCodex()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-c", `cli_auth_credentials_store="file"`, "delete", "--force", d.thread)
	cmd.Dir = d.account.Home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + homeDir(), "CODEX_HOME=" + d.account.Home, "LANG=en_US.UTF-8"}
	if cmd.Run() != nil {
		return errors.New("Codex 未确认删除。请检查 CLI 是否支持 delete，刷新后只重试仍在列表的会话")
	}
	db, err := webCodexDB(d.account)
	if err != nil {
		return errDeleteChanged
	}
	defer db.Close()
	for thread, expected := range d.files {
		var exists bool
		if db.QueryRow("SELECT EXISTS(SELECT 1 FROM threads WHERE id=?)", thread).Scan(&exists) != nil || exists || lexists(expected.path) {
			return errors.New("会话文件或索引尚未清理完，请先刷新核对")
		}
	}
	return nil
}
