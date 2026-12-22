<script lang="ts">
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Search, Terminal } from '@lucide/svelte';
  import SessionConsole from './SessionConsole.svelte';
  import { phases, type CodexOverview, type CodexSession } from './operations';

  let {
    overview,
    active,
    focusId = '',
    open,
    post,
    remove,
  }: {
    overview: CodexOverview;
    active: boolean;
    focusId?: string;
    open: (kind: string, row?: undefined, dest?: string, name?: string) => void;
    post: <T>(path: string, payload: object) => Promise<T>;
    remove: (items: CodexSession[]) => void;
  } = $props();

  let offset = 0;
  function restorePosition(node: HTMLDivElement) {
    node.scrollTop = offset;
    const remember = () => {
      offset = node.scrollTop;
    };
    node.addEventListener('scroll', remember);
    return () => node.removeEventListener('scroll', remember);
  }

  let current = $state(''),
    query = $state(''),
    liveOnly = $state(false),
    selectedIds = $state<string[]>([]),
    selectionListExpanded = $state(false);

  const sessions = $derived(
    overview.sessions.filter(
      (session) =>
        (!liveOnly || ['managed', 'open'].includes(session.phase)) &&
        [session.project, session.model, session.source, '#' + session.account, session.id.slice(0, 8)]
          .join(' ')
          .toLowerCase()
          .includes(query.toLowerCase().trim()),
    ),
  );
  const selected = $derived(sessions.find((session) => session.id === current) ?? sessions[0]);
  const selectedRows = $derived(
    overview.sessions.filter((session) => selectedIds.includes(session.id)),
  );
  const selectedCanDelete = $derived(selectedRows.filter((session) => session.canDelete));
  const selectedCannotDelete = $derived(selectedRows.filter((session) => !session.canDelete));
  const visibleIds = $derived(new Set(sessions.map((session) => session.id)));
  const selectedOutsideFilter = $derived(selectedRows.filter((session) => !visibleIds.has(session.id)));
  const availableInFilter = $derived(sessions.filter((session) => session.canDelete).length);
  const selectedInFilter = $derived(
    sessions.filter((session) => selectedIds.includes(session.id)).length,
  );

  $effect(() => {
    const liveIds = new Set(overview.sessions.map((session) => session.id));
    const stillPresent = selectedIds.filter((id) => liveIds.has(id));
    if (stillPresent.length !== selectedIds.length) selectedIds = stillPresent;
    if (current && !liveIds.has(current)) current = '';
  });

  let focused = $state('');
  $effect(() => {
    if (focusId && focused !== focusId && overview.sessions.some((v) => v.id === focusId)) {
      focused = focusId;
      query = '';
      liveOnly = false;
      current = focusId;
    }
  });
  function setSelected(id: string, checked: boolean) {
    if (checked) {
      if (!selectedIds.includes(id)) selectedIds = [...selectedIds, id];
      return;
    }
    selectedIds = selectedIds.filter((selectedId) => selectedId !== id);
  }

  function selectVisible() {
    const next = new Set(selectedIds);
    for (const session of sessions) next.add(session.id);
    selectedIds = [...next];
  }

  function clearVisible() {
    selectedIds = selectedIds.filter((id) => !visibleIds.has(id));
  }

  function removeSelected() {
    const liveRows = new Map(overview.sessions.map((session) => [session.id, session]));
    const removable = selectedIds
      .map((id) => liveRows.get(id))
      .filter((session): session is CodexSession => !!session?.canDelete);
    if (removable.length) remove(removable);
  }

  function chooseSession(id: string) {
    current = id;
    if (typeof window !== 'undefined' && window.matchMedia('(max-width: 900px)').matches) {
      requestAnimationFrame(() =>
        document.getElementById('codex-session-detail')?.scrollIntoView({
          behavior: 'smooth',
          block: 'start',
        }),
      );
    }
  }

  function sessionName(session: CodexSession) {
    return `${session.project} · #${session.account} · ${session.id.slice(0, 8)}`;
  }
</script>

