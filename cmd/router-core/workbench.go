package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const webControl = ".workbench.sock"

type workbench struct {
	host                   string
	uiMu                   sync.RWMutex
	uiID, uiWarning        string
	html                   []byte
	policy                 string
	mu                     sync.Mutex
	code, token            string
	codeReadOnly, readOnly bool
	until, expires         time.Time
	attempts               int
	vault                  os.FileInfo
	plan                   *webPlan
	receipts               []webReceipt
	projects               map[string]string
	terminals              []*webTerminal
	sockets                int
	stopping               bool
}

func newWorkbench(host string) (*workbench, error) {
	asset, err := activeUI()
	if err != nil {
		return nil, err
	}
	w := &workbench{host: host}
	w.setUI(asset)
	return w, nil
}

func (w *workbench) setUI(a *uiAsset) {
	w.uiMu.Lock()
	defer w.uiMu.Unlock()
	w.html, w.policy, w.uiID, w.uiWarning = a.html, a.policy(w.host), a.id, a.warning
}

func (w *workbench) reloadUI() error {
	s, err := readUISelection()
	if err != nil {
		return err
	}
	a, err := loadUI(s.Current)
	if err != nil {
		return err
	}
	w.setUI(a)
	return nil
}

func (w *workbench) issue() string { return w.issueFor(false) }
func (w *workbench) issueFor(readOnly bool) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		panic(err)
	}
	w.codeReadOnly = readOnly
	w.code = fmt.Sprintf("%06d", n.Int64())
	w.until = time.Now().Add(2 * time.Minute)
	w.attempts = 5
	return w.code
}
func (w *workbench) pair(code string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == "" || w.attempts <= 0 || !time.Now().Before(w.until) {
		return ""
	}
	w.attempts--
	if subtle.ConstantTimeCompare([]byte(w.code), []byte(code)) != 1 {
		return ""
	}
	w.code = ""
	w.readOnly = w.codeReadOnly
	w.forgetPlan()
	w.projects = nil
	w.token = randomHex(32)
	w.expires = time.Now().Add(8 * time.Hour)
	w.vault, _ = os.Lstat(privatePath(".vault.sock"))
	return w.token
}
func (w *workbench) canControl(token string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.readOnly && token != "" && token == w.token
}

func (w *workbench) authorized(token string) bool {
	return w.checkPair(token, true)
}

// A live stream checks token, expiry and vault socket identity on every frame.
// Verify the vault proof on attachment and heartbeat instead of reopening SQLite
// for each keystroke or terminal fragment.
func (w *workbench) checkPair(token string, verifyVault bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(w.token)) != 1 || !time.Now().Before(w.expires) {
		return false
	}
	// A lock followed by a rapid re-unlock still replaces the vault socket.
	if protected() {
		current, err := os.Lstat(privatePath(".vault.sock"))
		if err != nil || w.vault == nil || !os.SameFile(w.vault, current) || (verifyVault && !isUnlocked()) {
			w.token = ""
			w.forgetPlan()
			return false
		}
	}
	return true
}

