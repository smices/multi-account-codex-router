package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const proxyByteLimit = 256 << 20

var proxyItem = regexp.MustCompile(`^[a-zA-Z0-9!._~-]+(/[a-zA-Z0-9!._~-]+)*/@v/v[0-9][a-zA-Z0-9._+-]*\.(info|mod|zip)$`)
var errModulePackage = errors.New("Go 依赖包无效，请按当前依赖重新准备")

func moduleKey(repo string) (string, []byte, error) {
	var hashes []string
	var sums []byte
	for _, name := range []string{"go.mod", "go.sum"} {
		p := filepath.Join(repo, name)
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
			return "", nil, errors.New("请在含 go.mod 和 go.sum 的项目根目录执行")
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", nil, errModulePackage
		}
		hashes = append(hashes, clusterChecksum(b))
		if name == "go.sum" {
			sums = b
		}
	}
	return digest(strings.Join(hashes, ":")), sums, nil
}

func modulePackage(cache string, sums []byte) ([]byte, error) {
	files := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		row := strings.Fields(line)
		if len(row) != 3 || !strings.HasPrefix(row[2], "h1:") {
			return nil, errModulePackage
		}
		module := row[0]
		var encoded strings.Builder
		for _, r := range module {
			if r >= 'A' && r <= 'Z' {
				encoded.WriteByte('!')
				r += 'a' - 'A'
			}
			encoded.WriteRune(r)
		}
		version := strings.TrimSuffix(row[1], "/go.mod")
		path := encoded.String() + "/@v/" + version
		files[path+".mod"] = true
		if version == row[1] {
			files[path+".zip"] = true
			files[path+".info"] = true
		}
	}
	root, err := os.OpenRoot(cache)
	if err != nil {
		return nil, errModulePackage
	}
	defer root.Close()
	names := make([]string, 0, len(files))
	if len(files) > 4096 {
		return nil, errModulePackage
	}
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var b bytes.Buffer
	out := tar.NewWriter(&b)
	for _, name := range names {
		if !fs.ValidPath(name) || !proxyItem.MatchString(name) || len(name) > 512 {
			return nil, errModulePackage
		}
		st, e := root.Lstat(name)
		if e != nil {
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			return nil, errModulePackage
		}
		if !st.Mode().IsRegular() || st.Size()+int64(b.Len()) > proxyByteLimit {
			return nil, errModulePackage
		}
		f, e := root.Open(name)
		if e != nil {
			return nil, errModulePackage
		}
		e = out.WriteHeader(&tar.Header{Name: name, Size: st.Size(), Mode: 0600, Typeflag: tar.TypeReg})
		if e == nil {
			_, e = io.CopyN(out, f, st.Size())
		}
		f.Close()
		if e != nil {
			return nil, errModulePackage
		}
	}
	if out.Close() != nil || b.Len() > proxyByteLimit {
		return nil, errModulePackage
	}
	return b.Bytes(), nil
}

// Validate the complete archive before caching. The only extraction target is
// a new directory in the setup process's private temporary home.
func unpackModulePackage(body []byte, target string) error {
	if len(body) == 0 || len(body) > proxyByteLimit {
		return errModulePackage
	}
	tr := tar.NewReader(bytes.NewReader(body))
	seen := map[string]bool{}
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > proxyByteLimit || len(h.Name) > 512 || !fs.ValidPath(h.Name) || !proxyItem.MatchString(h.Name) || seen[h.Name] || len(seen) >= 4096 {
			return errModulePackage
		}
		seen[h.Name] = true
		total += h.Size
		if total > proxyByteLimit {
			return errModulePackage
		}
		if target == "" {
			continue
		}
		dst := filepath.Join(target, filepath.FromSlash(h.Name))
		if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return errModulePackage
		}
		f, e := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return errModulePackage
		}
		_, e = io.CopyN(f, tr, h.Size)
		if f.Close() != nil || e != nil {
			return errModulePackage
		}
	}
	if len(seen) == 0 {
		return errModulePackage
	}
	return nil
}

func modulePackageFile(key string) string {
	return filepath.Join(nodeBase(), "module-cache", key+".tar")
}

func installModulePackage(key string, body []byte) (M, []byte, error) {
	if !sha256Pattern.MatchString(key) || unpackModulePackage(body, "") != nil {
		return nil, nil, errModulePackage
	}
	path := modulePackageFile(key)
	if err := nodeEnsureDir(filepath.Dir(path)); err != nil {
		return nil, nil, err
	}
	if err := atomicWrite(path, body, 0600); err != nil {
		return nil, nil, err
	}
	return M{"installed": clusterChecksum(body)}, nil, nil
}

func localModuleProxy(repo, tmp string) (string, error) {
	key, _, e := moduleKey(repo)
	if e != nil && !existsEntry(filepath.Join(repo, "go.mod")) {
		// A joint checkout wraps its project one level below the setup script.
		// Never use a single project's proxy for an aggregate.
		dirs, err := os.ReadDir(repo)
		if err != nil {
			return "", err
		}
		var project string
		for _, dir := range dirs {
			if dir.Name() == ".git" || dir.Name() == "scripts" {
				continue
			}
			if !dir.IsDir() || project != "" {
				return "", nil
			}
			project = filepath.Join(repo, dir.Name())
		}
		if project != "" {
			key, _, e = moduleKey(project)
		}
	}
	if e != nil {
		return "", nil
	}
	path := modulePackageFile(key)
	if !existsEntry(path) {
		return "", nil
	}
	b, e := readOwnedFile(path, proxyByteLimit, true)
	proxy := filepath.Join(tmp, "go-proxy")
	if e != nil || os.Mkdir(proxy, 0700) != nil || unpackModulePackage(b, proxy) != nil {
		return "", errModulePackage
	}
	return (&url.URL{Scheme: "file", Path: proxy}).String(), nil
}

func clusterPrepareGo(args []string) error {
	if len(args) > 1 || len(args) == 1 && args[0] != "--apply" {
		return errors.New("用法：cluster prepare-go [--apply]")
	}
	names, err := clusterNodeNames()
	if err != nil || len(names) == 0 {
		return errors.New("请先登记执行节点")
	}
	key, sums, err := moduleKey(".")
	if err != nil {
		return err
	}
	cmd := exec.Command("go", "env", "GOMODCACHE")
	cmd.Env = setEnv(os.Environ(), "GOTOOLCHAIN", "local")
	cache, e := cmd.Output()
	if e != nil || !filepath.IsAbs(strings.TrimSpace(string(cache))) {
		return errors.New("无法读取本机 Go 模块缓存")
	}
	data, e := modulePackage(filepath.Join(strings.TrimSpace(string(cache)), "cache", "download"), sums)
	if e != nil || unpackModulePackage(data, "") != nil {
		return errModulePackage
	}
	fmt.Printf("向 %d 个已登记节点传输本项目 go.sum 对应的本机缓存模块（含依赖源码），共 %d 字节，依赖标识 %s。\n", len(names), len(data), key[:12])
	if len(args) == 0 {
		fmt.Println("仅预览。请核对依赖允许共享，确认后加 --apply。")
		return nil
	}
	if _, e = clusterPreflight(names, false, false, "codex", nil); e != nil {
		return e
	}
	for _, name := range names {
		info, _, err := clusterRPC(name, "install-go-cache", M{"key": key}, data)
		if err != nil {
			return err
		}
		if info["installed"] != clusterChecksum(data) {
			return errors.New("节点依赖包回执校验失败")
		}
		fmt.Println(name, "Go 依赖包已校验")
	}
	return nil
}
