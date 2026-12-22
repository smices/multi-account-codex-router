package main

import (
	"strings"
	"testing"
	"time"
)

func TestWebDirectoriesTraversal(t *testing.T) {
	setupWebHAPITest(t)
	original := webHAPIHubAPICallFactory
	valid := true
	webHAPIHubAPICallFactory = func() (hubCall, error) {
		existing, _ := original()
		return func(route string, query M) (M, error) {
			if strings.HasSuffix(route, "/list-directory") {
				if strings.TrimRight(str(query["path"]), "/") != testHAPIRoot || query["includeHidden"] != false {
					t.Fatal("unexpected enumeration")
				}
				rows := []any{M{"name": "..", "type": "directory"}, M{"name": "a/b", "type": "directory"}, M{"name": ".hidden", "type": "directory"}, M{"name": "file", "type": "file"}, M{"name": "alias", "type": "symlink"}}
				if valid {
					rows = append(rows, M{"name": "example", "type": "directory", "isGitRepo": true})
				}
				return M{"success": true, "entries": rows}, nil
			}
			return existing(route, query)
		}, nil
	}
	view, err := webHAPIOverview()
	if err != nil {
		t.Fatal(err)
	}
	root := view["machines"].([]M)[0]["dirs"].([]M)[0]
	result, err := webDirectories(str(root["id"]))
	if err != nil {
		t.Fatal(err)
	}
	dirs := result["dirs"].([]M)
	if len(dirs) != 1 || dirs[0]["git"] != true || dirs[0]["name"] != "example" || strings.Contains(mustJSON(result), testHAPIRoot) {
		t.Fatal("directory boundary")
	}
	_, run, e := webHAPIPlan("hapi-spawn", str(dirs[0]["id"]), "demo")
	if e != nil {
		t.Fatal(e)
	}
	called := false
	webHAPICommand = func(args []string, _ string, _ time.Duration) error {
		called = true
		if args[2] != testHAPIRoot+"/example" {
			t.Fatal("wrong directory")
		}
		return nil
	}
	valid = false
	if _, e = run(); e == nil || called {
		t.Fatal("stale directory")
	}
	valid = true
	if _, e = run(); e != nil || !called {
		t.Fatal("authorized spawn failed")
	}
	if _, e = webDirectories(testHAPIRoot); e == nil {
		t.Fatal("raw path")
	}
}