{#if active}
  {#if overview.detection_unavailable}<p class="error">
      暂时无法核对进程占用，已禁用恢复执行。可排队追加指令。
    </p>{/if}
  {#if overview.unavailable}<p class="error">
      有 {overview.unavailable} 个账号的部分会话索引或活动文件不可用。已保留可读取的统计。
    </p>{/if}

  <div class="session-layout">
    <section class="panel session-list-panel" aria-label="本机会话列表">
      <div class="session-list-tools">
        <div class="session-filter-line">
          <label class="session-live-filter">
            <input type="checkbox" bind:checked={liveOnly} />
            <span>只看已打开</span>
          </label>
          <span class="session-count" aria-live="polite">
            {sessions.length} 条 · 可删 {availableInFilter}
          </span>
        </div>
        <div class="search session-search">
          <Search size={16} />
          <Input aria-label="筛选会话" placeholder="搜索项目、账号或模型" bind:value={query} />
        </div>

        <div class="session-selection-actions" aria-label="批量删除选择">
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={sessions.length === 0 || selectedInFilter === sessions.length}
            aria-label="全选当前筛选"
            title="全选当前筛选"
            onclick={selectVisible}
          >
            全选
          </Button>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={selectedInFilter === 0}
            aria-label="清除筛选内选择"
            title="清除筛选内选择"
            onclick={clearVisible}
          >
            清除
          </Button>
          <Button
            type="button"
            size="sm"
            variant="destructive"
            disabled={selectedCanDelete.length === 0 || selectedCanDelete.length > 100}
            onclick={removeSelected}
          >
            删除所选 {selectedCanDelete.length}
          </Button>
        </div>

        {#if selectedRows.length > 0}
          <div class="session-selection-summary" aria-live="polite">
            <p class="session-selection-counts">
              已选 {selectedRows.length} 条 · 可删除 {selectedCanDelete.length} 条
            </p>
            {#if selectedCanDelete.length > 100}<p class="session-selection-note">
                一次最多删除 100 条，请缩小选择范围。
              </p>{/if}
            {#if selectedOutsideFilter.length > 0}
              <p class="session-selection-note">
                筛选外 {selectedOutsideFilter.length} 条仍计入批量删除。
              </p>
            {/if}
            {#if selectedCannotDelete.length > 0}
              <p class="session-selection-note">
                不可删除 {selectedCannotDelete.length} 条会跳过并保留选择。
              </p>
            {/if}
            {#if selectedRows.length > 0}
              <button
                type="button"
                class="session-selection-toggle"
                aria-expanded={selectionListExpanded}
                aria-controls="codex-session-selection-list"
                onclick={() => (selectionListExpanded = !selectionListExpanded)}
              >
                {selectionListExpanded ? '收起' : '展开'}已选会话清单（{selectedRows.length}）
              </button>
              <ul
                id="codex-session-selection-list"
                class="session-selection-list"
                aria-label="已选会话"
                hidden={!selectionListExpanded}
              >
                {#each selectedRows as session (session.id)}
                  <li>
                    <button
                      type="button"
                      class="session-selection-entry"
                      aria-label={'从批量删除选择中移除 ' + sessionName(session)}
                      onclick={() => setSelected(session.id, false)}
                    >
                      <span class="session-selection-name">
                        {sessionName(session)}
                        {#if !visibleIds.has(session.id)}<em>筛选外</em>{/if}
                      </span>
                      <span
                        class={session.canDelete
                          ? 'session-selection-state can-delete'
                          : 'session-selection-state blocked'}
                      >
                        {session.canDelete ? '可删除' : session.deleteReason || '当前会话不能删除'}
                      </span>
                    </button>
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
        {/if}
      </div>

      <div class="session-list-heading" aria-hidden="true">
        <span></span><span>项目 / 会话</span><span>状态 / 操作</span>
      </div>
      <div class="session-rows" {@attach restorePosition}>
        {#each sessions as row (row.id)}
          <div class={['session-row', { chosen: selected?.id === row.id }]}>
            <input
              class="session-checkbox"
              type="checkbox"
              checked={selectedIds.includes(row.id)}
              aria-label={'在批量删除中选择 ' + sessionName(row)}
              onchange={(event) => setSelected(row.id, event.currentTarget.checked)}
            />
            <button
              type="button"
              class="session-open"
              aria-pressed={selected?.id === row.id}
              onclick={() => chooseSession(row.id)}
            >
              <span class="session-row-name"><b>{row.project} · #{row.account}</b></span>
              <small class="session-row-meta">
                {row.id.slice(0, 8)} · {row.progress?.activity || row.source}
              </small>
              <small class="session-row-usage">
                {row.model || '模型未记录'} · {row.progress?.turn?.tokens != null
                  ? '本轮 ' + row.progress.turn.tokens.toLocaleString('zh-CN') + ' tokens'
                  : '本轮用量未上报'}
              </small>
              {#if !row.canDelete}
                <small class="session-row-reason" title={row.deleteReason}>
                  不可删除：{row.deleteReason || '当前会话不能删除'}
                </small>
              {/if}
            </button>
            <div class="session-row-side">
              <span
                class={[
                  'session-status',
                  row.phase === 'managed' ? 'running' : row.phase === 'open' ? 'done' : 'pending',
                ]}
                title={phases[row.phase] ?? row.phase}
              >
                <i></i><span>{phases[row.phase] ?? row.phase}</span>
              </span>
              {#if row.phase === 'open' || row.phase === 'managed'}
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  class="session-watch"
                  aria-label={'只读查看 ' + sessionName(row)}
                  onclick={() => open('web-watch', undefined, row.id)}
                >
                  只读查看
                </Button>
              {/if}
            </div>
          </div>
        {:else}
          <div class="session-empty"><Terminal size={22} />没有匹配的本机会话</div>
        {/each}
      </div>
    </section>

    <section id="codex-session-detail" class="panel session-console-panel" aria-label="会话控制台">
      {#if selected}
        {#key selected.id}<SessionConsole session={selected} {post} {open} {remove} />{/key}
      {:else}
        <div class="session-empty"><Terminal size={24} />选择会话查看控制台</div>
      {/if}
    </section>
  </div>
{/if}

<style>
  .session-layout {
    margin-block-start: 18px;
    display: grid;
    grid-template-columns: minmax(250px, 32fr) minmax(0, 68fr);
    gap: 16px;
    align-items: start;
  }

  .session-list-panel {
    position: sticky;
    top: 14px;
    display: flex;
    height: min(calc(100svh - 28px), 760px);
    flex-direction: column;
    overflow: hidden;
    min-width: 0;
  }

  .session-console-panel {
    min-width: 0;
    overflow: hidden;
  }

  .session-count {
    color: var(--secondary-ink);
    font-variant-numeric: tabular-nums;
  }

  .session-list-tools {
    padding: 13px;
    border-bottom: 1px solid var(--hairline);
  }

  .session-filter-line {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    margin-bottom: 10px;
    font-size: 12px;
  }

  .session-live-filter {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    cursor: pointer;
  }

  .session-live-filter input,
  .session-checkbox {
    accent-color: var(--brand);
  }

  .session-live-filter input {
    width: 16px;
    height: 16px;
    margin: 0;
  }

  .session-search {
    width: 100%;
  }

  .session-search :global(input) {
    min-width: 0;
  }

  .session-selection-actions {
    display: grid;
    grid-template-columns: 1fr 1fr 1.7fr;
    gap: 6px;
    margin-top: 10px;
  }

  .session-selection-actions :global(button) {
    min-width: 0;
    max-width: 100%;
    padding-inline: 4px;
    white-space: nowrap;
  }

  .session-selection-summary {
    margin-top: 10px;
    padding-top: 9px;
    border-top: 1px solid var(--hairline);
    color: var(--secondary-ink);
    font-size: 11px;
  }

  .session-selection-counts,
  .session-selection-note {
    margin: 3px 0;
    line-height: 1.45;
  }

  .session-selection-counts {
    display: flex;
    flex-wrap: wrap;
    gap: 2px 5px;
    color: var(--ink);
    font-variant-numeric: tabular-nums;
  }

  .session-selection-toggle {
    border: 0;
    padding: 3px 0;
    background: transparent;
    color: var(--brand);
    font: inherit;
    text-align: start;
    cursor: pointer;
  }

  .session-selection-list {
    max-height: 120px;
    overflow-y: auto;
    list-style: none;
    margin: 8px 0 0;
    padding: 0;
  }

  .session-selection-list li + li {
    border-top: 1px solid #edf0f4;
  }

  .session-selection-entry {
    display: block;
    width: 100%;
    min-width: 0;
    border: 0;
    padding: 7px 0;
    background: transparent;
    color: inherit;
    text-align: start;
    cursor: pointer;
  }

  .session-selection-entry:hover .session-selection-name {
    color: var(--brand);
  }

  .session-selection-name,
  .session-selection-state {
    display: block;
    overflow-wrap: anywhere;
  }

  .session-selection-name {
    color: var(--ink);
  }

  .session-selection-name em {
    margin-left: 5px;
    font-style: normal;
    color: var(--secondary-ink);
  }

  .session-selection-state {
    margin-top: 2px;
    line-height: 1.4;
  }

  .session-selection-state.can-delete {
    color: var(--ok);
  }

  .session-selection-state.blocked,
  .session-row-reason {
    color: var(--warn);
  }

  .session-list-heading,
  .session-row {
    display: grid;
    grid-template-columns: 20px minmax(0, 1fr) minmax(88px, auto);
    align-items: center;
    gap: 8px;
    padding: 10px 13px;
  }

  .session-list-heading {
    flex: 0 0 auto;
    overflow: hidden;
    scrollbar-gutter: stable;
    background: #f9fafc;
    color: var(--secondary-ink);
    font-size: 11px;
    font-weight: 550;
  }

  .session-list-heading span:last-child {
    text-align: end;
  }

  .session-row {
    min-width: 0;
    border-top: 1px solid #edf0f4;
    font-size: 12px;
  }

  .session-rows {
    flex: 1 1 0;
    min-height: 0;
    overflow-y: auto;
    overscroll-behavior: contain;
    scrollbar-gutter: stable;
  }

  .session-row.chosen {
    background: var(--focus);
    box-shadow: inset 3px 0 var(--brand);
  }

  .session-checkbox {
    width: 16px;
    height: 16px;
    margin: 0 2px;
    cursor: pointer;
  }

  .session-open {
    min-width: 0;
    border: 0;
    padding: 0;
    background: transparent;
    color: inherit;
    text-align: start;
    cursor: pointer;
  }

  .session-open:hover .session-row-name {
    color: var(--brand);
  }

  .session-open:focus-visible,
  .session-row-side :global(.session-watch:focus-visible),
  .session-checkbox:focus-visible,
  .session-selection-entry:focus-visible,
  .session-selection-toggle:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
    border-radius: 4px;
  }

  .session-row-name,
  .session-row-name b,
  .session-row-meta,
  .session-row-usage,
  .session-row-reason {
    display: block;
    min-width: 0;
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
  }

  .session-row-name b {
    font-size: 12px;
    font-weight: 600;
  }

  .session-row-meta,
  .session-row-usage,
  .session-row-reason {
    margin-top: 3px;
    font-size: 10px;
    line-height: 1.4;
  }

  .session-status {
    display: flex;
    min-width: 0;
    align-items: center;
    justify-self: end;
    gap: 5px;
    white-space: nowrap;
    font-size: 10px;
    font-weight: 550;
  }

  .session-status > span {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .session-status i {
    flex: 0 0 6px;
    width: 6px;
    height: 6px;
    border-radius: 50%;
    background: currentColor;
  }

  .session-status.running {
    color: var(--brand);
  }

  .session-status.done {
    color: var(--ok);
  }

  .session-status.pending {
    color: var(--secondary-ink);
  }

  .session-row-side {
    display: flex;
    min-width: 0;
    flex-direction: column;
    align-items: flex-end;
    gap: 6px;
  }

  .session-row-side :global(.session-watch) {
    max-width: 100%;
    white-space: nowrap;
  }

  .session-empty {
    display: flex;
    min-height: 110px;
    align-items: center;
    justify-content: center;
    gap: 9px;
    padding: 20px;
    color: var(--secondary-ink);
    text-align: center;
  }

  #codex-session-detail {
    scroll-margin-top: 14px;
  }

  @media (max-width: 900px) {
    .session-layout {
      grid-template-columns: minmax(0, 1fr);
    }

    .session-list-panel {
      position: static;
      height: auto;
    }

    .session-rows {
      flex: 0 1 auto;
      max-height: 44svh;
      min-height: 0;
    }

    .session-list-heading {
      flex: 0 0 auto;
    }
  }

  @media (max-height: 480px) and (min-width: 901px) {
    .session-list-tools {
      padding-block: 9px;
    }

    .session-selection-summary {
      margin-top: 6px;
      padding-top: 5px;
    }

    .session-selection-counts,
    .session-selection-note {
      margin-block: 1px;
      line-height: 1.3;
    }

    .session-selection-note {
      font-size: 10px;
    }

    .session-selection-list {
      max-height: 18svh;
    }

    .session-selection-actions {
      gap: 5px;
      margin-top: 7px;
    }
  }

  @media (max-width: 420px) {
    .session-list-tools {
      padding: 11px;
    }

    .session-list-heading,
    .session-row {
      grid-template-columns: 19px minmax(0, 1fr) minmax(82px, auto);
      gap: 6px;
      padding-inline: 10px;
    }
  }
</style>
