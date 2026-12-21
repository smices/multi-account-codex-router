package main

import (
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
	"strings"
	"testing"
)

func TestResponsiveDashboard(t *testing.T) {
	b := board{Service: "多机 · 常驻 · 已解锁"}
	for _, n := range []string{"本机", "worker-frontend-测试机", "开发 💻"} {
		b.Nodes = append(b.Nodes, machine{Name: n, Account: "可路由 3 个账号", Online: true, Quota: 75})
	}
	for i := 0; i < 53; i++ {
		b.Jobs = append(b.Jobs, taskRow{ID: fmt.Sprintf("%016d", i), Title: "🚀 Test 中英文组合 👩‍💻 é \x1b[33m\n任务标题很长很长很长", Phase: "reviewing", Auditor: "β 审核", Developer: "开发 🔧", Error: "\r\x1b[2J"})
	}
	for _, c := range []bool{false, true} {
		for _, w := range []int{46, 48, 54, 59, 60, 66, 72, 80, 91, 95, 110, 132, 180} {
			for _, h := range []int{13, 14, 16, 17, 18, 19, 20, 24, 35} {
				screen := drawBoard(b, 43, w, h, c, "")
				lines := strings.Split(strings.TrimSuffix(screen, "\n"), "\n")
				if len(lines) > h || !strings.Contains(screen, "任务队列") || strings.Contains(screen, "Q 退出") {
					t.Fatalf("%dx%d height or controls: %d", w, h, len(lines))
				}
				for _, s := range lines {
					if uniseg.StringWidth(ansi.Strip(s)) > w-1 || strings.Contains(s, "\x1b[2J") {
						t.Fatalf("%dx%d invalid line %q", w, h, s)
					}
				}
			}
		}
	}
	if trimCells("👩‍💻你好", 3) != "👩‍💻…" {
		t.Fatal("grapheme split")
	}
}
func TestMenuLayouts(t *testing.T) {
	for _, w := range []int{36, 46, 60, 80, 98, 130} {
		for page := 1; page <= 7; page++ {
			var items []option
			for i := 0; i < page*3; i++ {
				items = append(items, option{fmt.Sprintf("测试选项 %d", i), "", strings.Repeat("说明 ", 20)})
			}
			view := chooser{title: "🚀 选择", index: len(items) - 1, w: w, h: 14, items: items}.View()
			if strings.Count(view, "\n") > 13 || !strings.Contains(view, "▸") {
				t.Fatalf("unreachable menu %d at %d", page, w)
			}
			for _, s := range strings.Split(view, "\n") {
				if uniseg.StringWidth(ansi.Strip(s)) >= w {
					t.Fatalf("menu too wide %q", s)
				}
			}
		}
	}
}
