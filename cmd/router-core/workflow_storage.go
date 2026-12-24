package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var workflowFile = regexp.MustCompile(`^(source|outbox|result|step-(0[1-9]|1[0-2])(-input)?)\.bundle$`)

func workflowDataFile(name string) bool {
	return workflowFile.MatchString(name) || name == consoleFile || name == consoleFile+"-journal" || name == consoleFile+"-wal" || name == consoleFile+"-shm"
}
func (s workflowStore) usage(id string) int64 {
	if !fleetID.MatchString(id) {
		return 0
	}
	var bytes int64
	entries, _ := os.ReadDir(s.folder(id))
	for _, entry := range entries {
		if !workflowDataFile(entry.Name()) {
			continue
		}
		if st, e := entry.Info(); e == nil && st.Mode().IsRegular() {
			bytes += st.Size()
		}
	}
	return bytes
}

func (s workflowStore) matchesTombstone(id, identity string) bool {
	if !fleetID.MatchString(id) {
		return false
	}
	b, e := readOwnedFile(filepath.Join(s.folder(id), ".deleted"), 64, true)
	return e == nil && string(b) == identity
}

// Delete only Router-owned bundle and encrypted console names; never traverse a workspace or follow
// links. Keep a digest tombstone so retries can't resurrect a deleted request.
func (s workflowStore) deleteWorkflow(w *workflow) error {
	dir := s.folder(w.ID)
	if !fleetID.MatchString(w.ID) || owned(dir, os.ModeDir) != nil {
		return errors.New("工作流目录异常，拒绝清理")
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	var names []string
	for _, entry := range files {
		name := entry.Name()
		if !workflowDataFile(name) && name != "control.json" && name != "controller.beat" {
			continue
		}
		path := filepath.Join(dir, name)
		if owned(path, 0) != nil {
			return errors.New("工作流文件权限或类型异常，拒绝清理")
		}
		names = append(names, path)
	}
	// Keep every bundle in place until the record is gone. The tombstone
	// also makes a dropped remote acknowledgement safe to retry.
	marker := filepath.Join(dir, ".deleted")
	if existsEntry(marker) && !s.matchesTombstone(w.ID, w.identity()) {
		return errors.New("工作流删除标记异常")
	}
	if e = atomicWrite(marker, []byte(w.identity()), 0600); e != nil {
		return e
	}
	if e = s.deleteState(w.ID); e != nil {
		_ = os.Remove(marker)
		return e
	}
	for _, path := range names {
		if e = os.Remove(path); e != nil && !os.IsNotExist(e) {
			return errors.New("记录已移除，部分工作流文件未清理，请检查专属目录的权限")
		}
	}
	return nil
}

func (s workflowStore) deleteState(id string) error {
	name := filepath.Join(s.folder(id), "state.json")
	if s.pair != nil {
		if owned(name, 0) != nil {
			return errors.New("远端状态文件异常，拒绝清理")
		}
		return os.Remove(name)
	}
	key, e := recordName(name)
	if e != nil {
		return e
	}
	db, e := checkedDB()
	if e != nil {
		return e
	}
	defer db.Close()
	result, e := db.Exec("DELETE FROM records WHERE name=?", key)
	if e != nil {
		return e
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		return errors.New("工作流清理没有得到确认")
	}
	return nil
}

func (s workflowStore) wasDeleted(id, identity string) bool {
	return s.matchesTombstone(id, identity) && (s.pair == nil || !existsEntry(filepath.Join(s.folder(id), "state.json"))) && s.usage(id) == 0
}

// Inventory is on demand. State polling must not walk project worktrees.
func storageReport() error {
	if !isUnlocked() {
		return errLocked
	}
	s := workflowStore{}
	all, e := s.list()
	if e != nil {
		return e
	}
	var bytes, trees int64
	fmt.Println("工作流 · 编号 / 状态 / 本机 Git 包")
	for _, w := range all {
		n := s.usage(w.ID)
		bytes += n
		fmt.Printf("%s  %s  %d B\n", w.ID, w.Phase, n)
	}
	tasks, e := localRecords()
	if e != nil {
		return e
	}
	count := 0
	for _, j := range tasks {
		path, _, e := flowTreeInfo(j.file, j.key)
		if e != nil || !existsEntry(path) {
			continue
		}
		count++
		var n int64
		err := filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			st, e := d.Info()
			if e == nil {
				n += st.Size()
			}
			return e
		})
		trees += n
		note := ""
		if err != nil {
			note = "（部分文件不可读）"
		}
		fmt.Printf("%s · 任务 %s  %d B%s\n", cleanUI(filepath.Base(j.root)), j.key, n, note)
	}
	fmt.Printf("本机工作流 %d 个 · Git 包 %d B · 任务工作区 %d 个 · %d B\n", len(all), bytes, count, trees)
	fmt.Println("按项目预览 workflow delete ID、workflow prune DAYS 或 tasks cleanup ID。远端副本和已接收分支另计。")
	return nil
}

func workflowPrune(a []string) error {
	if len(a) != 2 && len(a) != 4 || len(a) == 4 && a[2] != "--confirm" {
		return errors.New("用法：workflow prune DAYS [--confirm 摘要]")
	}
	days, e := strconv.Atoi(a[1])
	if e != nil || days < 1 || days > 36500 {
		return errors.New("保留天数需要在 1 到 36500 之间")
	}
	root, e := repoTop()
	if e != nil {
		return e
	}
	s := workflowStore{}
	all, e := s.list()
	if e != nil {
		return e
	}
	var targets []*workflow
	var keys []string
	var size int64
	cutoff := time.Now().AddDate(0, 0, -days).Unix()
	for _, w := range all {
		if w.Root != root || w.Spec.Executor == "fleet" || w.Updated <= 0 || w.Updated >= cutoff || (w.Phase != "cancelled" && w.Phase != "passed") {
			continue
		}
		targets = append(targets, w)
		keys = append(keys, workflowControlDigest(w))
		size += s.usage(w.ID)
		fmt.Printf("%s  %s\n", w.ID, w.Phase)
	}
	fmt.Printf("本项目超过 %d 天的已取消或已通过工作流 %d 个，专属 Git 包 %d B。保留常驻双机记录和已接收分支。\n", days, len(targets), size)
	if len(targets) == 0 {
		return nil
	}
	confirmation := digest(root + "\n" + a[1] + "\n" + strings.Join(keys, ","))
	if len(a) == 2 {
		fmt.Printf("永久删除请使用 workflow prune %d --confirm %s\n", days, confirmation)
		return nil
	}
	if a[3] != confirmation {
		return errors.New("清理清单已变化，请重新预览")
	}
	for i, w := range targets {
		if _, err := s.change(w.ID, "delete", w.identity(), keys[i]); err != nil {
			return fmt.Errorf("已清理 %d 个，后续停止。%w", i, err)
		}
	}
	fmt.Println("已清理预览中的工作流。")
	return nil
}
