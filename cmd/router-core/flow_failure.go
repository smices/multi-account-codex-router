package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const (
	flowFailureStderrLimit = 16 << 10
	flowFailureJSONLimit   = 64 << 10
)

type flowFailureCapture struct {
	mu          sync.Mutex
	stderr      []byte
	jsonPending []byte
	jsonSkip    bool
	kind        string
	failed      bool
}

type flowFailureJSONWriter struct{ capture *flowFailureCapture }

func (w flowFailureJSONWriter) Write(p []byte) (int, error) {
	return w.capture.writeJSON(p)
}

func (c *flowFailureCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	remaining := flowFailureStderrLimit - len(c.stderr)
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		c.stderr = append(c.stderr, p...)
	}
	return n, nil
}

func (c *flowFailureCapture) writeJSON(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		line, tail, complete := bytes.Cut(p, []byte{'\n'})
		if !c.jsonSkip {
			if len(c.jsonPending)+len(line) > flowFailureJSONLimit {
				c.jsonPending = nil
				c.jsonSkip = true
			} else {
				c.jsonPending = append(c.jsonPending, line...)
			}
		}
		if complete {
			if !c.jsonSkip {
				c.acceptJSONLine(c.jsonPending)
			}
			c.jsonPending = nil
			c.jsonSkip = false
		}
		p = tail
	}
	return n, nil
}

func (c *flowFailureCapture) result() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.jsonPending) > 0 && !c.jsonSkip {
		c.acceptJSONLine(c.jsonPending)
		c.jsonPending = nil
	}
	if c.kind == "" {
		c.kind = flowClassifyFailureText(string(c.stderr))
	}
	return c.kind, c.failed
}

func (c *flowFailureCapture) acceptJSONLine(line []byte) {
	var event map[string]any
	if json.Unmarshal(line, &event) != nil || event == nil {
		return
	}
	typeName, _ := event["type"].(string)
	eventName, _ := event["event"].(string)
	errorValue, hasError := event["error"]
	if typeName == "turn.completed" || eventName == "turn.completed" {
		c.kind = ""
		c.failed = false
		return
	}
	turnFailed := typeName == "turn.failed" || eventName == "turn.failed"
	errorEvent := typeName == "error" || eventName == "error" || (hasError && errorValue != nil)
	if !turnFailed && !errorEvent {
		return
	}
	if turnFailed {
		c.failed = true
	}
	var message strings.Builder
	appendFailureValue(&message, errorValue)
	appendFailureValue(&message, event["message"])
	appendFailureValue(&message, event["code"])
	if kind := flowClassifyFailureText(message.String()); kind != "" {
		c.kind = kind
	}
}

func appendFailureValue(dst *strings.Builder, value any) {
	switch value := value.(type) {
	case string:
		if dst.Len() > 0 {
			dst.WriteByte(' ')
		}
		dst.WriteString(value)
	case map[string]any:
		for _, key := range []string{"type", "code", "message"} {
			appendFailureValue(dst, value[key])
		}
	}
}

func flowClassifyFailureText(text string) string {
	text = strings.NewReplacer("_", " ", "-", " ").Replace(strings.ToLower(text))
	contains := func(patterns ...string) bool {
		for _, pattern := range patterns {
			if strings.Contains(text, pattern) {
				return true
			}
		}
		return false
	}
	switch {
	case contains("sandbox denied", "sandbox blocked", "sandbox violation", "denied by sandbox", "sandbox 拒绝", "沙箱拒绝", "沙箱阻止"):
		return "sandbox"
	case contains("unauthorized", "authentication failed", "authentication required", "not authenticated", "invalid api key", "invalid token", "credential is invalid", "401 unauthorized", "http 401", "status 401", "未授权", "认证失败", "身份验证失败", "凭据无效", "api key 无效"):
		return "auth"
	case contains("quota exceeded", "insufficient quota", "billing hard limit", "usage limit reached", "exceeded your current quota", "rate limit exceeded", "too many requests", "配额不足", "额度已用尽", "超出额度", "请求过于频繁"):
		return "quota"
	case contains("model not found", "unknown model", "model unavailable", "model is not available", "unsupported model", "模型不存在", "模型不可用", "不支持该模型"):
		return "model"
	case contains("connection refused", "connection reset", "failed to connect", "network is unreachable", "no such host", "temporary failure in name resolution", "dns lookup", "tls handshake failed", "网络不可达", "连接被拒绝", "连接重置"):
		return "network"
	case contains("permission denied", "access denied", "forbidden", "http 403", "status 403", "operation not permitted", "权限不足", "无权访问"):
		return "permission"
	case contains("deadline exceeded", "request timed out", "request timeout", "operation timed out", "timed out", "超出任务时限", "请求超时"):
		return "timeout"
	default:
		return ""
	}
}

type flowFailureRecord struct {
	Stage string
	Kind  string
	Code  *int
}

func (r flowFailureRecord) taskValue() M {
	value := M{"stage": r.Stage, "kind": r.Kind}
	if r.Code != nil {
		value["code"] = *r.Code
	}
	return value
}

type flowCodedError struct {
	err  error
	kind string
	code *int
}

func (e *flowCodedError) Error() string { return e.err.Error() }
func (e *flowCodedError) Unwrap() error { return e.err }

// Keep the legacy CLI reason useful without persisting error strings from
// subprocesses, filesystems or providers. The original error stays with the
// caller, and the stored failure is independent of the provider's wording.
func flowStoredFailureReason(err error) string {
	var coded *flowCodedError
	if errors.As(err, &coded) {
		if coded.code != nil {
			return fmt.Sprintf("Codex 进程退出 %d，请检查授权、沙箱和模型可用性", *coded.code)
		}
		if !errors.Is(err, errFlowTimeout) {
			return "Codex 执行失败，请检查授权、沙箱和模型可用性"
		}
	}
	switch reason := err.Error(); reason {
	case "任务已暂停或取消", "超出任务时限", "模型未返回用量，暂停后续调用", "达到 Token 预算，停止后续调用",
		"任务提交已变化，停止执行", "工作区已变化", "验证入口已修改，需人工审查", "任务基准缺少受版本管理的可执行验证入口",
		"工作区未变化，停止重复执行", "没有待交付的变更", "快速验证改变了工作内容", "验收期间工作内容已变化",
		"审查格式异常", "审查问题格式异常", "未收到有效的审查报告", "审查期间文件已变化",
		"已达轮次上限，快速验证未通过，请复现并修复", "已达轮次上限，完整验证未通过，请复现并修复", "已达轮次上限，审查未通过":
		return reason
	default:
		return "任务执行失败"
	}
}

func flowFailureKindForStage(stage string) string {
	switch stage {
	case "verify_quick", "verify_full":
		return "verify"
	case "reviewing":
		return "review"
	default:
		return "unknown"
	}
}

func flowFailureFor(err error, stage string, fallbackKind string) flowFailureRecord {
	record := flowFailureRecord{Stage: stage, Kind: fallbackKind}
	if errors.Is(err, errFlowTimeout) {
		record.Kind = "timeout"
		return record
	}
	var coded *flowCodedError
	if errors.As(err, &coded) {
		record.Kind = coded.kind
		record.Code = coded.code
	}
	if record.Kind == "" {
		record.Kind = "unknown"
	}
	return record
}

func flowFailureWriter(capture *flowFailureCapture) (io.Writer, io.Writer) {
	return flowFailureJSONWriter{capture}, capture
}
