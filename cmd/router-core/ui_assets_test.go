package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestUIBundleValidation(t *testing.T) {
	uiReloadTestHome(t)
	data, _ := uiReloadBundle(t, "local")
	head, body, _ := bytes.Cut(data, []byte{'\n'})
	var m uiManifest
	wfCheck(t, json.Unmarshal(head, &m))
	modify := func(fn func(*uiManifest)) []byte {
		v := m
		fn(&v)
		h, err := json.Marshal(v)
		wfCheck(t, err)
		return append(append(h, '\n'), body...)
	}
	for name, bad := range map[string][]byte{
		"no-header": body, "empty": nil, "truncated": data[:len(data)-1],
		"trailing-json":    bytes.Replace(data, []byte("}\n"), []byte("}{}\n"), 1),
		"header-too-large": append(bytes.Repeat([]byte{' '}, 1025), data...),
		"extra-field":      bytes.Replace(data, []byte("{"), []byte(`{"url":"ignored",`), 1),
		"format":           modify(func(v *uiManifest) { v.Format++ }),
		"api":              modify(func(v *uiManifest) { v.API++ }),
		"checksum":         modify(func(v *uiManifest) { v.SHA256 = clusterChecksum(nil) }),
		"size":             modify(func(v *uiManifest) { v.Size++ }),
		"oversize":         make([]byte, uiBundleLimit+1),
	} {
		if err := installUIBundle(bad); err == nil {
			t.Errorf("accepted invalid bundle: %s", name)
		}
	}
	if existsEntry(uiStorePath("")) {
		t.Fatal("invalid bundles created local state")
	}
	for name, source := range map[string]string{
		"empty":        "<html></html>",
		"external":     `<ScRiPt SRC = "/app.js"></ScRiPt><script>ok()</script>`,
		"invalid-utf8": "<script>bad()</script>\xff",
		"too-many":     strings.Repeat("<script>test()</script>", 129),
		"expansion":    strings.Repeat("x", uiPageLimit+1),
	} {
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		_, e := z.Write([]byte(source))
		wfCheck(t, e)
		wfCheck(t, z.Close())
		if _, err := uiPage(buf.Bytes(), "test"); err == nil {
			t.Errorf("accepted invalid page: %s", name)
		}
	}
	for _, bad := range [][]byte{body[:len(body)-1], bytes.Repeat(body, 2), []byte("invalid")} {
		if _, err := uiPage(bad, "test"); err == nil {
			t.Fatal("accepted damaged or concatenated gzip streams")
		}
	}
}

func TestUICheckoutRequiresExplicitTrustedBuild(t *testing.T) {
	uiReloadTestHome(t)
	root := t.TempDir()
	build := filepath.Join(root, "workbench-ui", "build")
	target := filepath.Join(build, "workbench.ui")
	wfCheck(t, os.MkdirAll(build, 0700))
	t.Chdir(root)
	a, _ := uiReloadBundle(t, "not-approved")
	outside := filepath.Join(root, "downloaded.ui")
	wfCheck(t, os.WriteFile(outside, a, 0600))
	wfCheck(t, os.Symlink(outside, target))
	if err := updateUI(root); err == nil {
		t.Fatal("accepted symlinked package")
	}
	wfCheck(t, os.Remove(target))
	wfCheck(t, os.WriteFile(target, a, 0600))
	wfCheck(t, os.Chmod(target, 0666))
	if err := updateUI(root); err == nil {
		t.Fatal("accepted writable package")
	}
	wfCheck(t, os.Chmod(target, 0600))
	wfCheck(t, os.Chmod(build, 0777))
	if err := updateUI(root); err == nil {
		t.Fatal("accepted writable checkout directory")
	}
	wfCheck(t, os.Chmod(build, 0700))
	for _, args := range [][]string{{"ui", "reload", outside}, {"ui", "install", outside}, {"update", "ui", outside}, {"-a", "3", "ui", "status"}} {
		if err := run(args); err == nil {
			t.Fatal("accepted untrusted or unsupported CLI arguments")
		}
	}
	wfCheck(t, run([]string{"ui", "status"}))
	wfCheck(t, run([]string{"ui", "reload"}))
	if existsEntry(uiStorePath("")) {
		t.Fatal("status or reload implicitly installed a build")
	}
	asset, err := activeUI()
	wfCheck(t, err)
	if asset.id != uiBuiltin {
		t.Fatal("auto-loaded a package from current directory")
	}
	wfCheck(t, updateUI(root))
	s, err := readUISelection()
	wfCheck(t, err)
	if s.Current != clusterChecksum(a) || s.Previous != uiBuiltin {
		t.Fatal("unexpected first pin")
	}
	for _, file := range []string{"current.json", s.Current + ".ui"} {
		wfCheck(t, owned(uiStorePath(file), 0))
	}
	wfCheck(t, run([]string{"ui", "builtin"}))
	wfCheck(t, run([]string{"ui", "rollback"}))
	s, err = readUISelection()
	wfCheck(t, err)
	if s.Current != clusterChecksum(a) {
		t.Fatal("could not undo switching to builtin")
	}
}

