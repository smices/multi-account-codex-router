package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Only processes started here can be interrupted. A preview holds the specific
// execution, so a delayed stop cannot affect a new turn in the same session.
type webCodexRun struct {
	cancel   context.CancelFunc
	terminal string
}

var webCodexRuns = struct {
	sync.Mutex
	deleting map[string]bool
	queueing map[string]bool
	byID     map[string]*webCodexRun
}{byID: make(map[string]*webCodexRun), deleting: map[string]bool{}, queueing: map[string]bool{}}

func webCodexRunning(id string) *webCodexRun {
	webCodexRuns.Lock()
	defer webCodexRuns.Unlock()
	return webCodexRuns.byID[id]
}
func webCodexManaged(id string) bool { return webCodexRunning(id) != nil }

var webThreadID = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

type webTurnOptions struct {
	settings webModelChoice
	started  func(string)
}

func webCodexPlan(action, target, message string, options ...webTurnOptions) (string, func() (string, error), error) {
	if action == "codex-stop" {
		run := webCodexRunning(target)
		if run == nil || run.terminal != "" {
			return "", nil, errors.New("请在对应的 Web 控制台中断本轮或结束终端")
		}
		return "停止工作台恢复的当前轮次。已写入的文件和会话记录会保留。", func() (string, error) {
			webCodexRuns.Lock()
			defer webCodexRuns.Unlock()
			if webCodexRuns.byID[target] != run {
				return "", errors.New("原执行已结束，请刷新会话")
			}
			run.cancel()
			return "已请求停止当前轮次。", nil
		}, nil
	}
	if action != "codex-resume" && action != "codex-queue" && action != "codex-new" || !validGoal(message) {
		return "", nil, errors.New("请输入不超过 500 字的有效指令")
	}
	session, err := webCodexFind(target)
	if err != nil {
		return "", nil, err
	}
	return planSessionTurn(session, action, message, webCodexFind, options...)
}

