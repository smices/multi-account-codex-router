package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var webFleetSensitiveText = regexp.MustCompile(`(?i)(/users/|/home/|[a-z]:\\|bearer\s+|://[^/\s:@]+:[^/\s@]+@|(?:api[_-]?key|token|password|secret)\s*[:=])`)
var webFleetAbsolutePath = regexp.MustCompile(`(?i)(?:^|[\s"'=])/(?:[a-z0-9._-]+/)*[a-z0-9._-]+(?:/|$|[\s"'#,;:)\]])`)
var webFleetLongSecret = regexp.MustCompile(`\b[A-Za-z0-9_-]{40,}\b`)

type webFleetBinding struct {
	action, repo, head, developer, reviewer, schedulerPrimary string
	nodes                                                     []string
}

func (b webFleetBinding) matches(action, repo, head, developer, reviewer string, nodes []string) bool {
	return b.action == action && filepath.Clean(b.repo) == filepath.Clean(repo) && b.head == head &&
		b.developer == developer && b.reviewer == reviewer && sameWebFleetNames(b.nodes, nodes)
}

func sameWebFleetNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left, right := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(left)
	sort.Strings(right)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func webFleetSafeText(value string, width int) string {
	value = strings.TrimSpace(cleanUI(value))
	if value == "" {
		return ""
	}
	if webFleetSensitiveText.MatchString(value) || webFleetAbsolutePath.MatchString(value) || webFleetLongSecret.MatchString(value) {
		return "内容已隐藏"
	}
	return trimCells(value, width)
}

func webFleetName(value string) string {
	if !clusterNamePattern.MatchString(value) {
		return ""
	}
	return value
}

func webFleetHash(value any) string {
	text := str(value)
	if !gitRevision.MatchString(text) {
		return ""
	}
	return text[:12]
}

func webFleetReason(phase string, raw any) string {
	switch webFleetRecoveryDiagnostic(raw) {
	case "quota":
		return "节点额度不足，请检查节点账号额度后刷新状态"
	case "auth":
		return "节点授权不可用，请在该节点检查登录状态"
	case "workspace":
		return "节点工作区不可用，请检查节点配置后刷新状态"
	case "version":
		return "节点版本不一致，请核对节点版本后重新预览"
	case "reviewer":
		return "需要两台不同的在线节点，请检查节点登记"
	case "unavailable":
		return "节点暂不可达，请检查节点连接后刷新状态"
	case "busy":
		return "节点正忙，请稍后刷新队列状态"
	case "project":
		return "项目基准不一致，请重新预览"
	}
	if strings.TrimSpace(str(raw)) != "" {
		return "任务异常，详情已隐藏"
	}
	switch phase {
	case "rejected":
		return "审核未通过"
	case "blocked":
		return "任务受阻，请检查节点与任务条件"
	case "waiting", "retry":
		return "暂时无法执行，请检查节点状态"
	default:
		return ""
	}
}

func webFleetRecoveryDiagnostic(raw any) string {
	issue := strings.ToLower(strings.TrimSpace(str(raw)))
	if diagnostic := webFleetKnownRecoveryDiagnostic(issue); diagnostic != "" {
		return diagnostic
	}
	parts := strings.Fields(issue)
	if len(parts) > 1 && clusterNamePattern.MatchString(strings.TrimSuffix(parts[0], ":")) {
		return webFleetKnownRecoveryDiagnostic(strings.TrimSpace(strings.TrimPrefix(issue, parts[0])))
	}
	return ""
}

func webFleetKnownRecoveryDiagnostic(issue string) string {
	switch issue {
	case "额度耗尽", "quota exhausted":
		return "quota"
	case "授权或账号不可用", "account authorization unavailable", "authentication unavailable":
		return "auth"
	case "工作区不可用", "workspace unavailable":
		return "workspace"
	case "节点版本不一致", "版本已变更", "版本已变更，请核对后重新派单", "节点版本已变化", "审查版本或环境不一致", "审核版本不一致", "node version mismatch", "version changed":
		return "version"
	case "缺少独立审核节点", "开发机和审核机相同", "missing independent reviewer node":
		return "reviewer"
	case "ssh 未连接", "连接超时", "temporarily unavailable", "ssh not connected", "connection timed out", "node offline":
		return "unavailable"
	case "节点忙", "忙碌", "node busy", "busy":
		return "busy"
	case "项目基准不符", "候选版本不符", "基准提交无效", "向导确认后项目基准发生变化，未传输代码", "候选提交校验失败", "两端项目依赖准备方式不一致", "审核报告无效", "开发结果异常":
		return "project"
	}
	return ""
}

