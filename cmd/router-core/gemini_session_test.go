package main

import (
	"strings"
	"testing"
)

func TestOptionalGeminiSession(t *testing.T) {
	for _, args := range [][]string{nil, {"-a", "3"}, {"--", "--gemini"}, {"exec", "--gemini"}} {
		parsed, err := parseAccountRouterArgs(args)
		if err != nil || parsed.gemini {
			t.Fatal("default invocation changed")
		}
	}
	p, e := parseAccountRouterArgs([]string{"--gemini", "-a", "3", "resume", "fixture"})
	if e != nil || !p.gemini || p.accountID != 3 || strings.Join(p.codexArgs, " ") != "resume fixture" {
		t.Fatal("routing changed")
	}
	args := geminiSessionArgs(`local "binary"`)
	if len(args) != 2 || args[0] != "-c" || !strings.Contains(args[1], `default_tools_approval_mode="prompt"`) || !strings.Contains(args[1], `command="local \"binary\""`) {
		t.Fatal("unsafe config")
	}
}
