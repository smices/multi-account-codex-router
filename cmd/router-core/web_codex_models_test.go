package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func webModelTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	cache := M{"models": []any{
		M{
			"slug": "fixture-model", "visibility": "list", "supported_in_api": true,
			"additional_speed_tiers": []any{"fast", "ultrafast", "turbo", "fast"},
			"service_tiers":          []any{M{"id": "priority", "name": "Fast"}},
			"supported_reasoning_levels": []any{
				M{"effort": "medium"}, M{"effort": "high"}, M{"effort": "fast"}, M{"effort": "high"},
			},
		},
		M{"slug": "hidden-model", "visibility": "hide", "supported_in_api": true, "supported_reasoning_levels": []any{M{"effort": "high"}}},
		M{"slug": "unsupported-model", "visibility": "list", "supported_in_api": false},
		M{"slug": "unsafe slug", "visibility": "list", "supported_in_api": true},
	}}
	if err := writeMap(filepath.Join(home, "models_cache.json"), cache); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestWebModelOptionsUsesOnlyListedAPICapabilities(t *testing.T) {
	home := webModelTestHome(t)
	got := webModelOptions(home)
	if len(got) != 1 || got[0]["id"] != "fixture-model" {
		t.Fatalf("unexpected exposed models: %#v", got)
	}
	if !reflect.DeepEqual(got[0]["efforts"], []string{"medium", "high"}) {
		t.Fatalf("reasoning choices did not match advertised supported levels: %#v", got[0]["efforts"])
	}
	if !reflect.DeepEqual(got[0]["speeds"], []string{"fast", "ultrafast"}) {
		t.Fatalf("speed choices did not match advertised additional tiers: %#v", got[0]["speeds"])
	}
}

func TestWebModelArgsValidatesCacheAndBuildsConfigArguments(t *testing.T) {
	home := webModelTestHome(t)
	args, err := webModelArgs(home, webModelChoice{Model: "fixture-model", Effort: "high", Speed: "fast"})
	want := []string{"--model", "fixture-model", "-c", `model_reasoning_effort="high"`, "-c", `service_tier="fast"`}
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Fatalf("valid selection produced wrong args: %v err=%v", args, err)
	}
	args, err = webModelArgs(home, webModelChoice{Model: "fixture-model"})
	if err != nil || !reflect.DeepEqual(args, []string{"--model", "fixture-model"}) {
		t.Fatalf("model-only selection was rejected or changed: %v err=%v", args, err)
	}
	args, err = webModelArgs(filepath.Join(t.TempDir(), "missing-home"), webModelChoice{})
	if err != nil || len(args) != 0 {
		t.Fatalf("empty choice should produce no flags: %v err=%v", args, err)
	}

	invalid := []webModelChoice{
		{Effort: "high"},
		{Speed: "fast"},
		{Model: "hidden-model"},
		{Model: "unsupported-model"},
		{Model: "fixture-model", Effort: "ultra"},
		{Model: "fixture-model", Speed: "priority"},
		{Model: "fixture-model", Speed: "turbo"},
		{Model: `fixture-model -c`, Effort: `high" --unsafe`},
	}
	for _, choice := range invalid {
		if args, err := webModelArgs(home, choice); err == nil || args != nil {
			t.Errorf("invalid selection accepted: %#v -> %v err=%v", choice, args, err)
		}
	}
}

func TestWebModelOptionsRejectsOversizedCache(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(strings.Repeat(" ", webModelCacheLimit+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := webModelOptions(home); len(got) != 0 {
		t.Fatalf("oversized cache exposed model choices: %#v", got)
	}
	if args, err := webModelArgs(home, webModelChoice{Model: "fixture-model"}); err == nil || args != nil {
		t.Fatalf("model selection without a valid cache was accepted: %v err=%v", args, err)
	}
}