func webFleetRecoveryValue(phase string, raw any, offline, manual bool) any {
	recovery := webFleetRecovery(phase, raw, offline, manual)
	if recovery == nil {
		return nil
	}
	return recovery
}

func webFleetRecovery(phase string, raw any, offline, manual bool) M {
	switch phase {
	case "blocked", "failed", "rejected", "waiting", "retry":
	default:
		return nil
	}

	newJobAction, newJobLabel := "fleet", "预览后新建任务"
	if offline {
		newJobAction, newJobLabel = "rehearse", "重新离线演练"
		if manual {
			newJobAction, newJobLabel = "parallel-rehearse", "重新并行演练"
		}
	}

	makeRecovery := func(title, detail, next, action, label string) M {
		return M{"title": title, "detail": detail, "next": next, "action": action, "label": label}
	}
	refresh := func(title, detail, next string) M {
		return makeRecovery(title, detail, next, "refresh", "刷新节点状态")
	}
	newJob := func(title, detail, next string) M {
		return makeRecovery(title, detail, next, newJobAction, newJobLabel)
	}

	switch webFleetRecoveryDiagnostic(raw) {
	case "quota":
		return refresh("节点额度不足", "任务等待可用额度；此卡片不会自动重试任务。", "在开发机和审核机检查所用账号的剩余额度。额度恢复后刷新节点状态；仍不足时检查项目工作区并选择有额度的登记节点，再预览新任务。")
	case "auth":
		return refresh("节点账号授权不可用", "节点账号当前无法用于执行任务。", "在对应节点打开 Codex 账号设置，完成登录或重新授权并确认账号可用；回到此页刷新节点状态，再检查项目并预览新任务。")
	case "workspace":
		return refresh("节点工作区不可用", "节点未能准备任务所需的项目工作区。", "登录对应节点，检查项目工作区可访问、磁盘空间充足且所需依赖已安装；修复后刷新节点状态，再核对原项目分支和改动并预览新任务。")
	case "version":
		return refresh("节点版本不一致", "服务与登记节点的版本信息不一致，任务未能继续。", "分别查看服务和每台登记节点显示的版本，按现行运维流程处理版本差异；此页不会同步机器。版本一致后刷新状态，再核对项目基准并重新预览。")
	case "reviewer":
		return refresh("缺少独立审核节点", "多机任务需要两台可用且角色不同的登记节点。", "在节点登记中确认至少两台节点已登记并在线，开发机和审核机不是同一台；修复后刷新节点状态，再检查项目并预览新任务。")
	case "unavailable":
		return refresh("节点暂不可达", "任务当前无法联系到目标节点。", "检查目标节点是否开机联网、SSH 服务是否可用，以及节点登记中的连接地址和专用密钥是否正确；在节点确认 Router 服务运行后刷新状态，再核对项目并预览新任务。")
	case "busy":
		return refresh("节点正在处理其他任务", "队列仍在等待节点空闲；刷新只重新读取状态，不会立即重跑任务。", "查看队列中该节点的当前任务，等待其完成后刷新状态。若节点长时间不更新，检查节点服务和连接，再决定是否从原项目重新预览任务。")
	case "project":
		return newJob("项目或候选版本需要检查", "任务使用的项目基准、候选版本或验证环境未通过检查。", "打开原项目检查当前分支、git status、任务基准、改动和依赖；确认需要保留的变更后运行相关验证，再以修正后的目标预览并提交新任务。")
	}

	if phase == "rejected" {
		return newJob("独立审核未通过", "审核结果要求检查项目改动；此卡片不显示原始审查内容。", "在原项目检查本次任务对应的差异和审核记录，逐项核实问题并运行相关验证；修正后使用明确的新目标预览并提交新任务。")
	}
	if phase == "waiting" || phase == "retry" {
		return refresh("任务正在等待节点", "队列状态尚未确认任务已继续；这里的刷新不会重试任务。", "检查服务和开发机、审核机的在线状态，并查看队列中的当前任务；节点恢复或队列状态变化后刷新。若仍无变化，先检查项目状态和节点连接，再决定是否预览新任务。")
	}
	if strings.TrimSpace(str(raw)) != "" {
		return newJob("任务失败，详情已隐藏", "为避免展示节点输出、路径或凭据，原始错误详情不会出现在任务卡片中。", "在原项目检查当前分支、git status、任务基准、改动和依赖，并在本地重现失败；需要更具体原因时，由有权限的人员在对应节点检查该任务详情并先排除路径和凭据。修正后预览并提交新任务。")
	}
	return newJob("任务受阻", "任务未能继续，页面没有足够的安全诊断信息。", "先检查原项目的分支、git status、任务基准、改动和依赖，再检查服务及两台节点状态；定位原因并修正后预览并提交新任务。")
}

