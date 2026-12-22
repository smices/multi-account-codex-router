package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

type machine struct {
	Name    string  `json:"name"`
	Account string  `json:"account"`
	Online  bool    `json:"online"`
	Busy    bool    `json:"busy"`
	Load    float64 `json:"load"`
	Quota   float64 `json:"quota"`
}
type taskRow struct {
	progress                    M
	localRoot, localKey, accept string
	ID                          string `json:"id"`
	Title                       string `json:"title"`
	Phase                       string `json:"phase"`
	Developer                   string `json:"developer"`
	Auditor                     string `json:"auditor"`
	Sha                         string `json:"sha"`
	Error                       string `json:"error"`
	Findings                    int    `json:"findings"`
	Offline                     bool   `json:"offline"`
	Queued                      bool   `json:"queued"`
	Details                     []struct {
		Severity string `json:"severity"`
		Detail   string `json:"detail"`
	} `json:"details"`
}
type board struct {
	Service string    `json:"service"`
	Nodes   []machine `json:"nodes"`
	Jobs    []taskRow `json:"jobs"`
}

const (
	cyan      = "1;38;5;81"
	violet    = "1;38;5;141"
	green     = "1;38;5;78"
	orange    = "1;38;5;215"
	rose      = "1;38;5;210"
	muted     = "38;5;249"
	primary   = "1"
	highlight = "1;38;5;230;48;5;24"
)

func ansiEnabled() bool {
	switch os.Getenv("CODEX_ROUTER_COLOR") {
	case "always":
		return true
	case "never":
		return false
	}
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}
func paint(enabled bool, style, s string) string {
	if enabled && s != "" {
		return "\x1b[" + style + "m" + s + "\x1b[0m"
	}
	return s
}
func cleanUI(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\u200d' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}
func trimCells(s string, width int) string {
	s = cleanUI(s)
	if width < 1 {
		return ""
	}
	if uniseg.StringWidth(s) <= width {
		return s
	}
	g := uniseg.NewGraphemes(s)
	var result strings.Builder
	for g.Next() {
		if g.Width() > width-1 {
			break
		}
		result.WriteString(g.Str())
		width -= g.Width()
	}
	return result.String() + "…"
}
func cell(s string, width int) string {
	v := trimCells(s, width)
	return v + strings.Repeat(" ", max(0, width-uniseg.StringWidth(v)))
}
func stageText(phase string) string {
	names := map[string]string{"created": "待执行", "starting": "准备中", "editing": "开发中", "verifying": "验证中", "ready": "已验收", "paused": "暂停", "failed": "失败", "queued": "排队", "developing": "开发中", "candidate": "待审核", "reviewing": "审核中", "waiting": "等待资源", "passed": "通过", "rejected": "驳回", "blocked": "阻塞", "retry": "重试", "done": "完成", "cancelled": "已取消"}
	if s := names[phase]; s != "" {
		return s
	}
	return phase
}
func phaseColor(s string) string {
	switch s {
	case "passed", "done", "ready":
		return green
	case "rejected", "blocked", "failed":
		return rose
	case "paused", "waiting", "retry", "candidate":
		return orange
	case "reviewing", "verifying":
		return violet
	case "cancelled":
		return muted
	}
	return cyan
}
func glyph(emoji, plain string) string {
	if os.Getenv("CODEX_ROUTER_EMOJI") == "0" {
		return plain
	}
	return emoji
}

func console(args []string, p parsedRouterArgs) error {
	if len(args) == 1 && args[0] == "--once" {
		b, e := localOverview(false)
		if e != nil {
			return e
		}
		fmt.Print(drawBoard(b, 0, 120, max(22, min(8, len(b.Nodes)+4)+len(b.Jobs)+17), false, ""))
		return nil
	}
	if len(args) != 0 {
		return errors.New("console [--once]")
	}
	return accountPicker(p)
}
