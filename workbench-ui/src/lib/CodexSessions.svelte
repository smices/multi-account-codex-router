<script lang="ts">
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Badge } from '$lib/components/ui/badge';
  import { Search, Terminal } from '@lucide/svelte';
  import ProgressView from './ProgressView.svelte';
  import { labels, phases, type CodexOverview } from './operations';
  let {
    overview,
    open,
  }: {
    overview: CodexOverview;
    open: (kind: string, row?: undefined, dest?: string, name?: string) => void;
  } = $props();
  let current = $state(''),
    query = $state(''),
    liveOnly = $state(false);
  const sessions = $derived(
    overview.sessions.filter(
      (s) =>
        (!liveOnly || ['managed', 'open'].includes(s.phase)) &&
        [s.project, s.model, s.source, '#' + s.account, s.id.slice(0, 8)]
          .join(' ')
          .toLowerCase()
          .includes(query.toLowerCase().trim()),
    ),
  );
  const selected = $derived(sessions.find((s) => s.id === current) ?? sessions[0]);
</script>

<p>
  列出已登记账号的近期会话。打开中的会话可追加指令，原进程退出后可在这里继续工作。活动仅显示操作类型。
</p>
{#if overview.detection_unavailable}<p class="error">
    暂时无法核对进程占用，已禁用恢复执行。可排队追加指令。
  </p>{/if}
{#if overview.unavailable}<p class="error">
    有 {overview.unavailable} 个账号的部分会话索引或活动文件不可用。已保留可读取的统计。
  </p>{/if}
<div class="toolbar">
  <label><input type="checkbox" bind:checked={liveOnly} /> 只看已打开 · {sessions.length} 个会话</label>
  <div class="search">
    <Search size={16} /><Input
      aria-label="筛选会话"
      placeholder="搜索项目、账号或模型"
      bind:value={query}
    />
  </div>
</div>
<div class="split">
  <section class="panel">
    <div class="line heading"><span>项目 / 会话</span><span>状态</span><span>Token</span></div>
    {#each sessions as row (row.id)}
      <button
        class={['line task', { chosen: selected === row }]}
        aria-pressed={selected === row}
        onclick={() => (current = row.id)}
      >
        <span>
          <b>{row.project} · #{row.account}</b><small>
            {row.id.slice(0, 8)} · {row.progress?.activity || row.source}
            {#if row.progress?.updated}
              · {new Date(row.progress.updated * 1000).toLocaleString('zh-CN', {
                month: 'numeric',
                day: 'numeric',
                hour: '2-digit',
                minute: '2-digit',
              })}{/if}
          </small>
        </span>
        <span
          class={[
            'status',
            row.phase === 'managed' ? 'running' : row.phase === 'open' ? 'done' : 'pending',
          ]}
        >
          <i></i>{phases[row.phase] ?? row.phase}
        </span>
        <span>{row.progress?.tokens?.toLocaleString('zh-CN') ?? '未上报'}</span>
      </button>
    {:else}<div class="empty"><Terminal size={24} />没有匹配的本机会话</div>{/each}
  </section>
  <section class="panel detail">
    {#if selected}
      <h2>会话详情<Badge variant="secondary">{phases[selected.phase] ?? selected.phase}</Badge></h2>
      <h3>{selected.project} · #{selected.account}</h3>
      <small>{selected.source} · {selected.id.slice(0, 8)} · {selected.model || '模型未记录'}</small>
      <div class="controls-row actions">
        {#each selected.actions ?? [] as action (action)}
          <Button
            size="sm"
            variant={action === 'codex-stop' ? 'destructive' : 'default'}
            onclick={() =>
              open(
                action,
                undefined,
                selected.id,
                selected.project + ' · #' + selected.account + ' · ' + selected.id.slice(0, 8),
              )}
          >
            {labels[action]}
          </Button>
        {:else}<small>暂不可操作，请检查账号和原会话状态。</small>{/each}
      </div>
      {#if selected.phase === 'unknown'}<p>
          暂时无法确认原进程是否已退出。追加的指令可能需要等到下次恢复才会执行。
        </p>
      {:else if selected.phase === 'open'}<p>
          原进程仍打开会话。追加指令不会抢占终端或中断当前轮次。
        </p>{/if}
      <ProgressView progress={selected.progress} native />
    {:else}<p>选择左侧会话查看活动和用量。</p>{/if}
  </section>
</div>
