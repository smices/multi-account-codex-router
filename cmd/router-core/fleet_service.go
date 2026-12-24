package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const fleetLabel = "local.codex-router.scheduler"

var fleetID = regexp.MustCompile("^[0-9a-f]{16}$")
var gitRevision = regexp.MustCompile("^[0-9a-f]{40}$")
var fleetPublic = regexp.MustCompile("^ssh-ed25519 [a-zA-Z0-9+/=]{68}$")

func fleetDir(p ...string) string {
	return filepath.Join(append([]string{nodeBase(), "fleet"}, p...)...)
}
func peerBinary() string { return filepath.Join(nodeBase(), "current", "router") }
func fleetFinal(m M) bool {
	p := str(m["phase"])
	return p == "passed" || p == "rejected" || p == "blocked"
}
func fleetKey() (string, error) {
	path := fleetDir("peer")
	if !existsEntry(path) {
		if e := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-C", fleetLabel, "-N", "", "-f", path).Run(); e != nil {
			return "", e
		}
	}
	if e := owned(path, 0); e != nil {
		return "", e
	}
	b, e := exec.Command("ssh-keygen", "-y", "-f", path).Output()
	parts := strings.Fields(string(b))
	if e != nil || len(parts) < 2 || !fleetPublic.MatchString(strings.Join(parts[:2], " ")) {
		return "", errors.New("专用公钥异常")
	}
	return strings.Join(parts[:2], " "), nil
}
func fleetTrust(pub string) error {
	if !fleetPublic.MatchString(pub) {
		return errors.New("专用公钥格式无效")
	}
	dir := filepath.Join(homeDir(), ".ssh")
	if st, e := os.Lstat(dir); e != nil || !st.IsDir() {
		return errors.New("授权目录异常")
	}
	p := filepath.Join(dir, "authorized_keys")
	f, e := os.OpenFile(p, os.O_RDWR|os.O_APPEND|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		return e
	}
	row := "restrict,command=\"$HOME/.local/share/router-cluster/current/router node --peer\" " + pub + " " + fleetLabel
	b, e := os.ReadFile(p)
	if e != nil {
		return e
	}
	found := false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, pub) {
			if line != row || found {
				return errors.New("公钥已有其他授权")
			}
			found = true
		}
	}
	if found {
		return nil
	}
	if _, e = f.WriteString("\n" + row + "\n"); e != nil {
		return e
	}
	return f.Sync()
}
func fleetInstall(pair M) error {
	target := str(pair["target"])
	hostkey := str(pair["hostkey"])
	if !regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*@[a-zA-Z0-9][a-zA-Z0-9.-]*$").MatchString(target) || !fleetPublic.MatchString(hostkey) || pair["primary"] == pair["secondary"] {
		return errors.New("设备配置异常")
	}
	file := fleetDir("pair.json")
	if existsEntry(file) {
		old, e := readMap(file)
		if e != nil || !reflect.DeepEqual(pair, old) {
			return errors.New("节点登记已变化，未覆盖")
		}
	}
	if e := writeMap(file, pair); e != nil {
		return e
	}
	if e := atomicWrite(fleetDir("hosts"), []byte(strings.Split(target, "@")[1]+" "+hostkey+"\n"), 0600); e != nil {
		return e
	}
	if e := installService(fleetLabel, peerBinary(), "fleet"); e != nil {
		return e
	}
	return checkFleetService(str(pair["primary"]), clusterRelease(), true)
}
func fleetCall(pair M, name, op string, fields M, blob []byte) (M, []byte, error) {
	args := []string{peerBinary(), "node", "--peer"}
	if name != str(pair["primary"]) {
		if name != str(pair["secondary"]) {
			return nil, nil, errors.New("未登记节点")
		}
		args = []string{"ssh", "-F", "/dev/null", "-T", "-oBatchMode=yes", "-oIdentitiesOnly=yes", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=6", "-oServerAliveInterval=20", "-oServerAliveCountMax=3", "-oUserKnownHostsFile=" + fleetDir("hosts"), "-i", fleetDir("peer"), str(pair["target"]), "router"}
	}
	return clusterTransport(args, name, op, fields, blob)
}

const fleetIncomplete = "节点已有执行记录但结果未确认，请先核对，再手动重试"
const fleetAttemptFailed = "节点执行未通过"

func fleetRecorded(req M, body []byte) (M, []byte, error) {
	id, op := str(req["job"]), str(req["op"])
	if !fleetID.MatchString(id) || (op != "develop" && op != "review") {
		return nil, nil, errors.New("任务编号错误")
	}
	dir := fleetDir("receipts", id+"-"+op)
	unlock, err := lockFile(filepath.Join(dir, ".lock"), true)
	if err != nil {
		return nil, nil, errors.New("节点忙，请稍后重试")
	}
	defer unlock()
	receipt := filepath.Join(dir, "result.json")
	file := filepath.Join(dir, "body")
	canonicalReq := maps.Clone(req)
	delete(canonicalReq, "_console")
	delete(canonicalReq, "console_stream")
	canonical, e := json.Marshal(canonicalReq)
	if e != nil {
		return nil, nil, e
	}
	sig := digest(string(canonical))
	if existsEntry(receipt) {
		r, e := readMap(receipt)
		if e != nil || r["request"] != sig {
			return nil, nil, errors.New("任务编号冲突")
		}
		blob, e := os.ReadFile(file)
		if e != nil || r["digest"] != digest(string(blob)) {
			return nil, nil, errors.New("已存结果损坏")
		}
		return obj(r["info"]), blob, nil
	}
	// Persist intent before starting any model or project script. A worker
	// that dies before the final receipt may already have done billable work.
	started := filepath.Join(dir, "started.json")
	if existsEntry(started) {
		return nil, nil, errors.New(fleetIncomplete)
	}
	current := maps.Clone(req)
	current["job"] = randomHex(8)
	if e = writeMap(started, M{"request": sig, "job": current["job"]}); e != nil {
		return nil, nil, e
	}
	info, out, e := nodeJob(current, body)
	if e != nil {
		return nodeFailedUsage(info), nil, errors.New(fleetAttemptFailed + " · " + webActionError(e))
	}
	if e = atomicWrite(file, out, 0600); e != nil {
		return nil, nil, e
	}
	e = writeMap(receipt, M{"request": sig, "info": info, "digest": digest(string(out))})
	return info, out, e
}
func fleetJobs() ([]M, error) {
	files, e := filepath.Glob(fleetDir("queue", "*", "state.json"))
	if e != nil {
		return nil, e
	}
	var rows []M
	for _, p := range files {
		m, e := readMap(p)
		if e != nil {
			return nil, e
		}
		if !fleetID.MatchString(str(m["id"])) || m["id"] != filepath.Base(filepath.Dir(p)) {
			return nil, errors.New("队列编号不一致")
		}
		rows = append(rows, m)
	}
	sort.SliceStable(rows, func(i, j int) bool { return asFloat(rows[i]["created"]) < asFloat(rows[j]["created"]) })
	return rows, nil
}
func enqueueFleet(req M, blob []byte) error {
	id, goal := str(req["id"]), str(req["goal"])
	if !fleetID.MatchString(id) || !gitRevision.MatchString(str(req["base"])) || !validGoal(goal) || len(blob) == 0 {
		return errors.New("无效的队列任务")
	}
	if _, ok := req["offline"].(bool); !ok {
		return errors.New("模式无效")
	}
	if req["release"] != clusterRelease() || !regular(fleetDir("pair.json")) {
		return errors.New("请先对齐调度版本")
	}
	release, e := lockFile(fleetDir("enqueue.lock"), false)
	if e != nil {
		return e
	}
	defer release()
	m := M{"id": id, "base": req["base"], "goal": goal, "digest": digest(string(blob)), "created": nowSecs(), "phase": "queued", "release": req["release"], "offline": req["offline"], "failures": 0}
	folder := fleetDir("queue", id)
	if existsEntry(folder) {
		old, e := readMap(filepath.Join(folder, "state.json"))
		if e != nil {
			return e
		}
		for _, k := range []string{"base", "goal", "digest", "release", "offline"} {
			if m[k] != old[k] {
				return errors.New("队列编号冲突")
			}
		}
		return nil
	}
	if e = os.MkdirAll(fleetDir("queue"), 0700); e != nil {
		return e
	}
	stage, e := os.MkdirTemp(fleetDir(), "stage-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	if e = atomicWrite(filepath.Join(stage, "source.bundle"), blob, 0600); e != nil {
		return e
	}
	if e = writeMap(filepath.Join(stage, "state.json"), m); e != nil {
		return e
	}
	return os.Rename(stage, folder)
}
func fleetProbe(live bool) M {
	account := "unmanaged"
	quota := -1.0
	if regular(dataPath("config.json")) {
		account = "unknown"
		cfg, e := readMap(dataPath("config.json"))
		if e != nil {
			account = "invalid"
		} else {
			target, _ := os.Stat(filepath.Join(homeDir(), ".codex/auth.json"))
			for _, a := range list(cfg["accounts"]) {
				rec := obj(a)
				f, e := os.Stat(filepath.Join(str(rec["home"]), "auth.json"))
				if e == nil && target != nil && os.SameFile(target, f) {
					account = "ready"
					if rec["paused"] == true {
						account = "paused"
					}
					break
				}
			}
		}
	}
	if live && (account == "ready" || account == "unmanaged") {
		var e error
		quota, e = accountQuota(filepath.Join(homeDir(), ".codex"))
		if e != nil {
			account = "auth-error"
			quota = 0
		}
	}
	workspace := false
	if s, e := os.Lstat(nodeWorkspace()); e == nil {
		workspace = s.IsDir()
	}
	return M{"online": true, "load": hostLoad(), "busy": held(filepath.Join(nodeBase(), "node.lock")), "quota": quota, "account": account, "workspace": workspace, "release": clusterRelease()}
}
func fleetHistory() (M, error) {
	rows, e := fleetJobs()
	if e != nil {
		return nil, e
	}
	jobs := []M{}
	history := 0
	for _, done := range []bool{false, true} {
		for i := len(rows) - 1; i >= 0; i-- {
			m := rows[i]
			if fleetFinal(m) != done {
				continue
			}
			if done {
				history++
				if history > 100 {
					continue
				}
			}
			row := M{"queued": true, "title": trimCells(str(m["goal"]), 60), "error": str(m["issue"])}
			if m["offline"] == true {
				row["title"] = "离线演练"
			}
			for _, k := range []string{"id", "phase", "developer", "auditor", "findings", "details", "sha", "base", "offline", "started", "updated", "tokens", "input", "output"} {
				if v, ok := m[k]; ok {
					row[k] = v
				}
			}
			jobs = append(jobs, row)
		}
	}
	service := "服务未运行"
	if held(fleetDir("service.lock")) {
		service = "运行中"
	}
	last, _ := readMap(fleetDir("last.json"))
	id, _ := readMap(fleetDir("instance.json"))
	return M{"service": service, "jobs": jobs, "last": last, "instance": str(id["run"])}, nil
}
func fleetBundle(m M, kind, key string) ([]byte, error) {
	b, e := os.ReadFile(fleetDir("queue", str(m["id"]), kind+".bundle"))
	if e != nil || digest(string(b)) != m[key] {
		return nil, errors.New("任务包校验失败")
	}
	return b, nil
}
func fleetControl(req M, blob []byte) (M, []byte, error) {
	if e := os.MkdirAll(fleetDir(), 0700); e != nil {
		return nil, nil, e
	}
	if strings.HasPrefix(str(req["op"]), "fleet-workflow-") {
		return workflowNodeControl(req, blob)
	}
	switch str(req["op"]) {
	case "fleet-probe":
		if req["finalProbe"] != nil {
			return probeJointAccount(req), nil, nil
		}
		info := fleetProbe(req["live"] == true)
		if scope := str(req["jointCheck"]); fleetID.MatchString(scope) {
			if tag, err := jointIdentity(defaultCodexHome(), scope); err == nil {
				info["jointActor"] = tag
			}
		}
		return info, nil, nil
	case "fleet-status":
		v, e := fleetHistory()
		return v, nil, e
	case "fleet-service", "fleet-start":
		return M{}, nil, checkFleetService(str(req["primary"]), str(req["release"]), req["op"] == "fleet-start")
	case "fleet-enqueue":
		return M{}, nil, enqueueFleet(req, blob)
	case "fleet-install":
		return M{}, nil, fleetInstall(obj(req["pair"]))
	case "fleet-key":
		k, e := fleetKey()
		return M{"public": k}, nil, e
	case "fleet-trust":
		return M{}, nil, fleetTrust(str(req["public"]))
	case "fleet-result":
		id := str(req["id"])
		if !fleetID.MatchString(id) {
			return nil, nil, errors.New("编号无效")
		}
		m, e := readMap(fleetDir("queue", id, "state.json"))
		if e != nil || m["phase"] != "passed" || m["id"] != id {
			return nil, nil, errors.New("尚未通过审核")
		}
		b, e := fleetBundle(m, "candidate", "checksum")
		return m, b, e
	case "fleet-restart-test":
		rows, e := fleetJobs()
		if e != nil {
			return nil, nil, e
		}
		allowed := false
		for _, j := range rows {
			if j["offline"] == true && j["phase"] == "candidate" {
				allowed = true
			}
			if j["offline"] != true && !fleetFinal(j) {
				return nil, nil, errors.New("存在正式任务")
			}
		}
		if !allowed {
			return nil, nil, errors.New("只能在离线演练待审时测试恢复")
		}
		return M{}, nil, launchService("kill", "SIGKILL", launchDomain()+"/"+fleetLabel)
	}
	return nil, nil, errors.New("未知服务操作")
}
func fleetReason(n M, offline bool) string {
	if n["online"] != true {
		return "离线"
	}
	if n["busy"] == true {
		return "忙碌"
	}
	if n["workspace"] != true {
		return "工作区不可用"
	}
	if !offline {
		if asFloat(n["quota"]) == 0 {
			return "额度耗尽"
		}
		if n["account"] != "ready" && n["account"] != "unmanaged" {
			return "授权或账号不可用"
		}
	}
	return ""
}
func fleetScore(n M, offline bool) float64 {
	q := asFloat(n["quota"])
	if offline {
		q = 50
	} else if q < 0 {
		q = 25
	}
	return q / (1 + asFloat(n["load"]))
}
func runFleetStep(j, pair M, nodes []M) error {
	dir := fleetDir("queue", str(j["id"]))
	mark := func(phase, issue string, delay int) error {
		j["phase"], j["issue"], j["updated"], j["after"] = phase, issue, nowSecs(), nowSecs()+float64(delay)
		if phase == "developing" && j["started"] == nil {
			j["started"] = j["updated"]
		}
		return writeMap(filepath.Join(dir, "state.json"), j)
	}
	fail := func(e error) error {
		count := num(j["failures"]) + 1
		j["failures"] = count
		if count < 3 && (strings.Contains(e.Error(), "SSH") || strings.Contains(e.Error(), "节点忙")) {
			return mark("retry", trimCells(e.Error(), 150), count*10)
		}
		return mark("blocked", trimCells(e.Error(), 150), 0)
	}
	if fleetFinal(j) {
		return nil
	}
	if j["release"] != clusterRelease() {
		return mark("blocked", "版本已变更，请核对后重新派单", 0)
	}
	offline := j["offline"] == true
	ready := 0
	for _, n := range nodes {
		if n["online"] == true && n["release"] != j["release"] {
			return mark("blocked", "节点版本不一致", 0)
		}
		if str(j["sha"]) != "" && n["name"] != j["auditor"] {
			continue
		}
		if reason := fleetReason(n, offline); reason != "" {
			return mark("waiting", str(n["name"])+" "+reason, 30)
		}
		ready++
	}
	if ready == 0 || len(nodes) != 2 || nodes[0]["name"] == nodes[1]["name"] {
		return mark("waiting", "缺少独立审核节点", 30)
	}
	if str(j["developer"]) == "" {
		a, b := nodes[0], nodes[1]
		if fleetScore(a, offline) < fleetScore(b, offline) {
			a, b = b, a
		}
		j["developer"], j["auditor"] = a["name"], b["name"]
	}
	if j["developer"] == j["auditor"] {
		return mark("blocked", "开发机和审核机相同", 0)
	}
	fields := M{"base": j["base"], "release": j["release"], "goal": j["goal"], "offline": offline, "reviewer": "codex", "job": j["id"], "receipt": true}
	if str(j["sha"]) == "" {
		in, e := fleetBundle(j, "source", "digest")
		if e != nil {
			return fail(e)
		}
		if e = mark("developing", "", 0); e != nil {
			return e
		}
		fields["sha"] = j["base"]
		r, b, e := fleetCall(pair, str(j["developer"]), "develop", fields, in)
		if e != nil {
			return fail(e)
		}
		if r["quick"] != true || len(b) == 0 || !gitRevision.MatchString(str(r["sha"])) || r["sha"] == j["base"] {
			return mark("blocked", "开发结果异常", 0)
		}
		if e = atomicWrite(filepath.Join(dir, "candidate.bundle"), b, 0600); e != nil {
			return e
		}
		addNodeUsage(j, r, j)
		j["sha"], j["checksum"], j["deps"], j["failures"] = r["sha"], digest(string(b)), r["deps"], 0
		delay := 0
		if offline {
			delay = 12
		}
		return mark("candidate", "", delay)
	}
	b, e := fleetBundle(j, "candidate", "checksum")
	if e != nil {
		return fail(e)
	}
	if e = mark("reviewing", "", 0); e != nil {
		return e
	}
	fields["sha"] = j["sha"]
	r, _, e := fleetCall(pair, str(j["auditor"]), "review", fields, b)
	if e != nil {
		return fail(e)
	}
	passed, ok := r["passed"].(bool)
	if r["sha"] != j["sha"] || r["full"] != true || !reflect.DeepEqual(r["deps"], j["deps"]) || !ok {
		return mark("blocked", "审查版本或环境不一致", 0)
	}
	addNodeUsage(j, r, j)
	j["findings"], j["details"] = r["findings"], r["details"]
	if passed {
		return mark("passed", "", 0)
	}
	return mark("rejected", "", 0)
}
func fleetPass(pair M, job M) error {
	defer keepAwake()()
	nodes := make([]M, 2)
	var wg sync.WaitGroup
	for i, key := range []string{"primary", "secondary"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := str(pair[key])
			n, _, e := fleetCall(pair, name, "fleet-probe", M{"live": job["offline"] != true}, nil)
			if e != nil {
				n = M{"online": false, "quota": -1}
			}
			n["name"] = name
			nodes[i] = n
		}()
	}
	wg.Wait()
	if e := writeMap(fleetDir("last.json"), M{"time": nowSecs(), "nodes": nodes}); e != nil {
		return e
	}
	return runFleetStep(job, pair, nodes)
}

