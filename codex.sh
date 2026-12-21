#!/usr/bin/env bash

# When sourced, re-run in a child shell so exit/exec and strict-mode options
# cannot terminate or modify the caller's interactive shell.
if [ -z "${BASH_VERSION:-}" ] && [ -n "${ZSH_VERSION:-}" ]; then
  bash "${(%):-%x}" "$@"
  return $?
fi
if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  bash "${BASH_SOURCE[0]}" "$@"
  return $?
fi

set -euo pipefail

SCRIPT_PATH="${BASH_SOURCE[0]}"
while [[ -h "$SCRIPT_PATH" ]]; do
  SCRIPT_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" && pwd)"
  LINK_TARGET="$(readlink "$SCRIPT_PATH")"
  if [[ "$LINK_TARGET" == /* ]]; then
    SCRIPT_PATH="$LINK_TARGET"
  else
    SCRIPT_PATH="$SCRIPT_DIR/$LINK_TARGET"
  fi
done
SCRIPT_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" && pwd)"
ROUTER_PYTHON="${CODEX_ROUTER_PYTHON:-$SCRIPT_DIR/.venv/bin/python}"
ROUTER_SCRIPT="${CODEX_ROUTER_SCRIPT:-$SCRIPT_DIR/_codex.py}"

show_help() {
  cat <<'EOF'
Codex Router

Usage
  codex.sh [router options] [codex command/options/prompt...]

Global options
  -a <id>            强制指定本次运行账号（绕过默认/轮换）
  -q                 启动 Codex 时隐藏路由提示（管理命令无效）
  -v, --verbose      启动 Codex 时输出路由诊断（管理命令无效）
  -h, --help         显示帮助
  --                 结束路由器选项解析
  路由器选项必须放在第一个 Codex 参数之前；之后的参数原样转发。
  原生 Codex 的 -a 表示审批策略，可用 codex.sh -- -a never 传入。

Account management
  account list                 查看账号列表
  account add                  添加新的 Codex 账号（使用 codex login --device-auth）
  account rename <id> <name>   为账号设置本地识别名称
  account pause|enable <id>    暂停或恢复该账号的 Router 路由
  skills list|check|enable|disable|install|link|repair|repair-all
  account sync-shared          同步并修正所有账号的共享配置
  account default <id>         设置直接运行 codex 时默认账号
  account retry <id>           重新登录指定账号
  account remove <id>          移除路由登记和对应默认链接，保留本地认证与会话
  -a 仅适用于 Codex 启动和 status；其他管理命令不接受 -a。

Configuration
  deck doctor|list|attach ID   本机持久会话管理（Agent Deck）
  deck new [--account ID] [--worktree NAME] [--attach] -- 标题
  deck install|upgrade --apply 安装或更新本机会话工具
  dashboard                    本地健康摘要（Go）
  project [--apply 校验码]     预览项目验证脚本，确认后仅新建
  config apply                 补齐缺失的预设文件
  config preview               比较本机与仓库预设
  config adopt 文件 校验码     备份并采用选定的仓库预设
  config restore 文件 [校验码] 预览或恢复上一个版本
  config status                只读检查 Astra/Sol/Luna preset 与共享链接
  update                       仅更新程序，保留本地配置

Engineering
  local wizard|status|enqueue  本机任务向导、状态与后台队列
  local install|serve|once    安装登录服务、常驻调度或处理一项
  vault status|enable|check   加密存储状态、启用迁移或校验
  fleet wizard|status|rehearse 常驻队列、看板和离线演练
  fleet receive ID             取回已审核的候选分支
  acceptance quick|full|status 隔离验收和当前版本证据
  console [--once]             Go 调度看板
  cluster wizard               多机向导（面板按 5）
  cluster status|sync|rehearse|dispatch|history|receive
  tui                          Go 调度看板，1–7 打开原面板分组
  tui --classic                直接进入原有工作台
  -- COMMAND                   原样转发同名原生命令，例如 -- doctor
  hooks list|doctor|test|sync  静态检查与显式同步
  security doctor              检查权限和凭据文件模式
  context doctor               检查项目指令大小
  context inventory            查看 MCP 和供应商登记
  skills sources               查看共享来源和 Git 版本
  cluster resume 批次 --execute 恢复中断批次
  cluster integrate 批次 --execute  临时合并并完整验证
  worktree list|create|inspect|cleanup
  run ID [--execute]           在独立工作区执行，默认只预览
  retry ID [--execute]         从任务工作区继续
  review --structured          只读结构化审查，通过后记录变更摘要
  gate [--release] [--task ID] 执行验证并核对审查证据
  doctor [--all]               诊断默认或全部登记账号
  doctor --all --sync-hooks    仅为缺少 Hooks 的账号建立共享链接
  runners [--save-baseline]    通过 HAPI 检查机器和目录
  verify [quick|full]          执行当前项目 scripts/verify
  review [OPTIONS]             独立只读审查，默认 --uncommitted
  tasks [list|add|update|show|pause|cancel|done] 管理本项目的本地检查点
  resume-task ID [--run]       预览或从检查点启动新会话
  metrics                      本项目的本地统计

Reasoning profiles
  -p efficient                  GPT-6.1 Sol xhigh + GPT-6 Luna xhigh，日常默认模式
  -p quality                    Astra medium + Luna xhigh，高质量模式
  -p / --profile 为 Codex 原生参数，也支持已有的自定义 profile。
  ultra preset 已退役，不再随路由器提供。
  不传 -p                      使用 efficient 等价的共享默认配置
  Luna 无法推进                按调度规则交给 GPT-6.1 Sol xhigh 接管

Session & routing
  resume <SESSION_ID>          恢复 Codex session
  status                       显示账号状态与实时额度
  -a <id> <codex args...>     强制指定账号运行任意 codex 命令
  help <codex command>         显示 Codex 原生命令帮助
  管理命令均支持 -h / --help，例如 account remove --help。
  account、config、status、update 是路由器管理命令；login 请使用 account。
  update 更新路由器；升级 Codex CLI 请直接运行 codex update。

Examples
  codex.sh account add                 添加新账号
  codex.sh account list                查看账号列表
  codex.sh account retry 2             重新登录账号 2
  codex.sh account remove 2            移除账号 2，保留其本地数据
  codex.sh account rename 2 alias      修改账号 2 的名称
  codex.sh account sync-shared         同步共享配置
  codex.sh account default 3           将账号 3 设为默认
  codex.sh config apply                只补齐缺失的预设
  codex.sh config status               检查 Astra/Sol/Luna preset
  codex.sh -p efficient                使用高效模式启动 Codex
  codex.sh -p quality                  使用高质量模式启动 Codex
  codex.sh update                      更新本机路由器，保留共享配置
  codex.sh -a 2 -p quality             指定账号并使用高质量模式
  codex.sh status                      查看账号状态
  codex.sh resume <SESSION_ID>         按会话恢复
  codex.sh -a 2 resume <SESSION_ID>    强制用账号 2 恢复会话
  codex.sh -a 2 status                强制用账号 2 查看状态

EOF
}

die() {
  local code="$1"
  shift
  printf '❌ %s\n' "$*" >&2
  exit "$code"
}

run_status() {
  local status_file status_pid status_code spinner_index=0 started_at elapsed message
  local -a spinner_frames=("⠋" "⠙" "⠹" "⠸" "⠼" "⠴" "⠦" "⠧" "⠇" "⠏")
  status_file=$(mktemp "${TMPDIR:-/tmp}/codex-router-status.XXXXXX") || die 1 "无法创建状态临时文件"

  "$ROUTER_PYTHON" "$ROUTER_SCRIPT" status "$@" >"$status_file" 2>&1 &
  status_pid=$!
  started_at=$SECONDS
  if [[ -t 2 ]]; then
    while kill -0 "$status_pid" 2>/dev/null; do
      elapsed=$((SECONDS - started_at))
      if (( elapsed < 6 )); then
        message="正在读取账号额度..."
      else
        message="仍在等待服务端响应..."
      fi
      printf '\r\033[2K  %s  %s' "${spinner_frames[spinner_index++ % ${#spinner_frames[@]}]}" "$message" >&2
      sleep 0.12
    done
    printf '\r\033[2K' >&2
  else
    printf '正在读取账号额度...\n' >&2
  fi
  if wait "$status_pid"; then
    status_code=0
  else
    status_code=$?
  fi
  cat "$status_file"
  rm -f "$status_file"
  return "$status_code"
}

ARGS=("$@")
CODEX_ARGS=()
ACCOUNT_ID=""
QUIET=0
VERBOSE=0
INDEX=0
NATIVE_ARGS=0

while (( INDEX < ${#ARGS[@]} )); do
  ARG="${ARGS[INDEX]}"

  case "$ARG" in
    -h|--help)
      show_help
      exit 0
      ;;
    -a)
      if (( INDEX + 1 >= ${#ARGS[@]} )); then
        die 2 "-a 缺少账号 ID"
      fi
      ACCOUNT_ID="${ARGS[INDEX + 1]}"
      if [[ ! "$ACCOUNT_ID" =~ ^[1-9][0-9]*$ ]]; then
        die 2 "-a 需要正整数账号 ID"
      fi
      INDEX=$((INDEX + 2))
      continue
      ;;
    -q)
      QUIET=1
      INDEX=$((INDEX + 1))
      continue
      ;;
    --verbose|-v)
      VERBOSE=1
      INDEX=$((INDEX + 1))
      continue
      ;;
    --)
      NATIVE_ARGS=1
      INDEX=$((INDEX + 1))
      while (( INDEX < ${#ARGS[@]} )); do
        CODEX_ARGS+=("${ARGS[INDEX]}")
        INDEX=$((INDEX + 1))
      done
      break
      ;;
    *)
      CODEX_ARGS+=("${ARGS[@]:INDEX}")
      break
      ;;
  esac

done

if (( ${#CODEX_ARGS[@]} > 0 )); then
  case "${CODEX_ARGS[0]}" in
    account|config|status|update)
      for ARG in "${CODEX_ARGS[@]:1}"; do
        case "$ARG" in
          --) break ;;
          -h|--help) show_help; exit 0 ;;
        esac
      done
      ;;
  esac
fi

if (( ${#CODEX_ARGS[@]} > 0 )) && [[ "${CODEX_ARGS[0]}" == "update" ]]; then
  if (( ${#CODEX_ARGS[@]} != 1 )) || [[ -n "$ACCOUNT_ID" ]]; then
    die 2 "update 不接受额外参数或 -a"
  fi
  [[ -f "$SCRIPT_DIR/update.sh" ]] || die 1 "当前 checkout 缺少 update.sh，请先更新仓库"
  exec bash "$SCRIPT_DIR/update.sh"
fi

if (( ${#CODEX_ARGS[@]} > 1 )) && [[ "${CODEX_ARGS[0]}" == "account" ]]; then
  case "${CODEX_ARGS[1]}" in
    default|list|add|rename|sync-shared|retry|remove|pause|enable)
      ;;
    *)
      die 2 "未知 account 子命令: ${CODEX_ARGS[1]}"
      ;;
  esac
elif (( ${#CODEX_ARGS[@]} == 1 )) && [[ "${CODEX_ARGS[0]}" == "account" ]]; then
  show_help
  exit 0
elif (( ${#CODEX_ARGS[@]} > 0 )) && [[ "${CODEX_ARGS[0]}" == "login" ]]; then
  die 2 "已移除 login 子命令，请改用 account 代替"
fi

if (( ${#CODEX_ARGS[@]} > 0 )) && [[ "${CODEX_ARGS[0]}" == "config" ]]; then
  case "${CODEX_ARGS[1]:-}" in
    apply|status|preview) (( ${#CODEX_ARGS[@]} == 2 )) || die 2 "config 参数错误" ;;
    adopt|restore) (( ${#CODEX_ARGS[@]} == 3 || ${#CODEX_ARGS[@]} == 4 )) || die 2 "请指定文件和确认码" ;;
    *) die 2 "config 支持 apply/status/preview/adopt/restore" ;;
  esac
  if [[ -n "$ACCOUNT_ID" ]]; then
    die 2 "-a 不能与管理命令一起使用"
  fi
  if [[ ! -x "$ROUTER_PYTHON" || ! -f "$ROUTER_SCRIPT" ]]; then
    die 1 "路由器未安装或脚本不可读"
  fi
  exec "$ROUTER_PYTHON" "$ROUTER_SCRIPT" "${CODEX_ARGS[@]}"
fi

if (( NATIVE_ARGS == 0 )); then
  if [[ -x /usr/bin/caffeinate ]]; then
    case "${CODEX_ARGS[0]:-}" in
      run|retry|gate|verify|acceptance|review|exec)
        /usr/bin/caffeinate -is -w "$$" </dev/null >/dev/null 2>&1 &
        ;;
    esac
  fi
  case "${CODEX_ARGS[0]:-}" in
    local|vault)
      [[ -z "$ACCOUNT_ID" ]] || die 2 "请在本机向导中选取账号"
      exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_${CODEX_ARGS[0]}.py" "${CODEX_ARGS[@]:1}"
      ;;
    fleet)
      [[ -z "$ACCOUNT_ID" ]] || die 2 "调度使用执行节点本机账号"
      exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_fleet.py" "${CODEX_ARGS[@]:1}"
      ;;
    console|acceptance|dashboard|project|deck)
      [[ -z "$ACCOUNT_ID" ]] || die 2 "面向所有账号的命令"
      [[ -x "$SCRIPT_DIR/.router-core" ]] || die 1 "需要安装 Go 后运行 ./install.sh --program-only"
      exec "$SCRIPT_DIR/.router-core" "${CODEX_ARGS[@]}"
      ;;
    skills)
      [[ -z "$ACCOUNT_ID" ]] || die 2 "共享 Skills 对所有已链接账号生效"
      if [[ -x "$SCRIPT_DIR/.router-core" && "${CODEX_ARGS[1]:-}" == list && "${CODEX_ARGS[2]:-}" != -* ]]; then
        exec "$SCRIPT_DIR/.router-core" "${CODEX_ARGS[@]}"
      fi
      exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_diagnostics.py" "${CODEX_ARGS[@]:1}"
      ;;
    cluster)
      [[ -z "$ACCOUNT_ID" ]] || die 2 "多机任务使用目标机本地账号"
      exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_cluster.py" "${CODEX_ARGS[@]:1}"
      ;;
    tui|hooks|security|context|tasks|worktree|run|retry|gate|review)
      if [[ "${CODEX_ARGS[0]}" == tui && "${CODEX_ARGS[1]:-}" == --classic ]]; then
        CODEX_ARGS=(tui "${CODEX_ARGS[@]:2}")
      elif [[ "${CODEX_ARGS[0]}" == tui && -z "$ACCOUNT_ID" && -x "$SCRIPT_DIR/.router-core" && ${#CODEX_ARGS[@]} == 1 ]]; then
        exec "$SCRIPT_DIR/.router-core" console
      fi
      if [[ "${CODEX_ARGS[0]}" != review || "${CODEX_ARGS[1]:-}" == --structured ]]; then
        [[ -x "$ROUTER_PYTHON" ]] || die 1 "请先安装 Router 虚拟环境"
        if [[ -n "$ACCOUNT_ID" ]]; then
          exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_flow.py" --account "$ACCOUNT_ID" "${CODEX_ARGS[@]}"
        fi
        exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_flow.py" "${CODEX_ARGS[@]}"
      fi
      ;;
    doctor|runners|verify|resume-task|metrics)
      [[ -x "$ROUTER_PYTHON" ]] || die 1 "请先安装 Router 虚拟环境"
      if [[ -n "$ACCOUNT_ID" ]]; then
        exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_ops.py" --account "$ACCOUNT_ID" "${CODEX_ARGS[@]}"
      fi
      exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_ops.py" "${CODEX_ARGS[@]}"
      ;;
  esac
fi

# These unambiguous help forms need neither an account nor configuration writes.
if (( ${#CODEX_ARGS[@]} > 0 )) && {
  [[ "${CODEX_ARGS[0]}" == "help" || "${CODEX_ARGS[0]}" == "--help" || "${CODEX_ARGS[0]}" == "-h" ]] ||
  { (( ${#CODEX_ARGS[@]} == 2 )) && [[ "${CODEX_ARGS[1]}" == "--help" || "${CODEX_ARGS[1]}" == "-h" ]]; };
}; then
  command -v codex >/dev/null 2>&1 || die 1 "未找到 codex CLI 可执行命令"
  exec codex -c 'cli_auth_credentials_store="file"' "${CODEX_ARGS[@]}"
fi

if [[ ! -x "$ROUTER_PYTHON" ]]; then
  die 1 "未找到虚拟环境 Python: $ROUTER_PYTHON，请在仓库目录运行 ./install.sh"
fi

if [[ ! -f "$ROUTER_SCRIPT" || ! -r "$ROUTER_SCRIPT" ]]; then
  die 1 "未找到可读取的路由脚本 $ROUTER_SCRIPT"
fi

# Management commands are handled by the Python router.
if (( ${#CODEX_ARGS[@]} > 0 )) && [[ "${CODEX_ARGS[0]}" == "status" || "${CODEX_ARGS[0]}" == "account" ]]; then
  if [[ "${CODEX_ARGS[0]}" == "status" ]]; then
    if (( ${#CODEX_ARGS[@]} != 1 )); then
      die 2 "status 不接受位置参数，请使用 -a <id> status 指定账号"
    fi
    if [[ -n "$ACCOUNT_ID" ]]; then
      run_status "$ACCOUNT_ID"
    else
      run_status
    fi
    exit $?
  fi
  if [[ -n "$ACCOUNT_ID" ]]; then
    die 2 "-a 不能与管理命令一起使用"
  fi
  exec "$ROUTER_PYTHON" "$ROUTER_SCRIPT" "${CODEX_ARGS[@]}"
fi

# -a is router-only and must not be forwarded to the Codex CLI.
CHOOSER_ARGS=(--route-info)
if [[ -n "$ACCOUNT_ID" ]]; then
  CHOOSER_ARGS+=(--account "$ACCOUNT_ID")
fi
CHOOSER_ARGS+=("${CODEX_ARGS[@]}")

SELECTION=$("$ROUTER_PYTHON" "$ROUTER_SCRIPT" choose "${CHOOSER_ARGS[@]}")
IFS=$'\t' read -r SELECTED_CODEX_HOME ROUTE_MODE <<< "$SELECTION"
if [[ -z "$SELECTED_CODEX_HOME" ]]; then
  die 1 "没有可用账号"
fi

if ! command -v codex >/dev/null 2>&1; then
  die 1 "未找到 codex CLI 可执行命令"
fi

export CODEX_HOME="$SELECTED_CODEX_HOME"
if (( NATIVE_ARGS == 0 )) && [[ "${CODEX_ARGS[0]:-}" == review ]]; then
  exec "$ROUTER_PYTHON" "$SCRIPT_DIR/router_ops.py" "${CODEX_ARGS[@]}"
fi
SELECTED_ID="unknown"
if [[ "$(basename "$SELECTED_CODEX_HOME")" =~ account-([0-9]+)$ ]]; then
  SELECTED_ID="${BASH_REMATCH[1]}"
fi

if (( QUIET == 0 )); then
  case "$ROUTE_MODE" in
    forced)
      printf '🚀 Using account %s (forced):\n   %s\n' "$SELECTED_ID" "$SELECTED_CODEX_HOME"
      ;;
    default)
      printf '🚀 Using default account %s:\n   %s\n' "$SELECTED_ID" "$SELECTED_CODEX_HOME"
      ;;
    resume)
      printf '🚀 Using session account %s:\n   %s\n' "$SELECTED_ID" "$SELECTED_CODEX_HOME"
      ;;
    *)
      printf '🚀 Using account (round-robin): %s:\n   %s\n' "$SELECTED_ID" "$SELECTED_CODEX_HOME"
      ;;
  esac
fi

if (( VERBOSE == 1 )); then
  printf '🔎 route_mode=%s account_id=%s\n' "$ROUTE_MODE" "$SELECTED_ID" >&2
fi

# Account isolation and the default-account link both rely on auth.json.
exec codex -c 'cli_auth_credentials_store="file"' "${CODEX_ARGS[@]}"
