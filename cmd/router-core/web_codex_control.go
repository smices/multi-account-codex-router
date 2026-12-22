package main

import (
	"context"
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
type webCodexRun struct{ cancel context.CancelFunc }

var webCodexRuns = struct {
	sync.Mutex
	byID map[string]*webCodexRun
}{byID: make(map[string]*webCodexRun)}

func webCodexRunning(id string) *webCodexRun {
	webCodexRuns.Lock()
	defer webCodexRuns.Unlock()
	return webCodexRuns.byID[id]
}
func webCodexManaged(id string) bool { return webCodexRunning(id) != nil }

var webThreadID = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

func webCodexPlan(action, target, message string) (string, func() (string, error), error) {
	if action == "codex-stop" {
		run := webCodexRunning(target)
		if run == nil {
			return "", nil, errors.New("只能停止本工作台恢复的执行")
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
	if action != "codex-resume" && action != "codex-queue" || !validGoal(message) {
		return "", nil, errors.New("请输入不超过 500 字的有效指令")
	}
	session, err := webCodexFind(target)
	if err != nil {
		return "", nil, err
	}
	return planSessionTurn(session, action, message, webCodexFind)
}

func planSessionTurn(s webCodexSession, action, message string, find func(string) (webCodexSession, error)) (string, func() (string, error), error) {
	queue := action == "codex-queue"
	if !webThreadID.MatchString(s.thread) || s.id == "" || s.account <= 0 || !filepath.IsAbs(s.home) || !filepath.IsAbs(s.dir) || webCodexManaged(s.id) || (queue && s.phase != "open" && s.phase != "unknown") || (!queue && s.phase != "idle") {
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
	if queue {
		summary += "把指令加入原会话队列，不启动第二个进程。指令可能短暂出现在本机进程参数中。由原会话决定何时执行。"
	} else {
		summary += "在会话原目录继续一轮，沿用原账号及上下文，允许修改工作区。此操作会向该账号配置的模型服务发送上下文。请勿同时在其他终端恢复。"
	}
	return summary, func() (string, error) {
		fresh, e := find(s.id)
		st, statErr := os.Stat(s.dir)
		if e != nil || fresh.id != s.id || fresh.thread != s.thread || fresh.account != s.account || fresh.home != s.home || fresh.dir != s.dir || fresh.phase != s.phase || statErr != nil || !os.SameFile(identity, st) {
			return "", errors.New("会话、目录或占用状态已变化，请重新预览")
		}
		if _, e = flowChooseAccount(s.account); e != nil {
			return "", errors.New("原账号已暂停或未登录")
		}
		exe, e := requireCodex()
		if e != nil {
			return "", e
		}
		args := []string{"-c", `cli_auth_credentials_store="file"`}
		timeout := 2 * time.Hour
		if queue {
			args = append(args, "queue", "--thread", s.thread, "--message="+message)
			timeout = 20 * time.Second
		} else {
			args = append(args, "-a", "never", "exec", "--json", "--sandbox", "workspace-write", "resume", s.thread, "-")
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		webCodexRuns.Lock()
		if webCodexRuns.byID[s.id] != nil {
			webCodexRuns.Unlock()
			return "", errors.New("本会话已由工作台接管")
		}
		if !queue {
			webCodexRuns.byID[s.id] = &webCodexRun{cancel: cancel}
		}
		webCodexRuns.Unlock()
		if !queue {
			defer func() { webCodexRuns.Lock(); delete(webCodexRuns.byID, s.id); webCodexRuns.Unlock() }()
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir = s.dir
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
		return "本轮执行已结束，请核对活动与工作区变更。", nil
	}, nil
}
