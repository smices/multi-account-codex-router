package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func uiReloadTestHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_ROUTER_DISABLE_SHARED", "")
	t.Setenv("CODEX_ROUTER_SHARED_PATHS", "")
}

func uiReloadBundle(t *testing.T, label string) ([]byte, string) {
	t.Helper()
	script := fmt.Sprintf(`window.bundleName = %q;`, label)
	page := fmt.Sprintf(`<html><head><script>%s</script></head><body>Codex Router %s</body></html>`, script, label)
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	if _, err := gz.Write([]byte(page)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := body.Bytes()
	hash := sha256.Sum256(compressed)
	header, err := json.Marshal(struct {
		Format int    `json:"format"`
		API    int    `json:"api"`
		Size   int    `json:"size"`
		SHA256 string `json:"sha256"`
	}{Format: 1, API: 1, Size: len(compressed), SHA256: fmt.Sprintf("%x", hash[:])})
	if err != nil {
		t.Fatal(err)
	}
	pack := append(append(header, '\n'), compressed...)
	scriptHash := sha256.Sum256([]byte(script))
	policyHash := "'sha256-" + base64.StdEncoding.EncodeToString(scriptHash[:]) + "'"
	return pack, policyHash
}

func workbenchPage(t *testing.T, w *workbench) (string, string) {
	t.Helper()
	out := httptest.NewRecorder()
	w.ServeHTTP(out, httptest.NewRequest("GET", "http://"+w.host+"/", nil))
	if out.Code != 200 {
		t.Fatalf("GET / returned %d", out.Code)
	}
	return out.Body.String(), out.Header().Get("Content-Security-Policy")
}

func assertWorkbenchPage(t *testing.T, w *workbench, label, hash string) {
	t.Helper()
	page, policy := workbenchPage(t, w)
	if !strings.Contains(page, "Codex Router "+label) || !strings.Contains(page, `window.bundleName = "`+label+`";`) {
		t.Fatalf("unexpected page for %q: %s", label, page)
	}
	if !strings.Contains(policy, hash) {
		t.Fatalf("CSP does not authorize %q script", label)
	}
}

func TestWorkbenchUIReloadKeepsCSPSessionAndRollback(t *testing.T) {
	uiReloadTestHome(t)
	w, err := newWorkbench("127.0.0.1:43111")
	if err != nil {
		t.Fatal(err)
	}
	token := w.pair(w.issue())
	initialPage, initialPolicy := workbenchPage(t, w)

	packA, hashA := uiReloadBundle(t, "alpha")
	if err := installUIBundle(packA); err != nil {
		t.Fatal(err)
	}
	page, policy := workbenchPage(t, w)
	if page != initialPage || policy != initialPolicy {
		t.Fatal("install unexpectedly changed the active workbench")
	}
	assetA, err := activeUI()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.reloadUI(); err != nil {
		t.Fatal(err)
	}
	assertWorkbenchPage(t, w, "alpha", hashA)
	if !w.authorized(token) {
		t.Fatal("UI reload expired the existing web session")
	}

	packB, hashB := uiReloadBundle(t, "beta")
	if err := installUIBundle(packB); err != nil {
		t.Fatal(err)
	}
	page, policy = workbenchPage(t, w)
	if !strings.Contains(page, "Codex Router alpha") || !strings.Contains(policy, hashA) || strings.Contains(page, "Codex Router beta") {
		t.Fatal("install changed the active page before reload")
	}
	if err := w.reloadUI(); err != nil {
		t.Fatal(err)
	}
	assertWorkbenchPage(t, w, "beta", hashB)
	_, policy = workbenchPage(t, w)
	if strings.Contains(policy, hashA) {
		t.Fatal("CSP retained the previous bundle's script after reload")
	}
	if !w.authorized(token) {
		t.Fatal("hot reload replaced the existing web session")
	}
	if err := rollbackUI(); err != nil {
		t.Fatal(err)
	}
	if err := w.reloadUI(); err != nil {
		t.Fatal(err)
	}
	assertWorkbenchPage(t, w, "alpha", hashA)
	_, policy = workbenchPage(t, w)
	if strings.Contains(policy, hashB) {
		t.Fatal("CSP retained the rolled-back bundle's script")
	}
	asset, err := activeUI()
	if err != nil || asset.id != assetA.id {
		t.Fatalf("rollback selected %v, want %q (err %v)", asset, assetA.id, err)
	}
	if !w.authorized(token) {
		t.Fatal("rollback replaced the existing web session")
	}
}

func TestWorkbenchUIReloadInvalidPackageKeepsWorkingPage(t *testing.T) {
	uiReloadTestHome(t)
	w, err := newWorkbench("127.0.0.1:43111")
	if err != nil {
		t.Fatal(err)
	}
	token := w.pair(w.issue())
	pack, hash := uiReloadBundle(t, "stable")
	if err := installUIBundle(pack); err != nil {
		t.Fatal(err)
	}
	if err := w.reloadUI(); err != nil {
		t.Fatal(err)
	}
	beforePage, beforePolicy := workbenchPage(t, w)
	asset, err := activeUI()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uiStorePath(asset.id+".ui"), []byte("damaged package"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.reloadUI(); err == nil {
		t.Fatal("reload accepted a damaged package")
	}
	afterPage, afterPolicy := workbenchPage(t, w)
	if afterPage != beforePage || afterPolicy != beforePolicy || !strings.Contains(afterPolicy, hash) {
		t.Fatal("failed reload changed the working page or its CSP")
	}
	if !w.authorized(token) {
		t.Fatal("failed reload expired the existing web session")
	}
}

func TestWorkbenchUIReloadControlSocket(t *testing.T) {
	// A short fake home keeps the real control path under the Unix socket limit.
	home, err := os.MkdirTemp("/tmp", "ui-socket-")
	wfCheck(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	w, err := newWorkbench("127.0.0.1:43111")
	if err != nil {
		t.Fatal(err)
	}
	pack, hash := uiReloadBundle(t, "socket")
	if err := installUIBundle(pack); err != nil {
		t.Fatal(err)
	}
	asset, err := activeUI()
	if err != nil {
		t.Fatal(err)
	}
	path := privatePath(webControl)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = l.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveWebControl(ctx, l, w, cancel)
	}()
	t.Cleanup(func() {
		cancel()
		_ = l.Close()
		<-done
	})

	status, live, err := uiControl("ui-status")
	if err != nil || !live || status.UI != uiBuiltin || status.Code != "" {
		t.Fatal("status changed the current page or issued a code")
	}
	wfCheck(t, run([]string{"ui", "reload"}))
	reply, err := webClient(path, "ui-status")
	if err != nil {
		t.Fatal(err)
	}
	if reply.UI != asset.id || reply.Error != "" {
		t.Fatal("controller did not load selected interface")
	}
	assertWorkbenchPage(t, w, "socket", hash)
	wfCheck(t, os.WriteFile(uiStorePath(asset.id+".ui"), []byte("corrupt"), 0600))
	reply, live, err = uiControl("ui-reload")
	if !live || err == nil || reply.UI != asset.id || reply.Code != "" {
		t.Fatal("corrupt reload did not preserve the active interface")
	}
	assertWorkbenchPage(t, w, "socket", hash)
	wfCheck(t, run([]string{"ui", "rollback"}))
	reply, live, err = uiControl("ui-status")
	if err != nil || !live || reply.UI != uiBuiltin {
		t.Fatal("rollback did not switch running workbench to builtin")
	}
}
