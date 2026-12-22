package main

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestWebFleetRowsProjectsOnlyQueuedFleetJobs(t *testing.T) {
	base := strings.Repeat("a", 40)
	sha := strings.Repeat("b", 40)
	rows := []any{
		M{
			"queued": true, "id": "0123456789abcdef", "title": "Fix a small issue", "phase": "passed",
			"developer": "dev-a", "auditor": "review-b", "base": base, "sha": sha,
			"error": "", "offline": false, "private": "must not escape",
		},
		M{"queued": false, "id": "1111111111111111", "title": "local work", "phase": "editing"},
		M{"queued": true, "id": "not-an-id", "title": "invalid row", "phase": "passed"},
		M{
			"queued": true, "id": "2222222222222222", "title": "ignored offline title", "phase": "passed",
			"developer": "dev-a", "auditor": "review-b", "base": base, "sha": sha, "offline": true,
		},
	}

	got := webFleetRows(rows)
	if len(got) != 2 {
		t.Fatalf("projected %d jobs, want 2", len(got))
	}
	wantKeys := []string{"base", "canReceive", "developer", "id", "offline", "phase", "reason", "reviewer", "title"}
	for _, row := range got {
		keys := make([]string, 0, len(row))
		for key := range row {
			keys = append(keys, key)
		}
		if !reflect.DeepEqual(sortedWebFleetKeys(keys), wantKeys) {
			t.Fatalf("unexpected API keys: %v", keys)
		}
		if _, found := row["private"]; found {
			t.Fatalf("unapproved field escaped: %#v", row)
		}
	}
	if got[0]["phase"] != "passed" || got[0]["base"] != "aaaaaaaaaaaa" || got[0]["canReceive"] != true {
		t.Fatalf("passed job projection lost its raw phase, base, or receive eligibility: %#v", got[0])
	}
	if got[0]["reason"] != "" {
		t.Fatalf("normal passed job should have no reason: %#v", got[0]["reason"])
	}
	if got[1]["offline"] != true || got[1]["title"] != "离线演练" || got[1]["canReceive"] != false {
		t.Fatalf("offline candidate was made receivable: %#v", got[1])
	}
}

func TestWebFleetRowsMasksErrorsAndPaths(t *testing.T) {
	rows := []any{M{
		"queued": true, "id": "0123456789abcdef", "title": "Read /Volumes/person/private/project", "phase": "blocked",
		"error": "failed at /home/person/private/token.txt", "offline": false,
	}}
	got := webFleetRows(rows)
	if len(got) != 1 {
		t.Fatalf("projected %d jobs, want 1", len(got))
	}
	if got[0]["title"] != "内容已隐藏" || got[0]["reason"] != "任务异常，详情已隐藏" {
		t.Fatalf("sensitive text was not masked: %#v", got[0])
	}
}

func TestWebFleetBindingMatchesActionHeadNodesAndRoles(t *testing.T) {
	binding := webFleetBinding{
		action: "fleet-manual", repo: "/work/repo", head: strings.Repeat("a", 40),
		developer: "dev-a", reviewer: "review-b", nodes: []string{"dev-a", "review-b"},
	}
	if !binding.matches("fleet-manual", "/work/repo", strings.Repeat("a", 40), "dev-a", "review-b", []string{"review-b", "dev-a"}) {
		t.Fatal("equivalent node order should preserve binding")
	}
	checks := []struct {
		name                            string
		action, repo, head, dev, review string
		nodes                           []string
	}{
		{"action", "fleet", "/work/repo", strings.Repeat("a", 40), "dev-a", "review-b", []string{"dev-a", "review-b"}},
		{"repo", "fleet-manual", "/work/other", strings.Repeat("a", 40), "dev-a", "review-b", []string{"dev-a", "review-b"}},
		{"head", "fleet-manual", "/work/repo", strings.Repeat("b", 40), "dev-a", "review-b", []string{"dev-a", "review-b"}},
		{"developer", "fleet-manual", "/work/repo", strings.Repeat("a", 40), "review-b", "review-b", []string{"dev-a", "review-b"}},
		{"reviewer", "fleet-manual", "/work/repo", strings.Repeat("a", 40), "dev-a", "dev-a", []string{"dev-a", "review-b"}},
		{"nodes", "fleet-manual", "/work/repo", strings.Repeat("a", 40), "dev-a", "review-b", []string{"dev-a", "review-c"}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if binding.matches(check.action, check.repo, check.head, check.dev, check.review, check.nodes) {
				t.Fatal("changed plan binding was accepted")
			}
		})
	}
}

func TestWebFleetPlanRejectsUnknownActionWithoutReadingMachineState(t *testing.T) {
	if _, execute, err := webFleetPlan("unknown", "", "", "", ""); err == nil || execute != nil {
		t.Fatalf("unknown action returned executable plan: execute=%v err=%v", execute != nil, err)
	}
}

func TestWebFleetManualJobRef(t *testing.T) {
	batch, job, ok := webFleetManualJobRef("0123456789abcdef:fedcba9876543210")
	if !ok || batch != "0123456789abcdef" || job != "fedcba9876543210" {
		t.Fatalf("valid manual candidate reference rejected: %q %q %v", batch, job, ok)
	}
	for _, value := range []string{"0123456789abcdef", "../bad:fedcba9876543210", "0123456789abcdef:bad", "0123456789abcdef:fedcba9876543210:extra"} {
		if _, _, ok := webFleetManualJobRef(value); ok {
			t.Fatalf("invalid manual candidate reference accepted: %q", value)
		}
	}
}

func sortedWebFleetKeys(keys []string) []string {
	copyKeys := append([]string(nil), keys...)
	sort.Strings(copyKeys)
	return copyKeys
}
