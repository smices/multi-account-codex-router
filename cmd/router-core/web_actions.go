package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// A paired client can specify business operations and opaque targets only.
// It cannot supply a working directory, program, environment or argument vector.
type webRequest struct {
	Monitor   monitorSpec    `json:"monitor"`
	Workflow  workflowSpec   `json:"workflow"`
	Step      int            `json:"step"`
	Gemini    bool           `json:"gemini"`
	Action    string         `json:"action"`
	Phase     string         `json:"phase"`
	Mode      string         `json:"mode"`
	Goals     []string       `json:"goals"`
	Project   string         `json:"project"`
	Task      string         `json:"task"`
	Title     string         `json:"title"`
	Accept    string         `json:"accept"`
	Dev       int            `json:"dev"`
	Review    int            `json:"review"`
	Developer string         `json:"developer"`
	Reviewer  string         `json:"reviewer"`
	Target    string         `json:"target"`
	Targets   []string       `json:"targets"`
	Settings  webModelChoice `json:"settings"`
	started   func(string)
}

type webPlan struct {
	id, session, action string
	until               time.Time
	run                 func() (string, error)
	discard             func()
}
type webReceipt struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Phase   string `json:"phase"`
	Message string `json:"message"`
	Session string `json:"session,omitempty"`
}

func (w *workbench) forgetPlan() {
	if w.plan != nil && w.plan.discard != nil {
		w.plan.discard()
	}
	w.plan = nil
}

