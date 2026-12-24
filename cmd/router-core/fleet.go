package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

func registeredNames() ([]string, error) {
	m, e := readMap(dataPath("cluster", "nodes.json"))
	if e != nil || len(m) == 0 {
		return nil, errors.New("未登记执行节点，使用 cluster wizard 添加设备")
	}
	var names []string
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}
func fleetRemote(op string, fields M, body []byte) (M, []byte, error) {
	cfg, e := readMap(dataPath("cluster", "scheduler.json"))
	if e != nil {
		return nil, nil, errors.New("未登记常驻调度器")
	}
	return clusterRPC(str(cfg["primary"]), "fleet-"+op, fields, body)
}
func installPair(primary string) error {
	names, e := registeredNames()
	if e != nil {
		return e
	}
	if len(names) != 2 || primary != names[0] && primary != names[1] {
		return errors.New("需要指定主节点并登记两台机器")
	}
	secondary := names[0]
	if primary == secondary {
		secondary = names[1]
	}
	nodes, e := readMap(dataPath("cluster", "nodes.json"))
	if e != nil {
		return e
	}
	target := str(nodes[secondary])
	_, host, found := strings.Cut(target, "@")
	if !found {
		return errors.New("节点登记无效")
	}
	b, e := os.ReadFile(dataPath("cluster", "hosts"))
	if e != nil {
		return e
	}
	hostkey := ""
	for _, row := range strings.Split(string(b), "\n") {
		p := strings.Fields(row)
		if len(p) >= 3 && p[0] == host && p[1] == "ssh-ed25519" {
			if hostkey != "" {
				return errors.New("主机记录重复")
			}
			hostkey = p[1] + " " + p[2]
		}
	}
	if !fleetPublic.MatchString(hostkey) {
		return errors.New("缺少已核对的主机公钥")
	}
	for _, name := range names {
		m, _, e := clusterRPC(name, "doctor", M{}, nil)
		if e != nil {
			return e
		}
		if m["release"] != clusterRelease() {
			return errors.New("请先同步节点版本")
		}
	}
	pub, _, e := clusterRPC(primary, "fleet-key", M{}, nil)
	if e != nil {
		return e
	}
	if _, _, e = clusterRPC(secondary, "fleet-trust", M{"public": pub["public"]}, nil); e != nil {
		return e
	}
	pair := M{"primary": primary, "secondary": secondary, "target": target, "hostkey": hostkey}
	if _, _, e = clusterRPC(primary, "fleet-install", M{"pair": pair}, nil); e != nil {
		return e
	}
	return writeMap(dataPath("cluster", "scheduler.json"), M{"primary": primary})
}
func fleetSubmit(goal, id, expected string, offline bool) error {
	if id == "" {
		id = randomHex(8)
	}
	if !fleetID.MatchString(id) || !validGoal(goal) {
		return errors.New("任务或编号无效")
	}
	fn := clusterSource
	if offline {
		fn = clusterFixture
	}
	base, b, e := fn()
	if e != nil {
		return e
	}
	if expected != "" && expected != base {
		return errors.New("预览后提交已变化")
	}
	fmt.Println("任务编号", id)
	_, _, e = fleetRemote("enqueue", M{"id": id, "goal": goal, "base": base, "offline": offline, "release": clusterRelease()}, b)
	if e == nil {
		fmt.Println("已持久化，调度节点将独立执行")
	}
	return e
}
func fleetReceive(id string) error {
	if !fleetID.MatchString(id) {
		return errors.New("无效任务编号")
	}
	if protected() && !isUnlocked() {
		return errLocked
	}
	j, b, e := fleetRemote("result", M{"id": id}, nil)
	if e != nil {
		return e
	}
	if j["id"] != id || j["phase"] != "passed" || j["offline"] != false || j["checksum"] != digest(string(b)) {
		return errors.New("不能导入演练或未通过审核的结果")
	}
	head, e := gitAt(".", "rev-parse", "HEAD")
	if e != nil || head != j["base"] {
		return errors.New("当前项目与基准不符")
	}
	folder := dataPath("cluster", "batches", id)
	if e = os.MkdirAll(filepath.Dir(folder), 0700); e != nil {
		return e
	}
	if e = os.Mkdir(folder, 0700); e != nil {
		return e
	}
	j["job"] = id
	if e = atomicWrite(filepath.Join(folder, id+".bundle"), b, 0600); e != nil {
		return e
	}
	if e = writeMap(filepath.Join(folder, "state.json"), M{"id": id, "base": head, "mode": "queue", "jobs": []M{j}, "offline": false}); e != nil {
		return e
	}
	return clusterReceive(id, id)
}