func webFleetProgress(job M) M {
	stage := webFleetSafeText(str(job["phase"]), 24)
	if stage == "" {
		stage = "未知"
	}
	attempt := str(job["attempt"])
	if !clusterHex16.MatchString(attempt) {
		attempt = ""
	}
	started, updated := num(job["started"]), num(job["updated"])
	elapsed := 0
	if started > 0 {
		if str(job["phase"]) == "developing" || str(job["phase"]) == "reviewing" {
			elapsed = int(nowSecs()) - started
		} else if updated > started {
			elapsed = updated - started
		}
	}
	return M{
		"stage": stage, "attempt": attempt, "started": started, "updated": updated,
		"elapsed": elapsed, "tokens": webProgressCounter(job, "tokens"),
		"input": webProgressCounter(job, "input"), "output": webProgressCounter(job, "output"),
	}
}

func webFleetIntegration(folder string) M {
	batch, batchErr := readMap(filepath.Join(folder, "state.json"))
	data, err := readMap(filepath.Join(folder, "integration.json"))
	valid := batchErr == nil && err == nil && clusterIntegrationReceiptValid(folder, batch, data)
	reason := clusterIntegrationStoredFailure(folder, batch, data, valid)
	if reason == "" && batchErr == nil && err == nil && !valid {
		reason = "联合验证记录与当前候选不一致"
	}
	if !valid {
		return M{"verified": false, "tree": "", "verifiedAt": 0, "reason": reason}
	}
	return M{"verified": true, "tree": webFleetHash(data["tree"]), "verifiedAt": num(data["verified"]), "reason": reason}
}

func webFleetProjectID(value string) string {
	if len(value) == 24 && regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(value) {
		return value
	}
	return ""
}

func webFleetCanIntegrate(batch M) bool {
	if batch["offline"] == true {
		if str(batch["web_project_id"]) != webBatchOfflineProjectID {
			return false
		}
	} else if webFleetProjectID(str(batch["web_project_id"])) == "" || !clusterHex40.MatchString(str(batch["base"])) {
		return false
	}
	if !webBatchAllPassed(batch) {
		return false
	}
	return webFleetIntegration(clusterBatchDir(str(batch["id"])))["verified"] != true
}

// webFleetRows deliberately accepts only scheduler rows. Local workbench jobs
// are never passed through this projection, and rows without the scheduler's
// queued marker are ignored as a second boundary.
func webFleetRows(rows any) []M {
	projected := []M{}
	for _, raw := range list(rows) {
		job := obj(raw)
		if job == nil || job["queued"] != true {
			continue
		}
		id := str(job["id"])
		if !fleetID.MatchString(id) {
			continue
		}
		phase := str(job["phase"])
		title := str(job["title"])
		if job["offline"] == true {
			title = "离线演练"
		}
		if title == "" {
			title = str(job["goal"])
		}
		sha := str(job["sha"])
		canReceive := phase == "passed" && job["offline"] != true && gitRevision.MatchString(sha)
		goal := webFleetSafeText(title, 80)
		projected = append(projected, M{
			"id":           id,
			"batchId":      id,
			"jobId":        id,
			"mode":         "scheduled",
			"projectId":    "",
			"title":        goal,
			"goal":         goal,
			"phase":        phase,
			"stage":        webFleetSafeText(phase, 24),
			"progress":     webFleetProgress(job),
			"developer":    webFleetName(str(job["developer"])),
			"reviewer":     webFleetName(str(job["auditor"])),
			"base":         webFleetHash(job["base"]),
			"reason":       webFleetReason(phase, job["error"]),
			"recovery":     webFleetRecoveryValue(phase, job["error"], job["offline"] == true, false),
			"offline":      job["offline"] == true,
			"canReceive":   canReceive,
			"canIntegrate": false,
			"integration":  M{"verified": false, "tree": "", "verifiedAt": 0},
		})
	}
	return projected
}

