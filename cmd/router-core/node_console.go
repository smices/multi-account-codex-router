package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	consoleEventTextLimit = 8 << 10
	consoleOutputLimit    = 64 << 10
)

type consoleEmit func(M)

func consoleSink(req M) consoleEmit {
	if req == nil {
		return nil
	}
	emit, _ := req["_console"].(consoleEmit)
	if emit == nil {
		return nil
	}
	return emit
}

func consoleEmitter(emitters []consoleEmit) consoleEmit {
	if len(emitters) == 0 {
		return nil
	}
	return emitters[0]
}

var consolePatterns = struct {
	flagSecret      *regexp.Regexp
	privateKeyBlock *regexp.Regexp
	privateKeyStart *regexp.Regexp
}{
	flagSecret:      regexp.MustCompile(`(?i)(--?(?:api[-_]?key|access[-_]?token|refresh[-_]?token|token|password|passwd|secret|credential)(?:=|\s+))([^\s]+)`),
	privateKeyBlock: regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
	privateKeyStart: regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
}

func consoleCleanEvent(v M) M {
	if v == nil {
		return nil
	}
	kind, ok := v["kind"].(string)
	if !ok || !consoleEventKind(kind) {
		return nil
	}
	textValue, ok := v["text"].(string)
	if !ok {
		return nil
	}
	cleanText, wasTruncated := consoleSanitize(textValue, consoleEventTextLimit)
	result := M{"kind": kind, "text": cleanText}
	if raw, exists := v["truncated"]; exists {
		truncated, valid := raw.(bool)
		if !valid {
			return nil
		}
		wasTruncated = wasTruncated || truncated
	}
	if wasTruncated {
		result["truncated"] = true
	}
	for _, key := range []string{"tokens", "input", "output"} {
		if raw, exists := v[key]; exists {
			n, valid := webProgressInteger(raw)
			if !valid || n < 0 || int64(n) > 1<<40 {
				return nil
			}
			result[key] = n
		}
	}
	for _, key := range []string{"model", "effort", "speed"} {
		if raw, exists := v[key]; exists {
			value, valid := raw.(string)
			if !valid {
				return nil
			}
			limit := 256
			clean, truncated := consoleSanitize(value, limit)
			if clean != "" {
				result[key] = clean
			}
			if truncated {
				result["truncated"] = true
			}
		}
	}
	return result
}

func consoleEventKind(kind string) bool {
	switch kind {
	case "status", "command", "output", "assistant", "tool", "error", "file", "diff", "usage", "model", "review", "check":
		return true
	default:
		return false
	}
}

func consoleSend(emit consoleEmit, event M) {
	if emit == nil {
		return
	}
	if clean := consoleCleanEvent(event); clean != nil {
		emit(clean)
	}
}

func consoleSanitize(raw string, limit int) (string, bool) {
	if raw == "" {
		return "", false
	}
	text := strings.ToValidUTF8(raw, "�")
	text = webCodexConsolePatterns.ansi.ReplaceAllString(text, "")
	text = consolePatterns.privateKeyBlock.ReplaceAllString(text, "[redacted key]")
	text = webCodexConsolePatterns.privateKey.ReplaceAllString(text, "[redacted key]")
	text = consolePatterns.privateKeyStart.ReplaceAllString(text, "[redacted key]")
	text = webCodexConsolePatterns.credential.ReplaceAllString(text, "$1[redacted]")
	text = webCodexConsolePatterns.bearer.ReplaceAllString(text, "$1[redacted]")
	text = webCodexConsolePatterns.token.ReplaceAllString(text, "[redacted token]")
	text = nodeSecretPattern.ReplaceAllString(text, "[redacted credential]")
	text = consolePatterns.flagSecret.ReplaceAllString(text, "$1[redacted]")
	text = webCodexConsolePatterns.urlCred.ReplaceAllString(text, "$1[redacted]@")
	text = webCodexConsolePatterns.quotedPath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.userPath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.winPath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.homePath.ReplaceAllString(text, "[path]")
	text = webCodexConsolePatterns.absolutePath.ReplaceAllString(text, "[path]")
	var clean strings.Builder
	clean.Grow(min(len(text), limit+1))
	for _, r := range text {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			clean.WriteRune(r)
		}
	}
	text = strings.TrimSpace(clean.String())
	if len(text) <= limit {
		return text, false
	}
	text = text[:limit-len("…")]
	for !utf8.ValidString(text) && len(text) > 0 {
		text = text[:len(text)-1]
	}
	return text + "…", true
}

