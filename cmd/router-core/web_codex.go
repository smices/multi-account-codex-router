package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	webCodexPerAccountLimit = 40
	webCodexAccountLimit    = 32
	webCodexTailLimit       = 256 << 10
	webCodexProgressLimit   = 20
	webCodexProcessTimeout  = 2 * time.Second
	webCodexProcessOutLimit = 8 << 20
)

type webCodexSession struct {
	id, thread, home, dir, phase string
	account                      int
}

type webCodexRecord struct {
	account              routerAccount
	thread, rollout, cwd string
	created, updated     int64
	tokens               int64
	source, model        string
}

type webCodexTokenUsage struct {
	InputTokens           json.Number `json:"input_tokens"`
	CachedInputTokens     json.Number `json:"cached_input_tokens"`
	OutputTokens          json.Number `json:"output_tokens"`
	ReasoningOutputTokens json.Number `json:"reasoning_output_tokens"`
	TotalTokens           json.Number `json:"total_tokens"`
}

type webCodexRolloutEvent struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		DurationMS       json.Number         `json:"duration_ms"`
		Type             string              `json:"type"`
		Name             string              `json:"name"`
		TurnID           string              `json:"turn_id"`
		ResponseID       string              `json:"response_id"`
		Model            string              `json:"model"`
		Effort           string              `json:"effort"`
		ServiceTier      string              `json:"service_tier"`
		TurnTokenUsage   *webCodexTokenUsage `json:"turn_token_usage"`
		ThreadTokenUsage *webCodexTokenUsage `json:"thread_token_usage"`
		Info             struct {
			TotalTokenUsage webCodexTokenUsage `json:"total_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

type webCodexRolloutSummary struct {
	progress M
	started  bool
	finished bool
	result   string
}

type webCodexRolloutRead struct {
	path    string
	summary webCodexRolloutSummary
}

var webCodexOpenFileDetector = webCodexDetectOpenFiles

func webCodexOverview() (M, error) {
	return webCodexOverviewWithQuery(webCodexSessionQuery{})
}

func webCodexOverviewWithQuery(query webCodexSessionQuery) (M, error) {
	_, accounts, err := readAccountConfig()
	if err != nil {
		return nil, errors.New("Codex 账号配置暂不可用")
	}
	openFiles, openErr := webCodexOpenFileDetector()
	unavailable := 0
	if openErr != nil {
		openFiles = map[string]bool{}
	}
	if len(accounts) > webCodexAccountLimit {
		unavailable += len(accounts) - webCodexAccountLimit
		accounts = accounts[:webCodexAccountLimit]
	}
	if webCodexCanPageBeforeRollouts(query) {
		return webCodexFastOverview(query, accounts, openFiles, openErr, unavailable)
	}

	type candidate struct {
		row    M
		thread string
	}
	candidates := make([]candidate, 0, len(accounts)*webCodexPerAccountLimit)
	for _, account := range accounts {
		records, readErr := webCodexReadAccount(account, openFiles)
		if readErr != nil {
			unavailable++
			continue
		}
		familyChecks := map[string]webCodexFamilyResult{}
		if openErr == nil {
			threads := make([]string, 0, len(records))
			for _, record := range records {
				threads = append(threads, record.thread)
			}
			familyChecks = webCodexInspectFamilies(account, threads, openFiles)
		}
		accountUnavailable := false
		for _, record := range records {
			rollout, rolloutErr := webCodexReadRollout(record.account.Home, record.rollout)
			if rolloutErr != nil {
				accountUnavailable = true
			}
			opaque := webCodexOpaqueID(record.account.Home, record.thread)
			row := webCodexOverviewRow(record, opaque, rollout, rolloutErr, openFiles, openErr, familyChecks[record.thread])
			candidates = append(candidates, candidate{
				row: row, thread: record.thread,
			})
		}
		if accountUnavailable {
			unavailable++
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return webCodexSessionLess(candidates[i].row, candidates[j].row, query.Sort)
	})
	seen := make(map[string]bool, len(candidates))
	sessions := make([]M, 0, len(candidates))
	projects := map[string]bool{}
	models := map[string]bool{}
	accountsInSessions := map[int]bool{}
	for _, item := range candidates {
		if item.thread == "" || seen[item.thread] {
			continue
		}
		seen[item.thread] = true
		row := item.row
		projects[str(row["project"])] = true
		models[str(row["model"])] = true
		accountsInSessions[int(num(row["account"]))] = true
		if !query.matches(row) {
			continue
		}
		sessions = append(sessions, row)
	}
	webCodexSortSessionRows(sessions, query.Sort)
	total := len(sessions)
	pageSize := query.Limit
	if pageSize < 1 || pageSize > webCodexSessionPageLimit {
		pageSize = webCodexSessionPageDefault
	}
	offset := min(max(0, query.Offset), total)
	// Deletion can remove the last page while it is selected.
	if offset == total && total > 0 {
		offset = (total - 1) / pageSize * pageSize
	}
	end := min(total, offset+pageSize)
	page := append([]M{}, sessions[offset:end]...)
	return M{
		"sessions": page, "total": total, "offset": offset,
		"nextOffset": func() any {
			if end < total {
				return end
			}
			return nil
		}(),
		"filters": M{
			"projects": webCodexSortedStrings(projects),
			"models":   webCodexSortedStrings(models),
			"accounts": webCodexSortedInts(accountsInSessions),
		},
		"unavailable": unavailable, "detection_unavailable": openErr != nil,
	}, nil
}

type webCodexPageCandidate struct {
	record webCodexRecord
	id     string
	path   string
	active bool
	family webCodexFamilyResult
}

func webCodexCanPageBeforeRollouts(query webCodexSessionQuery) bool {
	sortBy := query.Sort
	if sortBy == "" {
		sortBy = "recent"
	}
	return query.Query == "" && len(query.Statuses) == 0 && len(query.Results) == 0 &&
		!query.LiveOnly && query.Deletion == "" && len(query.Models) == 0 &&
		!query.CompletedDeletable && (sortBy == "recent" || sortBy == "created")
}

func webCodexProjectName(cwd string) string {
	dir := webCodexInternalDir(cwd)
	if dir == "" {
		return "项目"
	}
	project := cleanUI(filepath.Base(dir))
	if project == "" || project == "." || project == string(filepath.Separator) {
		return "项目"
	}
	return project
}

func webCodexFastOverview(query webCodexSessionQuery, accounts []routerAccount, openFiles map[string]bool, openErr error, unavailable int) (M, error) {
	candidates := make([]webCodexPageCandidate, 0)
	for _, account := range accounts {
		records, err := webCodexReadAccount(account, openFiles)
		if err != nil {
			unavailable++
			continue
		}
		group := make([]webCodexPageCandidate, 0, len(records))
		threads := make([]string, 0, len(records))
		accountUnreadable := false
		for _, record := range records {
			path, _, pathErr := webCodexResolveRollout(record.account.Home, record.rollout)
			if pathErr != nil {
				accountUnreadable = true
			}
			opaque := webCodexOpaqueID(record.account.Home, record.thread)
			run := webCodexRunning(opaque)
			candidate := webCodexPageCandidate{record: record, id: opaque, path: path}
			candidate.active = run != nil || pathErr == nil && openFiles[path]
			group = append(group, candidate)
			threads = append(threads, record.thread)
		}
		if openErr == nil && query.Sort != "created" {
			families := webCodexInspectFamilies(account, threads, openFiles)
			for index := range group {
				group[index].family = families[group[index].record.thread]
				if errors.Is(group[index].family.err, errDeleteBusy) {
					rollout, rolloutErr := webCodexReadRollout(group[index].record.account.Home, group[index].record.rollout)
					if rolloutErr != nil {
						accountUnreadable = true
						continue
					}
					if rollout.summary.finished {
						group[index].active = true
					}
				}
			}
		}
		if accountUnreadable {
			unavailable++
		}
		candidates = append(candidates, group...)
	}
	sortBy := query.Sort
	if sortBy == "" {
		sortBy = "recent"
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if sortBy == "recent" && left.active != right.active {
			return left.active
		}
		leftValue, rightValue := left.record.updated, right.record.updated
		if sortBy == "created" {
			leftValue, rightValue = left.record.created, right.record.created
		}
		if leftValue != rightValue {
			return leftValue > rightValue
		}
		if left.record.updated != right.record.updated {
			return left.record.updated > right.record.updated
		}
		if left.record.account.ID != right.record.account.ID {
			return left.record.account.ID < right.record.account.ID
		}
		return left.record.thread < right.record.thread
	})
	seen := make(map[string]bool, len(candidates))
	unique := make([]webCodexPageCandidate, 0, len(candidates))
	projects, models, accountSet := map[string]bool{}, map[string]bool{}, map[int]bool{}
	for _, candidate := range candidates {
		if candidate.record.thread == "" || seen[candidate.record.thread] {
			continue
		}
		seen[candidate.record.thread] = true
		projects[webCodexProjectName(candidate.record.cwd)] = true
		if candidate.record.model != "" {
			models[candidate.record.model] = true
		}
		accountSet[candidate.record.account.ID] = true
		project := webCodexProjectName(candidate.record.cwd)
		if len(query.Accounts) > 0 && !containsInt(query.Accounts, candidate.record.account.ID) ||
			len(query.Projects) > 0 && !webCodexContains(query.Projects, project) ||
			query.fromTime > 0 && candidate.record.created < query.fromTime ||
			query.toTime > 0 && candidate.record.created >= query.toTime {
			continue
		}
		unique = append(unique, candidate)
	}
	total := len(unique)
	pageSize := query.Limit
	if pageSize < 1 || pageSize > webCodexSessionPageLimit {
		pageSize = webCodexSessionPageDefault
	}
	offset := min(max(0, query.Offset), total)
	if offset == total && total > 0 {
		offset = (total - 1) / pageSize * pageSize
	}
	end := min(total, offset+pageSize)
	pageCandidates := unique[offset:end]
	pageFamilies := map[int]map[string]webCodexFamilyResult{}
	if openErr == nil && query.Sort == "created" {
		byAccount := map[int][]string{}
		byID := map[int]routerAccount{}
		for _, candidate := range pageCandidates {
			byAccount[candidate.record.account.ID] = append(byAccount[candidate.record.account.ID], candidate.record.thread)
			byID[candidate.record.account.ID] = candidate.record.account
		}
		for id, threads := range byAccount {
			pageFamilies[id] = webCodexInspectFamilies(byID[id], threads, openFiles)
		}
	}
	page := make([]M, 0, len(pageCandidates))
	for _, candidate := range pageCandidates {
		rollout, rolloutErr := webCodexReadRollout(candidate.record.account.Home, candidate.record.rollout)
		family := candidate.family
		if found := pageFamilies[candidate.record.account.ID][candidate.record.thread]; found.files != nil || found.err != nil {
			family = found
		}
		row := webCodexOverviewRow(candidate.record, candidate.id, rollout, rolloutErr, openFiles, openErr, family)
		page = append(page, row)
	}
	return M{
		"sessions": page, "total": total, "offset": offset,
		"nextOffset": func() any {
			if end < total {
				return end
			}
			return nil
		}(),
		"filters": M{
			"projects": webCodexSortedStrings(projects),
			"models":   webCodexSortedStrings(models),
			"accounts": webCodexSortedInts(accountSet),
		},
		"unavailable": unavailable, "detection_unavailable": openErr != nil,
	}, nil
}

func containsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func webCodexOverviewRow(record webCodexRecord, opaque string, rollout webCodexRolloutRead, rolloutErr error, openFiles map[string]bool, openErr error, family webCodexFamilyResult) M {
	dir := webCodexInternalDir(record.cwd)
	open := rolloutErr == nil && openFiles[rollout.path]
	run := webCodexRunning(opaque)
	managed := run != nil
	phase := "unknown"
	if managed {
		phase = "managed"
	} else if open {
		phase = "open"
	} else if openErr == nil && rolloutErr == nil && rollout.summary.finished {
		phase = "idle"
	}
	activeAccount := !record.account.Paused && webCodexHasAuth(record.account.Home) && dir != ""
	actions := make([]string, 0, 3)
	if managed {
		actions = append(actions, "codex-stop")
	} else if activeAccount {
		switch phase {
		case "idle":
			actions = append(actions, "codex-resume")
		case "open", "unknown":
			actions = append(actions, "codex-queue")
		}
	}
	progress := webCodexProgressForRecord(rollout.summary.progress, record, (phase == "open" || phase == "managed") && !rollout.summary.finished)
	if rolloutErr != nil {
		progress = webCodexEmptyProgress(record)
	}
	model := webCodexTurnModel(progress, record.model)
	project := webCodexProjectName(record.cwd)
	reason := webDeleteDisabled(phase, openErr)
	status := phase
	if reason == "" {
		if family.err != nil {
			if errors.Is(family.err, errDeleteBusy) {
				reason = "会话或子会话仍在使用，请先退出后刷新"
				if phase == "idle" {
					status = "child-active"
					actions = []string{}
				}
			} else {
				reason = "无法核对会话及子会话，请刷新后重试"
				if phase == "idle" {
					status = "unknown"
					actions = []string{}
				}
			}
		} else if family.files == nil {
			reason = "无法核对会话及子会话，请刷新后重试"
			if phase == "idle" {
				status = "unknown"
				actions = []string{}
			}
		}
	}
	result := rollout.summary.result
	if rolloutErr != nil {
		result = "unknown"
	}
	row := M{
		"canDelete": reason == "", "deleteReason": reason,
		"id": opaque, "account": record.account.ID, "project": project,
		"source": record.source, "model": model, "phase": phase,
		"status": status, "result": result, "created": record.created,
		"updated": record.updated, "duration": progress["elapsed"],
		"actions": actions, "progress": progress,
	}
	if managed && run.terminal != "" {
		row["terminal"] = run.terminal
		row["actions"] = []string{}
	}
	return row
}

func webCodexFind(target string) (webCodexSession, error) {
	if !webCodexValidOpaqueID(target) {
		return webCodexSession{}, errors.New("Codex 会话不可用")
	}
	_, accounts, err := readAccountConfig()
	if err != nil {
		return webCodexSession{}, errors.New("Codex 会话不可用")
	}
	openFiles, openErr := webCodexOpenFileDetector()
	if openErr != nil {
		openFiles = map[string]bool{}
	}
	if len(accounts) > webCodexAccountLimit {
		accounts = accounts[:webCodexAccountLimit]
	}
	for _, account := range accounts {
		records, readErr := webCodexReadAccount(account, openFiles)
		if readErr != nil {
			continue
		}
		for _, record := range records {
			if webCodexOpaqueID(account.Home, record.thread) != target {
				continue
			}
			rollout, rolloutErr := webCodexReadRolloutFresh(account.Home, record.rollout)
			managed := webCodexManaged(target)
			phase := "unknown"
			if managed {
				phase = "managed"
			} else if rolloutErr == nil && openFiles[rollout.path] {
				phase = "open"
			} else if openErr == nil && rolloutErr == nil && rollout.summary.finished {
				phase = "idle"
				// Confirmation can arrive after a child started or its index
				// became unreadable. UI action lists are not an authority.
				d := sessionDeletion{account: record.account, id: target, thread: record.thread}
				if err := d.inspect(openFiles); err != nil {
					phase = "protected"
				}
			}
			return webCodexSession{
				id: target, thread: record.thread, home: account.Home,
				dir: webCodexInternalDir(record.cwd), phase: phase, account: account.ID,
			}, nil
		}
	}
	return webCodexSession{}, errors.New("Codex 会话不可用")
}

func webCodexDB(account routerAccount) (*sql.DB, error) {
	dbPath, err := webCodexStatePath(account)
	if err != nil {
		return nil, err
	}
	dbURL := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)"}
	db, err := sql.Open("sqlite", dbURL.String())
	if err != nil {
		return nil, errors.New("Codex 状态库不可用")
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func webCodexReadAccount(account routerAccount, openFiles map[string]bool) ([]webCodexRecord, error) {
	db, err := webCodexDB(account)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// Long-running sessions may have older metadata than the recent history.
	// Prioritize matching open rollouts before the combined overview sort.
	query := `SELECT id, rollout_path, created_at, updated_at, source, cwd, tokens_used, model
 FROM threads WHERE COALESCE(archived,0)=0 AND COALESCE(source,'') NOT LIKE '%subagent%' ORDER BY `
	args := []any{}
	if root, e := filepath.EvalSymlinks(filepath.Join(account.Home, "sessions")); e == nil {
		for path := range openFiles {
			if len(args) >= 128 {
				break
			}
			if !strings.HasSuffix(path, ".jsonl") || !strings.HasPrefix(path, root+string(filepath.Separator)) {
				continue
			}
			args = append(args, filepath.Join(account.Home, "sessions", strings.TrimPrefix(path, root+string(filepath.Separator))))
		}
	}
	if len(args) > 0 {
		query += "rollout_path IN (" + strings.Repeat("?,", len(args)-1) + "?) DESC, "
	}
	rows, err := db.Query(query+"updated_at DESC, id ASC", args...)
	if err != nil {
		return nil, errors.New("Codex 状态库不可用")
	}
	defer rows.Close()
	records := make([]webCodexRecord, 0)
	for rows.Next() {
		var id, rollout, source, cwd, model sql.NullString
		var created, updated, tokens any
		if err := rows.Scan(&id, &rollout, &created, &updated, &source, &cwd, &tokens, &model); err != nil {
			return nil, errors.New("Codex 状态库不可用")
		}
		thread := strings.TrimSpace(id.String)
		if !webThreadID.MatchString(thread) {
			continue
		}
		rolloutPath := strings.TrimSpace(rollout.String)
		if webCodexIsSubagent(source.String, rolloutPath) {
			continue
		}
		src := strings.ToLower(strings.TrimSpace(source.String))
		if src != "cli" && src != "exec" && src != "vscode" {
			src = "cli"
		}
		records = append(records, webCodexRecord{
			account: account,
			thread:  thread,
			rollout: rolloutPath,
			created: webCodexSQLiteInt(created),
			updated: webCodexSQLiteInt(updated),
			tokens:  webCodexSQLiteInt(tokens),
			source:  src,
			cwd:     strings.TrimSpace(cwd.String),
			model:   strings.TrimSpace(model.String),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("Codex 状态库不可用")
	}
	return records, nil
}

func webCodexStatePath(account routerAccount) (string, error) {
	expectedHome := accountHome(account.ID)
	if account.ID < 1 || filepath.Clean(account.Home) != filepath.Clean(expectedHome) {
		return "", errors.New("Codex 账号目录无效")
	}
	home, err := filepath.EvalSymlinks(account.Home)
	expectedResolved, expectedErr := filepath.EvalSymlinks(expectedHome)
	if err != nil || expectedErr != nil || home != expectedResolved {
		return "", errors.New("Codex 账号目录无效")
	}
	path := filepath.Join(home, "state_5.sqlite")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("Codex 状态库不可用")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", errors.New("Codex 状态库不可用")
	}
	return path, nil
}

func webCodexReadRollout(home, rawPath string) (webCodexRolloutRead, error) {
	return webCodexReadRolloutWithCache(home, rawPath, true)
}

func webCodexReadRolloutFresh(home, rawPath string) (webCodexRolloutRead, error) {
	return webCodexReadRolloutWithCache(home, rawPath, false)
}

func webCodexReadRolloutWithCache(home, rawPath string, useCache bool) (webCodexRolloutRead, error) {
	invalid := webCodexRolloutRead{summary: webCodexRolloutSummary{progress: M{"events": []any{}}}}
	resolved, info, err := webCodexResolveRollout(home, rawPath)
	if err != nil {
		return invalid, err
	}
	if useCache {
		if metrics, ok := webCodexRolloutCache.get(resolved, info); ok {
			return webCodexRolloutRead{path: resolved, summary: metrics.summary()}, nil
		}
	}
	webCodexRolloutCache.noteParseRead()
	summary, err := webCodexReadRolloutTail(resolved, info.Size())
	if err != nil {
		return invalid, err
	}
	if after, statErr := os.Lstat(resolved); statErr == nil && after.Mode().IsRegular() && os.SameFile(info, after) && info.Size() == after.Size() && info.ModTime().Equal(after.ModTime()) {
		webCodexRolloutCache.put(resolved, after, webCodexMetricsFromSummary(summary))
	}
	return webCodexRolloutRead{path: resolved, summary: summary}, nil
}

func webCodexResolveRollout(home, rawPath string) (string, os.FileInfo, error) {
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\r\n") {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	base := filepath.Join(home, "sessions")
	baseInfo, err := os.Lstat(base)
	if err != nil || !baseInfo.IsDir() {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	baseResolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	candidate := rawPath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(home, candidate)
	}
	if !filepath.IsAbs(candidate) {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	candidate = filepath.Clean(candidate)
	info, err := os.Lstat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	rel, err := filepath.Rel(baseResolved, resolved)
	if err != nil || !filepath.IsLocal(rel) || rel == "." || !strings.EqualFold(filepath.Ext(rel), ".jsonl") {
		return "", nil, errors.New("Codex 会话记录不可用")
	}
	return resolved, info, nil
}

func webCodexReadRolloutTail(path string, size int64) (webCodexRolloutSummary, error) {
	progress := M{"events": []any{}, "updated": int64(0), "tokens": nil, "input": nil, "output": nil, "turn": M{}}
	summary := webCodexRolloutSummary{progress: progress, result: "unknown"}
	f, err := os.Open(path)
	if err != nil {
		return summary, errors.New("Codex 会话记录不可用")
	}
	defer f.Close()
	start := max(int64(0), size-webCodexTailLimit)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return summary, errors.New("Codex 会话记录不可用")
	}
	buf := make([]byte, min(size-start, int64(webCodexTailLimit)))
	if _, err := io.ReadFull(f, buf); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return summary, errors.New("Codex 会话记录不可用")
	}
	if start > 0 {
		if newline := bytes.IndexByte(buf, '\n'); newline >= 0 {
			buf = buf[newline+1:]
		} else {
			return summary, nil
		}
	}
	var lastCumulative webCodexTokenUsage
	hasCumulative := false
	var legacyBaseline webCodexTokenUsage
	hasLegacyBaseline := false
	var turnUsage webCodexTokenUsage
	turnUsageSource := 0
	turnStartedAt := int64(0)
	turnWasStarted := false
	turnFinished := false
	turnElapsed := float64(0)
	hasTurnElapsed := false
	turnID := ""
	turnModel, turnEffort, turnSpeed := "", "", ""
	responseIDs := map[string]bool{}
	turnRequests := 0
	turnRecordsSeen := false
	var activity string
	var startedAt int64
	var updatedAt int64
	events := make([]any, 0, webCodexProgressLimit)
	scanner := bufio.NewScanner(bytes.NewReader(buf))
	scanner.Buffer(make([]byte, 4096), webCodexTailLimit)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || len(line) > webCodexTailLimit {
			continue
		}
		var event webCodexRolloutEvent
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()
		if decoder.Decode(&event) != nil {
			continue
		}
		at := webCodexEventTime(event.Timestamp)
		if at > 0 && (!summary.finished || event.Payload.Type == "task_started") {
			updatedAt = at
		}
		kind := event.Payload.Type
		if event.Type == "error" || event.Type == "turn_failed" || event.Type == "task_failed" {
			summary.started = true
			summary.finished = true
			summary.result = "failed"
			turnFinished = true
			activity = "任务失败"
			webCodexAppendProgress(&events, at, activity)
		}
		if event.Type == "event_msg" {
			if kind != "task_started" && !webCodexTurnMatches(turnID, event.Payload.TurnID) {
				continue
			}
			switch kind {
			case "task_started":
				summary.started = true
				summary.finished = false
				summary.result = "running"
				startedAt = at
				turnStartedAt = at
				turnWasStarted = true
				turnFinished = false
				turnElapsed = 0
				hasTurnElapsed = false
				turnID = strings.TrimSpace(event.Payload.TurnID)
				turnUsage = webCodexTokenUsage{}
				turnUsageSource = 0
				turnModel, turnEffort, turnSpeed = "", "", ""
				responseIDs = map[string]bool{}
				turnRequests = 0
				turnRecordsSeen = false
				legacyBaseline = lastCumulative
				hasLegacyBaseline = hasCumulative
				activity = "任务进行中"
				webCodexAppendProgress(&events, at, activity)
			case "task_complete":
				if duration, ok := webCodexJSONInt(event.Payload.DurationMS); ok {
					turnElapsed = float64(duration) / 1000
					hasTurnElapsed = true
				} else if turnStartedAt > 0 && at >= turnStartedAt {
					turnElapsed = float64(at - turnStartedAt)
					hasTurnElapsed = true
				}
				if duration, ok := webCodexJSONInt(event.Payload.DurationMS); ok && duration/1000 < at {
					startedAt = at - duration/1000
				}
				turnFinished = true
				summary.started = true
				summary.finished = true
				summary.result = "completed"
				activity = "任务已完成"
				webCodexAppendProgress(&events, at, activity)
			case "turn_aborted":
				summary.started = true
				summary.finished = true
				summary.result = "stopped"
				turnFinished = true
				if turnStartedAt > 0 && at >= turnStartedAt {
					turnElapsed = float64(at - turnStartedAt)
					hasTurnElapsed = true
				}
				activity = "任务已停止"
				webCodexAppendProgress(&events, at, activity)
			case "turn_failed", "task_failed", "task_error", "error":
				summary.started = true
				summary.finished = true
				summary.result = "failed"
				turnFinished = true
				if turnStartedAt > 0 && at >= turnStartedAt {
					turnElapsed = float64(at - turnStartedAt)
					hasTurnElapsed = true
				}
				activity = "任务失败"
				webCodexAppendProgress(&events, at, activity)
			case "token_count":
				usage := event.Payload.Info.TotalTokenUsage
				webCodexApplySessionUsage(progress, usage)
				webCodexMergeUsage(&lastCumulative, usage)
				hasCumulative = hasCumulative || webCodexUsageHasValues(usage)
				if turnWasStarted && hasLegacyBaseline && turnUsageSource < 2 {
					delta := webCodexUsageDifference(usage, legacyBaseline)
					if webCodexUsageHasValues(delta) {
						turnUsage = delta
						turnUsageSource = 1
					}
				}
			}
		}
		if event.Type == "turn_context" {
			candidateTurnID := strings.TrimSpace(event.Payload.TurnID)
			if webCodexTurnMatches(turnID, candidateTurnID) {
				if turnID == "" {
					turnID = candidateTurnID
				}
				if model := webCodexModelLabel(event.Payload.Model); model != "" {
					turnModel = model
				}
				if effort := webCodexTelemetryLabel(event.Payload.Effort); effort != "" {
					turnEffort = effort
				}
				if speed := webCodexTelemetryLabel(event.Payload.ServiceTier); speed != "" {
					turnSpeed = speed
				}
			}
		}
		if event.Type == "token_usage_record" {
			if event.Payload.ThreadTokenUsage != nil {
				webCodexApplySessionUsage(progress, *event.Payload.ThreadTokenUsage)
				webCodexMergeUsage(&lastCumulative, *event.Payload.ThreadTokenUsage)
				hasCumulative = hasCumulative || webCodexUsageHasValues(*event.Payload.ThreadTokenUsage)
			}
			candidateTurnID := strings.TrimSpace(event.Payload.TurnID)
			if webCodexTurnMatches(turnID, candidateTurnID) {
				if turnID == "" {
					turnID = candidateTurnID
				}
				turnRecordsSeen = true
				responseID := strings.TrimSpace(event.Payload.ResponseID)
				if len(responseID) > 0 && len(responseID) <= 256 {
					if !responseIDs[responseID] {
						responseIDs[responseID] = true
						turnRequests++
					}
				} else {
					turnRequests++
				}
				if event.Payload.TurnTokenUsage != nil {
					turnUsage = *event.Payload.TurnTokenUsage
					turnUsageSource = 2
				}
				if model := webCodexModelLabel(event.Payload.Model); model != "" {
					turnModel = model
				}
			}
		}
		if event.Type == "response_item" && (kind == "function_call" || kind == "custom_tool_call") {
			if category := webCodexToolCategory(event.Payload.Name); category != "" {
				activity = category
				webCodexAppendProgress(&events, at, activity)
			}
		}
	}
	if scanner.Err() != nil {
		return summary, errors.New("Codex 会话记录不可用")
	}
	progress["started"] = startedAt
	progress["updated"] = updatedAt
	if startedAt > 0 && updatedAt > 0 {
		progress["elapsed"] = max(int64(0), updatedAt-startedAt)
	} else {
		progress["elapsed"] = nil
	}
	progress["activity"] = activity
	progress["events"] = events

	turn := webCodexUsageMap(turnUsage)
	if turnModel != "" {
		turn["model"] = turnModel
	}
	if turnEffort != "" {
		turn["effort"] = turnEffort
	}
	if turnSpeed != "" {
		turn["speed"] = turnSpeed
	}
	if turnRecordsSeen {
		turn["requests"] = turnRequests
	}
	if turnStartedAt > 0 {
		if turnFinished && hasTurnElapsed {
			turn["elapsed"] = turnElapsed
		} else if !turnFinished {
			turn["elapsed"] = float64(max(int64(0), time.Now().Unix()-turnStartedAt))
		}
	} else if hasTurnElapsed {
		turn["elapsed"] = turnElapsed
	}
	progress["turn"] = turn
	return summary, nil
}

func webCodexUsageMap(usage webCodexTokenUsage) M {
	turn := M{}
	if value, ok := webCodexJSONInt(usage.TotalTokens); ok {
		turn["tokens"] = value
	}
	if value, ok := webCodexJSONInt(usage.InputTokens); ok {
		turn["input"] = value
	}
	if value, ok := webCodexJSONInt(usage.CachedInputTokens); ok {
		turn["cached"] = value
	}
	if value, ok := webCodexJSONInt(usage.OutputTokens); ok {
		turn["output"] = value
	}
	if value, ok := webCodexJSONInt(usage.ReasoningOutputTokens); ok {
		turn["reasoning"] = value
	}
	return turn
}

func webCodexApplySessionUsage(progress M, usage webCodexTokenUsage) {
	if value, ok := webCodexJSONInt(usage.TotalTokens); ok {
		progress["tokens"] = value
	}
	if value, ok := webCodexJSONInt(usage.InputTokens); ok {
		progress["input"] = value
	}
	if value, ok := webCodexJSONInt(usage.OutputTokens); ok {
		progress["output"] = value
	}
}

func webCodexMergeUsage(target *webCodexTokenUsage, source webCodexTokenUsage) {
	if source.InputTokens != "" {
		target.InputTokens = source.InputTokens
	}
	if source.CachedInputTokens != "" {
		target.CachedInputTokens = source.CachedInputTokens
	}
	if source.OutputTokens != "" {
		target.OutputTokens = source.OutputTokens
	}
	if source.ReasoningOutputTokens != "" {
		target.ReasoningOutputTokens = source.ReasoningOutputTokens
	}
	if source.TotalTokens != "" {
		target.TotalTokens = source.TotalTokens
	}
}

func webCodexUsageHasValues(usage webCodexTokenUsage) bool {
	_, total := webCodexJSONInt(usage.TotalTokens)
	_, input := webCodexJSONInt(usage.InputTokens)
	_, cached := webCodexJSONInt(usage.CachedInputTokens)
	_, output := webCodexJSONInt(usage.OutputTokens)
	_, reasoning := webCodexJSONInt(usage.ReasoningOutputTokens)
	return total || input || cached || output || reasoning
}

func webCodexUsageDifference(current, baseline webCodexTokenUsage) webCodexTokenUsage {
	var delta webCodexTokenUsage
	delta.TotalTokens = webCodexJSONDifference(current.TotalTokens, baseline.TotalTokens)
	delta.InputTokens = webCodexJSONDifference(current.InputTokens, baseline.InputTokens)
	delta.CachedInputTokens = webCodexJSONDifference(current.CachedInputTokens, baseline.CachedInputTokens)
	delta.OutputTokens = webCodexJSONDifference(current.OutputTokens, baseline.OutputTokens)
	delta.ReasoningOutputTokens = webCodexJSONDifference(current.ReasoningOutputTokens, baseline.ReasoningOutputTokens)
	return delta
}

func webCodexJSONDifference(current, baseline json.Number) json.Number {
	currentValue, currentOK := webCodexJSONInt(current)
	baselineValue, baselineOK := webCodexJSONInt(baseline)
	if !currentOK || !baselineOK || currentValue < baselineValue {
		return ""
	}
	return json.Number(strconv.FormatInt(currentValue-baselineValue, 10))
}

func webCodexTurnMatches(current, candidate string) bool {
	return current == "" || candidate == "" || current == candidate
}

func webCodexTelemetryLabel(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 32 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return ""
		}
	}
	return value
}

func webCodexAppendProgress(events *[]any, at int64, text string) {
	if text == "" {
		return
	}
	list := *events
	if len(list) > 0 && str(obj(list[len(list)-1])["text"]) == text {
		return
	}
	list = append(list, M{"at": at, "text": text})
	if len(list) > webCodexProgressLimit {
		list = list[len(list)-webCodexProgressLimit:]
	}
	*events = list
}

func webCodexToolCategory(name string) string {
	switch strings.ToLower(name) {
	case "exec", "functions.exec", "shell", "exec_command", "bash", "terminal":
		return "正在使用终端工具"
	case "apply_patch", "write_file", "edit_file":
		return "正在使用文件工具"
	case "browser", "browser_search", "browser_open":
		return "正在使用浏览器工具"
	case "":
		return ""
	default:
		return "正在使用其他工具"
	}
}

func webCodexEventTime(value string) int64 {
	if value == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0
	}
	return parsed.Unix()
}

func webCodexJSONInt(value json.Number) (int64, bool) {
	if value == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(value.String(), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func webCodexEmptyProgress(record webCodexRecord) M {
	activity := "缺少活动文件或无法读取"
	var tokens any
	if record.tokens > 0 {
		tokens = record.tokens
	}
	turn := M{}
	if model := webCodexModelLabel(record.model); model != "" {
		turn["model"] = model
	}
	return M{
		"started":  nil,
		"updated":  record.updated,
		"elapsed":  nil,
		"tokens":   tokens,
		"input":    nil,
		"output":   nil,
		"activity": activity,
		"events":   []any{},
		"turn":     turn,
	}
}

func webCodexProgressForRecord(progress M, record webCodexRecord, running bool) M {
	if progress == nil {
		progress = M{}
	}
	if num(progress["started"]) == 0 {
		progress["started"] = nil
	}
	if num(progress["updated"]) == 0 {
		progress["updated"] = record.updated
	}
	if progress["tokens"] == nil && record.tokens > 0 {
		progress["tokens"] = record.tokens
	}
	turn, ok := progress["turn"].(M)
	if !ok {
		turn = M{}
		progress["turn"] = turn
	}
	if str(turn["model"]) == "" {
		if model := webCodexModelLabel(record.model); model != "" {
			turn["model"] = model
		}
	}

	if str(progress["activity"]) == "" {
		progress["activity"] = "状态未知"
	}
	started := int64(num(progress["started"]))
	updated := int64(num(progress["updated"]))
	if started > 0 {
		if running {
			progress["elapsed"] = max(int64(0), time.Now().Unix()-started)
		} else if updated > 0 {
			progress["elapsed"] = max(int64(0), updated-started)
		}
	}
	return progress
}

func webCodexTurnModel(progress M, fallback string) string {
	if turn, ok := progress["turn"].(M); ok {
		if model := webCodexModelLabel(str(turn["model"])); model != "" {
			return model
		}
	}
	return webCodexModelLabel(fallback)
}

func webCodexOpaqueID(home, thread string) string {
	if home == "" || thread == "" {
		return ""
	}
	return digest(home + "\x00" + thread)[:24]
}

func webCodexValidOpaqueID(id string) bool {
	if len(id) != 24 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func webCodexIsSubagent(source, rollout string) bool {
	if strings.Contains(strings.ToLower(source), "subagent") {
		return true
	}
	for _, part := range strings.Split(filepath.ToSlash(rollout), "/") {
		if strings.EqualFold(part, "subagents") || strings.HasPrefix(strings.ToLower(part), "agent-") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(filepath.Base(rollout)), "subagent")
}

func webCodexSQLiteInt(value any) int64 {
	switch n := value.(type) {
	case int64:
		return max(int64(0), n)
	case int:
		return int64(max(0, n))
	case float64:
		if n >= 0 && n < float64(int64(^uint64(0)>>1)) {
			return int64(n)
		}
	case string:
		parsed, _ := strconv.ParseInt(n, 10, 64)
		return max(int64(0), parsed)
	case []byte:
		parsed, _ := strconv.ParseInt(string(n), 10, 64)
		return max(int64(0), parsed)
	}
	return 0
}

func webCodexProjectDir(cwd string) (string, bool) {
	if cwd == "" || !filepath.IsAbs(cwd) || strings.ContainsAny(cwd, "\x00\r\n") {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(cwd))
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	return resolved, err == nil && info.IsDir()
}

func webCodexInternalDir(cwd string) string {
	dir, ok := webCodexProjectDir(cwd)
	if !ok {
		return ""
	}
	return dir
}

func webCodexHasAuth(home string) bool {
	path := filepath.Join(home, "auth.json")
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func webCodexModelLabel(model string) string {
	model = strings.TrimSpace(model)
	if len(model) > 80 || model == "" {
		return ""
	}
	for _, r := range model {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return ""
		}
	}
	return model
}

func webCodexDetectOpenFiles() (map[string]bool, error) {
	path, err := exec.LookPath("lsof")
	if err != nil {
		return nil, errors.New("Codex 进程状态不可用")
	}
	uid := strconv.Itoa(os.Getuid())
	ctx, cancel := context.WithTimeout(context.Background(), webCodexProcessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-nP", "-a", "-u", uid, "-c", "codex", "-Fn")
	output, err := webCodexRunBounded(cmd, webCodexProcessOutLimit)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			if running, pgrepErr := webCodexHasProcess(uid); pgrepErr == nil && !running {
				return map[string]bool{}, nil
			}
		}
		return nil, errors.New("Codex 进程状态不可用")
	}
	open := map[string]bool{}
	for _, line := range strings.Split(string(output), "\n") {
		if strings.HasPrefix(line, "n") && len(line) > 1 && filepath.IsAbs(line[1:]) {
			open[filepath.Clean(line[1:])] = true
		}
	}
	return open, nil
}

func webCodexHasProcess(uid string) (bool, error) {
	path, err := exec.LookPath("pgrep")
	if err != nil {
		return false, errors.New("Codex 进程状态不可用")
	}
	ctx, cancel := context.WithTimeout(context.Background(), webCodexProcessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-x", "-u", uid, "codex")
	_, err = webCodexRunBounded(cmd, 4096)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, errors.New("Codex 进程状态不可用")
}

func webCodexRunBounded(cmd *exec.Cmd, limit int) ([]byte, error) {
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	var output bytes.Buffer
	_, readErr := io.Copy(&output, io.LimitReader(pipe, int64(limit)+1))
	if output.Len() > limit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("Codex 进程输出超出限制")
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil {
		return nil, waitErr
	}
	return output.Bytes(), nil
}
