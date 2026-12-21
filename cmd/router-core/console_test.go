package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBoardStates(t *testing.T) {
	var b board
	err := json.Unmarshal([]byte(`{"service":"运行中","nodes":[{"name":"alpha","online":true,"quota":42,"load":0.7},{"name":"beta","online":false,"quota":-1}],"jobs":[{"id":"demo","title":"验收","phase":"rejected","findings":1,"details":[{"severity":"high","detail":"缺少测试"}],"developer":"alpha","auditor":"beta"}]}`), &b)
	if err != nil {
		t.Fatal(err)
	}
	out := drawBoard(b, 0, 100, 24, false, "")
	for _, s := range []string{"运行中", "42%", "离线", "alpha → beta", "驳回", "缺少测试", "验收"} {
		if !strings.Contains(out, s) {
			t.Fatal(s, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Fatal("ANSI in plain output")
	}
}
func TestBoardBoundaries(t *testing.T) {
	b := board{Service: "\x1b[2J\r\nwrong"}
	for i := 0; i < 60; i++ {
		b.Jobs = append(b.Jobs, taskRow{ID: "test", Phase: "blocked"})
	}
	b.Jobs[59].ID = "last"
	s := drawBoard(b, 59, 80, 17, false, "")
	if !strings.Contains(s, "last") || strings.Contains(s, "\x1b") || strings.Count(s, "\n") > 17 {
		t.Fatal(s)
	}
	if !strings.Contains(drawBoard(b, 0, 42, 12, false, ""), "扩大终端") {
		t.Fatal("small window")
	}
	if !strings.Contains(drawBoard(board{}, 0, 80, 24, false, ""), "没有任务") {
		t.Fatal("empty state")
	}
}