// The current binary can change while the old scheduler still owns the lock.
// Never interrupt a running job or recreate the pair and its credentials.
func checkFleetService(primary, revision string, start bool) error {
	pair, err := readMap(fleetDir("pair.json"))
	if err != nil || primary == "" || pair["primary"] != primary || revision == "" || revision != clusterRelease() {
		return errors.New("常驻调度器登记或程序版本不一致")
	}
	lock := fleetDir("service.lock")
	deadline := time.Now().Add(20 * time.Second)
	requested := false
	for {
		running := held(lock)
		if running {
			instance, err := readMap(fleetDir("instance.json"))
			if err == nil && instance["release"] == revision && held(lock) {
				return nil
			}
		} else if start && !requested {
			target := launchDomain() + "/" + fleetLabel
			if launchService("print", target) != nil {
				if err := installService(fleetLabel, peerBinary(), "fleet"); err != nil {
					return err
				}
			}
			if !held(lock) && launchService("kickstart", target) != nil && !held(lock) {
				return errors.New("无法唤起已登记的常驻调度服务，请检查登录会话")
			}
			requested = true
		}
		if !start || time.Now().After(deadline) {
			if running {
				return errors.New("常驻调度服务尚未切换版本，请等待当前任务结束")
			}
			return errors.New("常驻调度服务未运行，请检查启动项并执行 cluster sync --apply")
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func serveFleet() error {
	pair, e := readMap(fleetDir("pair.json"))
	if e != nil {
		return e
	}
	release, e := lockFile(fleetDir("service.lock"), true)
	if e != nil {
		return e
	}
	defer release()
	if e = writeMap(fleetDir("instance.json"), M{"run": randomHex(6), "started": nowSecs(), "release": clusterRelease()}); e != nil {
		return e
	}
	started, e := os.Stat(selfPath())
	if e != nil {
		return e
	}
	var stamp time.Time
	for {
		if st, e := os.Stat(peerBinary()); e != nil || !os.SameFile(st, started) {
			return nil
		}
		if _, e := (workflowStore{pair: pair}).tick(); e != nil {
			return e
		}
		st, e := os.Stat(fleetDir("queue"))
		if os.IsNotExist(e) || e == nil && st.ModTime().Equal(stamp) {
			time.Sleep(2 * time.Second)
			continue
		}
		if e != nil {
			return e
		}
		jobs, e := fleetJobs()
		if e != nil {
			return e
		}
		idle := true
		for _, j := range jobs {
			if fleetFinal(j) {
				continue
			}
			idle = false
			if asFloat(j["after"]) <= nowSecs() {
				if e = fleetPass(pair, j); e != nil {
					return e
				}
				break
			}
		}
		if idle {
			stamp = st.ModTime()
		}
		time.Sleep(2 * time.Second)
	}
}
func mustStatSelf() os.FileInfo { s, _ := os.Stat(selfPath()); return s }