func consoleJSONLine(emit consoleEmit, line []byte) {
	if emit == nil || len(line) == 0 {
		return
	}
	if len(line) > 256<<10 {
		consoleSend(emit, M{"kind": "output", "text": "Oversized Codex event omitted", "truncated": true})
		return
	}
	var event M
	if json.Unmarshal(line, &event) != nil || event == nil {
		return
	}
	typ := strings.ToLower(str(event["type"]))
	consoleModelConfig(emit, event)
	switch typ {
	case "thread.started":
		consoleSend(emit, M{"kind": "status", "text": "Codex task started"})
	case "turn.started":
		consoleSend(emit, M{"kind": "status", "text": "Codex turn started"})
	case "turn.completed":
		consoleSend(emit, M{"kind": "status", "text": "Codex turn completed"})
		consoleUsageEvent(emit, obj(event["usage"]))
	case "turn.failed", "error":
		consoleSend(emit, M{"kind": "error", "text": "Codex reported a failed turn"})
	case "turn.aborted":
		consoleSend(emit, M{"kind": "status", "text": "Codex turn interrupted"})
	case "item.started", "item.updated", "item.completed", "item.failed":
		item := obj(event["item"])
		if item == nil {
			return
		}
		itemType := consoleNormalizeType(str(item["type"]))
		switch itemType {
		case "command_execution":
			consoleCommandItem(emit, typ, item)
		case "mcp_tool_call", "tool_call", "web_search", "function_call", "custom_tool_call":
			consoleToolItem(emit, typ, item)
		case "agent_message":
			if typ == "item.updated" && !consoleInternalChannel(str(item["phase"])) && !consoleInternalChannel(str(item["channel"])) {
				delta := consoleJSONText(item["delta"])
				if delta == "" {
					delta = consoleJSONText(event["delta"])
				}
				if delta != "" {
					consoleSend(emit, M{"kind": "assistant", "text": delta})
				}
			} else if typ == "item.completed" && !consoleInternalChannel(str(item["phase"])) && !consoleInternalChannel(str(item["channel"])) {
				if text := consoleAssistantText(item); text != "" {
					consoleSend(emit, M{"kind": "assistant", "text": text})
				}
			}
		case "file_change", "patch_apply":
			if typ == "item.completed" {
				consoleSend(emit, M{"kind": "status", "text": "Workspace changes completed"})
			}
		}
	}
}

func consoleNormalizeType(value string) string {
	value = strings.ToLower(strings.ReplaceAll(value, "-", "_"))
	switch value {
	case "commandexecution":
		return "command_execution"
	case "mcp_tool_call", "mcptoolcall":
		return "mcp_tool_call"
	case "toolcall":
		return "tool_call"
	case "websearch":
		return "web_search"
	case "functioncall":
		return "function_call"
	case "customtoolcall":
		return "custom_tool_call"
	case "agentmessage":
		return "agent_message"
	case "filechange":
		return "file_change"
	case "patchapply":
		return "patch_apply"
	default:
		return value
	}
}

func consoleInternalChannel(value string) bool {
	value = strings.ToLower(value)
	return value == "analysis" || value == "reasoning" || value == "justify" || value == "confidence" || value == "delegate_summary" || value == "juicepred"
}

func consoleCommandItem(emit consoleEmit, eventType string, item M) {
	command := consoleJSONText(item["command"])
	if eventType == "item.started" {
		if command != "" {
			consoleSend(emit, M{"kind": "command", "text": "Command started: " + command})
		} else {
			consoleSend(emit, M{"kind": "command", "text": "Command started"})
		}
		return
	}
	if eventType == "item.updated" {
		output := consoleJSONText(item["output_delta"])
		if output == "" {
			output = consoleJSONText(item["delta"])
		}
		if output != "" {
			consoleSend(emit, M{"kind": "output", "text": output})
		}
		return
	}
	output := consoleJSONText(item["aggregated_output"])
	if output == "" {
		output = consoleJSONText(item["output"])
	}
	if output != "" {
		consoleSend(emit, M{"kind": "output", "text": output})
	}
	if code, ok := webProgressInteger(item["exit_code"]); ok {
		consoleSend(emit, M{"kind": "command", "text": "Command exited with status " + str(code)})
	} else if eventType == "item.failed" {
		consoleSend(emit, M{"kind": "error", "text": "Command failed"})
	}
}

