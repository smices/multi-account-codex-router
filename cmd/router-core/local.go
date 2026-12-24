package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const localLabel = "local.codex-router.local-queue"

var localAccountQuota = accountQuota
var localSelfPath = selfPath
var localWaitResource = waitResource

type capacity struct {
	id       int
	name     string
	left     float64
	priority bool
}

func currentAccounts(live bool) ([]capacity, error) {
	return accountCapacities(live, false)
}

func accountCapacities(live, requireAuth bool) ([]capacity, error) {
	cfg, e := readMap(dataPath("config.json"))
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	auth, _ := os.Stat(filepath.Join(homeDir(), ".codex", "auth.json"))
	var all []capacity
	var wg sync.WaitGroup
	var mu sync.Mutex
	limit := make(chan struct{}, 4)
	for _, raw := range list(cfg["accounts"]) {
		v := obj(raw)
		path := str(v["home"])
		id := num(v["id"])
		if s, e := os.Stat(path); e != nil || !s.IsDir() || v["paused"] == true || id < 1 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := capacity{id, str(v["name"]), -1, false}
			st, e := os.Stat(filepath.Join(path, "auth.json"))
			if requireAuth && (e != nil || !st.Mode().IsRegular()) {
				return
			}
			rec.priority = auth != nil && e == nil && os.SameFile(auth, st)
			if live {
				limit <- struct{}{}
				rec.left, e = localAccountQuota(path)
				<-limit
				if e != nil {
					rec.left = 0
				}
			}
			mu.Lock()
			all = append(all, rec)
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.left != b.left {
			return a.left > b.left
		}
		if a.priority != b.priority {
			return a.priority
		}
		return a.id < b.id
	})
	return all, nil
}
func rolePair(all []capacity, dev, review int) (int, int, bool) {
	pick := func(want, avoid int) int {
		fallback := 0
		for _, a := range all {
			if a.left == 0 || want != 0 && a.id != want {
				continue
			}
			if a.id != avoid {
				return a.id
			}
			fallback = a.id
		}
		return fallback
	}
	d := pick(dev, review)
	r := pick(review, d)
	return d, r, d != 0 && r != 0
}

func hostLoad() float64 {
	var value float64
	if runtime.GOOS == "darwin" {
		out, _ := exec.Command("/usr/sbin/sysctl", "-n", "vm.loadavg").Output()
		fmt.Sscanf(string(out), "{ %f", &value)
	} else {
		b, _ := os.ReadFile("/proc/loadavg")
		fmt.Sscan(string(b), &value)
	}
	return value / float64(runtime.NumCPU())
}

const memoryWarningWait = "等待内存压力下降"

func hostMemoryPressure() int {
	if runtime.GOOS != "darwin" {
		return 1
	}
	b, err := exec.Command("/usr/sbin/sysctl", "-n", "kern.memorystatus_vm_pressure_level").Output()
	if err != nil {
		return 0
	}
	return num(strings.TrimSpace(string(b)))
}

func resourceWaitReason(load float64, level int, immediate bool) string {
	if load > 1.5 {
		return "等待 CPU 负载下降"
	}
	// Darwin exposes the dispatch memory pressure flags. Only a confirmed
	// controller review can proceed under the warning flag (2).
	switch level {
	case 1:
		return ""
	case 2:
		if !immediate {
			return memoryWarningWait
		}
	case 4:
		return "内存压力严重，等待系统恢复"
	default:
		if immediate || level > 1 {
			return "无法确认内存压力，等待系统恢复"
		}
	}
	return ""
}
func waitResource() string {
	return resourceWaitReason(hostLoad(), hostMemoryPressure(), false)
}
func held(path string) bool {
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}
func localProjectPath(root string) string { return dataPath("projects", digest(root)+".json") }
func repoTop() (string, error) {
	root, e := gitAt(".", "rev-parse", "--show-toplevel")
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(root)
}

type localItem struct {
	root, file, key string
	task            M
}

