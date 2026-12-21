package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type operationResult struct {
	key, label, output string
	account            *int
	projectChanged     bool
	generation         int
	selectFirst        bool
	err                error
}
type terminalOperation struct {
	item    option
	row     deskRow
	account string
	result  operationResult
}

// Bubble Tea releases the TTY while running a wizard or the native Codex
// interface. The command runs in the same working directory as the table.
func (*terminalOperation) SetStdin(io.Reader)  {}
func (*terminalOperation) SetStdout(io.Writer) {}
func (*terminalOperation) SetStderr(io.Writer) {}
func (o *terminalOperation) Run() (err error) {
	before, _ := os.Getwd()
	defer func() {
		if r := recover(); r != nil {
			if r != uiCancel {
				panic(r)
			}
			err = uiCancel
		}
		after, _ := os.Getwd()
		o.result.projectChanged = before != after
	}()
	key, id := o.item.value, o.row.target
	switch key {
	case "@projectdir":
		return selectProject()
	case "@switch-root":
		return openProject(o.row.root)
	case "@pick", "@use":
		if key == "@pick" {
			id, err = selectAccount("临时账号", true, false)
			if err != nil {
				return err
			}
		}
		n := num(id)
		o.result.account = &n
		return nil
	case "@start":
		return runMenu(option{value: "@codex"}, id)
	case "@add", "@edit":
		if key == "@edit" && id == "" {
			id, err = chooseTask()
			if err != nil {
				return err
			}
		}
		title, accept := "", ""
		if key == "@edit" {
			_, file, e := flowProject()
			if e != nil {
				return e
			}
			t, e := flowStateTask(file, id)
			if e != nil {
				return e
			}
			title, accept = str(t["label"]), str(t["accept"])
		}
		title = editField("任务描述（不填写凭据）", title)
		if !validGoal(title) {
			return errors.New("任务描述需为 1 到 500 个可打印字符，请重新输入")
		}
		label := "验收条件（可留空）"
		if key == "@edit" && accept != "" {
			label = "验收条件（留空保留原条件）"
		}
		accept = editField(label, accept)
		if key == "@add" {
			_, e := flowAdd(title, accept)
			o.result.selectFirst = e == nil
			return e
		}
		if !confirmUI("保存任务 #" + id + " 的修改并重置审核结果？") {
			return uiCancel
		}
		args := []string{"update", id}
		if accept != "" {
			args = append(args, "--accept", accept)
		}
		return flowTasks(append(args, "--", title))
	case "@import":
		if !confirmUI("创建候选分支，不切换或合并？") {
			return uiCancel
		}
		return fleetReceive(o.row.key)
	case "@sync-one":
		if !confirmUI("更新 " + id + " 上的 Router 和受管工具？") {
			return uiCancel
		}
		err = uiExec("cluster", "sync", "--node", id, "--apply")
	case "@enable-skill", "@disable-skill", "@install-skill", "@repair-skill":
		op := strings.TrimSuffix(strings.TrimPrefix(key, "@"), "-skill")
		args := []string{op, id}
		if op == "repair" {
			p := askText("包含 SKILL.md 的同名目录")
			if p == "" {
				return uiCancel
			}
			args = append(args, p)
		}
		if !confirmUI(o.item.label + " · " + id + "？") {
			return uiCancel
		}
		return skillsCommand(args)
	default:
		err = runBound(o.item, o.account, id)
	}
	if err == nil && (key == "@pause" || key == "@remove") && id != "" && id == o.account {
		zero := 0
		o.result.account = &zero
	}
	if !errors.Is(err, uiCancel) && key != "@codex" && key != "@deck-attach" {
		uiPause(nil)
	}
	return err
}
func openProject(root string) error {
	old, e := os.Getwd()
	if e != nil {
		return e
	}
	if e = os.Chdir(root); e != nil {
		return e
	}
	if _, e = repoTop(); e != nil {
		if restore := os.Chdir(old); restore != nil {
			return restore
		}
		return e
	}
	return nil
}

// Only noninteractive, read-only commands may render output in a scrollable
// pane. Operations that prompt or change state keep their confirmation flow.
func reportArgs(key, target, account string) []string {
	switch key {
	case "@probe":
		return []string{"cluster", "status", "--node", target}
	case "@status":
		return []string{"-a", target, "status"}
	case "tasks show ID", "run ID", "resume-task ID", "worktree inspect ID":
		if !decimalID(target) {
			return nil
		}
		args := strings.Fields(strings.Replace(key, "ID", target, 1))
		if account != "" && (args[0] == "run" || args[0] == "resume-task") {
			args = append([]string{"-a", account}, args...)
		}
		return args
	case "doctor":
		if account != "" {
			return []string{"-a", account, "doctor"}
		}
		return []string{"doctor"}
	case "dashboard", "local status", "metrics", "tasks list", "worktree list", "config preview", "config status", "vault check", "hooks list", "hooks test", "hooks doctor", "doctor --all", "context inventory", "security doctor", "context doctor", "deck doctor", "acceptance status", "skills check", "skills sources", "cluster history", "fleet status":
		return strings.Fields(key)
	}
	return nil
}
func (m *desk) execute(item option, r deskRow) tea.Cmd {
	if m.busy {
		m.note = "刷新中，请稍后重试"
		return nil
	}
	if item.value == "@machines" && m.page != 5 {
		return m.switchPage(5)
	}
	if item.value == "fleet status" {
		m.fleet = true
		return m.switchPage(1)
	}
	if item.value == "@accounts" && m.page != 6 || item.value == "@skills" && m.page != 7 {
		if item.value == "@accounts" {
			return m.switchPage(6)
		}
		return m.switchPage(7)
	}
	if item.value == "status" && m.page == 6 {
		m.mode = ""
		return m.reload(true)
	}
	m.mode = ""
	m.action = 0
	account := ""
	if m.account > 0 {
		account = strconv.Itoa(m.account)
	}
	result := operationResult{key: item.value, label: item.label, generation: m.generation}
	m.busy = true
	if args := reportArgs(item.value, r.target, account); len(args) > 0 {
		return func() tea.Msg {
			cmd := exec.Command(selfPath(), args...)
			out := cappedBuffer{limit: 2 << 20}
			cmd.Stdout, cmd.Stderr = &out, &out
			result.err = cmd.Run()
			result.output = strings.TrimSpace(out.String())
			if result.output == "" && result.err == nil {
				result.output = "已完成，没有其他输出。"
			}
			return result
		}
	}
	op := &terminalOperation{item: item, row: r, account: account, result: result}
	return tea.Exec(op, func(e error) tea.Msg { ret := op.result; ret.err = e; return ret })
}
