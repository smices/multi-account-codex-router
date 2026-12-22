package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Tabs belong to the loopback workbench, not to a particular HTTP connection.
// Closing a tab in the browser need not interrupt an in-flight Codex turn.
// Only metadata is included in state. PTY output stays in a bounded memory ring.
const webTerminalLimit = 8

type webTerminal struct {
	id, project, source, model string
	account                    int
	started                    int64
	process                    *webPTY
}

func (t *webTerminal) exited() bool {
	select {
	case <-t.process.done:
		return true
	default:
		return false
	}
}
func (w *workbench) terminalList() []M {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := make([]M, 0, len(w.terminals))
	for _, t := range w.terminals {
		list = append(list, M{"id": t.id, "project": t.project, "account": t.account, "model": t.model, "source": t.source, "started": t.started, "exited": t.exited()})
	}
	return list
}

func (w *workbench) getTerminal(id string) *webTerminal {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range w.terminals {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (w *workbench) stopTerminals() {
	w.mu.Lock()
	w.stopping = true
	tabs := w.terminals
	w.terminals = nil
	w.mu.Unlock()
	for _, t := range tabs {
		t.process.terminate()
	}
}

var errTerminalMissing = errors.New("终端已关闭，请刷新终端列表")
var errTerminalIO = errors.New("终端无响应或已经退出，请重新连接并核对最后一次操作")

func (w *workbench) terminalEndPlan(token, id string, forget bool) (string, func() (string, error), error) {
	tab := w.getTerminal(id)
	if tab == nil {
		return "", nil, errTerminalMissing
	}
	if forget != tab.exited() {
		return "", nil, errors.New("终端状态已变化，请刷新后重试")
	}
	text := "结束 Codex 进程和本轮执行，保留本地会话及已写入的文件。仅想中断本轮请在终端使用 Ctrl+C。"
	if forget {
		text = "关闭已退出的终端并丢弃内存中的屏幕记录。Codex 保存的会话不受影响。"
	}
	return fmt.Sprintf("%s · 账号 #%d\n%s", tab.project, tab.account, text), func() (string, error) {
		if !w.authorized(token) || w.getTerminal(id) != tab {
			return "", errTerminalMissing
		}
		if !forget {
			tab.process.terminate()
			return "Codex 终端已结束。", nil
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		i := slices.Index(w.terminals, tab)
		if i < 0 {
			return "", errTerminalMissing
		}
		w.terminals = slices.Delete(w.terminals, i, i+1)
		return "已关闭终端标签。", nil
	}, nil
}

// Only a server-resolved Git root or an idle local Codex session can supply a
// working directory. The executable and its argument structure are never taken
// from the browser. Keep the native interactive approval and sandbox settings.
func (w *workbench) prepareTerminal(token, id string, r webRequest) (string, func() (string, error), error) {
	if r.Title != "" || r.Task != "" || r.Accept != "" || len(r.Goals) > 0 || len(r.Targets) > 0 || r.Mode != "" || r.Developer != "" || r.Reviewer != "" || r.Review != 0 || r.Phase != "" {
		return "", nil, errors.New("交互终端启动后，请在终端内输入指令")
	}
	if r.Action == "web-terminal-stop" || r.Action == "web-terminal-close" {
		if r.Project != "" || r.Dev != 0 || r.Gemini || r.Settings != (webModelChoice{}) {
			return "", nil, errTerminalMissing
		}
		return w.terminalEndPlan(token, r.Target, r.Action == "web-terminal-close")
	}
	resume := r.Action == "web-resume"
	var root string
	var session webCodexSession
	var err error
	if resume {
		if r.Project != "" || r.Dev != 0 || r.Gemini {
			return "", nil, errors.New("接管会话使用原项目和原账号")
		}
		session, err = webCodexFind(r.Target)
		if err != nil || session.phase != "idle" || session.dir == "" {
			return "", nil, errors.New("请在原终端退出 Codex 后刷新，只有明确空闲的会话可以在浏览器接管")
		}
		root = session.dir
		r.Dev = session.account
	} else {
		w.mu.Lock()
		root = w.projects[r.Project]
		w.mu.Unlock()
		if r.Target != "" || root == "" {
			return "", nil, errors.New("请先选择已登记的 Git 项目")
		}
		if top, e := gitAt(root, "rev-parse", "--show-toplevel"); e != nil || top != root {
			return "", nil, errors.New("请重新选择可用的 Git 项目")
		}
	}
	st, e := os.Stat(root)
	if e != nil || !st.IsDir() {
		return "", nil, errors.New("所选工作目录不可用")
	}
	account, e := flowChooseAccount(r.Dev)
	if e != nil {
		return "", nil, errors.New("请选择已登录且未暂停的账号")
	}
	home := accountHome(account)
	if resume && session.home != home {
		return "", nil, errors.New("原账号目录已变化，请重新选择会话")
	}
	exe, e := requireCodex()
	if e != nil {
		return "", nil, e
	}
	if _, e = webModelArgs(home, r.Settings); e != nil {
		return "", nil, e
	}
	project := cleanUI(filepath.Base(root))
	verb := "启动新会话"
	if resume {
		verb = "恢复会话 " + r.Target[:8]
	}
	summary := fmt.Sprintf("%s · 账号 #%d · %s。%s\n浏览器将直接连接本机 Codex CLI。键盘输入和审批会立即送达，屏幕可能显示敏感信息。沿用账号的沙箱和审批设置。", project, account, verb, webModelSummary(r.Settings))
	if r.Gemini {
		if !geminiReady() {
			return "", nil, errors.New("未找到本机 agy")
		}
		summary += "本次启用 Gemini 咨询，调用时会向 Google 发送咨询内容。"
	}
	return summary, func() (string, error) {
		if !w.authorized(token) {
			return "", errors.New("配对已失效，请重新连接")
		}
		current, statErr := os.Stat(root)
		if statErr != nil || !os.SameFile(st, current) {
			return "", errors.New("项目目录已变化，请重新预览")
		}
		if n, e := flowChooseAccount(account); e != nil || n != account {
			return "", errors.New("账号已不可用，请重新选择")
		}
		if path, e := requireCodex(); e != nil || path != exe {
			return "", errors.New("Codex CLI 已变化，请重新预览")
		}
		if resume {
			fresh, e := webCodexFind(r.Target)
			if e != nil || fresh != session {
				return "", errors.New("会话或占用状态已变化，请刷新后重新选择")
			}
		} else if top, e := gitAt(root, "rev-parse", "--show-toplevel"); e != nil || top != root {
			return "", errors.New("项目无法核对，请重新预览")
		}
		args := []string{"-c", `cli_auth_credentials_store="file"`}
		if r.Gemini {
			if !geminiReady() {
				return "", errors.New("Gemini 工具已经不可用")
			}
			args = append(args, geminiSessionArgs(selfPath())...)
		}
		flags, e := webModelArgs(home, r.Settings)
		if e != nil {
			return "", e
		}
		args = append(args, flags...)
		if resume {
			args = append(args, "resume", session.thread)
		}
		cmd := exec.Command(exe, args...)
		cmd.Dir = root
		env := slices.DeleteFunc(cmd.Environ(), func(s string) bool {
			name, _, _ := strings.Cut(s, "=")
			switch name {
			case "CODEX_THREAD_ID", "CODEX_SHELL", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "TMUX", "STY", "COLUMNS", "LINES":
				return true
			}
			return false
		})
		env = setEnv(env, "CODEX_HOME", home)
		env = setEnv(env, "TERM", "xterm-256color")
		cmd.Env = setEnv(env, "COLORTERM", "truecolor")
		tab := &webTerminal{id: id, source: r.Target, project: project, account: account, started: time.Now().Unix(), model: r.Settings.Model}
		if e = w.startTerminal(tab, cmd, token); e != nil {
			return "", e
		}
		return "已连接 Codex CLI。可以在 Web 控制台继续输入。", nil
	}, nil
}

func (w *workbench) startTerminal(t *webTerminal, cmd *exec.Cmd, token string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || token != w.token || !time.Now().Before(w.expires) {
		return errors.New("配对已失效，请重新连接")
	}
	expired := -1
	if len(w.terminals) >= webTerminalLimit {
		expired = slices.IndexFunc(w.terminals, func(t *webTerminal) bool { return t.exited() })
		if expired < 0 {
			return errors.New("最多同时打开 8 个终端，请先结束一个终端")
		}
	}
	if t.source != "" {
		webCodexRuns.Lock()
		defer webCodexRuns.Unlock()
		if webCodexRuns.deleting[t.source] || webCodexRuns.queueing[t.source] || webCodexRuns.byID[t.source] != nil {
			return errDeleteBusy
		}
	}
	p, e := startWebPTY(cmd, 100, 30)
	if e != nil {
		return errors.New("无法启动 Codex 交互终端，请检查本机 CLI 和终端权限")
	}
	t.process = p
	if expired >= 0 {
		w.terminals = slices.Delete(w.terminals, expired, expired+1)
	}
	w.terminals = append(w.terminals, t)
	if t.source != "" {
		run := &webCodexRun{terminal: t.id}
		webCodexRuns.byID[t.source] = run
		go func() {
			<-p.done
			webCodexRuns.Lock()
			if webCodexRuns.byID[t.source] == run {
				delete(webCodexRuns.byID, t.source)
			}
			webCodexRuns.Unlock()
		}()
	}
	return nil
}
