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

type webCodexRolloutEvent struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		DurationMS json.Number `json:"duration_ms"`
		Type       string      `json:"type"`
		Name       string      `json:"name"`
		Info       struct {
			TotalTokenUsage struct {
				TotalTokens  json.Number `json:"total_tokens"`
				InputTokens  json.Number `json:"input_tokens"`
				OutputTokens json.Number `json:"output_tokens"`
			} `json:"total_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

type webCodexRolloutSummary struct {
	progress M
	started  bool
	finished bool
}

type webCodexRolloutRead struct {
	path    string
	summary webCodexRolloutSummary
}

var webCodexOpenFileDetector = webCodexDetectOpenFiles

func webCodexOverview() (M, error) {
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

	type candidate struct {
		row     M
		session webCodexSession
		updated int64
		thread  string
	}
	candidates := make([]candidate, 0, len(accounts)*webCodexPerAccountLimit)
	for _, account := range accounts {
		records, readErr := webCodexReadAccount(account, openFiles)
		if readErr != nil {
			unavailable++
			continue
		}
		accountUnavailable := false
		for _, record := range records {
			rollout, rolloutErr := webCodexReadRollout(record.account.Home, record.rollout)
			if rolloutErr != nil {
				accountUnavailable = true
			}
			opaque := webCodexOpaqueID(record.account.Home, record.thread)
			open := rolloutErr == nil && openFiles[rollout.path]
			managed := webCodexManaged(opaque)
			phase := "unknown"
			if managed {
				phase = "managed"
			} else if open {
				phase = "open"
			} else if openErr == nil && rolloutErr == nil && rollout.summary.finished {
				phase = "idle"
			}
			dir := webCodexInternalDir(record.cwd)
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
			project := "项目"
			if dir != "" {
				project = cleanUI(filepath.Base(dir))
				if project == "" || project == "." || project == string(filepath.Separator) {
					project = "项目"
				}
			}
			row := M{
				"id":       opaque,
				"account":  record.account.ID,
				"project":  project,
				"source":   record.source,
				"model":    webCodexModelLabel(record.model),
				"phase":    phase,
				"actions":  actions,
				"progress": progress,
			}
			candidates = append(candidates, candidate{
				row: row,
				session: webCodexSession{
					id: opaque, thread: record.thread, home: record.account.Home,
					dir: dir, phase: phase, account: record.account.ID,
				},
				updated: record.updated,
				thread:  record.thread,
			})
		}
		if accountUnavailable {
			unavailable++
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		iOpen := candidates[i].session.phase == "open" || candidates[i].session.phase == "managed"
		jOpen := candidates[j].session.phase == "open" || candidates[j].session.phase == "managed"
		if iOpen != jOpen {
			return iOpen
		}
		if candidates[i].updated != candidates[j].updated {
			return candidates[i].updated > candidates[j].updated
		}
		return candidates[i].session.account < candidates[j].session.account
	})
	seen := make(map[string]bool, len(candidates))
	sessions := make([]M, 0, len(candidates))
	for _, item := range candidates {
		if item.thread == "" || seen[item.thread] {
			continue
		}
		seen[item.thread] = true
		sessions = append(sessions, item.row)
	}
	return M{"sessions": sessions, "unavailable": unavailable, "detection_unavailable": openErr != nil}, nil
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
			rollout, rolloutErr := webCodexReadRollout(account.Home, record.rollout)
			managed := webCodexManaged(target)
			phase := "unknown"
			if managed {
				phase = "managed"
			} else if rolloutErr == nil && openFiles[rollout.path] {
				phase = "open"
			} else if openErr == nil && rolloutErr == nil && rollout.summary.finished {
				phase = "idle"
			}
			return webCodexSession{
				id: target, thread: record.thread, home: account.Home,
				dir: webCodexInternalDir(record.cwd), phase: phase, account: account.ID,
			}, nil
		}
	}
	return webCodexSession{}, errors.New("Codex 会话不可用")
}

func webCodexReadAccount(account routerAccount, openFiles map[string]bool) ([]webCodexRecord, error) {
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
	defer db.Close()
	// Long-running sessions may have older metadata than the recent history.
	// Include matching open rollouts before limiting recent user sessions.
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
	args = append(args, webCodexPerAccountLimit+len(args))
	rows, err := db.Query(query+"updated_at DESC LIMIT ?", args...)
	if err != nil {
		return nil, errors.New("Codex 状态库不可用")
	}
	defer rows.Close()
	records := make([]webCodexRecord, 0, webCodexPerAccountLimit)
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
	invalid := webCodexRolloutRead{summary: webCodexRolloutSummary{progress: M{"events": []any{}}}}
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\r\n") {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	base := filepath.Join(home, "sessions")
	baseInfo, err := os.Lstat(base)
	if err != nil || !baseInfo.IsDir() {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	baseResolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	candidate := rawPath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(home, candidate)
	}
	if !filepath.IsAbs(candidate) {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	candidate = filepath.Clean(candidate)
	info, err := os.Lstat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	rel, err := filepath.Rel(baseResolved, resolved)
	if err != nil || !filepath.IsLocal(rel) || rel == "." || !strings.EqualFold(filepath.Ext(rel), ".jsonl") {
		return invalid, errors.New("Codex 会话记录不可用")
	}
	summary, err := webCodexReadRolloutTail(candidate, info.Size())
	if err != nil {
		return invalid, err
	}
	return webCodexRolloutRead{path: resolved, summary: summary}, nil
}

func webCodexReadRolloutTail(path string, size int64) (webCodexRolloutSummary, error) {
	progress := M{"events": []any{}, "updated": int64(0), "tokens": nil, "input": nil, "output": nil}
	summary := webCodexRolloutSummary{progress: progress}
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
	var tokens, input, output any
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
		if event.Type == "event_msg" {
			switch kind {
			case "task_started":
				summary.started = true
				summary.finished = false
				startedAt = at
				activity = "任务进行中"
				webCodexAppendProgress(&events, at, activity)
			case "task_complete":
				if duration, ok := webCodexJSONInt(event.Payload.DurationMS); ok && duration > 0 && duration/1000 < at {
					startedAt = at - duration/1000
				}
				summary.started = true
				summary.finished = true
				activity = "任务已完成"
				webCodexAppendProgress(&events, at, activity)
			case "turn_aborted":
				summary.started = true
				summary.finished = true
				activity = "任务已停止"
				webCodexAppendProgress(&events, at, activity)
			case "token_count":
				total := event.Payload.Info.TotalTokenUsage
				if n, ok := webCodexJSONInt(total.TotalTokens); ok {
					tokens = n
				}
				if n, ok := webCodexJSONInt(total.InputTokens); ok {
					input = n
				}
				if n, ok := webCodexJSONInt(total.OutputTokens); ok {
					output = n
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
	progress["tokens"] = tokens
	progress["input"] = input
	progress["output"] = output
	progress["activity"] = activity
	progress["events"] = events
	return summary, nil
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
	case "shell", "exec_command", "bash", "terminal":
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
	return M{
		"started":  nil,
		"updated":  record.updated,
		"elapsed":  nil,
		"tokens":   tokens,
		"input":    nil,
		"output":   nil,
		"activity": activity,
		"events":   []any{},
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
