package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlockedCandidateHasUsageWithoutPayload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wfCheck(t, os.Mkdir(nodeWorkspace(), 0700))
	base, initial, err := clusterFixture()
	wfCheck(t, err)
	bin := t.TempDir()
	const fake = `#!/bin/sh
printf 'hello' > .env
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":17,"output_tokens":4}}'
`
	wfCheck(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(fake), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	req := M{"job": randomHex(8), "op": "develop", "sha": base, "base": base, "goal": "sample"}
	metrics, body, err := fleetRecorded(req, initial)
	if err == nil || !strings.Contains(err.Error(), "敏感文件") || len(body) != 0 || len(metrics) != 3 || num(metrics["tokens"]) != 21 {
		t.Fatal("content guard did not fail closed with measured usage")
	}
	if start, end := codexInterval(metrics); start == 0 || end < start {
		t.Fatal("duration missing")
	}
	if _, _, err = fleetRecorded(req, initial); err == nil || err.Error() != fleetIncomplete {
		t.Fatal("blocked work unexpectedly replayed")
	}
}

func TestFailedUsageFrameProjection(t *testing.T) {
	body := "never accept this patch"
	report := M{"size": len(body), "sum": clusterChecksum([]byte(body)), "error": "failed", "pass": true, "text": "private", "tokens": 26, "codexStartedMs": 1001, "codexEndedMs": 1022}
	script := transportScript(t, report, body)
	for _, op := range []string{"develop", "review", "doctor"} {
		metrics, b, err := clusterTransport([]string{script}, "node", op, nil, nil)
		if err == nil || len(b) != 0 || strings.Contains(err.Error(), "private") {
			t.Fatal("error frame leaked data")
		}
		if op == "doctor" {
			if metrics != nil {
				t.Fatal("unexpected metrics for probe")
			}
		} else if len(metrics) != 3 || num(metrics["tokens"]) != 26 || metrics["codexStartedMs"] != int64(1001) || metrics["codexEndedMs"] != int64(1022) {
			t.Fatal("wrong projection")
		}
	}
	report["tokens"] = -1
	if _, ok := nodeFailedUsage(report)["tokens"]; ok {
		t.Fatal("negative token count retained")
	}
	report["codexEndedMs"] = 500
	if nodeFailedUsage(report) != nil {
		t.Fatal("invalid interval retained")
	}
}
