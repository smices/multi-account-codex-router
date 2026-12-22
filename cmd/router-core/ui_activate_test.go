package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUIActivationLostControlKeepsBothPins(t *testing.T) {
	uiReloadTestHome(t)
	root := t.TempDir()
	path := filepath.Join(root, "workbench-ui", "build", "workbench.ui")
	wfCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
	first, _ := uiReloadBundle(t, "original")
	a, _ := uiReloadBundle(t, "working")
	wfCheck(t, installUIBundle(first))
	wfCheck(t, installUIBundle(a))
	w, e := newWorkbench("127.0.0.1:44111")
	wfCheck(t, e)
	wfCheck(t, os.WriteFile(privatePath(webControl), []byte("unreachable"), 0600))
	for _, label := range []string{"one", "two"} {
		data, _ := uiReloadBundle(t, label)
		wfCheck(t, os.WriteFile(path, data, 0600))
		if updateUI(root) == nil || uiCommand([]string{"rollback"}) == nil || uiCommand([]string{"builtin"}) == nil {
			t.Fatal("accepted update without a control channel")
		}
		s, e := readUISelection()
		wfCheck(t, e)
		disk, e := activeUI()
		wfCheck(t, e)
		if w.uiID != clusterChecksum(a) || s.Current != w.uiID || disk.id != w.uiID || s.Previous != clusterChecksum(first) {
			t.Fatal("failed update changed serving, startup, or rollback version")
		}
		if existsEntry(uiStorePath(clusterChecksum(data) + ".ui")) {
			t.Fatal("inactive package was retained")
		}
		_, e = loadUI(s.Previous)
		wfCheck(t, e)
	}
}

func TestUIActivationRefusesUnacknowledgedStage(t *testing.T) {
	home, e := os.MkdirTemp("/tmp", "ui-tx-")
	wfCheck(t, e)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	original, _ := uiReloadBundle(t, "known")
	wfCheck(t, installUIBundle(original))
	w, e := newWorkbench("127.0.0.1:44111")
	wfCheck(t, e)
	token := w.pair(w.issue())
	for _, invalid := range []string{"../outside:x", randomHex(8) + ":" + randomHex(32)} {
		if w.activateUI(invalid) == nil {
			t.Fatal("unknown activation accepted")
		}
	}
	ctl := privatePath(webControl)
	l, e := net.Listen("unix", ctl)
	wfCheck(t, e)
	defer l.Close()
	wfCheck(t, os.Chmod(ctl, 0600))
	done := make(chan bool, 1)
	go func() {
		for i, op := range []string{"ui-status", "ui-activate:"} {
			c, e := l.Accept()
			if e != nil {
				done <- false
				return
			}
			var v string
			if json.NewDecoder(c).Decode(&v) != nil || !strings.HasPrefix(v, op) {
				_ = c.Close()
				done <- false
				return
			}
			if i == 0 {
				_ = json.NewEncoder(c).Encode(webReply{URL: "http://" + w.host, UI: clusterChecksum(original), CanActivate: true})
			}
			_ = c.Close()
		}
		done <- true
	}()
	b, hash := uiReloadBundle(t, "candidate")
	if selectUI(clusterChecksum(b), b, true) == nil || !<-done {
		t.Fatal("missing acknowledgement was ignored")
	}
	s, e := readUISelection()
	wfCheck(t, e)
	if s.Current != clusterChecksum(original) || existsEntry(uiStorePath(clusterChecksum(b)+".ui")) {
		t.Fatal("aborted change left a new pin or package")
	}
	entries, e := filepath.Glob(uiStorePath(".stage-*"))
	wfCheck(t, e)
	if len(entries) > 0 {
		t.Fatal("stale requests can still commit")
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go serveWebControl(ctx, l, w, stop)
	wfCheck(t, selectUI(clusterChecksum(b), b, true))
	assertWorkbenchPage(t, w, "candidate", hash)
	wfCheck(t, uiCommand([]string{"rollback"}))
	status, _, e := uiControl("ui-status")
	wfCheck(t, e)
	if status.UI != clusterChecksum(original) || !w.authorized(token) {
		t.Fatal("rollback lost original page or pairing")
	}
	viewer, e := webClient(ctl, "open-viewer")
	wfCheck(t, e)
	if !viewer.ReadOnly || !w.canControl(token) || viewer.Code == "" {
		t.Fatal("invalid viewer code")
	}
	if w.canControl(w.pair(viewer.Code)) {
		t.Fatal("control socket granted write access")
	}
}
