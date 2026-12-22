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

func TestWebModelCatalogIsolatesAccountsAndRejectsLegacySharedCache(t *testing.T) {
	accountTestHome(t)
	fixture := filepath.Join(webModelTestHome(t), "models_cache.json")
	data, e := os.ReadFile(fixture)
	if e != nil {
		t.Fatal(e)
	}
	shared := filepath.Join(sharedHome(), "models_cache.json")
	if e = os.MkdirAll(sharedHome(), 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(shared, data, 0600); e != nil {
		t.Fatal(e)
	}
	for _, id := range []int{1, 2, 3} {
		home := accountHome(id)
		if e = os.MkdirAll(home, 0700); e != nil {
			t.Fatal(e)
		}
		target := shared
		if id == 2 {
			target = filepath.Join("..", "shared", "models_cache.json")
		} else if id == 3 {
			target = fixture
		}
		if e = os.Symlink(target, filepath.Join(home, "models_cache.json")); e != nil {
			t.Fatal(e)
		}
		options := webModelOptions(home)
		if len(options) != 0 {
			t.Fatalf("legacy or unrelated symlink exposed model capabilities for fixture %d", id)
		}
	}
	writeTestAccountConfig(t, M{"id": 1, "name": "one", "home": accountHome(1)}, M{"id": 2, "name": "two", "home": accountHome(2)})
	catalog := webModelCatalog()
	if len(catalog[1]) != 0 || len(catalog[2]) != 0 {
		t.Fatal("legacy shared catalog leaked into accounts")
	}
	for id, model := range map[int]string{1: "account-one", 2: "account-two"} {
		if e = os.Remove(filepath.Join(accountHome(id), "models_cache.json")); e != nil {
			t.Fatal(e)
		}
		if e = writeMap(filepath.Join(accountHome(id), "models_cache.json"), M{"models": []any{M{
			"slug": model, "visibility": "list", "supported_in_api": true,
			"supported_reasoning_levels": []any{M{"effort": "medium"}},
		}}}); e != nil {
			t.Fatal(e)
		}
	}
	catalog = webModelCatalog()
	if len(catalog[1]) != 1 || catalog[1][0]["id"] != "account-one" || len(catalog[2]) != 1 || catalog[2][0]["id"] != "account-two" {
		t.Fatalf("account catalogs were not independent: %#v", catalog)
	}
	if _, e = webModelArgs(accountHome(1), webModelChoice{Model: "account-one", Effort: "medium"}); e != nil {
		t.Fatal(e)
	}
	if _, e = webModelArgs(accountHome(1), webModelChoice{Model: "account-two"}); e == nil {
		t.Fatal("another account's model was accepted")
	}
}