func webFleetOverview() (M, error) {
	names, err := clusterNodeNames()
	if err != nil {
		service := "不可用"
		if strings.Contains(err.Error(), "未登记") {
			service = "未登记"
		}
		return M{"service": service, "nodes": []M{}, "jobs": []M{}}, nil
	}

	nodes := make([]M, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			row := M{"name": name, "online": false, "busy": false, "quota": -1.0, "load": -1.0}
			info, _, callErr := clusterRPC(name, "fleet-probe", M{"live": false}, nil)
			if callErr == nil {
				row["online"] = info["online"] == true
				row["busy"] = info["busy"] == true
				row["load"] = asFloat(info["load"])
				if value, ok := info["quota"].(float64); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
					row["quota"] = value
				}
			}
			nodes[i] = row
		}(i, name)
	}
	wg.Wait()

	service := "调度器未配置"
	jobs := []M{}
	if regular(dataPath("cluster", "scheduler.json")) {
		info, _, callErr := fleetRemote("status", M{}, nil)
		if callErr != nil {
			service = "调度器不可用"
		} else {
			service = "未运行"
			if str(info["service"]) == "运行中" {
				service = "运行中"
			}
			jobs = webFleetRows(info["jobs"])
			// Prefer a recent probe already performed by the scheduler. Opening the
			// dashboard must not contact the model provider for live quotas.
			last := obj(info["last"])
			if age := nowSecs() - asFloat(last["time"]); age >= 0 && age < 300 {
				for _, raw := range list(last["nodes"]) {
					prior := obj(raw)
					for _, node := range nodes {
						if node["online"] == true && prior["name"] == node["name"] {
							if q, ok := prior["quota"].(float64); ok && q >= 0 && q <= 100 {
								node["quota"] = q
							}
						}
					}
				}
			}
		}
	}
	jobs = append(jobs, webFleetManualRows()...)
	return M{"service": service, "nodes": nodes, "jobs": jobs}, nil
}

func webFleetManualRows() []M {
	files, err := filepath.Glob(filepath.Join(clusterBatchesPath(), "*", "state.json"))
	if err != nil || len(files) == 0 {
		return []M{}
	}
	type batchFile struct {
		path string
		mod  int64
	}
	ordered := make([]batchFile, 0, len(files))
	for _, path := range files {
		if st, statErr := os.Stat(path); statErr == nil {
			ordered = append(ordered, batchFile{path: path, mod: st.ModTime().UnixNano()})
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].mod > ordered[j].mod })
	if len(ordered) > 100 {
		ordered = ordered[:100]
	}
	rows := []M{}
	for _, file := range ordered {
		batch, readErr := readMap(file.path)
		if readErr != nil {
			continue
		}
		if str(batch["mode"]) != "serial" && str(batch["mode"]) != "parallel" && str(batch["mode"]) != "chain" {
			continue
		}
		batchID := str(batch["id"])
		if !clusterHex16.MatchString(batchID) || batchID != filepath.Base(filepath.Dir(file.path)) {
			continue
		}
		integration := webFleetIntegration(filepath.Dir(file.path))
		canIntegrate := webFleetCanIntegrate(batch)
		for _, raw := range list(batch["jobs"]) {
			job := obj(raw)
			jobID := str(job["job"])
			if job == nil || !clusterHex16.MatchString(jobID) {
				continue
			}
			phase := str(job["phase"])
			offline := batch["offline"] == true
			sha := str(job["sha"])
			reason := job["error"]
			if str(reason) == "" {
				reason = job["issue"]
			}
			goal := webFleetSafeText(str(job["goal"]), 80)
			rows = append(rows, M{
				"id":           batchID + ":" + jobID,
				"batchId":      batchID,
				"jobId":        jobID,
				"mode":         str(batch["mode"]),
				"projectId":    webFleetProjectID(str(batch["web_project_id"])),
				"title":        goal,
				"goal":         goal,
				"phase":        phase,
				"stage":        webFleetSafeText(phase, 24),
				"progress":     webFleetProgress(job),
				"developer":    webFleetName(str(job["developer"])),
				"reviewer":     webFleetName(str(job["auditor"])),
				"base":         webFleetHash(batch["base"]),
				"reason":       webFleetReason(phase, reason),
				"recovery":     webFleetRecoveryValue(phase, reason, offline, true),
				"offline":      offline,
				"canReceive":   !offline && phase == "passed" && gitRevision.MatchString(sha),
				"canIntegrate": canIntegrate,
				"integration":  integration,
			})
		}
	}
	return rows
}

