package main

import (
	"context"
	"database/sql"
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

type webCodexFamilyResult struct {
	files map[string]deletionFile
	err   error
}

const webCodexFamilyBatchSize = 128

// Codex also deletes spawned descendants. Bind the complete tree to the
// preview and check every file under the account, including archived children.
func (d *sessionDeletion) inspect(open map[string]bool) error {
	result := webCodexInspectFamilies(d.account, []string{d.thread}, open)[d.thread]
	if result.err != nil {
		return result.err
	}
	files := result.files
	if d.files != nil && !d.sameFiles(files) {
		return errDeleteChanged
	}
	d.files = files
	return nil
}

// Inspect multiple parent sessions with one recursive query per bounded batch.
// This keeps overview work proportional to accounts and batches instead of
// opening a SQLite connection and walking the same family for each session.
func webCodexInspectFamilies(account routerAccount, threads []string, open map[string]bool) map[string]webCodexFamilyResult {
	results := make(map[string]webCodexFamilyResult, len(threads))
	unique := make([]string, 0, len(threads))
	seen := map[string]bool{}
	for _, thread := range threads {
		if !webThreadID.MatchString(thread) || seen[thread] {
			continue
		}
		seen[thread] = true
		unique = append(unique, thread)
		results[thread] = webCodexFamilyResult{files: map[string]deletionFile{}}
	}
	if len(unique) == 0 {
		return results
	}
	db, err := webCodexDB(account)
	if err != nil {
		for _, thread := range unique {
			results[thread] = webCodexFamilyResult{err: errDeleteChanged}
		}
		return results
	}
	defer db.Close()
	home, err := filepath.EvalSymlinks(account.Home)
	if err != nil {
		for _, thread := range unique {
			results[thread] = webCodexFamilyResult{err: errDeleteChanged}
		}
		return results
	}
	for start := 0; start < len(unique); start += webCodexFamilyBatchSize {
		end := min(start+webCodexFamilyBatchSize, len(unique))
		batch := unique[start:end]
		rootSelect := make([]string, len(batch))
		args := make([]any, len(batch))
		for i, thread := range batch {
			rootSelect[i], args[i] = "SELECT ?", thread
		}
		query := `WITH RECURSIVE roots(root_id) AS (` + strings.Join(rootSelect, " UNION ALL ") + `),
 family(root_id,id) AS (
  SELECT root_id,root_id FROM roots
  UNION
  SELECT family.root_id,thread_spawn_edges.child_thread_id
  FROM thread_spawn_edges JOIN family ON thread_spawn_edges.parent_thread_id=family.id
 )
 SELECT family.root_id,threads.id,threads.rollout_path,threads.updated_at,threads.archived
 FROM family LEFT JOIN threads ON threads.id=family.id LIMIT 524289`
		rows, err := db.Query(query, args...)
		if err != nil {
			for _, thread := range batch {
				results[thread] = webCodexFamilyResult{err: errors.New("无法核对 Codex 子会话，请检查本机 CLI 版本和会话索引")}
			}
			continue
		}
		for rows.Next() {
			var root string
			var thread, path sql.NullString
			var updated, archived sql.NullInt64
			if rows.Scan(&root, &thread, &path, &updated, &archived) != nil {
				for _, id := range batch {
					results[id] = webCodexFamilyResult{err: errDeleteChanged}
				}
				continue
			}
			result, ok := results[root]
			if !ok || result.err != nil {
				continue
			}
			if !thread.Valid || !webThreadID.MatchString(thread.String) || result.files == nil || len(result.files) >= 4096 || root == thread.String && archived.Valid && archived.Int64 != 0 {
				result.err = errDeleteChanged
				results[root] = result
				continue
			}
			rollout := path.String
			clean := filepath.Clean(rollout)
			if !path.Valid || !filepath.IsAbs(rollout) || clean != rollout || !strings.HasSuffix(rollout, ".jsonl") {
				result.err = errDeleteChanged
				results[root] = result
				continue
			}
			relative, err := filepath.Rel(account.Home, rollout)
			if err != nil || !filepath.IsLocal(relative) {
				result.err = errDeleteChanged
				results[root] = result
				continue
			}
			rootName, _, ok := strings.Cut(relative, string(os.PathSeparator))
			if !ok || rootName != "sessions" && rootName != "archived_sessions" {
				result.err = errDeleteChanged
				results[root] = result
				continue
			}
			canonical := filepath.Join(home, relative)
			for parent := canonical; parent != home; parent = filepath.Dir(parent) {
				info, e := os.Lstat(parent)
				if errors.Is(e, os.ErrNotExist) {
					continue
				}
				if e != nil || info.Mode()&os.ModeSymlink != 0 {
					result.err = errDeleteChanged
					break
				}
			}
			if result.err != nil {
				results[root] = result
				continue
			}
			info, e := os.Lstat(canonical)
			if e != nil && !errors.Is(e, os.ErrNotExist) || info != nil && !info.Mode().IsRegular() {
				result.err = errDeleteChanged
				results[root] = result
				continue
			}
			result.files[thread.String] = deletionFile{path: canonical, updated: updated.Int64, archived: archived.Valid && archived.Int64 != 0, file: info}
			results[root] = result
		}
		queryErr := rows.Err()
		_ = rows.Close()
		if queryErr != nil {
			for _, thread := range batch {
				results[thread] = webCodexFamilyResult{err: errDeleteChanged}
			}
		}
		for _, root := range batch {
			result := results[root]
			if result.err == nil && result.files[root].path == "" {
				result.err = errDeleteChanged
			}
			if result.err == nil {
				for thread, file := range result.files {
					if open[file.path] || open[filepath.Clean(file.path)] || webCodexManaged(webCodexOpaqueID(account.Home, thread)) {
						result.err = errDeleteBusy
						break
					}
				}
			}
			results[root] = result
		}
	}
	return results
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