func unpackRow(v any, dst any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, dst)
}
func fleetOverview(live bool) (board, error) {
	local, e := localOverview(live)
	if e != nil {
		return board{}, e
	}
	names, _ := registeredNames()
	report := board{Service: "多机 · 未登记常驻调度器", Nodes: append(local.Nodes, make([]machine, len(names))...), Jobs: []taskRow{}}
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, _, e := clusterRPC(name, "fleet-probe", M{"live": live}, nil)
			n := machine{Name: name, Quota: -1}
			if e == nil {
				_ = unpackRow(info, &n)
			}
			report.Nodes[i+1] = n
		}()
	}
	var last M
	if regular(dataPath("cluster", "scheduler.json")) {
		info, _, e := fleetRemote("status", M{}, nil)
		if e != nil {
			report.Service = "多机 · 调度节点离线"
		} else {
			report.Service = "多机 · " + str(info["service"])
			last = obj(info["last"])
			_ = unpackRow(info["jobs"], &report.Jobs)
		}
	}
	wg.Wait()
	if !live && nowSecs()-asFloat(last["time"]) < 300 {
		for i, n := range report.Nodes {
			for _, r := range list(last["nodes"]) {
				v := obj(r)
				if n.Online && n.Name == v["name"] {
					report.Nodes[i].Quota = asFloat(v["quota"])
				}
			}
		}
	}
	known := map[string]bool{}
	for _, j := range report.Jobs {
		known[j.ID] = true
	}
	files, _ := filepath.Glob(dataPath("cluster", "batches", "*", "state.json"))
	modified := map[string]time.Time{}
	for _, file := range files {
		if s, e := os.Stat(file); e == nil {
			modified[file] = s.ModTime()
		}
	}
	sort.Slice(files, func(i, j int) bool { return modified[files[i]].After(modified[files[j]]) })
	for _, p := range files[:min(20, len(files))] {
		m, e := readMap(p)
		if e != nil {
			report.Service += " · 本机批次已锁定或异常"
			break
		}
		for _, raw := range list(m["jobs"]) {
			j := obj(raw)
			id := str(j["job"])
			if known[id] {
				continue
			}
			var row taskRow
			_ = unpackRow(j, &row)
			row.ID = id
			row.Title = str(j["goal"])
			if m["offline"] == true {
				row.Title = "前台演练"
				row.Offline = true
			}
			report.Jobs = append(report.Jobs, row)
		}
	}
	report.Jobs = append(report.Jobs, local.Jobs...)
	return report, nil
}
func fleetCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("fleet wizard | status | rehearse | receive | install | submit | serve")
	}
	switch args[0] {
	case "finals":
		pair, err := readMap(fleetDir("pair.json"))
		if err != nil || str(pair["primary"]) == "" || str(pair["secondary"]) == "" {
			return errors.New("请在常驻调度节点上查看联合终审")
		}
		text, err := (workflowStore{pair: pair}).fleetFinals(args[1:])
		if err == nil {
			fmt.Print(text)
		}
		return err
	case "serve":
		st, e := os.Stat(peerBinary())
		if e != nil || !os.SameFile(st, mustStatSelf()) {
			return errors.New("仅服务节点可以运行")
		}
		return serveFleet()
	case "rehearse":
		return fleetSubmit("离线演练", "", "", true)
	case "install":
		if len(args) != 3 || args[2] != "--apply" {
			return errors.New("fleet install 主节点 --apply 将安装调度器并登记专用密钥")
		}
		return installPair(args[1])
	case "status":
		f := flag.NewFlagSet("fleet status", flag.ContinueOnError)
		live := f.Bool("live", false, "在线额度")
		out := f.Bool("json", false, "JSON")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 {
			return errors.New("fleet status [--json] [--live]")
		}
		b, e := fleetOverview(*live)
		if e != nil {
			return e
		}
		return showBoard(b, *out)
	case "receive":
		if len(args) == 2 {
			return fleetReceive(args[1])
		}
	case "submit", "wizard":
		expected, e := gitAt(".", "rev-parse", "HEAD")
		if e != nil {
			return e
		}
		id, goal, apply := "", "", false
		if args[0] == "wizard" {
			goal = askText("任务及验收条件（不要填写凭据）")
		} else {
			for i := 1; i < len(args); i++ {
				switch args[i] {
				case "--execute":
					apply = true
				case "--id":
					i++
					if i >= len(args) {
						return errors.New("缺少编号")
					}
					id = args[i]
				default:
					if goal != "" || strings.HasPrefix(args[i], "-") {
						return errors.New("参数错误")
					}
					goal = args[i]
				}
			}
		}
		if !validGoal(goal) {
			return errors.New("任务无效，未提交")
		}
		fmt.Println("提交", expected[:12], "· 双机开发和独立审核，将传送 Git 历史、执行项目脚本及调用模型")
		if args[0] == "wizard" {
			apply = confirmUI("确认提交双机队列？")
		}
		if !apply {
			fmt.Println("仅预览，添加 --execute 才会提交")
			return nil
		}
		return fleetSubmit(goal, id, expected, false)
	}
	return errors.New("未知队列命令或参数错误")
}
