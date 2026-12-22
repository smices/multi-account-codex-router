package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGeminiServeProtocolWithSyntheticAgy(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
[ "$AGY_ADC_AUTH" = "true" ] || exit 21
[ -z "$OPENAI_API_KEY" ] || exit 22
[ "$#" -eq 7 ] || exit 23
[ "$1" = "--sandbox" ] || exit 24
[ "$2" = "--no-server" ] || exit 25
[ "$3" = "--mode=plan" ] || exit 26
[ "$4" = "--disable-slash-commands" ] || exit 27
[ "$5" = "--model=gemini-4-carbon-medium" ] || exit 28
[ "$6" = "--print-timeout=90s" ] || exit 29
case "$7" in --print=*) ;; *) exit 30 ;; esac
printf 'synthetic Gemini answer\n'
`
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("OPENAI_API_KEY", "must-not-be-forwarded")
	if !geminiReady() {
		t.Fatal("geminiReady did not find the synthetic agy executable")
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":"p","method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"gemini_consult","arguments":{"question":"synthetic question"}}}`,
	}, "\n")
	var output strings.Builder
	if err := geminiServe(strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	responses := make([]map[string]any, 0, 4)
	scanner := bufio.NewScanner(strings.NewReader(output.String()))
	for scanner.Scan() {
		var response map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			t.Fatalf("invalid server response: %v", err)
		}
		responses = append(responses, response)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(responses) != 4 {
		t.Fatalf("got %d responses, want 4 (initialized notification has no response)", len(responses))
	}
	initialize := responses[0]
	initResult := initialize["result"].(map[string]any)
	if initResult["protocolVersion"] != geminiProtocolVersion {
		t.Fatalf("unexpected protocol version: %#v", initResult)
	}
	listResult := responses[1]["result"].(map[string]any)
	tools := listResult["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != geminiToolName {
		t.Fatalf("unexpected tool list: %#v", tools)
	}
	if _, ok := responses[2]["result"].(map[string]any); !ok {
		t.Fatalf("ping did not return an empty result: %#v", responses[2])
	}
	callResult := responses[3]["result"].(map[string]any)
	content := callResult["content"].([]any)
	if callResult["isError"] == true || content[0].(map[string]any)["text"] != "synthetic Gemini answer" {
		t.Fatalf("unexpected consultation result: %#v", callResult)
	}
}

func TestGeminiServeRejectsInvalidToolArgumentsAndUnknownMethod(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"gemini_consult","arguments":{"question":"ok","extra":"no"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"not/a-method"}`,
		`[]`,
		`not-json`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}, "\n")
	var output strings.Builder
	if err := geminiServe(strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(strings.NewReader(output.String()))
	var errorsSeen []int
	for scanner.Scan() {
		var response geminiRPCResponse
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Error == nil {
			t.Fatalf("request unexpectedly succeeded: %s", scanner.Text())
		}
		errorsSeen = append(errorsSeen, response.Error.Code)
	}
	if len(errorsSeen) != 4 || errorsSeen[0] != -32602 || errorsSeen[1] != -32601 || errorsSeen[2] != -32600 || errorsSeen[3] != -32700 {
		t.Fatalf("unexpected JSON-RPC errors: %#v", errorsSeen)
	}
}

func TestGeminiConsultTimeoutStopsProcessGroup(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\nwhile :; do :; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", root)
	oldTimeout := geminiProcessTimeout
	geminiProcessTimeout = 100 * time.Millisecond
	t.Cleanup(func() { geminiProcessTimeout = oldTimeout })
	start := time.Now()
	if _, err := geminiConsult("bounded synthetic timeout test"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected bounded timeout error, got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("timeout cleanup took too long: %s", time.Since(start))
	}
}
