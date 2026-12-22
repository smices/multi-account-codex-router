package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
)

var webSpecialDiff = regexp.MustCompile(`(?m)^:(?:160000 |[0-7]{6} 160000 )`)
var webCodexExit = regexp.MustCompile("^Codex 进程退出 ([0-9]{1,3})，请检查授权、沙箱和模型可用性$")

func webRecovery(title, detail, next, action, label string) M {
	return M{"title": title, "detail": detail, "next": next, "action": action, "label": label}
}

// Compute advice from current checks. A nonempty workspace left by Codex
// can be valid when its fingerprint still matches the previous stop.
func webLocalRecovery(state webLocalPlanState, result M, moved, dirty, exists, verifyMissing bool) {
	actions := result["actions"].([]string)
	phase := str(state.task["phase"])
	failure := webTaskFailure(state.task)
	set := func(title, next, action, label string) {
		detail := str(result["reason"])
		if str(result["changes"]) != "" {
			detail += " " + str(result["changes"])
		}
		recovery := webRecovery(title, detail, next, action, label)
		if failure.summary != "" {
			recovery["cause"] = failure.summary
		}
		if changes := str(result["changes"]); changes != "" {
			recovery["changes"] = changes
		}
		result["recovery"] = recovery
	}
	if moved {
		if dirty && phase != "queued" && phase != "ready" && phase != "created" && state.head["branch"] == state.task["branch"] && str(result["changes"]) != "" {
			result["actions"] = append(actions, "carry")
			set("项目有新提交，旧工作区还有改动", "预览并检查冲突。确认后，改动会复制到最新提交上的新任务。新任务先暂停，原任务和工作区保留。", "carry", "保留改动创建新任务")
		} else {
			set("当前分支或提交与任务基准不一致", "核对当前项目和分支，再复制需求。新草稿不含旧工作区的文件，旧任务和改动都会保留。", "recreate", "按当前提交复制需求")
		}
		return
	}
	if verifyMissing {
		set("项目缺少验收入口", "在项目里提交可执行的 scripts/verify 后刷新，再把需求复制到新提交。现在可以查看已有改动。", "inspect", "查看工作区")
		return
	}
	if exists && (phase == "paused" || phase == "blocked" || phase == "failed" || activePhase(phase)) {
		path, e := flowCheckTree(state.root, state.file, state.key)
		var current []byte
		var err error
		if e == nil {
			current, err = flowGit(path, "rev-parse", "HEAD")
		}
		if e != nil || err != nil || strings.TrimSpace(string(current)) != state.task["base"] {
			set("任务工作区或提交无法核对", "先找回原任务的独立工作区并核对分支和提交。为避免覆盖已有文件，已暂停继续执行。", "inspect", "核对工作区")
			result["actions"] = []string{"inspect", "cancel"}
			return
		}
		if dirty || str(state.task["snapshot"]) != "" {
			fingerprint, e := flowFingerprint(path)
			if e != nil || fingerprint != state.task["snapshot"] {
				result["actions"] = []string{"inspect", "checkpoint", "cancel"}
				set("任务暂停后工作区发生了变化", "先查看变更范围，确认后将当前文件作为新的检查点。此操作不会提交文件，会清除旧审查结论。随后可继续执行。", "checkpoint", "核对并接管改动")
				return
			}
			result["reason"] = strings.ReplaceAll(str(result["reason"]), "任务工作区有未核对的变更。", "工作区改动与上次停止时一致。")
		}
	}
	if phase != "blocked" && phase != "failed" && !activePhase(phase) {
		return
	}
	if _, _, err := webLocalAccounts(state.task, 0, 0); err != nil {
		set("执行账号暂不可用", "先在账号页确认开发和审核账号可用，在本机登录或恢复账号后刷新，再继续执行。", "accounts", "查看账号")
		return
	}
	if !exists {
		if status, err := flowGit(state.root, "status", "--porcelain"); err != nil || len(status) > 0 {
			set("项目中还有未提交改动", "请先保存并处理当前项目改动，再刷新。创建任务工作区需要干净的项目目录。", "refresh", "重新检查")
			return
		}
	}
	if failure.summary != "" {
		set(failure.summary, failure.next, failure.action, failure.label)
		return
	}
	set("上次执行未完成", "先查看改动，再从当前检查点继续。继续执行会调用模型并重新验收。", "retry", "从检查点继续")
}

