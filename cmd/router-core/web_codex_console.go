package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	webCodexConsoleReadLimit   = 256 << 10
	webCodexConsoleLineLimit   = 64 << 10
	webCodexConsoleEntryLimit  = 120
	webCodexConsoleTextLimit   = 4096
	webCodexConsoleCursorLimit = 8192
)

type webCodexConsoleCursor struct {
	Version   int                          `json:"v"`
	Target    string                       `json:"target"`
	FileID    string                       `json:"file"`
	Offset    int64                        `json:"offset"`
	Anchor    string                       `json:"anchor,omitempty"`
	SkipLine  bool                         `json:"skip"`
	AgentSeen bool                         `json:"agent_seen,omitempty"`
	Pending   []webCodexConsolePendingCall `json:"pending,omitempty"`
}

type webCodexConsolePendingCall struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type webCodexConsoleParser struct {
	entries   []M
	agentSeen bool
	pending   map[string]string
	truncated bool
	at        int64
}

var webCodexConsolePatterns = struct {
	ansi         *regexp.Regexp
	credential   *regexp.Regexp
	bearer       *regexp.Regexp
	token        *regexp.Regexp
	privateKey   *regexp.Regexp
	userPath     *regexp.Regexp
	quotedPath   *regexp.Regexp
	absolutePath *regexp.Regexp
	homePath     *regexp.Regexp
	winPath      *regexp.Regexp
	urlCred      *regexp.Regexp
	jsonTool     *regexp.Regexp
}{
	ansi:         regexp.MustCompile("\\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\\a]*(?:\\a|\\x1b\\\\))"),
	credential:   regexp.MustCompile(`(?i)((?:\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|token|password|passwd|secret|credential|client[_-]?secret)\b|密码|密钥|令牌)["\']?\s*[=:：]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`),
	bearer:       regexp.MustCompile(`(?i)(\b(?:authorization\s*[:=]\s*)?bearer\s+)[A-Za-z0-9._~+/-]+=*`),
	token:        regexp.MustCompile(`(?i)\b(?:eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{12,}|ya29\.[A-Za-z0-9._-]{20,})\b`),
	privateKey:   regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	userPath:     regexp.MustCompile(`(?i)(?:/Users|/home|/root|/Volumes|/private/var/folders|/var/folders)/[^\s"'<>|&;]+`),
	quotedPath:   regexp.MustCompile(`(?i)(?:"(?:/Users|/home|/root|/Volumes|/private/var/folders|/var/folders)/[^"]*"|'(?:/Users|/home|/root|/Volumes|/private/var/folders|/var/folders)/[^']*')`),
	absolutePath: regexp.MustCompile(`/(?:[A-Za-z0-9._-]+)(?:/[A-Za-z0-9._-]+)+`),
	homePath:     regexp.MustCompile(`(?:~|\$HOME)(?:/[^\s"'<>|&;]*)?`),
	winPath:      regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\s"'<>|&;]+`),
	urlCred:      regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^/\s@]+@`),
	jsonTool:     regexp.MustCompile(`(?i)^(?:exec_command|functions\.exec(?:_command)?|apply_patch|write_stdin|read_file|write_file|browser|web_search|image_gen|mcp__[^\s]+)$`),
}

// webCodexConsole returns a bounded, incremental, redacted view of one local
// rollout. Browser supplied values are used only as opaque IDs and cursors;
// rollout paths always come from the account's local state database.
func webCodexConsole(target, cursor string) (M, error) {
	record, err := webCodexConsoleRecord(target, false)
	if err != nil {
		return nil, err
	}
	return webCodexConsoleForRecord(target, record, cursor)
}

// Resolve an opaque ID from the local index. An active watch additionally
// requires a verified open file or a workbench-managed process on attachment.
func webCodexConsoleRecord(target string, requireOpen bool) (webCodexRecord, error) {
	if !webCodexValidOpaqueID(target) {
		return webCodexRecord{}, errors.New("Codex 会话不可用")
	}
	_, accounts, err := readAccountConfig()
	if err != nil {
		return webCodexRecord{}, errors.New("Codex 会话不可用")
	}
	if len(accounts) > webCodexAccountLimit {
		accounts = accounts[:webCodexAccountLimit]
	}
	openFiles, detectErr := webCodexOpenFileDetector()
	if detectErr != nil {
		openFiles = map[string]bool{}
	} else if requireOpen {
		openFiles = webCodexWatchCanonicalOpenFiles(openFiles)
	}
	managed := requireOpen && webCodexManaged(target)
	for _, account := range accounts {
		rows, readErr := webCodexReadAccount(account, openFiles)
		if readErr != nil {
			continue
		}
		for _, record := range rows {
			if webCodexOpaqueID(account.Home, record.thread) != target {
				continue
			}
			if !requireOpen {
				return record, nil
			}
			path, _, pathErr := webCodexConsoleRolloutPath(record.account.Home, record.rollout)
			if pathErr != nil || !managed && (detectErr != nil || !openFiles[path]) {
				return webCodexRecord{}, errors.New("Codex 会话不可用")
			}
			record.rollout = path
			return record, nil
		}
	}
	return webCodexRecord{}, errors.New("Codex 会话不可用")
}

// webCodexConsoleForRecord reads an already resolved session without repeating
// account discovery. It keeps the same path, cursor and size checks as the
// public console read while allowing a watcher to pin one verified rollout.
func webCodexConsoleForRecord(target string, record webCodexRecord, cursor string) (M, error) {
	if !webCodexValidOpaqueID(target) {
		return nil, errors.New("Codex 会话不可用")
	}
	path, info, err := webCodexConsoleRolloutPath(record.account.Home, record.rollout)
	if err != nil {
		return nil, errors.New("Codex 会话记录不可用")
	}
	fileID := webCodexConsoleFileID(info)
	state, validCursor := webCodexConsoleDecodeCursor(cursor, target)
	reset := !validCursor || state.FileID != fileID || state.Offset < 0 || state.Offset > info.Size()
	if !reset && state.Anchor != "" {
		anchor, anchorErr := webCodexConsoleReadAnchor(path, info, state.Offset)
		if anchorErr != nil || anchor != state.Anchor {
			reset = true
		}
	}
	if reset {
		start := max(int64(0), info.Size()-webCodexConsoleReadLimit)
		state = webCodexConsoleCursor{Version: 1, Target: target, FileID: fileID, Offset: start, SkipLine: start > 0}
	}
	state.Version = 1
	state.Target = target
	state.FileID = fileID
	state.Pending = webCodexConsolePendingLimit(state.Pending)

	entries, next, truncated, err := webCodexConsoleRead(path, info, state)
	if err != nil {
		return nil, errors.New("Codex 会话记录不可用")
	}
	cursorValue := webCodexConsoleEncodeCursor(next)
	return M{
		"entries":   entries,
		"cursor":    cursorValue,
		"reset":     reset,
		"truncated": truncated,
	}, nil
}

func webCodexConsoleRolloutPath(home, rawPath string) (string, os.FileInfo, error) {
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\r\n") {
		return "", nil, errors.New("invalid rollout")
	}
	base := filepath.Join(home, "sessions")
	baseInfo, err := os.Lstat(base)
	if err != nil || !baseInfo.IsDir() || baseInfo.Mode()&os.ModeSymlink != 0 {
		return "", nil, errors.New("invalid session directory")
	}
	baseResolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", nil, errors.New("invalid session directory")
	}
	candidate := rawPath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(home, candidate)
	}
	candidate = filepath.Clean(candidate)
	info, err := os.Lstat(candidate)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", nil, errors.New("invalid rollout file")
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", nil, errors.New("invalid rollout file")
	}
	rel, err := filepath.Rel(baseResolved, resolved)
	if err != nil || rel == "." || !filepath.IsLocal(rel) || !strings.EqualFold(filepath.Ext(rel), ".jsonl") {
		return "", nil, errors.New("rollout outside session directory")
	}
	return resolved, info, nil
}

func webCodexConsoleFileID(info os.FileInfo) string {
	sys := reflect.ValueOf(info.Sys())
	if sys.IsValid() && sys.Kind() == reflect.Pointer && !sys.IsNil() {
		sys = sys.Elem()
	}
	get := func(names ...string) (string, bool) {
		if !sys.IsValid() || sys.Kind() != reflect.Struct {
			return "", false
		}
		for _, name := range names {
			field := sys.FieldByName(name)
			if field.IsValid() && (field.Kind() >= reflect.Int && field.Kind() <= reflect.Int64 || field.Kind() >= reflect.Uint && field.Kind() <= reflect.Uint64) {
				return fmt.Sprint(field.Interface()), true
			}
		}
		return "", false
	}
	dev, hasDev := get("Dev", "VolumeSerialNumber")
	ino, hasIno := get("Ino", "FileIndexHigh")
	if hasDev && hasIno {
		if high, ok := get("FileIndexHigh"); ok {
			if low, lowOK := get("FileIndexLow"); lowOK {
				ino += ":" + high + ":" + low
			}
		}
		return digest(fmt.Sprintf("%T:%s:%s", info.Sys(), dev, ino))[:32]
	}
	return digest(fmt.Sprintf("%s:%d", info.Name(), info.ModTime().UnixNano()))[:32]
}

// The cursor carries pending tool categories. Authenticate it so a client
// cannot relabel a different tool's output as shell output or rewind the tail.
var webConsoleCursorKey = []byte(randomHex(32))

func webConsoleCursorMAC(data []byte) []byte {
	mac := hmac.New(sha256.New, webConsoleCursorKey)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func webCodexConsoleDecodeCursor(raw, target string) (webCodexConsoleCursor, bool) {
	if raw == "" || len(raw) > webCodexConsoleCursorLimit {
		return webCodexConsoleCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) > webCodexConsoleCursorLimit || len(data) <= sha256.Size || !hmac.Equal(data[:sha256.Size], webConsoleCursorMAC(data[sha256.Size:])) {
		return webCodexConsoleCursor{}, false
	}
	var state webCodexConsoleCursor
	if err := json.Unmarshal(data[sha256.Size:], &state); err != nil || state.Version != 1 || state.Target != target || state.FileID == "" || state.Offset < 0 {
		return webCodexConsoleCursor{}, false
	}
	state.Pending = webCodexConsolePendingLimit(state.Pending)
	return state, true
}

func webCodexConsoleEncodeCursor(state webCodexConsoleCursor) string {
	state.Pending = webCodexConsolePendingLimit(state.Pending)
	data, err := json.Marshal(state)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(append(webConsoleCursorMAC(data), data...))
}

func webCodexConsolePendingLimit(in []webCodexConsolePendingCall) []webCodexConsolePendingCall {
	if len(in) > 32 {
		in = in[len(in)-32:]
	}
	out := make([]webCodexConsolePendingCall, 0, len(in))
	for _, call := range in {
		if len(call.ID) == 64 && (call.Kind == "exec" || call.Kind == "wrapped" || call.Kind == "change" || call.Kind == "tool") {
			out = append(out, call)
		}
	}
	return out
}

func webCodexConsoleRead(path string, info os.FileInfo, state webCodexConsoleCursor) ([]M, webCodexConsoleCursor, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, state, false, err
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, state, false, errors.New("rollout changed while opening")
	}
	if state.Offset > openedInfo.Size() {
		return nil, state, false, errors.New("rollout shrank")
	}
	remaining := openedInfo.Size() - state.Offset
	readSize := min(remaining, int64(webCodexConsoleReadLimit))
	data := make([]byte, readSize)
	if readSize > 0 {
		if _, err := f.ReadAt(data, state.Offset); err != nil && err != io.EOF {
			return nil, state, false, err
		}
	}
	parser := webCodexConsoleParser{
		entries:   make([]M, 0, 16),
		agentSeen: state.AgentSeen,
		pending:   make(map[string]string, len(state.Pending)),
	}
	for _, call := range state.Pending {
		parser.pending[call.ID] = call.Kind
	}
	nextOffset, skipLine, parseTruncated := webCodexConsoleConsume(data, state.Offset, state.SkipLine, &parser)
	if len(parser.entries) > webCodexConsoleEntryLimit {
		parser.entries = parser.entries[:webCodexConsoleEntryLimit]
		parseTruncated = true
	}
	for _, entry := range parser.entries {
		delete(entry, "_fallback")
	}
	// Keep the cursor at the last parsed complete line when the entry cap was
	// reached. Entries are already capped during parsing, so this is defensive.
	next := webCodexConsoleCursor{
		Version: 1, Target: state.Target, FileID: state.FileID, Offset: nextOffset,
		SkipLine: skipLine, AgentSeen: parser.agentSeen,
	}
	for id, kind := range parser.pending {
		next.Pending = append(next.Pending, webCodexConsolePendingCall{ID: id, Kind: kind})
	}
	if len(next.Pending) > 32 {
		next.Pending = next.Pending[len(next.Pending)-32:]
	}
	anchor, err := webCodexConsoleReadAnchor(path, openedInfo, next.Offset)
	if err != nil {
		return nil, state, false, err
	}
	next.Anchor = anchor
	return parser.entries, next, parseTruncated || parser.truncated, nil
}

func webCodexConsoleReadAnchor(path string, expected os.FileInfo, offset int64) (string, error) {
	if offset < 0 {
		return "", errors.New("invalid cursor offset")
	}
	start := max(int64(0), offset-64)
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(expected, info) || offset > info.Size() {
		return "", errors.New("rollout changed while anchoring cursor")
	}
	data := make([]byte, offset-start)
	if len(data) > 0 {
		if _, err := f.ReadAt(data, start); err != nil && err != io.EOF {
			return "", err
		}
	}
	return digest(string(data)), nil
}

func webCodexConsoleConsume(data []byte, base int64, skip bool, parser *webCodexConsoleParser) (int64, bool, bool) {
	truncated := false
	if skip {
		newline := bytes.IndexByte(data, '\n')
		if newline < 0 {
			return base + int64(len(data)), true, true
		}
		base += int64(newline + 1)
		data = data[newline+1:]
		skip = false
		truncated = true
	}
	lineStart := 0
	for i, b := range data {
		if b != '\n' {
			continue
		}
		line := bytes.TrimSuffix(data[lineStart:i], []byte{'\r'})
		if len(line) > webCodexConsoleLineLimit {
			truncated = true
		} else if len(parser.entries) < webCodexConsoleEntryLimit {
			webCodexConsoleParseLine(line, parser)
		} else {
			truncated = true
			return base + int64(lineStart), false, truncated
		}
		lineStart = i + 1
	}
	trailing := len(data) - lineStart
	if trailing > webCodexConsoleLineLimit {
		return base + int64(len(data)), true, true
	}
	return base + int64(lineStart), false, truncated
}

func webCodexConsoleParseLine(line []byte, parser *webCodexConsoleParser) {
	if len(line) == 0 {
		return
	}
	var row map[string]any
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if dec.Decode(&row) != nil {
		return
	}
	parser.at = webCodexConsoleTimestamp(row["timestamp"])
	switch strings.ToLower(webCodexConsoleString(row["type"])) {
	case "event_msg":
		payload, _ := row["payload"].(map[string]any)
		webCodexConsoleEvent(payload, parser)
	case "response_item":
		payload, _ := row["payload"].(map[string]any)
		webCodexConsoleResponseItem(payload, parser)
	case "custom_tool_call":
		webCodexConsoleCustomTool(row, parser)
	}
}

func webCodexConsoleEvent(payload map[string]any, parser *webCodexConsoleParser) {
	if payload == nil {
		return
	}
	typ := strings.ToLower(webCodexConsoleString(payload["type"]))
	switch typ {
	case "user_message":
		webCodexConsoleAdd(parser, "user", webCodexConsoleFirstText(payload, "message", "text", "content"))
	case "agent_message":
		phase := strings.ToLower(webCodexConsoleString(payload["phase"]))
		if webCodexConsoleInternalPhase(phase) {
			return
		}
		message := webCodexConsoleFirstText(payload, "message", "text", "content")
		if message == "" {
			return
		}
		parser.agentSeen = true
		webCodexConsoleDropFallback(parser)
		if phase != "final_answer" && phase != "final" && phase != "commentary" {
			phase = ""
		}
		webCodexConsoleAddPhase(parser, "assistant", message, phase)
	case "agent_message_delta", "user_message_delta":
		return
	case "exec_command_end":
		if command := webCodexConsoleCommand(payload); command != "" {
			webCodexConsoleAdd(parser, "command", command)
		}
		if output := webCodexConsoleFirstText(payload, "aggregated_output", "stdout", "stderr", "output"); output != "" {
			webCodexConsoleAdd(parser, "output", output)
		}
	case "task_start", "task_started":
		parser.agentSeen = false
		for _, entry := range parser.entries {
			delete(entry, "_fallback")
		}
		webCodexConsoleAddPhase(parser, "status", "开始处理", "started")
	case "task_complete", "task_completed":
		if !parser.agentSeen {
			last := webCodexConsoleString(payload["last_agent_message"])
			if last != "" {
				webCodexConsoleDropFallback(parser)
				webCodexConsoleAddPhase(parser, "assistant", last, "final_answer")
			}
		}
		webCodexConsoleAddPhase(parser, "status", "本轮已完成", "complete")
	case "turn_aborted", "interrupt", "interrupted":
		webCodexConsoleAddPhase(parser, "status", "本轮已中断", "interrupted")
	case "error":
		message := webCodexConsoleFirstText(payload, "message", "text", "error")
		if message == "" {
			message = "Codex 遇到错误"
		}
		webCodexConsoleAdd(parser, "error", message)
	}
}

func webCodexConsoleResponseItem(payload map[string]any, parser *webCodexConsoleParser) {
	if payload == nil {
		return
	}
	typ := strings.ToLower(webCodexConsoleString(payload["type"]))
	switch typ {
	case "message":
		if webCodexConsoleInternalPhase(strings.ToLower(webCodexConsoleString(payload["phase"]))) || strings.ToLower(webCodexConsoleString(payload["role"])) != "assistant" || webCodexConsoleInternalPhase(strings.ToLower(webCodexConsoleString(payload["channel"]))) || webCodexConsoleString(payload["recipient"]) != "" || webCodexConsoleString(payload["to"]) != "" || parser.agentSeen {
			return
		}
		content := webCodexConsoleFirstText(payload, "content", "message", "text")
		if content != "" {
			entry := webCodexConsoleEntry(parser, "assistant", content)
			if phase := webCodexConsoleString(payload["channel"]); (phase == "final_answer" || phase == "final" || phase == "commentary") && entry != nil {
				entry["phase"] = phase
			}
			if entry != nil {
				entry["_fallback"] = true
				if len(parser.entries) < webCodexConsoleEntryLimit {
					parser.entries = append(parser.entries, entry)
				} else {
					parser.truncated = true
				}
			}
		}
	case "function_call":
		name := strings.TrimSpace(webCodexConsoleString(payload["name"]))
		id := webCodexConsoleString(payload["call_id"])
		kind := webCodexConsoleToolKind(name)
		if id != "" {
			parser.pending[digest(id)] = kind
		}
		if kind == "exec" {
			if args := webCodexConsoleString(payload["arguments"]); args != "" {
				if command := webCodexConsoleCommandArgs(args); command != "" {
					webCodexConsoleAdd(parser, "command", command)
				}
			}
		}
		if kind == "wrapped" {
			label := "调用 functions.exec"
			webWrappedCommands(parser, webCodexConsoleString(payload["arguments"]))
			if via := webCodexConsoleWrapperSummary(webCodexConsoleString(payload["arguments"])); via != "" {
				label += "（" + via + "）"
			}
			webCodexConsoleAdd(parser, "tool", label)
		} else {
			webCodexConsoleToolEntry(parser, name, kind)
		}
	case "function_call_output":
		id := webCodexConsoleString(payload["call_id"])
		kind := parser.pending[digest(id)]
		delete(parser.pending, digest(id))
		output := webCodexConsoleFirstText(payload, "output", "content", "text")
		switch kind {
		case "exec", "wrapped":
			if output != "" {
				webCodexConsoleAdd(parser, "output", output)
			}
		case "change":
			webCodexChangeResult(parser, webCodexConsoleFirstText(payload, "output", "content", "text"))
		case "tool":
			webCodexConsoleAdd(parser, "status", "工具已完成")
		}
	case "custom_tool_call":
		webCodexConsoleCustomTool(payload, parser)
	case "custom_tool_call_output":
		id := webCodexConsoleString(payload["call_id"])
		kind := parser.pending[digest(id)]
		delete(parser.pending, digest(id))
		switch kind {
		case "change":
			webCodexChangeResult(parser, webCodexConsoleFirstText(payload, "output", "content", "text"))
		case "wrapped":
			if output := webCodexConsoleFirstText(payload, "output", "content", "text"); output != "" {
				webCodexConsoleAdd(parser, "output", output)
			}
		case "tool":
			webCodexConsoleAdd(parser, "status", "工具已完成")
		}
	}
}

func webCodexConsoleCustomTool(payload map[string]any, parser *webCodexConsoleParser) {
	name := webCodexConsoleString(payload["name"])
	if name == "" {
		name = webCodexConsoleString(payload["tool_name"])
	}
	kind := webCodexConsoleToolKind(name)
	if id := webCodexConsoleString(payload["call_id"]); id != "" {
		parser.pending[digest(id)] = kind
	}
	if kind == "wrapped" {
		label := "调用 functions.exec"
		webWrappedCommands(parser, webCodexConsoleString(payload["input"]))
		if via := webCodexConsoleWrapperSummary(webCodexConsoleString(payload["input"])); via != "" {
			label += "（" + via + "）"
		}
		webCodexConsoleAdd(parser, "tool", label)
		return
	}
	webCodexConsoleToolEntry(parser, name, kind)
}

func webCodexConsoleToolKind(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "exec_command", "shell", "terminal", "run_command", "shell_command":
		return "exec"
	case "exec", "functions.exec", "functions.exec_command":
		return "wrapped"
	case "apply_patch", "write_file", "edit_file", "replace_file":
		return "change"
	case "read_file", "write_stdin", "browser", "web_search", "image_gen":
		return "tool"
	default:
		if strings.HasPrefix(name, "mcp__") {
			return "tool"
		}
		return "tool"
	}
}

func webCodexConsoleToolEntry(parser *webCodexConsoleParser, name, kind string) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !webCodexConsolePatterns.jsonTool.MatchString(name) {
		name = "tool"
	}
	switch kind {
	case "exec":
		webCodexConsoleAdd(parser, "tool", "开始运行命令工具")
	case "wrapped":
		webCodexConsoleAdd(parser, "tool", "调用 functions.exec")
	case "change":
		webCodexConsoleAdd(parser, "change", "请求修改文件")
	default:
		if strings.HasPrefix(name, "mcp__") {
			name = "连接工具"
		}
		webCodexConsoleAdd(parser, "tool", "使用工具："+name)
	}
}

func webCodexConsoleCommand(payload map[string]any) string {
	for _, key := range []string{"command", "cmd", "argv"} {
		if value, ok := payload[key]; ok {
			if command := webCodexConsoleString(value); command != "" {
				return command
			}
			if parts, ok := value.([]any); ok {
				var args []string
				for _, part := range parts {
					if s := webCodexConsoleString(part); s != "" {
						args = append(args, s)
					}
				}
				return strings.Join(args, " ")
			}
		}
	}
	return ""
}

func webCodexConsoleCommandArgs(raw string) string {
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args) == nil {
		if command := webCodexConsoleCommand(args); command != "" {
			return command
		}
	}
	// Raw functions.exec arguments often contain a JavaScript tool wrapper.
	// Never render that payload as a command.
	return ""
}

func webCodexConsoleWrapperSummary(raw string) string {
	if raw == "" {
		return ""
	}
	call := webWrappedTool.FindStringSubmatch(raw)
	if len(call) != 2 {
		return ""
	}
	switch call[1] {
	case "exec_command", "web__run", "image_gen__imagegen", "mcp__context7__query_docs", "mcp__chrome_devtools__evaluate_script":
		return call[1]
	default:
		return "tool"
	}
}

func webCodexConsoleFirstText(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if text := webCodexConsoleFlatten(payload[key], 0); text != "" {
			return text
		}
	}
	return ""
}

func webCodexConsoleFlatten(value any, depth int) string {
	if depth > 3 {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if part := webCodexConsoleFlatten(item, depth+1); part != "" {
				parts = append(parts, part)
				if len(parts) >= 32 {
					break
				}
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if webCodexConsoleInternalPhase(strings.ToLower(webCodexConsoleString(v["type"]))) || strings.Contains(strings.ToLower(webCodexConsoleString(v["type"])), "reasoning") {
			return ""
		}
		for _, key := range []string{"text", "output_text", "message", "content"} {
			if part := webCodexConsoleFlatten(v[key], depth+1); part != "" {
				return part
			}
		}
	}
	return ""
}

func webCodexConsoleString(value any) string {
	s, _ := value.(string)
	return s
}

func webCodexConsoleInternalPhase(phase string) bool {
	switch phase {
	case "analysis", "reasoning", "reasoning_text", "reasoning_summary", "justify", "confidence", "delegate_summary", "summary", "notification", "complete", "commentary_private":
		return true
	default:
		return strings.Contains(phase, "analysis") || strings.Contains(phase, "internal") || strings.Contains(phase, "private")
	}
}

func webCodexConsoleAdd(parser *webCodexConsoleParser, kind, text string) {
	webCodexConsoleAddPhase(parser, kind, text, "")
}

func webCodexConsoleDropFallback(parser *webCodexConsoleParser) {
	entries := parser.entries[:0]
	for _, entry := range parser.entries {
		if entry["_fallback"] != true {
			entries = append(entries, entry)
		}
	}
	parser.entries = entries
}

func webCodexConsoleAddPhase(parser *webCodexConsoleParser, kind, text, phase string) {
	entry := webCodexConsoleEntry(parser, kind, text)
	if entry == nil {
		return
	}
	if phase != "" {
		entry["phase"] = phase
	}
	delete(entry, "_fallback")
	if len(parser.entries) > 0 {
		last := parser.entries[len(parser.entries)-1]
		if last["kind"] == entry["kind"] && last["text"] == entry["text"] {
			return
		}
	}
	if len(parser.entries) < webCodexConsoleEntryLimit {
		parser.entries = append(parser.entries, entry)
	} else {
		parser.truncated = true
	}
}

func webCodexConsoleEntry(parser *webCodexConsoleParser, kind, raw string) M {
	if kind != "user" && kind != "assistant" && kind != "command" && kind != "output" && kind != "error" && kind != "status" && kind != "tool" && kind != "change" {
		return nil
	}
	text := webCodexConsoleSanitize(raw)
	if text == "" {
		return nil
	}
	at := parser.at
	return M{"at": at, "kind": kind, "text": text}
}

func webCodexConsoleSanitize(raw string) string {
	if raw == "" {
		return ""
	}
	text := strings.ToValidUTF8(raw, "�")
	text = webCodexConsolePatterns.ansi.ReplaceAllString(text, "")
	text = webCodexConsolePatterns.privateKey.ReplaceAllString(text, "[redacted key]")
	text = webCodexConsolePatterns.credential.ReplaceAllString(text, "$1[redacted]")
	text = webCodexConsolePatterns.bearer.ReplaceAllString(text, "$1[redacted]")
	text = webCodexConsolePatterns.token.ReplaceAllString(text, "[redacted token]")
	text = webCodexConsolePatterns.urlCred.ReplaceAllString(text, "$1[redacted]@")
	text = webCodexConsolePatterns.quotedPath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.userPath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.winPath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.homePath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.absolutePath.ReplaceAllString(text, "[path]")
	var clean strings.Builder
	for _, r := range text {
		if r == '\n' || r == '\t' || r == '\r' || unicode.IsPrint(r) {
			if r == '\r' {
				continue
			}
			clean.WriteRune(r)
		}
	}
	text = strings.TrimSpace(clean.String())
	if len(text) > webCodexConsoleTextLimit {
		text = text[:webCodexConsoleTextLimit]
		for !utf8Boundary(text) {
			text = text[:len(text)-1]
		}
		text += "…"
	}
	return text
}

func utf8Boundary(s string) bool { return utf8.ValidString(s) }

func webCodexConsoleTimestamp(value any) int64 {
	if raw, ok := value.(string); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return parsed.Unix()
		}
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			if n > 1_000_000_000_000 {
				n /= 1000
			}
			return n
		}
	}
	if n, ok := value.(json.Number); ok {
		if parsed, err := n.Int64(); err == nil && parsed > 0 {
			if parsed > 1_000_000_000_000 {
				parsed /= 1000
			}
			return parsed
		}
	}
	return time.Now().Unix()
}

// Extract only literal shell commands from the local CLI's exec wrapper.
// The wrapper may include unrelated data and must never be printed or run.
var webWrappedTool = regexp.MustCompile(`\btools\.([A-Za-z0-9_]+)\s*\(`)
var webLiteralCommand = regexp.MustCompile(`\btools\.exec_command\s*\(\s*\{\s*["']?cmd["']?\s*:\s*("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "\x60[^\x60]*\x60" + `)\s*[,}]`)

func webWrappedCommands(parser *webCodexConsoleParser, raw string) {
	for _, group := range webLiteralCommand.FindAllStringSubmatch(raw, 8) {
		value := group[1]
		var command string
		switch value[0] {
		case '"':
			if json.Unmarshal([]byte(value), &command) != nil {
				continue
			}
		case 96:
			if strings.Contains(value, "$"+"{") {
				continue
			}
			command = value[1 : len(value)-1]
		case '\'':
			command = strings.ReplaceAll(value[1:len(value)-1], `\'`, "'")
		}
		webCodexConsoleAdd(parser, "command", command)
	}
}

func webCodexChangeResult(parser *webCodexConsoleParser, output string) {
	if output == "" {
		webCodexConsoleAdd(parser, "change", "文件工具已返回，未记录修改结果")
		return
	}
	kind := "change"
	if strings.Contains(strings.ToLower(output), "failed") || strings.Contains(strings.ToLower(output), "error:") {
		kind = "error"
	}
	webCodexConsoleAdd(parser, kind, output)
}
