package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	resources "router.local/core"
	"slices"
	"sort"
	"strings"
)

func skillsDir() string { return dataPath("shared", "skills") }
func skillsCatalog() ([]skill, error) {
	rows, e := catalog(sharedHome(), "")
	if e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, s := range rows {
		seen[s.name] = true
	}
	es, e := resources.Files.ReadDir("shared-skills")
	if e != nil {
		return nil, e
	}
	for _, ent := range es {
		if ent.IsDir() && !seen[ent.Name()] && !existsEntry(filepath.Join(skillsDir(), ent.Name())) && !existsEntry(dataPath("shared", "skills-disabled", ent.Name())) {
			rows = append(rows, skill{ent.Name(), "可安装", "内置"})
		}
	}
	return rows, nil
}
func skillsAllowed() error {
	items, e := routerSharedItems()
	if e != nil {
		return e
	}
	if routerSharedDisabled() || !slices.Contains(items, "skills") {
		return errors.New("当前已关闭 Skills 共享")
	}
	return nil
}
func skillLinks(repair bool) error {
	if e := skillsAllowed(); e != nil {
		return e
	}
	src := skillsDir()
	if s, e := os.Lstat(src); e != nil || !s.IsDir() {
		return errors.New("共享目录缺失或指向外部")
	}
	_, accounts, e := readAccountConfig()
	if e != nil {
		return e
	}
	issues := 0
	for _, a := range accounts {
		path := filepath.Join(a.Home, "skills")
		msg := "已链接"
		if h, e := os.Lstat(a.Home); e != nil || !h.IsDir() {
			msg = "账号目录异常"
		} else if existsEntry(path) {
			if _, e := os.Readlink(path); e != nil || !sameResolvedPath(src, path) {
				msg = "独立目录或其他链接，保留"
			}
		} else if repair {
			if e = os.Symlink(src, path); e != nil {
				return e
			}
		} else {
			msg = "缺失"
		}
		if msg != "已链接" {
			issues++
		}
		fmt.Printf("账号 #%d · %s\n", a.ID, msg)
	}
	if issues > 0 {
		return errors.New("部分账号未共享，已保留原状")
	}
	return nil
}
func skillSafeDir(p string) error {
	if s, e := os.Lstat(p); e == nil && !s.IsDir() {
		return errors.New("拒绝修改外部链接或普通文件")
	}
	return os.MkdirAll(p, 0700)
}
func installEmbeddedSkill(name, dest string) error {
	root := "shared-skills/" + name
	if _, e := resources.Files.ReadFile(root + "/SKILL.md"); e != nil {
		return errors.New("未找到内置 Skill")
	}
	temp, e := os.MkdirTemp(skillsDir(), ".new-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temp)
	e = fs.WalkDir(resources.Files, root, func(path string, d fs.DirEntry, e error) error {
		if e != nil || path == root {
			return e
		}
		dst := filepath.Join(temp, strings.TrimPrefix(path, root+"/"))
		if d.IsDir() {
			return os.MkdirAll(dst, 0700)
		}
		data, e := resources.Files.ReadFile(path)
		if e != nil {
			return e
		}
		mode := os.FileMode(0600)
		if strings.HasPrefix(string(data), "#!") {
			mode = 0700
		}
		return os.WriteFile(dst, data, mode)
	})
	if e != nil {
		return e
	}
	return os.Rename(temp, dest)
}
func validSkillTarget(target, name string) bool {
	p, e := os.Lstat(target)
	if e != nil || !p.IsDir() || filepath.Base(target) != name {
		return false
	}
	entry, e := os.Lstat(filepath.Join(target, "SKILL.md"))
	return e == nil && entry.Mode().IsRegular()
}
func skillChange(action, name, target string) (string, error) {
	if name == "" || strings.HasPrefix(name, ".") || filepath.Base(name) != name || name != cleanUI(name) {
		return "", errors.New("Skill 名称无效")
	}
	if e := skillsAllowed(); e != nil {
		return "", e
	}
	active, disabled := filepath.Join(skillsDir(), name), dataPath("shared", "skills-disabled", name)
	for _, p := range []string{skillsDir(), filepath.Dir(disabled)} {
		if e := skillSafeDir(p); e != nil {
			return "", e
		}
	}
	switch action {
	case "repair":
		dest, e := filepath.Abs(expandUser(target))
		if e != nil || !validSkillTarget(dest, name) {
			return "", errors.New("请选择含 SKILL.md 的同名常规目录")
		}
		dest, e = filepath.EvalSymlinks(dest)
		if e != nil {
			return "", e
		}
		original, e := os.Readlink(active)
		if e != nil {
			return "", errors.New("只能修复失效链接")
		}
		if _, e = os.Stat(active); !os.IsNotExist(e) {
			return "", errors.New("链接有效或状态未知，拒绝覆盖")
		}
		backup := dataPath("backups", "skills")
		if e = skillSafeDir(backup); e != nil {
			return "", e
		}
		saved := filepath.Join(backup, name+"."+randomHex(6))
		if e = os.Symlink(original, saved); e != nil {
			return "", e
		}
		tmp := filepath.Join(skillsDir(), ".repair-"+randomHex(8))
		if e = os.Symlink(dest, tmp); e != nil {
			return "", e
		}
		defer os.Remove(tmp)
		if current, e := os.Readlink(active); e != nil || current != original {
			return "", errors.New("链接已变化")
		}
		return saved, os.Rename(tmp, active)
	case "install":
		if existsEntry(active) || existsEntry(disabled) {
			return "", errors.New("已存在，保留原状")
		}
		return "", installEmbeddedSkill(name, active)
	case "disable", "enable":
		src, dest := active, disabled
		if action == "enable" {
			src, dest = dest, src
		}
		if existsEntry(dest) || !regular(filepath.Join(src, "SKILL.md")) {
			return "", errors.New("目标已存在或来源无效")
		}
		return "", os.Rename(src, dest)
	}
	return "", errors.New("未知 Skill 操作")
}
func skillPlan(dir string) (string, []string, string, error) {
	root, e := filepath.Abs(expandUser(dir))
	if e != nil || dir == "" {
		return "", nil, "", errors.New("目录无效")
	}
	root, e = filepath.EvalSymlinks(root)
	if e != nil {
		return "", nil, "", e
	}
	rows, e := skillsCatalog()
	if e != nil {
		return "", nil, "", e
	}
	names := []string{}
	h := sha256.New()
	h.Write([]byte(root))
	for _, s := range rows {
		name := s.name
		if s.status != "失效链接" || !validSkillTarget(filepath.Join(root, name), name) {
			continue
		}
		active := filepath.Join(skillsDir(), name)
		original, e := os.Readlink(active)
		if e != nil {
			continue
		}
		if _, e = os.Stat(active); !os.IsNotExist(e) {
			continue
		}
		body, e := os.ReadFile(filepath.Join(root, name, "SKILL.md"))
		if e != nil {
			return "", nil, "", e
		}
		names = append(names, name)
		h.Write([]byte("\x00" + name + "\x00" + original))
		sum := sha256.Sum256(body)
		h.Write(sum[:])
	}
	return root, names, fmt.Sprintf("%x", h.Sum(nil)), nil
}
func skillBatch(args []string) error {
	if len(args) < 1 {
		return errors.New("请指定目录")
	}
	root, names, signature, e := skillPlan(args[0])
	if e != nil {
		return e
	}
	apply := false
	token := ""
	var expected []string
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--apply":
			apply = true
		case "--digest":
			i++
			if i >= len(args) {
				return errors.New("缺少预览校验码")
			}
			token = args[i]
		case "--expected":
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				i++
				expected = append(expected, args[i])
			}
		default:
			return errors.New("未知批量修复参数")
		}
	}
	if !apply {
		fmt.Println("预览，可修复", len(names), "项 · --digest", signature)
		for _, n := range names {
			fmt.Println(n)
		}
		return nil
	}
	if token != "" && token != signature || len(expected) > 0 && !slices.Equal(names, expected) {
		return errors.New("预览后匹配项发生变化")
	}
	saved := map[string]string{}
	for _, n := range names {
		target := filepath.Join(root, n)
		backup, e := skillChange("repair", n, target)
		if e != nil {
			for name, p := range saved {
				link := filepath.Join(skillsDir(), name)
				if cur, _ := os.Readlink(link); cur == filepath.Join(root, name) {
					if err := os.Rename(p, link); err != nil {
						return errors.Join(err, e)
					}
				}
			}
			return e
		}
		saved[n] = backup
	}
	fmt.Println("已修复", len(saved), "项，原链接已备份")
	return nil
}
func skillsCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("skills list | check | sources | link | enable | disable | install | repair | repair-all")
	}
	op := args[0]
	if op == "list" || op == "sources" {
		rows, e := skillsCatalog()
		if e != nil {
			return e
		}
		q := ""
		if len(args) > 1 {
			q = strings.ToLower(args[1])
		}
		sources := map[string][2]int{}
		for _, s := range rows {
			if op == "list" {
				if strings.Contains(strings.ToLower(s.name), q) {
					fmt.Println(s.status, s.name, s.kind)
				}
				continue
			}
			path, err := os.Readlink(filepath.Join(skillsDir(), s.name))
			if err != nil {
				continue
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(skillsDir(), path)
			}
			key := filepath.Dir(path)
			v := sources[key]
			v[0]++
			if s.status != "已共享" {
				v[1]++
			}
			sources[key] = v
		}
		dirs := []string{}
		for d := range sources {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for _, d := range dirs {
			rev, err := gitAt(d, "rev-parse", "--short=12", "HEAD")
			if err != nil {
				rev = "无 Git 信息"
			}
			v := sources[d]
			fmt.Printf("来源 %s  链接 %d  异常 %d  工作区版本 %s\n", digest(d)[:8], v[0], v[1], rev)
		}
		return nil
	}
	return withConfigLock(func() error {
		switch op {
		case "link", "check":
			return skillLinks(op == "link")
		case "repair-all":
			return skillBatch(args[1:])
		case "enable", "disable", "install":
			if len(args) == 2 {
				_, e := skillChange(op, args[1], "")
				return e
			}
		case "repair":
			if len(args) == 3 {
				_, e := skillChange(op, args[1], args[2])
				return e
			}
		}
		return errors.New("Skills 操作或参数无效")
	})
}
func manageSkills(key string) error {
	if key == "@repair-all" {
		root, names, signature, e := skillPlan(askText("Skill 来源父目录"))
		if e != nil {
			return e
		}
		for _, s := range names {
			fmt.Println("  " + s)
		}
		if len(names) == 0 {
			fmt.Println("没有可修复的链接")
			return nil
		}
		if !confirmUI(fmt.Sprintf("确认修复以上 %d 项？", len(names))) {
			return uiCancel
		}
		return skillsCommand([]string{"repair-all", root, "--apply", "--digest", signature})
	}
	rows, e := skillsCatalog()
	if e != nil {
		return e
	}
	var items []option
	for i, s := range rows {
		if key == "@broken" && s.status != "失效链接" {
			continue
		}
		items = append(items, option{s.name, fmt.Sprint(i), s.status + " · " + s.kind})
	}
	index, e := pickUI("共享 Skills · / 搜索", items)
	if e != nil {
		return e
	}
	s := rows[num(index)]
	op := map[string]string{"已共享": "disable", "已停用": "enable", "失效链接": "repair", "可安装": "install"}[s.status]
	if op == "" {
		return errors.New("请先补齐 SKILL.md")
	}
	args := []string{op, s.name}
	if op == "repair" {
		args = append(args, askText("正确的同名目录"))
	}
	if !confirmUI("确认 " + op + " " + s.name + "？") {
		return uiCancel
	}
	return skillsCommand(args)
}