func webFleetContext() (string, string, []string, error) {
	repo, err := repoTop()
	if err != nil {
		return "", "", nil, errors.New("请在有效的 Git 工作区中操作")
	}
	head, err := gitAt(repo, "rev-parse", "HEAD")
	if err != nil || !gitRevision.MatchString(head) {
		return "", "", nil, errors.New("无法读取当前工作区基准")
	}
	nodes, err := clusterNodeNames()
	if err != nil {
		return "", "", nil, errors.New("无法读取节点登记")
	}
	return repo, head, nodes, nil
}

func webFleetCheckBinding(binding webFleetBinding) error {
	if binding.action == "rehearse" {
		nodes, err := clusterNodeNames()
		if err != nil || !binding.matches(binding.action, "", "", binding.developer, binding.reviewer, nodes) {
			return errors.New("节点登记已变化，请重新预览")
		}
		if !webFleetPrimaryMatches(binding.schedulerPrimary) {
			return errors.New("调度器节点角色已变化，请重新预览")
		}
		return nil
	}
	repo, err := repoTop()
	if err != nil {
		return errors.New("工作区已变化，请重新预览")
	}
	head, err := gitAt(binding.repo, "rev-parse", "HEAD")
	if err != nil {
		return errors.New("工作区已变化，请重新预览")
	}
	nodes, err := clusterNodeNames()
	if err != nil || !binding.matches(binding.action, repo, head, binding.developer, binding.reviewer, nodes) {
		return errors.New("基准或节点登记已变化，请重新预览")
	}
	if !webFleetPrimaryMatches(binding.schedulerPrimary) {
		return errors.New("调度器节点角色已变化，请重新预览")
	}
	return nil
}