type webRecoverySnapshot struct {
	fingerprint, summary string
	patch                []byte
}

func webRecoveryChanges(s webLocalPlanState, carry bool) (webRecoverySnapshot, error) {
	var out webRecoverySnapshot
	path, e := flowCheckTree(s.root, s.file, s.key)
	if e != nil {
		return out, errors.New("任务工作区不可用，请核对原任务分支")
	}
	head, e := flowGit(path, "rev-parse", "HEAD")
	if e != nil || strings.TrimSpace(string(head)) != s.task["base"] {
		return out, errors.New("任务分支已有其他提交，请先人工核对")
	}
	status, e := flowGit(path, "status", "--porcelain", "--untracked-files=all")
	if e != nil {
		return out, errors.New("无法读取任务变更")
	}
	fingerprint, e := flowFingerprint(path)
	if e != nil {
		return out, errors.New("无法核对文件内容")
	}
	out.fingerprint = fingerprint
	out.summary = webRecoverySummary(status)
	unresolved, e := flowGit(path, "ls-files", "-u")
	if e != nil || len(unresolved) > 0 {
		return out, errors.New("仍有未解决的合并冲突，请在任务工作区处理后再核对")
	}
	check, e := flowGit(path, "status", "--porcelain", "--", "scripts/verify")
	if e != nil || len(check) > 0 {
		return out, errors.New("验收脚本有未核对的改动，请先人工审查并恢复受信任的版本")
	}
	if !carry {
		return out, nil
	}
	if s.task["branch"] != s.head["branch"] || s.task["base"] == s.head["base"] {
		return out, errors.New("只能把旧提交的改动带到同一分支的新提交")
	}
	if changes, e := flowGit(s.root, "status", "--porcelain"); e != nil || len(changes) > 0 {
		return out, errors.New("项目目录有未提交变更，请先保存并处理，再预览复制。原任务不变")
	}
	raw, e := flowGit(path, "diff", "--raw", "--no-renames", "HEAD", "--")
	if e != nil || webSpecialDiff.Match(raw) {
		return out, errors.New("无法核对文件类型或包含子模块，请手动处理")
	}
	buf := &webOutputLimit{max: 8 << 20}
	diff := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"diff", "--no-ext-diff", "--no-textconv", "--binary", "--no-renames"}, args...)...)
		cmd.Dir = path
		cmd.Stdout = buf
		err := cmd.Run()
		if buf.full {
			return errors.New("超过改动大小限制")
		}
		return err
	}
	if diff("HEAD", "--") != nil {
		return out, errors.New("变更超过 8 MiB 或无法读取，请手动处理")
	}
	extra, e := flowGit(path, "ls-files", "--others", "--exclude-standard", "-z")
	if e != nil {
		return out, errors.New("无法核对新增文件")
	}
	for _, raw := range bytes.Split(extra, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		name := string(raw)
		st, err := os.Lstat(filepath.Join(path, name))
		if !filepath.IsLocal(name) || err != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
			return out, errors.New("新增文件类型或大小不适合自动复制，请手动处理")
		}
		var exit *exec.ExitError
		if err = diff("--no-index", "--", "/dev/null", name); !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return out, errors.New("新增文件无法完整复制，请手动处理")
		}
	}
	out.patch = buf.data.Bytes()
	if len(out.patch) == 0 {
		return out, errors.New("没有可复制的变更，请改用仅复制需求")
	}
	if !webApplyRecovery(s.root, out.patch, true) {
		return out, errors.New("改动与新提交存在冲突，未创建新任务。可先人工合并，或选择仅复制需求。原任务及文件都保留")
	}
	if after, err := flowFingerprint(path); err != nil || after != fingerprint {
		return out, errors.New("读取期间文件已变化，请重新预览")
	}
	return out, nil
}