func (j localItem) lock() string { return strings.TrimSuffix(j.file, ".json") + "." + j.key + ".lock" }
func (j localItem) busy() bool   { return held(j.lock()) }
func activePhase(phase string) bool {
	return phase == "starting" || phase == "editing" || phase == "reviewing" || phase == "verifying"
}
func pendingTask(m M) bool {
	return m["background"] == true && (m["phase"] == "queued" || activePhase(str(m["phase"])))
}
func localRecords() ([]localItem, error) {
	var out []localItem
	e := eachRecord(func(id string, data M) error {
		for k, v := range obj(data["tasks"]) {
			m := obj(v)
			root := str(m["project"])
			if root == "" {
				continue
			}
			file := localProjectPath(root)
			name, e := recordName(file)
			if e != nil || name != id || !filepath.IsAbs(root) || !decimalID(k) {
				return errors.New("加密任务索引不一致")
			}
			out = append(out, localItem{root, file, k, m})
		}
		return nil
	})
	return out, e
}
func decimalID(v string) bool { return num(v) > 0 && strconv.Itoa(num(v)) == v }
func modifyLocal(j localItem, fn func(M) error) error {
	return withConfigLock(func() error {
		data, e := loadProject(j.file)
		if e != nil {
			return e
		}
		m := obj(obj(data["tasks"])[j.key])
		if m == nil {
			return errors.New("任务不存在")
		}
		if e = fn(m); e != nil {
			return e
		}
		return saveProject(j.file, data)
	})
}
func queueLocal(key string, d, r int) error {
	if !isUnlocked() {
		return errLocked
	}
	if !decimalID(key) {
		return errors.New("任务编号无效")
	}
	root, e := repoTop()
	if e != nil {
		return e
	}
	all, e := currentAccounts(false)
	if e != nil {
		return e
	}
	head, e := gitAt(root, "rev-parse", "HEAD")
	if e != nil {
		return e
	}
	j := localItem{root, localProjectPath(root), key, nil}
	release, e := lockFile(j.lock(), true)
	if e != nil {
		return errors.New("任务执行中")
	}
	defer release()
	e = modifyLocal(j, func(m M) error {
		if m["project"] != root || m["base"] != head || m["done"] == true || m["phase"] != "created" && m["phase"] != "paused" && m["phase"] != "blocked" {
			return errors.New("仅可加入当前基准下的新建、阻塞或暂停的加密任务")
		}
		if orig := num(m["account"]); orig > 0 {
			if d > 0 && orig != d {
				return errors.New("请使用原任务账号")
			}
			d = orig
		}
		if r == 0 {
			r = num(m["review_account"])
		}
		if d > 0 || r > 0 {
			if _, _, ok := rolePair(all, d, r); !ok {
				return errors.New("请检查可用账号")
			}
		}
		m["background"], m["phase"], m["queued_at"], m["reason"], m["recoveries"] = true, "queued", nowSecs(), "", 0
		m["waiting_reason"] = ""
		if d > 0 {
			m["account"] = d
		}
		if r > 0 {
			m["review_account"] = r
		}
		return nil
	})
	if e != nil {
		return e
	}
	fmt.Println("本机已排队", key)
	if !held(privatePath("scheduler.lock")) {
		fmt.Println("调度器未运行，请使用 local serve 或 local once")
	}
	return nil
}
func nowSecs() float64      { return float64(time.Now().UnixMicro()) / 1e6 }
func asFloat(v any) float64 { n, _ := strconv.ParseFloat(str(v), 64); return n }
func execLocal(root, key string, d, r int, retry, queued bool) error {
	op := "run"
	if retry {
		op = "retry"
	}
	args := []string{"-a", strconv.Itoa(d), op, key, "--review-account", strconv.Itoa(r), "--execute"}
	if queued {
		args = append(args, "--queued")
	}
	cmd := exec.Command(localSelfPath(), args...)
	cmd.Dir = root
	if !queued {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	return cmd.Run()
}
func blockLocal(j localItem, reason string) error {
	return modifyLocal(j, func(m M) error {
		if pendingTask(m) && m["queued_at"] == j.task["queued_at"] {
			flowAttemptCompleteInterrupted(m, int64(time.Now().Unix()))
			m["phase"], m["background"], m["reason"] = "blocked", false, reason
			m["waiting_reason"] = ""
		}
		return nil
	})
}

func localSetWaiting(j localItem, reason string) error {
	return modifyLocal(j, func(m M) error {
		if pendingTask(m) && m["queued_at"] == j.task["queued_at"] && str(m["waiting_reason"]) != reason {
			m["waiting_reason"], m["updated"] = reason, nowSecs()
		}
		return nil
	})
}

func localAccountWaitReason(all []capacity, task M) string {
	if len(all) == 0 {
		return "等待可用账号"
	}
	available := map[int]bool{}
	for _, account := range all {
		if account.left != 0 {
			available[account.id] = true
		}
	}
	if d := num(task["account"]); d > 0 && !available[d] {
		return "等待开发账号额度"
	}
	if r := num(task["review_account"]); r > 0 && !available[r] {
		return "等待审查账号额度"
	}
	if len(available) == 0 {
		return "等待账号额度恢复"
	}
	return "等待可用账号或额度"
}

func localWaitAll(pending []localItem, reason string) error {
	for _, j := range pending {
		if err := localSetWaiting(j, reason); err != nil {
			return err
		}
	}
	return nil
}
func localTick() (string, error) {
	jobs, e := localRecords()
	if e != nil {
		return "", e
	}
	pending := jobs[:0]
	for _, j := range jobs {
		if pendingTask(j.task) {
			if j.busy() {
				return "运行中", nil
			}
			pending = append(pending, j)
		}
	}
	if len(pending) == 0 {
		return "空闲", nil
	}
	if reason := localWaitResource(); reason != "" {
		if e = localWaitAll(pending, reason); e != nil {
			return "", e
		}
		return reason, nil
	}
	all, e := currentAccounts(true)
	if e != nil {
		return "", e
	}
	sort.Slice(pending, func(i, j int) bool {
		return asFloat(pending[i].task["queued_at"]) < asFloat(pending[j].task["queued_at"])
	})
	for _, j := range pending {
		d, r, ok := rolePair(all, num(j.task["account"]), num(j.task["review_account"]))
		if !ok {
			if e = localSetWaiting(j, localAccountWaitReason(all, j.task)); e != nil {
				return "", e
			}
			continue
		}
		if p, e := filepath.EvalSymlinks(j.root); e != nil || p != j.root || !existsEntry(filepath.Join(j.root, ".git")) {
			return "任务阻塞", blockLocal(j, "项目目录不可用")
		}
		retry := j.task["phase"] != "queued"
		if retry {
			if num(j.task["recoveries"]) >= 1 {
				return "任务阻塞", blockLocal(j, "重复中断，需人工确认工作区")
			}
			if e = modifyLocal(j, func(m M) error {
				if !pendingTask(m) || m["queued_at"] != j.task["queued_at"] {
					return errors.New("队列已变化")
				}
				m["recoveries"] = 1
				return nil
			}); e != nil {
				return "", e
			}
		}
		if e = localSetWaiting(j, ""); e != nil {
			return "", e
		}
		if e = execLocal(j.root, j.key, d, r, retry, true); e != nil {
			if !j.busy() {
				return "任务阻塞", blockLocal(j, "请核对基准提交、工作区及账号")
			}
			return "运行中", nil
		}
		return "已处理一项", nil
	}
	return "等待可用账号或额度", nil
}
func serveLocal(once bool) error {
	if e := privateRoot(); e != nil {
		return e
	}
	done, e := lockFile(privatePath("scheduler.lock"), true)
	if e != nil {
		return errors.New("已有本机调度器运行")
	}
	defer done()
	launched, err := os.Stat(selfPath())
	if err != nil {
		return err
	}
	if !once {
		stop := make(chan struct{})
		defer close(stop)
		go monitorLoop(stop)
		go controllerHeartbeatLoop(stop)
	} else if isUnlocked() {
		if err := monitorTick(time.Now().Unix()); err != nil {
			return err
		}
	}
	previous := ""
	var stamp time.Time
	for {
		if !once && selfPath() == localWorker() {
			if current, e := os.Stat(localWorker()); e == nil && !os.SameFile(current, launched) {
				return nil
			}
		}
		status := "等待解锁"
		if isUnlocked() {
			st, err := os.Stat(privatePath("tasks.sqlite3"))
			if err != nil {
				return err
			}
			if previous == "空闲" && stamp.Equal(st.ModTime()) {
				status = "空闲"
			} else {
				stamp = st.ModTime()
				status, e = localTick()
				if e == nil && status != "运行中" {
					status, e = workflowAfterLocal(status)
				}
				if e != nil {
					if once {
						return e
					}
					status = "读取队列异常"
				}
			}
		}
		if once {
			if status != "空闲" && status != "已处理一项" {
				return errors.New(status)
			}
			fmt.Println(status)
			return nil
		}
		if status != previous {
			if e = atomicWrite(privatePath("scheduler.state"), []byte(status), 0600); e != nil {
				return e
			}
			previous = status
		}
		if status == "等待可用账号或额度" {
			time.Sleep(25 * time.Second)
		}
		time.Sleep(5 * time.Second)
	}
}
func accountLabel(v any) string {
	if num(v) > 0 {
		return "#" + str(v)
	}
	return "自动"
}
func localOverview(live bool) (board, error) {
	all, e := accountCapacities(live, true)
	if e != nil {
		return board{}, e
	}
	n := machine{Name: "本机", Online: true, Load: hostLoad(), Quota: -1, Account: fmt.Sprintf("可路由 %d 个账号", len(all))}
	if len(all) > 0 {
		n.Quota = all[0].left
	}
	label := "未启用加密"
	if protected() {
		label = "等待解锁 · vault unlock"
	}
	var rows []localItem
	if isUnlocked() {
		label = "已解锁"
		rows, e = localRecords()
		if e != nil {
			return board{}, e
		}
	}
	service := "前台可用"
	if held(privatePath("scheduler.lock")) {
		service = "常驻"
		if b, e := os.ReadFile(privatePath("scheduler.state")); e == nil && string(b) != "等待解锁" && label == "已解锁" {
			service += " · " + string(b)
		}
	}
	current := ""
	if root, e := repoTop(); e == nil {
		current = localProjectPath(root)
		m, e := legacyProject(current)
		if e != nil {
			return board{}, e
		}
		for k, v := range obj(m["tasks"]) {
			if decimalID(k) {
				rows = append(rows, localItem{root, current, k, obj(v)})
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i].task, rows[j].task
		tsA, tsB := max(asFloat(a["queued_at"]), asFloat(a["updated"])), max(asFloat(b["queued_at"]), asFloat(b["updated"]))
		if tsA != tsB {
			return tsA > tsB
		}
		if rows[i].file != rows[j].file {
			return rows[i].file < rows[j].file
		}
		return num(rows[i].key) > num(rows[j].key)
	})
	report := board{Jobs: []taskRow{}}
	for _, j := range rows {
		m := j.task
		phase := str(m["phase"])
		if phase == "" && m["done"] == true {
			phase = "done"
		}
		if phase == "" {
			phase = "created"
		}
		if activePhase(phase) {
			if j.busy() {
				n.Busy = true
			} else if m["background"] == true {
				phase = "retry"
			} else {
				phase = "blocked"
			}
		}
		title, prefix := str(m["label"]), "本项目"
		if j.file != current {
			prefix = filepath.Base(j.file)[:6]
			title = filepath.Base(j.root) + " · " + title
		}
		reason := str(m["reason"])
		if phase == "queued" && reason == "" {
			reason = str(m["waiting_reason"])
		}
		report.Jobs = append(report.Jobs, taskRow{progress: webProgress(m), localRoot: j.root, localKey: j.key, accept: str(m["accept"]), ID: prefix + "-" + j.key, Title: title, Phase: phase, Developer: accountLabel(m["account"]), Auditor: accountLabel(m["review_account"]), Error: reason, Sha: str(m["base"])})
	}
	if n.Busy && held(privatePath("scheduler.lock")) {
		service = "常驻 · 运行中"
	}
	report.Service = "本机 · " + service + " · " + label
	report.Nodes = []machine{n}
	return report, nil
}
func showBoard(b board, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(b)
	}
	fmt.Println(b.Service)
	for _, n := range b.Nodes {
		fmt.Printf("%s 在线 %t 负载 %.2f  可用额度 %.0f\n", n.Name, n.Online, n.Load, n.Quota)
	}
	for _, j := range b.Jobs {
		fmt.Println(j.ID, j.Phase, j.Title, j.Developer, j.Auditor, j.Error)
	}
	return nil
}
func localCommand(a []string) error {
	if len(a) == 0 {
		return errors.New("local status | wizard | enqueue | install | serve | once | machines")
	}
	f := flag.NewFlagSet("local", flag.ContinueOnError)
	switch a[0] {
	case "wizard":
		return localWizard()
	case "machines":
		return machineSelector()
	case "serve", "once":
		// The service runs from its private copy without the controller launcher.
		// Match the optional controller Git used by workflow and workbench.
		root := dataPath("cluster", "git-runtime")
		if st, e := os.Lstat(root); e == nil && st.Mode()&os.ModeSymlink != 0 {
			bin := filepath.Join(root, "bin")
			helpers := filepath.Join(root, "libexec", "git-core")
			if file, err := os.Stat(filepath.Join(bin, "git")); err == nil && file.Mode().IsRegular() && file.Mode()&0111 != 0 && existsEntry(helpers) {
				if e = os.Setenv("PATH", bin+":"+helpers+":"+os.Getenv("PATH")); e != nil {
					return e
				}
			}
		}
		return serveLocal(a[0] == "once")
	case "refresh":
		if len(a) != 1 {
			return errors.New("local refresh 不接受额外参数")
		}
		if !existsEntry(localWorker()) {
			return nil
		}
		return stageLocalWorker(selfPath())
	case "install":
		if len(a) != 1 {
			return errors.New("local install 不接受额外参数")
		}
		if err := installService(localLabel, localWorker(), "local"); err != nil {
			return err
		}
		return serviceReady(privatePath("scheduler.lock"))
	case "enqueue":
		if len(a) < 2 {
			return errors.New("local enqueue ID --execute")
		}
		apply := f.Bool("execute", false, "允许调用模型")
		dev := f.Int("developer", 0, "开发账号")
		review := f.Int("review-account", 0, "审核账号")
		if f.Parse(a[2:]) != nil || !*apply || f.NArg() != 0 {
			return errors.New("请用 --execute 确认入队")
		}
		return queueLocal(a[1], *dev, *review)
	case "status":
		live := f.Bool("live", false, "读取在线额度")
		output := f.Bool("json", false, "JSON")
		if f.Parse(a[1:]) != nil || f.NArg() != 0 {
			return errors.New("local status [--live] [--json]")
		}
		b, e := localOverview(*live)
		if e != nil {
			return e
		}
		return showBoard(b, *output)
	}
	return errors.New("未知本机命令")
}