func webFleetPlan(action, goal, dev, review, job string) (string, func() (string, error), error) {
	if action != "fleet" && action != "fleet-manual" && action != "rehearse" && action != "receive" {
		return "", nil, errors.New("不支持的多机操作")
	}
	if (action == "fleet" || action == "fleet-manual") && !validGoal(goal) {
		return "", nil, errors.New("任务描述无效")
	}
	if action != "receive" && job != "" {
		return "", nil, errors.New("任务编号无效")
	}
	if action == "receive" {
		_, _, manual := webFleetManualJobRef(job)
		if !fleetID.MatchString(job) && !manual {
			return "", nil, errors.New("任务编号无效")
		}
	}

	var repo, head string
	var nodes []string
	var err error
	if action == "rehearse" {
		nodes, err = clusterNodeNames()
		if err != nil {
			return "", nil, errors.New("无法读取节点登记")
		}
	} else {
		repo, head, nodes, err = webFleetContext()
		if err != nil {
			return "", nil, err
		}
	}
	binding := webFleetBinding{action: action, repo: repo, head: head, developer: dev, reviewer: review, nodes: append([]string(nil), nodes...)}
	var summary, success string
	var run func() error
	schedulerPrimary := ""

	switch action {
	case "fleet":
		if len(nodes) != 2 {
			return "", nil, errors.New("自动调度需要两台已配置的节点")
		}
		primary, err := webFleetSchedulerReady(nodes)
		if err != nil {
			return "", nil, err
		}
		schedulerPrimary = primary
		job = randomHex(8)
		summary, success = "自动双机任务 · 基准 "+head[:12]+" · 编号 "+job, "已提交自动双机任务 "+job
		goalValue, idValue, headValue := goal, job, head
		run = func() error { return fleetSubmit(goalValue, idValue, headValue, false) }
	case "rehearse":
		if len(nodes) != 2 {
			return "", nil, errors.New("离线演练需要两台已登记节点")
		}
		primary, err := webFleetSchedulerReady(nodes)
		if err != nil {
			return "", nil, err
		}
		schedulerPrimary = primary
		job = randomHex(8)
		summary, success = "离线合成演练 · 编号 "+job, "已提交离线合成演练 "+job
		idValue := job
		run = func() error { return fleetSubmit("离线演练", idValue, "", true) }
	case "fleet-manual":
		if dev == "" || review == "" || dev == review || !contains(nodes, dev) || !contains(nodes, review) {
			return "", nil, errors.New("请选择两台不同的已登记节点")
		}
		batch, planErr := clusterPlan([]string{goal}, []string{dev, review}, "serial", "codex", false)
		if planErr != nil {
			return "", nil, errors.New("无法准备手动双机任务")
		}
		batch["expected_base"] = head
		batch["web_project_id"] = webBatchProjectID(repo)
		id := str(batch["id"])
		summary, success = "手动双机任务 · 开发 "+dev+" · 审核 "+review+" · 基准 "+head[:12], "已完成手动双机任务 "+id
		run = func() error { return clusterRun(batch, false) }
	case "receive":
		if batchID, jobID, manual := webFleetManualJobRef(job); manual {
			folder := clusterBatchDir(batchID)
			batch, readErr := readMap(filepath.Join(folder, "state.json"))
			if readErr != nil || str(batch["id"]) != batchID || batch["offline"] == true {
				return "", nil, errors.New("批次记录不可用或属于离线演练")
			}
			projectID := str(batch["web_project_id"])
			if (projectID != "" && projectID != webBatchProjectID(repo)) || str(batch["base"]) != head {
				return "", nil, errors.New("项目或基准与批次不符，请回到原项目重试")
			}
			selected := clusterFindJob(batch, jobID)
			if selected == nil || str(selected["phase"]) != "passed" {
				return "", nil, errors.New("未通过验收")
			}
			batchSnapshot := cloneMap(batch)
			summary, success = "导入已通过审核的候选分支 · 批次 "+batchID[:8], "候选分支已导入；当前分支未切换"
			run = func() error {
				fresh, err := readMap(filepath.Join(folder, "state.json"))
				freshProjectID := str(fresh["web_project_id"])
				if err != nil || !reflect.DeepEqual(fresh, batchSnapshot) || (freshProjectID != "" && freshProjectID != webBatchProjectID(repo)) || str(fresh["base"]) != head {
					return errors.New("批次或项目基准已变化，请重新预览")
				}
				freshJob := clusterFindJob(fresh, jobID)
				if freshJob == nil || str(freshJob["phase"]) != "passed" {
					return errors.New("候选不再通过验收")
				}
				return clusterReceive(batchID, jobID)
			}
		} else {
			if !fleetID.MatchString(job) {
				return "", nil, errors.New("任务编号无效")
			}
			primary, err := webFleetSchedulerReady(nodes)
			if err != nil {
				return "", nil, err
			}
			schedulerPrimary = primary
			jobValue := job
			summary, success = "导入已通过审核的候选分支 · 编号 "+jobValue, "候选分支已导入；当前分支未切换"
			run = func() error { return fleetReceive(jobValue) }
		}
	}
	binding.schedulerPrimary = schedulerPrimary

	plannedAction := action
	plannedDev, plannedReview := dev, review
	execute := func() (string, error) {
		if err := webFleetCheckBinding(binding); err != nil {
			return "", err
		}
		if binding.action != plannedAction || binding.developer != plannedDev || binding.reviewer != plannedReview {
			return "", errors.New("操作计划已变化，请重新预览")
		}
		if run == nil {
			return "", errors.New("操作计划无效")
		}
		if err := run(); err != nil {
			switch err.Error() {
			case "请先处理本地未提交变更", "缺少可执行的 scripts/verify", "缺少已跟踪的 scripts/verify", "当前项目与基准不符", "预览后提交已变化", "不能导入演练或未通过审核的结果", "候选分支已存在或无法导入":
				return "", err
			}
			if action == "fleet" || action == "rehearse" {
				return "", errors.New("未确认是否送达，请先在多机队列核对编号 " + job + "，避免重复派单")
			}
			return "", errors.New("操作未完成，请核对多机状态、版本和项目的提交记录")
		}
		return success, nil
	}
	return summary, execute, nil
}

func webFleetManualJobRef(value string) (batchID, jobID string, ok bool) {
	batchID, jobID, ok = strings.Cut(value, ":")
	return batchID, jobID, ok && clusterHex16.MatchString(batchID) && clusterHex16.MatchString(jobID)
}

func webFleetSchedulerReady(nodes []string) (string, error) {
	scheduler, err := readMap(dataPath("cluster", "scheduler.json"))
	primary := str(scheduler["primary"])
	if err != nil || !contains(nodes, primary) {
		return "", errors.New("常驻调度器未配置，请先完成多机设置")
	}
	return primary, nil
}

func webFleetPrimaryMatches(expected string) bool {
	if expected == "" {
		return true
	}
	scheduler, err := readMap(dataPath("cluster", "scheduler.json"))
	return err == nil && str(scheduler["primary"]) == expected
}