func webApplyRecovery(path string, patch []byte, check bool) bool {
	args := []string{"apply", "--whitespace=nowarn"}
	if check {
		args = append(args, "--check")
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = path
	cmd.Stdin = bytes.NewReader(patch)
	return cmd.Run() == nil
}

func webRecoveryPlan(s webLocalPlanState, carry bool) (string, func() (string, error), error) {
	phase := str(s.task["phase"])
	if s.key == "" || held(webFlowLock(s.file, s.key)) || phase == "queued" || phase == "ready" || phase == "created" {
		return "", nil, errors.New("请先暂停任务，确认工作区空闲后再操作")
	}
	label, accept := str(s.task["label"]), str(s.task["accept"])
	if !flowLabelValid(label) || accept != "" && !flowLabelValid(accept) {
		return "", nil, errors.New("原任务需求不可用")
	}
	if !carry && (s.task["branch"] != s.head["branch"] || s.task["base"] != s.head["base"]) {
		return "", nil, errors.New("基准已变化，请按最新提交创建任务")
	}
	checked, e := webRecoveryChanges(s, carry)
	if e != nil {
		return "", nil, e
	}
	summary := "以当前文件为检查点，作废原审查结果并暂停任务。不会提交代码或调用模型。"
	if carry {
		summary = fmt.Sprintf("从 %s 复制到 %s 的新任务工作区。包含未跟踪文件，暂存状态不保留。原任务不变，不提交代码或调用模型。", shortString(str(s.task["base"]), 12), shortString(str(s.head["base"]), 12))
	}
	return summary + "\n" + checked.summary, func() (string, error) {
		unlock, e := flowExclusive(s.file, s.key)
		if e != nil {
			return "", errors.New("任务已被占用，请刷新")
		}
		defer unlock()
		if _, e = webLocalRevalidate(s, true, true); e != nil {
			return "", webSafeLocalError(e)
		}
		next, e := webRecoveryChanges(s, carry)
		if e != nil || !reflect.DeepEqual(next, checked) {
			return "", errors.New("工作区发生变化，请重新预览")
		}
		key, snapshot := s.key, next.fingerprint
		msg := "已接管当前改动，任务已暂停。可选择继续执行或后台排队。"
		partial := ""
		if carry {
			key, e = webLocalWriteNew(s, label, accept, false, 0, 0)
			if e != nil {
				return "", e
			}
			partial = "原任务保持不变。已创建草稿 #" + key + "，请核对其工作区。"
			release, err := flowExclusive(s.file, key)
			if err != nil {
				return partial, errors.New("新任务已被占用，未复制文件")
			}
			defer release()
			path, err := flowCreateTree(s.root, s.file, key)
			if err != nil {
				return partial, errors.New("无法创建新工作区，未复制文件")
			}
			if status, err := flowGit(path, "status", "--porcelain"); err != nil || len(status) > 0 || !webApplyRecovery(path, next.patch, false) {
				return partial, errors.New("未能在干净工作区应用改动，未启动任务")
			}
			snapshot, err = flowFingerprint(path)
			if err != nil {
				return partial, errors.New("复制后未能核对文件，未启动任务")
			}
			msg = "已保留改动创建新任务 #" + key + "，原任务不变。新任务已暂停，可查看后继续执行。"
		}
		if e = flowUpdateTaskClearing(s.file, key, M{"phase": "paused", "snapshot": snapshot, "review": nil, "reason": "已核对工作区"}, "failure"); e != nil {
			return partial, webSafeLocalError(e)
		}
		return msg, nil
	}, nil
}

func webRecoverySummary(status []byte) string {
	var summary string
	summary = webChangeSummary(status)
	if len(status) == 0 {
		summary = "工作区干净"
	}
	if len(status) > 0 {
		lines := strings.Split(strings.TrimSuffix(string(status), "\n"), "\n")
		for _, line := range lines[:min(20, len(lines))] {
			summary += "\n" + shortString(cleanUI(line), 140)
		}
		if len(lines) > 20 {
			summary += fmt.Sprintf("\n还有 %d 项", len(lines)-20)
		}
	}
	return summary
}

// Keep only bounded Git output. A diff --no-index command normally returns
// status 1, so track write overflow independently from its exit status.
type webOutputLimit struct {
	data bytes.Buffer
	max  int
	full bool
}

func (w *webOutputLimit) Write(p []byte) (int, error) {
	if len(p) > w.max-w.data.Len() {
		w.full = true
		return 0, errors.New("Git 输出超过大小限制")
	}
	return w.data.Write(p)
}
