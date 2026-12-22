package main

import (
	"errors"
	"fmt"
	"os"
)

func uiLabel(id string) string {
	switch {
	case id == uiBuiltin:
		return "内置版"
	case uiIDPattern.MatchString(id):
		return id[:12]
	default:
		return "无"
	}
}

// The local control socket is the only live update channel. Never request
// a new pairing code or implicitly start or stop a workbench.
func uiControl(op string) (webReply, bool, error) {
	path := privatePath(webControl)
	if !existsEntry(path) {
		return webReply{}, false, nil
	}
	if owned(privatePath(""), os.ModeDir) != nil {
		return webReply{}, false, errors.New("工作台控制目录权限异常")
	}
	reply, err := webClient(path, op)
	if err != nil {
		return webReply{}, false, errors.New("工作台控制通道不可达，请检查 workbench status 后重试 ui reload")
	}
	if !uiIDValid(reply.UI) {
		return webReply{}, true, errors.New("当前工作台不支持界面热加载，请在任务空闲时用新版程序重新启动工作台")
	}
	if reply.Error != "" {
		return reply, true, errors.New("工作台保留原页面。" + reply.Error)
	}
	return reply, true, nil
}

func uiStatus() error {
	s, err := readUISelection()
	if err == nil {
		fmt.Printf("本机登记  %s\n上一版    %s\n", uiLabel(s.Current), uiLabel(s.Previous))
	}
	asset, e := activeUI()
	if e != nil {
		return e
	}
	fmt.Println("启动版本 ", uiLabel(asset.id))
	if asset.warning != "" {
		fmt.Println("启动将回退。", asset.warning, "可运行 update ui 重新安装，或运行 ui builtin 恢复内置版。")
	}
	reply, live, e := uiControl("ui-status")
	if e != nil {
		return e
	}
	if !live {
		fmt.Println("工作台未运行")
	} else {
		fmt.Println("运行版本 ", uiLabel(reply.UI))
		if reply.Warning != "" {
			fmt.Println("上次启动已回退。", reply.Warning)
		}
		if reply.UI != asset.id && asset.warning == "" {
			fmt.Println("运行 ui reload 切换到本机登记版本。")
		}
	}
	if asset.warning != "" {
		return errors.New("本机界面需要修复")
	}
	return nil
}

func applyUI() error {
	s, e := readUISelection()
	if e != nil {
		return e
	}
	if _, e = loadUI(s.Current); e != nil {
		return e
	}
	fmt.Println("本机登记 ", uiLabel(s.Current))
	reply, live, err := uiControl("ui-reload")
	if err != nil {
		return err
	}
	if !live {
		fmt.Println("工作台未运行，下次启动自动加载。")
		return nil
	}
	if reply.UI != s.Current {
		return errors.New("界面版本在加载期间发生变化，请运行 ui status 核对")
	}
	fmt.Println("已热加载，现有页面和终端保持连接。刷新浏览器查看新版，如需配对请重新运行 workbench。")
	return nil
}

func updateUI(root string) error {
	data, err := readCheckoutUI(root)
	if err != nil {
		return err
	}
	if err = installUIBundle(data); err != nil {
		return err
	}
	return applyUI()
}

func uiCommand(args []string) error {
	if len(args) == 0 {
		return uiStatus()
	}
	if len(args) == 1 {
		switch args[0] {
		case "status":
			return uiStatus()
		case "reload":
			return applyUI()
		case "rollback":
			if err := rollbackUI(); err != nil {
				return err
			}
			return applyUI()
		case "builtin":
			if err := chooseUI(uiBuiltin, nil); err != nil {
				return err
			}
			return applyUI()
		}
	}
	return commandError(2, "用法：ui [status|reload|rollback|builtin]。安装本机前端构建请使用 update ui。")
}
