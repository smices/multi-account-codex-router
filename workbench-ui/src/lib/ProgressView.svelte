<script lang="ts">
  import { Activity } from '@lucide/svelte';
  import type { Progress } from './operations';
  let { progress, native = false }: { progress?: Progress; native?: boolean } = $props();
  function clock(at?: number) {
    if (!at) return '未记录';
    return new Date(at * 1000).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    });
  }
  function duration(value: number) {
    const n = Math.max(0, Math.floor(value));
    return (
      (n >= 3600 ? Math.floor(n / 3600) + ' 小时 ' : '') +
      (n >= 60 ? (Math.floor(n / 60) % 60) + ' 分 ' : '') +
      (n % 60) +
      ' 秒'
    );
  }
  const count = (v?: number | null) => (v == null ? '未上报' : v.toLocaleString('zh-CN'));
</script>

<section class="telemetry" aria-label="执行进度">
  <div class="controls-row">
    <Activity size={16} /><b>{progress?.activity || '暂无执行活动'}</b>
    {#if progress?.round}<small>第 {progress.round} 轮</small>{/if}
  </div>
  <div class="measures">
    <div>
      <small>{native ? '最近一轮耗时' : '累计执行耗时'}</small>
      <b>
        {progress?.elapsed != null && (progress.started || progress.elapsed)
          ? duration(progress.elapsed)
          : '未记录'}
      </b>
    </div>
    <div><small>{native ? '会话 Token' : '累计 Token'}</small><b>{count(progress?.tokens)}</b></div>
  </div>
  {#if progress?.input != null || progress?.output != null}
    <small>输入 {count(progress.input)} · 输出 {count(progress.output)}</small>
  {/if}
  {#if progress?.changes}<small>{progress.changes}</small>{/if}
  {#if progress?.started}<small>开始于 {clock(progress.started)}</small>{/if}
  {#if progress?.updated}<small>最近活动 {clock(progress.updated)}</small>{/if}
  {#if progress?.events?.length}
    <h4>最近活动</h4>
    <ol>
      {#each progress.events.slice().reverse() as event, i (i)}
        <li><time>{event.at ? clock(event.at).slice(-8) : '—'}</time><span>{event.text}</span></li>
      {/each}
    </ol>
  {/if}
</section>

<style>
  .telemetry {
    margin-top: 18px;
    border-top: 1px solid var(--hairline);
    padding-top: 15px;
    font-size: 13px;
    font-variant-numeric: tabular-nums;
  }
  .telemetry :global(svg) {
    color: var(--brand);
  }
  .telemetry small {
    display: block;
    line-height: 1.8;
  }
  .measures {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 8px;
    margin: 12px 0;
  }
  .measures div {
    background: var(--paper);
    padding: 10px;
    border-radius: 9px;
  }
  .measures b {
    font-size: 15px;
  }
  ol {
    max-height: 220px;
    overflow: auto;
    margin-top: 8px;
  }
  li {
    display: flex;
    align-items: baseline;
    gap: 12px;
    padding: 5px 0;
  }
  time {
    font-size: 12px;
    color: var(--secondary-ink);
  }
  li:first-child span {
    color: var(--brand);
    font-weight: 600;
  }
</style>
