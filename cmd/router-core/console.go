package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type machine struct {
	Name, Account string
	Online, Busy  bool
	Load, Quota   float64
}
type taskRow struct {
	ID, Title, Phase, Developer, Auditor, Sha, Error string
	Findings                                         int
	Offline, Queued                                  bool
	Details                                          []struct{ Severity, Detail string }
}
type board struct {
	Service string
	Nodes   []machine
	Jobs    []taskRow
}

func routerCLI(ctx context.Context, args ...string) *exec.Cmd {
	exe, _ := os.Executable()
	return exec.CommandContext(ctx, "bash", append([]string{filepath.Join(filepath.Dir(exe), "codex.sh")}, args...)...)
}
func readBoard(live, fleet bool) (board, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	args := []string{"local", "status", "--json"}
	if fleet {
		args[0] = "fleet"
	}
	if live {
		args = append(args, "--live")
	}
	data, e := routerCLI(ctx, args...).Output()
	var b board
	if e != nil || json.Unmarshal(data, &b) != nil || b.Service == "" {
		return b, errors.New("无法读取队列，按 R 重试或检查本机加密存储")
	}
	return b, nil
}

func trimCells(s string, width int) string {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsPrint(r) {
			continue
		}
		width--
		if r >= 0x2e80 {
			width--
		}
		if width < 0 {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stageText(phase string) string {
	names := map[string]string{"created": "待执行", "starting": "准备中", "editing": "开发中", "verifying": "验证中", "ready": "已验收", "paused": "暂停", "failed": "失败", "queued": "排队", "developing": "开发中", "candidate": "待审核", "reviewing": "审核中", "waiting": "等待资源", "passed": "通过", "rejected": "驳回", "blocked": "阻塞", "retry": "重试", "done": "完成", "cancelled": "已取消"}
	if s := names[phase]; s != "" {
		return s
	}
	return phase
}

func drawBoard(b board, selected, width, height int, color bool, note string) string {
	var out strings.Builder
	line := func(style, s string) {
		if color {
			fmt.Fprintf(&out, "\x1b[%sm%s\x1b[0m\x1b[K\r\n", style, trimCells(s, width-1))
		} else {
			fmt.Fprintln(&out, trimCells(s, width-1))
		}
	}
	if width < 60 || height < 17 {
		line("33", "请扩大终端至 60×17，或按 1 进入原面板 · Q 退出")
		return out.String()
	}
	line("1;36", "  CODEX   /   调度中心     "+b.Service+"   ·   "+time.Now().Format("15:04:05"))
	for _, n := range b.Nodes {
		state, style := "空闲", "32"
		if n.Account == "controller" {
			state = "控制端"
		}
		if n.Busy {
			state, style = "忙碌", "33"
		}
		if !n.Online {
			line("31", "  × "+n.Name+"  离线")
			continue
		}
		q := "未知"
		if n.Quota >= 0 {
			q = fmt.Sprintf("%.0f%%", n.Quota)
		}
		line(style, fmt.Sprintf("  ● %-14s %s   每核负载 %.2f   余量 %s  %s", n.Name, state, n.Load, q, n.Account))
	}
	line("2", "  "+strings.Repeat("─", max(0, width-5)))
	line("1", "  任务编号           状态      开发 → 审核    ·    任务")
	visible := max(1, height-len(b.Nodes)-11)
	begin := max(0, min(selected-visible/2, len(b.Jobs)-visible))
	if len(b.Jobs) == 0 {
		line("2", "  还没有任务，按 N 新建")
	}
	for i := begin; i < min(len(b.Jobs), begin+visible); i++ {
		j := b.Jobs[i]
		style := "0"
		if j.Phase == "rejected" || j.Phase == "blocked" {
			style = "31"
		}
		if i == selected {
			style = "7"
		}
		line(style, fmt.Sprintf("  %-16s  %s   %s → %s  ·  %s", j.ID, stageText(j.Phase), j.Developer, j.Auditor, j.Title))
	}
	if selected >= 0 && selected < len(b.Jobs) {
		j := b.Jobs[selected]
		line("36", fmt.Sprintf("  候选 %.12s   审核发现 %d 项  %s", j.Sha, j.Findings, j.Error))
		if len(j.Details) > 0 {
			line("33", "  "+j.Details[0].Severity+"  "+j.Details[0].Detail)
		}
	}
	line("33", "  "+note)
	line("1;36", "  N 本机新任务  M 多机状态  F 切换看板  U 解锁  X 锁定  Q 退出")
	line("2", "  1 工作台  2 任务  3 质量  4 环境  5 集群  6 账号  7 Skills  E 验收  I 导入")
	return out.String()
}

func tty(args ...string) (string, error) {
	c := exec.Command("stty", args...)
	c.Stdin = os.Stdin
	out, e := c.Output()
	return strings.TrimSpace(string(out)), e
}

func console(args []string) error {
	if len(args) == 1 && args[0] == "--once" {
		b, e := readBoard(false, false)
		if e != nil {
			return e
		}
		fmt.Print(drawBoard(b, 0, 120, len(b.Nodes)+len(b.Jobs)+18, false, ""))
		return nil
	}
	if len(args) != 0 {
		return errors.New("用法 console [--once]")
	}
	original, e := tty("-g")
	if e != nil {
		return errors.New("请使用交互式终端，或使用 console --once")
	}
	enter := func() error {
		if _, e := tty("-icanon", "-echo", "min", "0", "time", "2"); e != nil {
			return e
		}
		fmt.Print("\x1b[?1049h\x1b[?25l")
		return nil
	}
	leave := func() { tty(original); fmt.Print("\x1b[?25h\x1b[?1049l") }
	if e = enter(); e != nil {
		return e
	}
	defer leave()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGWINCH)
	defer signal.Stop(signals)
	b := board{Service: "正在读取"}
	index := 0
	next := time.Time{}
	note := "↑↓ 选择 · R 刷新 · L 在线额度 · E 验收 · I 导入"
	type update struct {
		b board
		e error
	}
	done := make(chan update, 1)
	fleet := false
	pending, redraw, live := false, true, false
	for {
		select {
		case sig := <-signals:
			if sig != syscall.SIGWINCH {
				return nil
			}
			redraw = true
		case result := <-done:
			pending = false
			redraw = true
			if result.e != nil {
				b = board{Service: "暂不可用"}
				index = 0
				note = result.e.Error()
			} else {
				id := ""
				if index < len(b.Jobs) {
					id = b.Jobs[index].ID
				}
				b = result.b
				index = 0
				for i, j := range b.Jobs {
					if j.ID == id {
						index = i
						break
					}
				}
				note = "↑↓ 选择 · R 刷新 · L 在线额度 · E 验收 · I 导入"
			}
		default:
		}
		if !pending && time.Now().After(next) {
			pending = true
			next = time.Now().Add(10 * time.Second)
			go func(l, f bool) { s, e := readBoard(l, f); done <- update{s, e} }(live, fleet)
			live = false
		}
		if redraw {
			dims, _ := tty("size")
			var h, w int
			fmt.Sscan(dims, &h, &w)
			fmt.Print("\x1b[H" + drawBoard(b, index, w, h, true, note) + "\x1b[J")
			redraw = false
		}
		buf := make([]byte, 32)
		n, err := syscall.Read(0, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		key := strings.ToLower(string(buf[:n]))
		redraw = true
		var action []string
		prompt := ""
		page := 0
		switch key {
		case "q", "\x1b":
			return nil
		case "j", "\x1b[b":
			index = min(max(0, len(b.Jobs)-1), index+1)
		case "k", "\x1b[a":
			index = max(0, index-1)
		case "r", "l":
			live = key == "l"
			next = time.Time{}
			note = "正在刷新…"
		case "1", "2", "3", "4", "5", "6", "7":
			page, _ = strconv.Atoi(key)
			action = []string{"tui", "--classic"}
		case "n":
			action = []string{"local", "wizard"}
		case "m":
			page = 8
			action = []string{"tui", "--classic"}
		case "u":
			action = []string{"vault", "unlock"}
		case "x":
			action = []string{"vault", "lock"}
			prompt = "锁定新任务会中断正在运行的本机任务，确认？"
		case "f":
			if pending {
				note = "请等待当前刷新完成"
				continue
			}
			fleet = !fleet
			b = board{Service: "正在读取"}
			index = 0
			next = time.Time{}
		case "e":
			action = []string{"acceptance", "full"}
			prompt = "将执行项目准备及完整验证脚本，确认信任当前仓库？"
		case "i":
			if !fleet || index >= len(b.Jobs) || b.Jobs[index].Phase != "passed" || b.Jobs[index].Offline || !b.Jobs[index].Queued {
				note = "仅支持常驻队列中已审核通过的正式候选"
				continue
			}
			action = []string{"fleet", "receive", b.Jobs[index].ID}
			prompt = "在当前仓库新建候选分支，不切换或合并，确认？"
		}
		if action != nil {
			leave()
			input := bufio.NewReader(os.Stdin)
			confirmed := true
			if prompt != "" {
				fmt.Print(prompt, " [y/N] ")
				answer, _ := input.ReadString('\n')
				confirmed = strings.TrimSpace(answer) == "y"
			}
			if confirmed {
				cmd := routerCLI(context.Background(), action...)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
				cmd.Env = append(os.Environ(), "CODEX_ROUTER_PAGE="+strconv.Itoa(page))
				e = cmd.Run()
				if e != nil {
					fmt.Println("操作结束", e)
				}
				if page == 0 || e != nil {
					fmt.Print("回车返回看板")
					input.ReadString('\n')
				}
			}
			if key == "x" || key == "u" {
				if pending {
					<-done
					pending = false
				}
				b = board{Service: "正在读取"}
				index = 0
			}
			if e = enter(); e != nil {
				return e
			}
			next = time.Time{}
		}
	}
}
