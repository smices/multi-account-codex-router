package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestDeckProjection(t *testing.T) {
	type row struct {
		ID, Profile, Command, Title, Status, Path string
		Archived                                  bool
	}
	valid := row{"abcd-123", deckProfile, deckLauncher + " -a 7", "修复", "waiting", "private", false}
	input := []row{valid}
	for _, change := range []func(*row){
		func(s *row) { s.Archived = true },
		func(s *row) { s.Profile = "other" },
		func(s *row) { s.Command += "; true" },
		func(s *row) { s.ID = "--help" },
	} {
		r := valid
		change(&r)
		input = append(input, r)
	}
	input = append(input, row{"auto", deckProfile, deckLauncher, "\x1b[2J", "\r", "private", false})
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := deckRows(data)
	if err != nil || len(rows) != 2 || rows[0].Account != "7" || rows[1].Title != "未命名" || rows[1].Status != "unknown" || rows[1].Account != "" {
		t.Fatalf("%+v %v", rows, err)
	}
	projected, _ := json.Marshal(rows)
	if strings.Contains(string(projected), "private") || strings.Contains(string(projected), "codex.sh") {
		t.Fatal("exposed upstream fields")
	}
	for _, invalid := range []string{"null", "{}", "not JSON"} {
		if _, e := deckRows([]byte(invalid)); e == nil {
			t.Fatal("expected invalid response")
		}
	}
}

func TestDeckGuardrails(t *testing.T) {
	for _, args := range [][]string{{"new", "--account", "1;true", "job"}, {"new", "--account", "0", "job"}, {"new", "--", "a\nb"}, {"new", "--", strings.Repeat("界", 81)}, {"install"}, {"upgrade"}, {"attach", "-p"}, {"list", "--all"}} {
		if deck(args) == nil {
			t.Fatal(args)
		}
	}
	t.Setenv("AGENTDECK_ACCOUNT", "old")
	t.Setenv("CODEX_HOME", "previous")
	t.Setenv("CODEX_ROUTER_SCRIPT", "override")
	cmd := deckProcess(context.Background(), "list", "--json")
	if strings.Join(cmd.Args[1:], " ") != "-p codex-router list --json" {
		t.Fatal("profile not pinned")
	}
	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "AGENTDECK_ACCOUNT=") || strings.Contains(env, "CODEX_HOME=") || strings.Contains(env, "CODEX_ROUTER_SCRIPT=") || !strings.Contains(env, "AGENTDECK_TELEMETRY=0") {
		t.Fatal("invalid environment")
	}
}
