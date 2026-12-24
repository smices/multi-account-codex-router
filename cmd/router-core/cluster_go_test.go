package main

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNodeGoPackageRoundTrip(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	repo := t.TempDir()
	source := t.TempDir()
	artifact := "example.test/!demo/@v/v1.0.0.mod"
	wfCheck(t, os.MkdirAll(filepath.Dir(filepath.Join(source, artifact)), 0700))
	wfCheck(t, os.WriteFile(filepath.Join(source, artifact), []byte("module example.test/Demo\n"), 0600))
	wfCheck(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module sample\n"), 0600))
	wfCheck(t, os.WriteFile(filepath.Join(repo, "go.sum"), []byte("example.test/Demo v1.0.0/go.mod h1:sample\n"), 0600))
	key, list, err := moduleKey(repo)
	wfCheck(t, err)
	b, err := modulePackage(source, list)
	wfCheck(t, err)
	if _, _, err := nodeHandle(M{"op": "install-go-cache", "key": key}, b, true); err == nil {
		t.Fatal("worker-only key permitted installation")
	}
	if _, _, err := installModulePackage("../test", b); err == nil {
		t.Fatal("accepted invalid key")
	}
	info, _, err := nodeHandle(M{"op": "install-go-cache", "key": key}, b, false)
	wfCheck(t, err)
	if info["installed"] != clusterChecksum(b) {
		t.Fatal("bad receipt")
	}
	stage := t.TempDir()
	proxy, err := localModuleProxy(repo, stage)
	wfCheck(t, err)
	if !strings.HasPrefix(proxy, "file:///") {
		t.Fatal("not a local module source")
	}
	got, err := os.ReadFile(filepath.Join(stage, "go-proxy", artifact))
	wfCheck(t, err)
	if string(got) != "module example.test/Demo\n" {
		t.Fatal("corrupt package")
	}
	joint := t.TempDir()
	for _, dir := range []string{".git", "scripts", "service"} {
		wfCheck(t, os.Mkdir(filepath.Join(joint, dir), 0700))
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		body, e := os.ReadFile(filepath.Join(repo, name))
		wfCheck(t, e)
		wfCheck(t, os.WriteFile(filepath.Join(joint, "service", name), body, 0600))
	}
	if proxy, e := localModuleProxy(joint, t.TempDir()); e != nil || proxy == "" {
		t.Fatal("missing single-project joint proxy", e)
	}
	wfCheck(t, os.Mkdir(filepath.Join(joint, "other"), 0700))
	if proxy, e := localModuleProxy(joint, t.TempDir()); e != nil || proxy != "" {
		t.Fatal("single-project proxy leaked to an aggregate")
	}
	wfCheck(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module changed\n"), 0600))
	if proxy, e := localModuleProxy(repo, t.TempDir()); proxy != "" || e != nil {
		t.Fatal("cache served for a different project")
	}
}

func TestNodeGoPackageRejectsInvalidMembers(t *testing.T) {
	for _, member := range []struct {
		name  string
		kind  byte
		count int
	}{
		{"../example/@v/v1.zip", tar.TypeReg, 1}, {"x/@v/v1.zip", tar.TypeSymlink, 1},
		{"x/@v/v1.zip", tar.TypeReg, 2}, {"x/@v/secret", tar.TypeReg, 1},
		{"/x/@v/v1.mod", tar.TypeReg, 1}, {"x/./y/@v/v1.mod", tar.TypeReg, 1},
	} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for n := 0; n < member.count; n++ {
			size := int64(1)
			if member.kind == tar.TypeSymlink {
				size = 0
			}
			wfCheck(t, tw.WriteHeader(&tar.Header{Name: member.name, Typeflag: member.kind, Size: size}))
			if size > 0 {
				_, err := tw.Write([]byte("a"))
				wfCheck(t, err)
			}
		}
		wfCheck(t, tw.Close())
		if unpackModulePackage(b.Bytes(), "") == nil {
			t.Fatalf("accepted unsafe member %s", member.name)
		}
	}
}

func TestNodeGoPackageSafeErrors(t *testing.T) {
	for hint, want := range map[string]string{
		"Operation not permitted": "权限", "dial tcp": "网络", "command not found": "构建工具", "checksum mismatch": "校验失败", "go-proxy/absent": "依赖不完整", "unexpected": "退出异常",
	} {
		err := nodeProjectFailure("private-marker " + hint)
		if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-marker") {
			t.Fatalf("unsafe or missing diagnosis for %s", hint)
		}
	}
}

func TestNodeProjectSandboxAncestorMetadataOnly(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires sandbox-exec")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	work := filepath.Join(home, "nested", "checkout")
	wfCheck(t, os.MkdirAll(work, 0700))
	sibling := filepath.Join(home, "nested", "private")
	wfCheck(t, os.WriteFile(sibling, []byte("private"), 0600))
	_, e := nodeGit(work, "init", "--quiet")
	wfCheck(t, e)
	wfCheck(t, os.WriteFile(filepath.Join(work, "go.mod"), []byte("module demo\n"), 0600))
	_, e = nodeGit(work, "add", "go.mod")
	wfCheck(t, e)
	_, e = nodeGit(work, "commit", "-qm", "demo")
	wfCheck(t, e)
	cmd := []string{"/bin/sh", "-ec", `
 git diff --exit-code HEAD -- go.mod
 test -r go.mod
 if cat "$1" >/dev/null 2>&1 || ls .. >/dev/null 2>&1 || echo changed > "$1" 2>/dev/null; then exit 81; fi
 echo ok > marker
 `, "test", sibling}
	wfCheck(t, nodeProjectCommand(work, cmd, time.Minute, false))
	b, err := os.ReadFile(sibling)
	if err != nil || string(b) != "private" || !regular(filepath.Join(work, "marker")) {
		t.Fatal("sandbox did not preserve the boundary")
	}
}
