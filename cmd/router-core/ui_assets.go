package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	resources "router.local/core"
)

const (
	uiAPI         = 1
	uiBundleLimit = 4 << 20
	uiPageLimit   = 12 << 20
	uiBuiltin     = "builtin"
)

type uiManifest struct {
	Format int    `json:"format"`
	API    int    `json:"api"`
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
}

// An asset is immutable once published. The page and its script allowlist
// must come from the same bytes even while a browser requests a reload.
type uiAsset struct {
	id      string
	html    []byte
	hashes  string
	warning string
}

type uiSelection struct {
	Current  string `json:"current"`
	Previous string `json:"previous,omitempty"`
}

var (
	uiScripts        = regexp.MustCompile(`(?is)<script\b[^>]*>(.*?)</script>`)
	uiExternalScript = regexp.MustCompile(`(?i)<script\b[^>]*\ssrc\s*=`)
)

func uiStorePath(name string) string { return privatePath(filepath.Join("workbench-ui", name)) }

func uiPage(body []byte, id string) (*uiAsset, error) {
	r := bytes.NewReader(body)
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, errors.New("工作台资源压缩格式无效")
	}
	defer z.Close()
	z.Multistream(false)
	page, err := io.ReadAll(io.LimitReader(z, uiPageLimit+1))
	if err != nil || len(page) > uiPageLimit || r.Len() != 0 || !utf8.Valid(page) || uiExternalScript.Match(page) {
		return nil, errors.New("工作台页面损坏、体积过大或存在外部脚本")
	}
	var hashes strings.Builder
	scripts := uiScripts.FindAllSubmatch(page, 129)
	if len(scripts) > 128 {
		return nil, errors.New("工作台页面脚本数量异常")
	}
	for _, m := range scripts {
		if len(m[1]) == 0 {
			continue
		}
		h := sha256.Sum256(m[1])
		hashes.WriteString(" 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'")
	}
	if hashes.Len() == 0 {
		return nil, errors.New("工作台页面脚本缺失或数量异常")
	}
	return &uiAsset{id: id, html: page, hashes: hashes.String()}, nil
}

func (a *uiAsset) policy(host string) string {
	return "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; img-src 'self' data:; connect-src 'self' ws://" + host + "; style-src 'unsafe-inline'; script-src" + a.hashes
}

// The build digest detects corruption. Trust comes from explicitly installing
// the fixed local checkout's build, never from a package-supplied digest.
func parseUIBundle(data []byte) (*uiAsset, error) {
	if len(data) > uiBundleLimit {
		return nil, errors.New("工作台资源包超过 4 MiB")
	}
	header, body, ok := bytes.Cut(data, []byte{'\n'})
	if !ok || len(header) > 1024 {
		return nil, errors.New("工作台资源包缺少有效清单")
	}
	var m uiManifest
	d := json.NewDecoder(bytes.NewReader(header))
	d.DisallowUnknownFields()
	if d.Decode(&m) != nil || d.Decode(&struct{}{}) != io.EOF || m.Format != 1 {
		return nil, errors.New("无法识别工作台资源包格式")
	}
	if m.API != uiAPI {
		return nil, errors.New("工作台与当前程序的 API 版本不兼容")
	}
	if m.Size != len(body) || m.SHA256 != clusterChecksum(body) {
		return nil, errors.New("工作台资源包长度或摘要不匹配")
	}
	return uiPage(body, clusterChecksum(data))
}

func readCheckoutUI(root string) ([]byte, error) {
	dir := root
	for _, name := range []string{"", "workbench-ui", "build"} {
		dir = filepath.Join(dir, name)
		st, e := os.Lstat(dir)
		if e != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return nil, errors.New("仅从当前程序所在的可信工作副本加载，请先在 workbench-ui 运行 npm run build 并检查目录权限")
		}
	}
	b, err := readOwnedFile(filepath.Join(dir, "workbench.ui"), uiBundleLimit, false)
	if err != nil {
		return nil, errors.New("未找到安全的本机构建包，请在 workbench-ui 运行 npm run build 并检查文件权限")
	}
	return b, nil
}

func uiDirectory(create bool) error {
	if create {
		if err := privateRoot(); err != nil {
			return err
		}
		if err := os.Mkdir(uiStorePath(""), 0700); err != nil && !os.IsExist(err) {
			return err
		}
	}
	if owned(privatePath(""), os.ModeDir) != nil || owned(uiStorePath(""), os.ModeDir) != nil {
		return errors.New("工作台本机目录权限异常")
	}
	return nil
}

func uiIDValid(id string) bool { return id == uiBuiltin || sha256Pattern.MatchString(id) }