func consoleToolItem(emit consoleEmit, eventType string, item M) {
	if eventType == "item.started" {
		name := str(item["name"])
		if name == "" {
			name = str(item["tool"])
		}
		if name == "" {
			name = str(item["server"])
		}
		if name == "" {
			name = consoleNormalizeType(str(item["type"]))
		}
		consoleSend(emit, M{"kind": "tool", "text": "Tool started: " + name})
	} else if eventType == "item.completed" {
		consoleSend(emit, M{"kind": "tool", "text": "Tool completed"})
	} else if eventType == "item.failed" {
		consoleSend(emit, M{"kind": "error", "text": "Tool failed"})
	}
}

func consoleAssistantText(item M) string {
	if text, ok := item["text"].(string); ok {
		return text
	}
	content, ok := item["content"].([]any)
	if !ok {
		return ""
	}
	var parts []string
	for _, raw := range content {
		entry := obj(raw)
		if entry == nil {
			continue
		}
		kind := strings.ToLower(str(entry["type"]))
		if kind == "output_text" || kind == "text" {
			if text, ok := entry["text"].(string); ok {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func consoleJSONText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		var parts []string
		for _, raw := range value {
			if text, ok := raw.(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, " ")
	default:
		return ""
	}
}

func consoleUsageEvent(emit consoleEmit, usage M) {
	if usage == nil {
		return
	}
	input, hasInput := webProgressInteger(usage["input_tokens"])
	output, hasOutput := webProgressInteger(usage["output_tokens"])
	tokens, hasTokens := webProgressInteger(usage["total_tokens"])
	if !hasTokens {
		if !hasInput && !hasOutput {
			return
		}
		tokens = input + output
	}
	if tokens < 0 || input < 0 || output < 0 || int64(tokens) > 1<<40 || int64(input) > 1<<40 || int64(output) > 1<<40 {
		return
	}
	event := M{"kind": "usage", "text": "Model usage"}
	if hasTokens {
		event["tokens"] = tokens
	} else if hasInput || hasOutput {
		event["tokens"] = tokens
	}
	if hasInput {
		event["input"] = input
	}
	if hasOutput {
		event["output"] = output
	}
	consoleSend(emit, event)
}

func consoleModelConfig(emit consoleEmit, event M) {
	model := str(event["model"])
	effort := str(event["reasoning_effort"])
	if effort == "" {
		effort = str(event["effort"])
	}
	speed := str(event["service_tier"])
	if speed == "" {
		speed = str(event["speed"])
	}
	if config := obj(event["model_config"]); config != nil {
		if model == "" {
			model = str(config["model"])
		}
		if effort == "" {
			effort = str(config["reasoning_effort"])
		}
		if speed == "" {
			speed = str(config["speed"])
		}
	}
	if model == "" && effort == "" && speed == "" {
		return
	}
	eventValue := M{"kind": "model", "text": "Model configuration"}
	if model != "" {
		eventValue["model"] = model
	}
	if effort != "" {
		eventValue["effort"] = effort
	}
	if speed != "" {
		eventValue["speed"] = speed
	}
	consoleSend(emit, eventValue)
}

type consoleOutputWriter struct {
	mu          sync.Mutex
	emit        consoleEmit
	pending     []byte
	lineSkipped bool
	privateKey  bool
	written     int
	stopped     bool
}

func (w *consoleOutputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		if w.stopped {
			return n, nil
		}
		part := p
		if idx := bytes.IndexByte(p, '\n'); idx >= 0 {
			part = p[:idx]
		}
		w.appendPart(part)
		if len(part) < len(p) {
			w.finishLine()
			p = p[len(part)+1:]
		} else {
			p = nil
		}
	}
	return n, nil
}

func (w *consoleOutputWriter) appendPart(part []byte) {
	if w.written+len(part) > consoleOutputLimit {
		remaining := max(0, consoleOutputLimit-w.written)
		part = part[:min(len(part), remaining)]
		w.stopped = true
		w.lineSkipped = true
	}
	w.written += len(part)
	room := consoleEventTextLimit - len(w.pending)
	if room > 0 {
		w.pending = append(w.pending, part[:min(room, len(part))]...)
	}
	if len(part) > room {
		w.lineSkipped = true
	}
}

func (w *consoleOutputWriter) finishLine() {
	line := strings.TrimSuffix(string(w.pending), "\r")
	w.pending = w.pending[:0]
	if w.privateKey {
		if strings.Contains(strings.ToUpper(line), "-----END ") {
			w.privateKey = false
		}
		return
	}
	if consolePatterns.privateKeyStart.MatchString(line) {
		w.privateKey = !strings.Contains(strings.ToUpper(line), "-----END ")
		consoleSend(w.emit, M{"kind": "output", "text": "[sensitive output omitted]"})
		return
	}
	if consoleContainsSecret(line) {
		consoleSend(w.emit, M{"kind": "output", "text": "[sensitive output omitted]"})
		return
	}
	consoleSend(w.emit, M{"kind": "output", "text": line, "truncated": w.lineSkipped})
	w.lineSkipped = false
	if w.stopped {
		consoleSend(w.emit, M{"kind": "output", "text": "Remaining project output omitted", "truncated": true})
	}
}

func (w *consoleOutputWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) > 0 || w.lineSkipped {
		w.finishLine()
	}
}

func consoleContainsSecret(text string) bool {
	return webCodexConsolePatterns.privateKey.MatchString(text) || webCodexConsolePatterns.credential.MatchString(text) || webCodexConsolePatterns.bearer.MatchString(text) || webCodexConsolePatterns.token.MatchString(text) || nodeSecretPattern.MatchString(text) || consolePatterns.flagSecret.MatchString(text)
}

func consoleGitBounded(repo string, limit int, args ...string) ([]byte, bool, error) {
	full := []string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false"}
	full = append(full, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir, cmd.Env = repo, nodeSafeEnv()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err = cmd.Start(); err != nil {
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, int64(limit+1)))
	_, drainErr := io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if readErr != nil || drainErr != nil || waitErr != nil {
		return nil, false, errors.New("Git 操作失败")
	}
	truncated := len(data) > limit
	if truncated {
		data = data[:limit]
	}
	return data, truncated, nil
}

func nodeConsoleHasCachedChanges(repo string) (bool, error) {
	names, truncated, err := consoleGitBounded(repo, 128<<10, "diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return false, err
	}
	return truncated || len(names) > 0, nil
}

func nodeConsoleCandidate(repo, base, candidate string, emit consoleEmit) {
	if emit == nil {
		return
	}
	names, namesTruncated, err := consoleGitBounded(repo, 128<<10, "diff", "--name-only", "--no-renames", "-z", base, candidate)
	if err != nil {
		return
	}
	if namesTruncated {
		if end := bytes.LastIndexByte(names, 0); end >= 0 {
			names = names[:end+1]
		} else {
			names = nil
		}
	}
	paths := bytes.Split(names, []byte{0})
	count := 0
	for _, raw := range paths {
		if len(raw) == 0 {
			continue
		}
		if count == 100 {
			consoleSend(emit, M{"kind": "file", "text": "Additional changed paths omitted", "truncated": true})
			break
		}
		consoleSend(emit, M{"kind": "file", "text": string(raw)})
		count++
	}
	if namesTruncated {
		consoleSend(emit, M{"kind": "file", "text": "Additional changed paths omitted", "truncated": true})
	}
	diff, diffTruncated, err := consoleGitBounded(repo, consoleEventTextLimit, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0", base, candidate)
	if err != nil || len(diff) == 0 {
		return
	}
	consoleSend(emit, M{"kind": "diff", "text": string(diff), "truncated": diffTruncated})
}

func nodeConsoleReview(emit consoleEmit, passed bool, findings []any) {
	if emit == nil {
		return
	}
	text := "Review completed with findings"
	if passed {
		text = "Review passed"
	}
	consoleSend(emit, M{"kind": "review", "text": text})
	for _, raw := range nodeSanitized(findings) {
		finding := obj(raw)
		if finding == nil {
			continue
		}
		consoleSend(emit, M{"kind": "review", "text": str(finding["severity"]) + ": " + str(finding["detail"])})
	}
}