func (w *workbench) rememberProject(root string) string {
	if root == "" {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.projects == nil {
		w.projects = map[string]string{}
	}
	id := digest(root)[:24]
	w.projects[id] = root
	return id
}

// Resolve the directory once on the host. Subsequent plans only accept the
// opaque project ID and revalidate the Git root at the time of use.
func (w *workbench) projectFromDirectory(path string) (M, error) {
	if len(path) > 4096 || strings.ContainsAny(path, "\x00\r\n") || !filepath.IsAbs(expandUser(path)) {
		return nil, errors.New("请输入本机的绝对路径，或以波浪号开头的主目录路径")
	}
	dir, err := filepath.EvalSymlinks(expandUser(path))
	if err != nil {
		return nil, errors.New("目录不存在或工作台没有访问权限")
	}
	root, err := gitAt(dir, "rev-parse", "--show-toplevel")
	if err != nil || root == "" || !filepath.IsAbs(root) || strings.ContainsAny(root, "\r\n") {
		if p, e := jointInventory(dir); e == nil && p.Aggregate && len(p.Repos) > 0 {
			return M{"id": w.rememberProject(dir), "name": cleanUI(filepath.Base(dir)), "aggregate": true}, nil
		}
		return nil, errors.New("请选择 Git 仓库或含有独立 Git 仓库的聚合目录")
	}
	return M{"id": w.rememberProject(root), "name": cleanUI(filepath.Base(root))}, nil
}

func (w *workbench) addControls(state M) {
	w.workflowState(state)
	if isUnlocked() {
		if rows, e := monitorViews(w); e == nil {
			state["monitors"] = rows
		} else {
			state["monitorError"] = true
		}
	}
	current, _ := repoTop()
	state["project"] = w.rememberProject(current)
	state["canGemini"] = geminiReady()
	state["canPick"] = runtime.GOOS == "darwin"
	for _, t := range state["tasks"].([]M) {
		t["projectId"] = w.rememberProject(str(t["localRoot"]))
		if _, key, ok := strings.Cut(str(t["id"]), "-"); ok && decimalID(key) && str(t["projectId"]) != "" {
			t["consoleTarget"] = str(t["projectId"]) + ":" + key
		}
		delete(t, "localRoot")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	projects := []M{}
	for id, root := range w.projects {
		projects = append(projects, M{"id": id, "name": cleanUI(filepath.Base(root)), "aggregate": !existsEntry(filepath.Join(root, ".git"))})
	}
	sort.Slice(projects, func(i, j int) bool { return str(projects[i]["id"]) < str(projects[j]["id"]) })
	state["projects"] = projects

}

func webOperation(r webRequest) (string, func() (string, error), error) {
	if r.Settings != (webModelChoice{}) && r.Action != "codex-resume" && r.Action != "codex-new" && r.Action != "terminal" {
		return "", nil, errors.New("仅新建或接管会话时可指定模型、推理等级和速度")
	}
	if len(r.Targets) > 0 && r.Action != "codex-delete" {
		return "", nil, errors.New("当前操作不接受会话列表")
	}
	switch r.Action {
	case "monitor-add", "monitor-pause", "monitor-resume", "monitor-delete", "monitor-check":
		return monitorPlan(strings.TrimPrefix(r.Action, "monitor-"), r.Target, r.Monitor)
	case "workflow-submit":
		return workflowSubmitPlan(r.Workflow)
	case "workflow-receive", "workflow-advance", "workflow-retry", "workflow-resend", "workflow-pause", "workflow-resume", "workflow-cancel", "workflow-delete", "workflow-upgrade":
		return workflowControlPlan(r.Action, r.Target, r.Step)
	case "delete", "purge", "cleanup":
		if r.Action == "purge" && r.Task == "" {
			return taskHistoryPlan(r.Action, "", r.Phase)
		}
		key, e := webLocalTaskID(r.Task)
		if e != nil {
			return "", nil, e
		}
		return taskHistoryPlan(r.Action, key, r.Phase)
	case "collaborate", "parallel-rehearse", "integrate":
		return webBatchPlan(r.Action, r.Mode, r.Goals, r.Developer, r.Reviewer, r.Target)
	case "codex-delete":
		if r.Target != "" || r.Task != "" || r.Title != "" || r.Project != "" {
			return "", nil, errors.New("删除会话仅接受选中的本机会话编号")
		}
		return webCodexDeletePlan(r.Targets)
	case "codex-queue", "codex-resume", "codex-stop", "codex-new":
		return webCodexPlan(r.Action, r.Target, r.Title, webTurnOptions{settings: r.Settings, started: r.started})
	case "terminal":
		return webTerminalPlan(r.Dev, r.Gemini, r.Settings)
	case "draft", "queue", "run", "pause", "retry", "cancel", "recreate", "carry", "checkpoint", "inspect", "done":
		return webLocalPlan(r.Action, r.Task, r.Title, r.Accept, r.Dev, r.Review)
	case "fleet", "fleet-manual", "rehearse", "receive":
		goal := r.Title
		if r.Accept != "" {
			goal += " · 验收：" + r.Accept
		}
		if r.Action == "fleet" || r.Action == "fleet-manual" {
			if !validGoal(r.Title) || !validGoal(goal) {
				return "", nil, errors.New("双机任务和验收条件合计不能超过 500 字，请精简后重试")
			}
		}
		return webFleetPlan(r.Action, goal, r.Developer, r.Reviewer, r.Target)
	case "hapi-send", "hapi-spawn":
		return webHAPIPlan(r.Action, r.Target, r.Title)
	}
	return "", nil, errors.New("不支持此操作")
}

// Project-specific CLI code uses relative paths. Run in its own process when
// the user selects another repo. Never change the HTTP server's working directory.
func (w *workbench) prepare(token string, r webRequest) (*webPlan, string, error) {
	switch r.Action {
	case "draft", "queue", "run", "pause", "cancel", "retry", "recreate", "carry", "checkpoint", "done":
		if !isUnlocked() {
			return nil, "", errors.New("请在本机终端启用并解锁任务库，工作台不会写入明文任务")
		}
	}
	p := &webPlan{id: randomHex(16), session: token, action: r.Action}
	if r.Action == "codex-new" {
		r.started = func(session string) {
			w.mu.Lock()
			defer w.mu.Unlock()
			for i := range w.receipts {
				if w.receipts[i].ID == p.id {
					w.receipts[i].Session = session
					break
				}
			}
		}
	}
	var summary string
	var e error
	if r.Action == "web-terminal" || r.Action == "web-resume" || r.Action == "web-terminal-stop" || r.Action == "web-terminal-close" {
		summary, p.run, e = w.prepareTerminal(token, p.id, r)
	} else if r.Action == "hapi-send" || r.Action == "hapi-spawn" || r.Action == "rehearse" || r.Action == "parallel-rehearse" || strings.HasPrefix(r.Action, "codex-") {
		summary, p.run, e = webOperation(r)
	} else {
		w.mu.Lock()
		root := w.projects[r.Project]
		w.mu.Unlock()
		if root == "" {
			return nil, "", errors.New("请先选择已登记的 Git 项目")
		}
		if r.Action == "monitor-pause" || r.Action == "monitor-delete" {
			summary, p.run, e = monitorManage(strings.TrimPrefix(r.Action, "monitor-"), r.Target, root)
			if e != nil {
				return nil, "", e
			}
			p.until = time.Now().Add(2 * time.Minute)
			return p, summary, nil
		}
		if top, err := gitAt(root, "rev-parse", "--show-toplevel"); (err != nil || top != root) && !(strings.HasPrefix(r.Action, "workflow-") && (r.Action != "workflow-submit" || r.Workflow.Joint) && !existsEntry(filepath.Join(root, ".git"))) {
			return nil, "", errors.New("项目目录已变化或不可访问，请重新选择")
		}
		start, _ := repoTop()
		if start == "" && strings.HasPrefix(r.Action, "workflow-") {
			start, _ = workflowRoot(true)
		}
		if r.Task != "" {
			prefix, key, ok := strings.Cut(r.Task, "-")
			want := digest(root)[:6]
			if root == start {
				want = "本项目"
			}
			if !ok || !decimalID(key) || prefix != want {
				return nil, "", errors.New("任务与项目不匹配")
			}
			r.Task = "本项目-" + key
		}
		if start == root {
			summary, p.run, e = webOperation(r)
		} else {
			summary, p.run, p.discard, e = webOtherProject(root, r)
		}
		summary = fmt.Sprintf("%s · %s\n%s", cleanUI(filepath.Base(root)), r.Project[:6], summary)
	}
	if e != nil {
		return nil, "", e
	}
	p.until = time.Now().Add(2 * time.Minute)
	return p, summary, nil
}

var unsafeWebError = regexp.MustCompile(`(/|\\|@|[A-Za-z0-9_-]{28,}|(?i:bearer |password|secret|token=))`)

func webActionError(err error) string {
	msg := cleanUI(err.Error())
	if strings.Contains(msg, "scripts/verify") {
		return "请在项目中提交可执行的 scripts/verify，再开始执行。可以先保存草稿。"
	}
	if unsafeWebError.MatchString(msg) || msg == "" || len(msg) > 480 {
		return "操作未完成，请核对项目、账号和节点状态。外部操作请先检查是否已送达。"
	}
	return msg
}
func (w *workbench) confirm(token, id string) (webReceipt, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.plan
	if p == nil || p.id != id || p.session != token || token != w.token || !time.Now().Before(p.until) {
		return webReceipt{}, errors.New("计划已失效或已提交，请查看操作结果后再决定是否重新预览")
	}
	w.plan = nil
	receipt := webReceipt{ID: id, Action: p.action, Phase: "running", Message: "正在执行"}
	w.receipts = append([]webReceipt{receipt}, w.receipts...)
	if len(w.receipts) > 20 {
		for i := len(w.receipts) - 1; i >= 20; i-- {
			if w.receipts[i].Phase != "running" {
				w.receipts = append(w.receipts[:i], w.receipts[i+1:]...)
			}
		}
	}
	go w.execute(p)
	return receipt, nil
}
func (w *workbench) execute(p *webPlan) {
	phase, msg := "done", "操作完成"
	defer func() {
		if recover() != nil {
			phase = "error"
			msg = "执行中断，请先检查任务及目标状态，再决定是否重新提交"
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		for i, r := range w.receipts {
			if r.ID == p.id {
				w.receipts[i].Phase = phase
				w.receipts[i].Message = msg
				break
			}
		}
	}()
	if p.discard != nil {
		defer p.discard()
	}
	result, e := p.run()
	if e != nil {
		phase = "error"
		msg = webActionError(e)
		if result != "" {
			msg = result + " " + msg
		}
	} else if result != "" {
		msg = result
	}
}

func webRead(r *http.Request, out http.ResponseWriter, dst any) error {
	d := json.NewDecoder(http.MaxBytesReader(out, r.Body, 32<<10))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("请求格式错误")
	}
	return nil
}

func (w *workbench) control(out http.ResponseWriter, r *http.Request, token string) {
	if r.Method != "POST" || r.Header.Get("Origin") != "http://"+w.host || r.Header.Get("Content-Type") != "application/json" {
		out.WriteHeader(403)
		return
	}
	var answer any
	var e error
	switch r.URL.Path {
	case "/api/v1/preview":
		var req webRequest
		if webRead(r, out, &req) != nil || len(req.Title) > 4096 || len(req.Accept) > 4096 {
			out.WriteHeader(400)
			return
		}
		p, summary, err := w.prepare(token, req)
		if err != nil {
			e = err
			break
		}
		w.mu.Lock()
		if token == w.token {
			w.forgetPlan()
			w.plan = p
			id := p.id
			time.AfterFunc(2*time.Minute, func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				if w.plan != nil && w.plan.id == id {
					w.forgetPlan()
				}
			})
		} else if p.discard != nil {
			p.discard()
		}
		w.mu.Unlock()
		answer = M{"id": p.id, "summary": summary}
	case "/api/v1/confirm":
		var in struct {
			ID string `json:"id"`
		}
		if webRead(r, out, &in) != nil {
			out.WriteHeader(400)
			return
		}
		if !w.authorized(token) {
			out.WriteHeader(401)
			return
		}
		answer, e = w.confirm(token, in.ID)
	case "/api/v1/workflow-refresh":
		var in struct {
			ID string `json:"id"`
		}
		if webRead(r, out, &in) != nil {
			out.WriteHeader(400)
			return
		}
		e = workflowRefresh(in.ID)
		answer = M{"ok": e == nil}
	case "/api/v1/codex-git":
		var req struct {
			Target string `json:"target"`
		}
		if webRead(r, out, &req) != nil {
			out.WriteHeader(400)
			return
		}
		answer, e = webCodexLastCommit(req.Target)
	case "/api/v1/codex-console":
		var req struct {
			Target string `json:"target"`
			Cursor string `json:"cursor"`
		}
		if webRead(r, out, &req) != nil {
			out.WriteHeader(400)
			return
		}
		answer, e = webCodexConsole(req.Target, req.Cursor)
	case "/api/v1/directories":
		var req struct {
			Target string `json:"target"`
		}
		if webRead(r, out, &req) != nil {
			out.WriteHeader(400)
			return
		}
		answer, e = webDirectories(req.Target)
	case "/api/v1/joint-accounts":
		var req struct {
			Developer string `json:"developer"`
			Reviewer  string `json:"reviewer"`
		}
		if webRead(r, out, &req) != nil || !isUnlocked() {
			out.WriteHeader(403)
			return
		}
		answer, e = jointAccountOptions(req.Developer, req.Reviewer)
	case "/api/v1/joint-discover":
		var req struct {
			Project string `json:"project"`
		}
		if webRead(r, out, &req) != nil {
			out.WriteHeader(400)
			return
		}
		w.mu.Lock()
		root := w.projects[req.Project]
		w.mu.Unlock()
		if root == "" || !isUnlocked() {
			out.WriteHeader(403)
			return
		}
		answer, e = jointInventory(root)
	case "/api/v1/project":
		var req struct {
			Path string `json:"path"`
		}
		if webRead(r, out, &req) != nil {
			out.WriteHeader(400)
			return
		}
		answer, e = w.projectFromDirectory(req.Path)
	case "/api/v1/fleet", "/api/v1/hapi", "/api/v1/pick", "/api/v1/codex", "/api/v1/codex-models":
		var codexQuery webCodexSessionQuery
		if r.URL.Path == "/api/v1/codex" {
			if webRead(r, out, &codexQuery) != nil {
				out.WriteHeader(400)
				return
			}
			codexQuery, e = webCodexParseSessionQuery(codexQuery)
			if e != nil {
				out.WriteHeader(400)
				return
			}
		} else if webRead(r, out, &struct{}{}) != nil {
			out.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/api/v1/codex-models":
			answer = webModelCatalog()
		case "/api/v1/codex":
			var overview M
			overview, e = webCodexOverviewWithQuery(codexQuery)
			if e == nil {
				overview["models"] = webModelCatalog()
			}
			answer = overview
		case "/api/v1/fleet":
			answer, e = webFleetOverview()
		case "/api/v1/hapi":
			answer, e = webHAPIOverview()
		case "/api/v1/pick":
			if runtime.GOOS != "darwin" {
				e = errors.New("请从项目目录启动工作台")
				break
			}
			ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
			defer cancel()
			b, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", "activate", "-e", `POSIX path of (choose folder with prompt "选择允许 Router 处理的 Git 项目")`).Output()
			if err != nil {
				e = errors.New("没有选择项目")
				break
			}
			answer, e = w.projectFromDirectory(strings.TrimSuffix(string(b), "\n"))
		}
	}
	if !w.authorized(token) {
		out.WriteHeader(401)
		return
	}
	if e != nil {
		out.WriteHeader(409)
		answer = M{"error": webActionError(e)}
	}
	_ = json.NewEncoder(out).Encode(answer)
}

// The child's only input is a typed plan followed by a single acknowledgement.
// A private pipe keeps ordinary CLI output and diagnostics off the HTTP API.
type webWorkerReply struct{ Text, Error string }

func webPlanWorker() error {
	pipe := os.NewFile(3, "reply")
	if pipe == nil {
		return errors.New("需要工作台管道")
	}
	defer pipe.Close()
	in := json.NewDecoder(io.LimitReader(os.Stdin, 36<<10))
	out := json.NewEncoder(pipe)
	var req webRequest
	if in.Decode(&req) != nil {
		return errors.New("工作台计划无效")
	}
	summary, run, e := webOperation(req)
	if e != nil {
		return out.Encode(webWorkerReply{Error: webActionError(e)})
	}
	if out.Encode(webWorkerReply{Text: summary}) != nil {
		return nil
	}
	var approved bool
	if in.Decode(&approved) != nil || !approved {
		return nil
	}
	result, e := run()
	if e != nil {
		return out.Encode(webWorkerReply{Error: webActionError(e)})
	}
	return out.Encode(webWorkerReply{Text: result})
}

func webOtherProject(root string, r webRequest) (string, func() (string, error), func(), error) {
	cmd := exec.Command(selfPath(), "workbench", "--plan-worker")
	cmd.Dir = root
	read, write, e := os.Pipe()
	if e != nil {
		return "", nil, nil, e
	}
	defer write.Close()
	cmd.ExtraFiles = []*os.File{write}
	in, e := cmd.StdinPipe()
	if e != nil {
		read.Close()
		return "", nil, nil, e
	}
	if e = cmd.Start(); e != nil {
		read.Close()
		in.Close()
		return "", nil, nil, e
	}
	write.Close()
	stop := func() { in.Close(); read.Close(); go cmd.Wait() }
	decoder := json.NewDecoder(io.LimitReader(read, 64<<10))
	exchange := func(v any) (string, error) {
		var msg webWorkerReply
		if json.NewEncoder(in).Encode(v) != nil || decoder.Decode(&msg) != nil {
			return "", errors.New("项目处理进程中断，请核对任务状态")
		}
		if msg.Error != "" {
			return "", errors.New(msg.Error)
		}
		return msg.Text, nil
	}
	summary, e := exchange(r)
	if e != nil {
		stop()
		return "", nil, nil, e
	}
	return summary, func() (string, error) { return exchange(true) }, stop, nil
}

// Account selection is resolved before approval. Terminal receives only the
// trusted executable, its numeric account and a selected repository. No task
// text or arbitrary browser input is ever evaluated as a shell command.
func webTerminalPlan(requested int, gemini bool, choice webModelChoice) (string, func() (string, error), error) {
	if runtime.GOOS != "darwin" {
		return "", nil, errors.New("此系统请在终端直接启动 Codex")
	}
	root, e := repoTop()
	if e != nil || strings.ContainsAny(root+selfPath(), "\r\n") {
		return "", nil, errors.New("请重新选择项目")
	}
	account, e := flowChooseAccount(requested)
	if e != nil {
		return "", nil, errors.New("请先选择已登录且未暂停的账号")
	}
	summary := fmt.Sprintf("在本机终端打开 Codex · 账号 #%d。直接使用当前项目目录，未隔离工作区。对话会使用账号配置的模型服务。", account)
	if _, e := webModelArgs(accountHome(account), choice); e != nil {
		return "", nil, e
	}
	summary += webModelSummary(choice)
	option := ""
	if gemini {
		if !geminiReady() {
			return "", nil, errors.New("未找到本机 agy")
		}
		summary += " 仅本次启用可选 Gemini 咨询，调用时会将咨询内容发给 Google。"
		option = "--gemini"
	}
	return summary, func() (string, error) {
		actual, e := repoTop()
		if e != nil || root != actual {
			return "", errors.New("项目已变化，请重新预览")
		}
		if n, e := flowChooseAccount(account); e != nil || n != account {
			return "", errors.New("账号状态已变化，请重新预览")
		}
		flags, e := webModelArgs(accountHome(account), choice)
		if e != nil {
			return "", e
		}
		const script = `on run argv
 set cmd to "cd -- " & quoted form of (item 1 of argv) & " && " & quoted form of (item 2 of argv) & " -a " & quoted form of (item 3 of argv)
 if (item 4 of argv) is "--gemini" then set cmd to cmd & " --gemini"
 if (count of argv) > 4 then
  set cmd to cmd & " --"
  repeat with i from 5 to (count of argv)
   set cmd to cmd & " " & quoted form of (item i of argv)
  end repeat
 end if
 tell application "Terminal"
  activate
  do script cmd
 end tell
end run`
		args := append([]string{"-e", script, root, selfPath(), fmt.Sprint(account), option}, flags...)
		if exec.Command("/usr/bin/osascript", args...).Run() != nil {
			return "", errors.New("未能打开终端，请检查 macOS 自动化权限")
		}
		return "已请求在独立终端启动 Codex。", nil
	}, nil
}