func readUISelection() (uiSelection, error) {
	file := uiStorePath("current.json")
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		return uiSelection{Current: uiBuiltin}, nil
	}
	if err := uiDirectory(false); err != nil {
		return uiSelection{}, err
	}
	data, err := readOwnedFile(file, 1024, true)
	var s uiSelection
	if err != nil || json.Unmarshal(data, &s) != nil || !uiIDValid(s.Current) || (s.Previous != "" && !uiIDValid(s.Previous)) || s.Current == s.Previous {
		return uiSelection{}, errors.New("工作台本机登记损坏，请重新执行 update ui 或 ui builtin")
	}
	return s, nil
}

func loadUI(id string) (*uiAsset, error) {
	if id == uiBuiltin {
		return uiPage(resources.Workbench, uiBuiltin)
	}
	if !sha256Pattern.MatchString(id) {
		return nil, errors.New("工作台版本标识无效")
	}
	if err := uiDirectory(false); err != nil {
		return nil, err
	}
	data, err := readOwnedFile(uiStorePath(id+".ui"), uiBundleLimit, true)
	if err != nil {
		return nil, err
	}
	if clusterChecksum(data) != id {
		return nil, errors.New("工作台资源与本机登记摘要不匹配")
	}
	return parseUIBundle(data)
}

// Startup is resilient, but a live reload must never replace a known-good
// UI silently when the selected asset cannot be verified.
func activeUI() (*uiAsset, error) {
	s, err := readUISelection()
	if err == nil {
		var a *uiAsset
		a, err = loadUI(s.Current)
		if err == nil {
			return a, nil
		}
		if s.Previous != "" {
			if a, e := loadUI(s.Previous); e == nil {
				a.warning = err.Error()
				return a, nil
			}
		}
	}
	a, e := loadUI(uiBuiltin)
	if e != nil {
		return nil, e
	}
	a.warning = err.Error()
	return a, nil
}

func installUIBundle(data []byte) error {
	a, e := parseUIBundle(data)
	if e != nil {
		return e
	}
	return chooseUI(a.id, data)
}

func rollbackUI() error { return chooseUI("previous", nil) }

func chooseUI(id string, data []byte) error {
	return selectUI(id, data, false)
}

// The client serializes pin changes. When a workbench is running, only
// that process can promote a staged selection to the startup pointer.
func selectUI(id string, data []byte, notify bool) error {
	if err := uiDirectory(true); err != nil {
		return err
	}
	release, err := lockFile(uiStorePath(".lock"), false)
	if err != nil {
		return err
	}
	defer release()
	var running webReply
	var live bool
	if notify {
		running, live, err = uiControl("ui-status")
		if err != nil {
			return err
		}
		if live && !running.CanActivate {
			return errors.New("当前工作台不支持原子切换，请在空闲时用新版程序重新启动。已保留原登记。")
		}
	}
	old, e := readUISelection()
	if id == "previous" {
		if e != nil {
			return e
		}
		if old.Previous == "" {
			return errors.New("暂无可回滚版本")
		}
		id = old.Previous
		if _, err := loadUI(id); err != nil {
			return errors.New("上一版不可用，请使用 ui builtin 恢复内置页面")
		}
	}
	// Evaluate the actual usable version before changing either reference.
	previous, err := activeUI()
	if err != nil {
		return err
	}
	if live && running.UI != previous.id {
		if a, e := loadUI(running.UI); e == nil {
			previous = a
		}
	}
	if !uiIDValid(id) {
		return errors.New("工作台版本标识无效")
	}
	if data != nil {
		if clusterChecksum(data) != id {
			return errors.New("资源摘要与待安装版本不一致")
		}
		if err = atomicWrite(uiStorePath(id+".ui"), data, 0600); err != nil {
			return err
		}
		if _, err = loadUI(id); err != nil {
			return err
		}
	}
	next := uiSelection{Current: id, Previous: previous.id}
	if next.Previous == id {
		next.Previous = ""
		if old.Current == id && old.Previous != "" {
			if _, err := loadUI(old.Previous); err == nil {
				next.Previous = old.Previous
			}
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if live {
		if err = activateRunningUI(next, encoded); err != nil {
			// Never discard a payload still referenced by a serving or
			// bootable version, including a commit with a lost response.
			if data != nil && id != running.UI && id != old.Current && id != old.Previous {
				if current, e := readUISelection(); e == nil && current.Current != id && current.Previous != id {
					_ = os.Remove(uiStorePath(id + ".ui"))
				}
			}
			return err
		}
	} else if err = atomicWrite(uiStorePath("current.json"), encoded, 0600); err != nil {
		return err
	}
	if notify {
		announceUI(next.Current, live)
	}
	// Retire only formerly pinned versions, after the new pointers are durable.
	for _, retired := range []string{old.Current, old.Previous} {
		if sha256Pattern.MatchString(retired) && retired != next.Current && retired != next.Previous {
			path := uiStorePath(retired + ".ui")
			if owned(path, 0) == nil {
				_ = os.Remove(path)
			}
		}
	}
	return nil
}
