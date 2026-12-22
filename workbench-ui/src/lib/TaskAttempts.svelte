<script lang="ts">
  import type { Task } from './operations';
  let { task }: { task: Task } = $props();
  const stages: Record<string, string> = {
    starting: '准备工作区',
    editing: '开发',
    verify_quick: '快速验证',
    reviewing: '审核',
    verify_full: '完整验证',
  };
  const results: Record<string, string> = {
    running: '进行中',
    passed: '通过',
    failed: '失败',
    rejected: '驳回',
    paused: '暂停',
    cancelled: '取消',
    interrupted: '中断',
  };
  const errors: Record<string, string> = {
    auth: '账号授权',
    quota: '额度',
    model: '模型',
    network: '网络',
    permission: '权限',
    sandbox: '沙箱',
    timeout: '超时',
    verify: '验证',
    review: '审核',
    interrupted: '中断',
    unknown: '未记录具体原因',
  };
  const time = (value: number) =>
    new Date(value * 1000).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    });
</script>

{#if task.attempts?.length}
  <section class="history" aria-label="执行历史">
    <h4>执行历史 · 最近 {task.attempts.length} 次</h4>
    {#each [...task.attempts].reverse() as a (task.projectId + '-' + task.id + '-' + a.id)}
      <details>
        <summary>
          第 {a.id} 次 · {stages[a.stage] ?? '执行'} · {results[a.outcome] ?? '未确认'}
        </summary>
        <p>{time(a.started)} · {Math.max(0, (a.finished || a.updated) - a.started)} 秒</p>
        <p>
          开发 {a.developer ? '#' + a.developer : '未分配'} → 审核 {a.reviewer
            ? '#' + a.reviewer
            : '未分配'}
        </p>
        <p>
          本次 {a.tokens?.toLocaleString() ?? '未上报'} Token · 输入 {a.input?.toLocaleString() ??
            '未上报'} · 输出 {a.output?.toLocaleString() ?? '未上报'}
        </p>
        {#if a.changes}<p>
            新增 {a.changes.added} · 修改 {a.changes.changed} · 删除 {a.changes.deleted}
          </p>{/if}
        {#each a.evidence as r, index (index)}
          <p>
            第 {r.round} 轮 · 快验 {results[r.quick ?? ''] ?? '—'} · 审核 {results[
              r.review ?? ''
            ] ?? '—'} · 完整验证 {results[r.full ?? ''] ?? '—'}
          </p>
        {/each}
        {#if a.failure}<p class="attention">
            {stages[a.failure.stage] ?? '执行'} · {errors[a.failure.kind] ?? '失败'}
            {a.failure.code != null ? '· 退出码 ' + a.failure.code : ''}
          </p>{/if}
      </details>
    {/each}
  </section>
{/if}

<style>
  .history {
    font-variant-numeric: tabular-nums;
    overflow-wrap: anywhere;
  }
  summary {
    color: var(--brand);
    cursor: pointer;
    padding-block: 8px;
  }
  summary:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  details + details {
    border-block-start: 1px solid var(--hairline);
  }
  .history p {
    margin-block: 4px;
  }
  .history p.attention {
    color: var(--warn);
  }
</style>