func planSessionTurn(s webCodexSession, action, message string, find func(string) (webCodexSession, error), options ...webTurnOptions) (string, func() (string, error), error) {
	queue := action == "codex-queue"
	newThread := action == "codex-new"
	var opt webTurnOptions
	if len(options) > 0 {
		opt = options[0]
	}
	if queue && opt.settings != (webModelChoice{}) {
		return "", nil, errors.New("追加指令沿用原终端的模型、推理等级和速度")
	}
	if _, err := webModelArgs(s.home, opt.settings); err != nil {
		return "", nil, err
	}
	if !webThreadID.MatchString(s.thread) || s.id == "" || s.account <= 0 || !filepath.IsAbs(s.home) || !filepath.IsAbs(s.dir) || !newThread && webCodexManaged(s.id) || (queue && s.phase != "open" && s.phase != "unknown") || (!queue && !newThread && s.phase != "idle") {
		return "", nil, errors.New("会话状态不允许该操作，请刷新后选择")
	}
	identity, err := os.Stat(s.dir)
	if err != nil || !identity.IsDir() {
		return "", nil, errors.New("会话原目录不可用")
	}
	if _, err := flowChooseAccount(s.account); err != nil {
		return "", nil, errors.New("原账号已暂停或未登录")
	}
	summary := fmt.Sprintf("账号 #%d · %s · ", s.account, cleanUI(filepath.Base(s.dir)))
	summary += webModelSummary(opt.settings)
	if newThread {
		summary += "在同一目录新建只读会话，不传入旧对话。将指令和必要的项目上下文发给所选模型服务。"
	} else if queue {
		summary += "把指令加入原会话队列，不启动第二个进程。指令可能短暂出现在本机进程参数中。由原会话决定何时执行。"
	} else {
		summary += "在会话原目录继续一轮，沿用原账号及上下文，允许修改工作区。此操作会向该账号配置的模型服务发送上下文。请勿同时在其他终端恢复。"
	}
	return summary, func() (string, error) {
		fresh, e := find(s.id)
		st, statErr := os.Stat(s.dir)
		if e != nil || fresh.id != s.id || fresh.thread != s.thread || fresh.account != s.account || fresh.home != s.home || fresh.dir != s.dir || !newThread && fresh.phase != s.phase || statErr != nil || !os.SameFile(identity, st) {
			return "", errors.New("会话、目录或占用状态已变化，请重新预览")
		}
		if _, e = flowChooseAccount(s.account); e != nil {
			return "", errors.New("原账号已暂停或未登录")
		}
		exe, e := requireCodex()
		if e != nil {
			return "", e
		}
		flags, err := webModelArgs(s.home, opt.settings)
		if err != nil {
			return "", err
		}
		args := []string{"-c", `cli_auth_credentials_store="file"`}
		timeout := 2 * time.Hour
		if queue {
			args = append(args, "queue", "--thread", s.thread, "--message="+message)
			timeout = 20 * time.Second
		} else {
			args = append(args, "-a", "never", "exec", "--json", "--sandbox")
			if newThread {
				args = append(args, "read-only")
			} else {
				args = append(args, "workspace-write", "resume")
			}
			args = append(args, flags...)
			if !newThread {
				args = append(args, s.thread)
			}
			args = append(args, "-")
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		run := &webCodexRun{cancel: cancel}
		runID := s.id
		if newThread {
			runID = "new:" + s.id
		}
		webCodexRuns.Lock()
		if webCodexRuns.byID[runID] != nil || webCodexRuns.deleting[s.id] || webCodexRuns.queueing[s.id] {
			webCodexRuns.Unlock()
			return "", errors.New("本会话已由工作台接管")
		}
		if queue {
			webCodexRuns.queueing[s.id] = true
		} else {
			webCodexRuns.byID[runID] = run
		}
		webCodexRuns.Unlock()
		defer func() {
			webCodexRuns.Lock()
			if queue {
				delete(webCodexRuns.queueing, s.id)
			} else if webCodexRuns.byID[runID] == run {
				delete(webCodexRuns.byID, runID)
			}
			webCodexRuns.Unlock()
		}()
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir = s.dir
		if newThread {
			cmd.Stdout = &webThreadStartWriter{notify: func(thread string) {
				id := webCodexOpaqueID(s.home, thread)
				webCodexRuns.Lock()
				if webCodexRuns.byID[id] != nil || webCodexRuns.deleting[id] || webCodexRuns.queueing[id] || id == s.id {
					webCodexRuns.Unlock()
					cancel()
					return
				}
				delete(webCodexRuns.byID, runID)
				runID = id
				webCodexRuns.byID[id] = run
				webCodexRuns.Unlock()
				if opt.started != nil {
					opt.started(id)
				}
			}}
		}
		cmd.Env = setEnv(cmd.Environ(), "CODEX_HOME", s.home)
		if !queue {
			cmd.Stdin = strings.NewReader(message + "\n")
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
		cmd.WaitDelay = 5 * time.Second
		if e = cmd.Run(); e != nil {
			if ctx.Err() == context.Canceled {
				return "已停止本轮执行，请核对工作区。", nil
			}
			if ctx.Err() != nil {
				return "", errors.New("Codex 响应超时，请核对原会话后再操作")
			}
			return "", errors.New("Codex 操作失败，请检查原会话、登录和 CLI 版本")
		}
		if queue {
			return "指令已入队，尚未确认原会话执行。", nil
		}
		if newThread {
			return "新会话已结束，请在控制台查看答复。", nil
		}
		return "本轮执行已结束，请在控制台查看答复和命令结果。", nil
	}, nil
}

// Bind a newly started CLI process to its actual opaque session ID without
// keeping the response stream or mutating its parent session.
type webThreadStartWriter struct {
	pending []byte
	skip    bool
	notify  func(string)
}

func (w *webThreadStartWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && w.notify != nil {
		line, rest, ok := bytes.Cut(p, []byte{'\n'})
		if len(w.pending)+len(line) > 4096 {
			w.skip = true
		}
		if !w.skip {
			w.pending = append(w.pending, line...)
		}
		if !ok {
			break
		}
		var event struct {
			Type   string `json:"type"`
			Thread string `json:"thread_id"`
		}
		if !w.skip && json.Unmarshal(w.pending, &event) == nil && event.Type == "thread.started" && webThreadID.MatchString(event.Thread) {
			w.notify(event.Thread)
			w.notify = nil
		}
		w.pending = nil
		w.skip = false
		p = rest
	}
	return n, nil
}

// A fixed, read-only action for a common query. No shell, model or git fetch.
func webCodexLastCommit(target string) (M, error) {
	s, e := webCodexFind(target)
	if e != nil || s.dir == "" {
		return nil, errors.New("会话原目录不可用")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-pager", "-c", "log.showSignature=false", "-c", "color.ui=false", "log", "-1", "--no-ext-diff", "--no-textconv", "--no-decorate", "--format=%h  %ci%n%s", "--stat=90,60,15", "HEAD", "--")
	cmd.Dir = s.dir
	cmd.Env = []string{"HOME=" + homeDir(), "PATH=" + os.Getenv("PATH"), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "LANG=en_US.UTF-8"}
	out := &webOutputLimit{max: 32768}
	cmd.Stdout = out
	if cmd.Run() != nil || out.data.Len() == 0 {
		return nil, errors.New("无法读取本地提交，请确认会话目录是已有提交的 Git 仓库")
	}
	return M{"text": webCodexConsoleSanitize(out.data.String())}, nil
}