func TestUIStartupFallbackAndRepair(t *testing.T) {
	uiReloadTestHome(t)
	a, _ := uiReloadBundle(t, "a")
	b, _ := uiReloadBundle(t, "b")
	c, _ := uiReloadBundle(t, "c")
	idA, idB := clusterChecksum(a), clusterChecksum(b)
	if err := rollbackUI(); err == nil {
		t.Fatal("nothing to roll back before first installation")
	}
	wfCheck(t, installUIBundle(a))
	wfCheck(t, installUIBundle(b))
	wfCheck(t, installUIBundle(b))
	check := func(want string, fallback bool) {
		t.Helper()
		asset, err := activeUI()
		wfCheck(t, err)
		if asset.id != want || (asset.warning != "") != fallback {
			t.Fatalf("wrong startup version or warning: %s, %t", uiLabel(asset.id), asset.warning != "")
		}
	}
	check(idB, false)
	// Even a fully self-consistent replacement must match the local pin.
	wfCheck(t, os.WriteFile(uiStorePath(idB+".ui"), c, 0600))
	check(idA, true)
	if uiStatus() == nil || uiCommand([]string{"reload"}) == nil {
		t.Fatal("corruption was not reported")
	}
	wfCheck(t, installUIBundle(b))
	check(idB, false)
	wfCheck(t, os.Chmod(uiStorePath(idB+".ui"), 0644))
	check(idA, true)
	wfCheck(t, os.Remove(uiStorePath(idA+".ui")))
	check(uiBuiltin, true)
	if rollbackUI() == nil {
		t.Fatal("accepted missing previous version")
	}
	wfCheck(t, os.WriteFile(uiStorePath("current.json"), []byte(`{"current":"../untrusted"}`), 0600))
	check(uiBuiltin, true)
	wfCheck(t, uiCommand([]string{"builtin"}))
	check(uiBuiltin, false)
	wfCheck(t, installUIBundle(a))
	wfCheck(t, installUIBundle(b))
	wfCheck(t, installUIBundle(c))
	if existsEntry(uiStorePath(idA + ".ui")) {
		t.Fatal("third version failed to retire obsolete pin")
	}
	wfCheck(t, rollbackUI())
	check(idB, false)
}

func TestUIConcurrentPageAndPolicy(t *testing.T) {
	uiReloadTestHome(t)
	a, ha := uiReloadBundle(t, "one")
	b, hb := uiReloadBundle(t, "two")
	wfCheck(t, installUIBundle(a))
	wfCheck(t, installUIBundle(b))
	w, err := newWorkbench("127.0.0.1:43111")
	wfCheck(t, err)
	var wg sync.WaitGroup
	defer wg.Wait()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 80 {
				out := httptest.NewRecorder()
				w.ServeHTTP(out, httptest.NewRequest("GET", "http://"+w.host+"/", nil))
				html, policy := out.Body.String(), out.Header().Get("Content-Security-Policy")
				if !(strings.Contains(html, "Router one") && strings.Contains(policy, ha) || strings.Contains(html, "Router two") && strings.Contains(policy, hb)) {
					t.Error("page was served with the wrong script policy")
					return
				}
			}
		}()
	}
	for range 12 {
		wfCheck(t, rollbackUI())
		wfCheck(t, w.reloadUI())
	}
}