func (w *workbench) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	out.Header().Set("Cache-Control", "no-store")
	w.uiMu.RLock()
	page, policy := w.html, w.policy
	w.uiMu.RUnlock()
	out.Header().Set("Content-Security-Policy", policy)
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	origin := "http://" + w.host
	if r.Host != w.host || r.URL.RawQuery != "" || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		out.WriteHeader(http.StatusForbidden)
		return
	}
	if r.URL.Path == "/" && r.Method == "GET" {
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = out.Write(page)
		return
	}
	if r.URL.Path == "/api/v1/terminal" {
		if r.Method != "GET" || r.Header.Get("Origin") != origin {
			out.WriteHeader(http.StatusForbidden)
			return
		}
		w.terminalSocket(out, r)
		return
	}
	out.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/v1/pair" && r.Method == "POST" {
		if r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
			out.WriteHeader(403)
			return
		}
		var in struct {
			Code string `json:"code"`
		}
		b, err := io.ReadAll(http.MaxBytesReader(out, r.Body, 256))
		if err != nil || json.Unmarshal(b, &in) != nil {
			out.WriteHeader(400)
			return
		}
		if protected() && !isUnlocked() {
			out.WriteHeader(423)
			return
		}
		token := w.pair(in.Code)
		if token == "" {
			out.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(out).Encode(M{"token": token})
		return
	}
	switch r.URL.Path {
	case "/api/v1/state", "/api/v1/logout", "/api/v1/preview", "/api/v1/workflow-refresh", "/api/v1/confirm", "/api/v1/fleet", "/api/v1/hapi", "/api/v1/pick", "/api/v1/project", "/api/v1/joint-discover", "/api/v1/joint-accounts", "/api/v1/codex", "/api/v1/codex-console", "/api/v1/codex-git", "/api/v1/codex-models", "/api/v1/directories":
	default:
		out.WriteHeader(404)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !w.authorized(token) {
		out.WriteHeader(401)
		return
	}
	if r.URL.Path == "/api/v1/logout" {
		if r.Method != "POST" || r.Header.Get("Origin") != origin {
			out.WriteHeader(403)
			return
		}
		w.mu.Lock()
		if token == w.token {
			w.token = ""
			w.forgetPlan()
		}
		w.mu.Unlock()
		out.WriteHeader(204)
		return
	}
	viewer := !w.canControl(token)
	if r.URL.Path != "/api/v1/state" {
		if viewer {
			out.WriteHeader(http.StatusForbidden)
			return
		}
		w.control(out, r, token)
		return
	}
	if r.Method != "GET" {
		out.WriteHeader(405)
		return
	}
	// Snapshot receipts before reading projects. A completion must never be
	// published alongside a task list read before that operation committed.
	w.mu.Lock()
	receipts := append([]webReceipt{}, w.receipts...)
	w.mu.Unlock()
	state, err := workbenchState()
	if err == nil && viewer {
		w.viewerState(state)
	} else if err == nil {
		state["receipts"] = receipts
		state["terminals"] = w.terminalList()
		w.addControls(state)
	}
	if !w.authorized(token) {
		out.WriteHeader(401)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	_ = json.NewEncoder(out).Encode(state)
}

// Deliberately project a small set of fields. Neither raw account config,
// task logs, command lines nor Codex session contents belong in the overview.
func workbenchState() (M, error) {
	b, e := localOverview(false)
	if e != nil {
		return nil, e
	}
	_, accounts, e := readAccountConfig()
	if e != nil {
		return nil, e
	}
	def := defaultAccountID(accounts)
	users := []M{}
	for _, a := range accounts {
		users = append(users, M{"id": a.ID, "alias": cleanUI(a.Name), "default": a.ID == def, "paused": a.Paused, "auth": hasAuth(a)})
	}
	jobs := []M{}
	for _, j := range b.Jobs {
		project := filepath.Base(j.localRoot)
		info := webLocalInfo(j)
		actions, _ := info["actions"].([]string)
		group := workbenchTaskGroup(j.Phase, actions)
		phase := stageText(j.Phase)
		if j.Phase == "ready" && group == "attention" {
			phase = "待复核"
		}
		if j.progress != nil {
			j.progress["changes"] = str(info["changes"])
		}
		jobs = append(jobs, M{"progress": j.progress, "history": finalPhases[j.Phase], "localRoot": j.localRoot, "reason": info["reason"], "waitingReason": info["waitingReason"], "attempts": info["attempts"], "advice": info["advice"], "recovery": info["recovery"], "actions": info["actions"], "id": j.ID, "project": project, "title": cleanUI(strings.TrimPrefix(j.Title, project+" · ")), "phase": phase, "group": group, "developer": j.Developer, "reviewer": j.Auditor, "base": j.Sha[:min(12, len(j.Sha))], "accept": cleanUI(j.accept)})
	}
	skills := []M{}
	catalog, err := skillsCatalog()
	for _, s := range catalog {
		skills = append(skills, M{"name": s.name, "status": s.status, "kind": s.kind})
	}
	return M{"service": b.Service, "accounts": users, "tasks": jobs, "skills": skills, "skillsError": err != nil, "encrypted": protected(), "scheduler": held(privatePath("scheduler.lock"))}, nil
}

func workbenchTaskGroup(phase string, actions []string) string {
	switch phase {
	case "cancelled":
		return "cancelled"
	case "failed", "blocked", "rejected", "retry":
		return "attention"
	case "ready":
		if !containsString(actions, "done") {
			return "attention"
		}
		return "done"
	case "done", "passed":
		return "done"
	default:
		if activePhase(phase) || phase == "queued" {
			return "running"
		}
		return "pending"
	}
}

type webReply struct {
	URL, Code, UI, Warning, Error string
	CanActivate, ReadOnly         bool
}

func serveWebControl(ctx context.Context, l net.Listener, w *workbench, stop context.CancelFunc) {
	for ctx.Err() == nil {
		c, e := l.Accept()
		if e != nil {
			return
		}
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		var op string
		if json.NewDecoder(io.LimitReader(c, 128)).Decode(&op) == nil {
			reply := webReply{URL: "http://" + w.host}
			if op == "ui-reload" || op == "ui-status" || strings.HasPrefix(op, "ui-activate:") {
				reply.CanActivate = true
				if request, ok := strings.CutPrefix(op, "ui-activate:"); ok {
					if err := w.activateUI(request); err != nil {
						reply.Error = err.Error()
					}
				}
				if op == "ui-reload" {
					if err := w.reloadUI(); err != nil {
						reply.Error = err.Error()
					}
				}
				w.uiMu.RLock()
				reply.UI, reply.Warning = w.uiID, w.uiWarning
				w.uiMu.RUnlock()
			}
			if op == "open" || op == "open-viewer" {
				reply.ReadOnly = op == "open-viewer"
				reply.Code = w.issueFor(reply.ReadOnly)
			}
			_ = json.NewEncoder(c).Encode(reply)
			if op == "stop" {
				stop()
			}
		}
		_ = c.Close()
	}
}

func webClient(path, op string) (webReply, error) {
	var reply webReply
	if e := owned(path, os.ModeSocket); e != nil {
		return reply, e
	}
	c, e := net.DialTimeout("unix", path, time.Second)
	if e != nil {
		return reply, e
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if e = json.NewEncoder(c).Encode(op); e != nil {
		return reply, e
	}
	e = json.NewDecoder(io.LimitReader(c, 2048)).Decode(&reply)
	if e == nil && !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+$`).MatchString(reply.URL) {
		e = errors.New("无效工作台地址")
	}
	return reply, e
}
func showWeb(reply webReply, open bool) {
	fmt.Println("本机工作台", reply.URL)
	if reply.Code == "" {
		return
	}
	if reply.ReadOnly {
		fmt.Println("只读配对 · 仅可查看本机任务和工作流快照")
	}
	fmt.Println("一次性配对码（2 分钟内有效）", reply.Code)
	if open && runtime.GOOS == "darwin" {
		if exec.Command("/usr/bin/open", reply.URL).Run() != nil {
			fmt.Println("请使用本机浏览器访问上方地址")
		}
	}
}
func workbenchCommand(args []string) error {
	if len(args) == 1 && args[0] == "--plan-worker" {
		return webPlanWorker()
	}
	op, open := "open", true
	for _, arg := range args {
		switch {
		case len(args) == 1 && (arg == "status" || arg == "stop"):
			op = arg
		case arg == "--no-open" && open:
			open = false
		case arg == "--read-only" && op == "open":
			op = "open-viewer"
		default:
			return commandError(2, "用法：workbench [--read-only] [--no-open] 或 workbench status|stop")
		}
	}
	path := privatePath(webControl)
	if owned(privatePath(""), os.ModeDir) == nil {
		if reply, e := webClient(path, op); e == nil {
			if op == "stop" {
				fmt.Println("已请求停止工作台")
				return nil
			}
			if op == "open-viewer" && (!reply.ReadOnly || reply.Code == "") {
				return errors.New("当前工作台不支持只读配对，请在空闲时用新版程序重新启动工作台")
			}
			showWeb(reply, open)
			return nil
		}
	}
	if op != "open" && op != "open-viewer" {
		return errors.New("本机工作台未运行或不可达")
	}
	if e := privateRoot(); e != nil {
		return e
	}
	release, e := lockFile(privatePath("workbench.lock"), true)
	if e != nil {
		return errors.New("工作台正在启动或退出，请稍后重试")
	}
	defer release()
	if existsEntry(path) {
		if e = owned(path, os.ModeSocket); e != nil {
			return e
		}
		if e = os.Remove(path); e != nil {
			return e
		}
	}
	control, e := net.Listen("unix", path)
	if e != nil {
		return e
	}
	defer control.Close()
	if e = os.Chmod(path, 0600); e != nil {
		return e
	}
	listener, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return e
	}
	defer listener.Close()
	w, e := newWorkbench(listener.Addr().String())
	if e != nil {
		return e
	}
	if w.uiWarning != "" {
		fmt.Fprintln(os.Stderr, "工作台已回退到可用版本。", w.uiWarning, "运行 ui status 查看详情。")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer w.stopTerminals()
	srv := &http.Server{Handler: w, ReadTimeout: 5 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 8192}
	go serveWebControl(ctx, control, w, stop)
	go func() { <-ctx.Done(); _ = srv.Close() }()
	showWeb(webReply{URL: "http://" + w.host, Code: w.issueFor(op == "open-viewer"), ReadOnly: op == "open-viewer"}, open)
	fmt.Println("保持此终端运行 · Ctrl+C 停止 · 重新配对请再次运行 workbench")
	if e = srv.Serve(listener); e != nil && !errors.Is(e, http.ErrServerClosed) {
		return e
	}
	return nil
}
