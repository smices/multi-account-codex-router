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

  let listScrollOffset = 0;
  let offset = $state(0);
  function restorePosition(node: HTMLDivElement) {
    node.scrollTop = listScrollOffset;
    const remember = () => {
      listScrollOffset = node.scrollTop;
    };
    node.addEventListener('scroll', remember);
    return () => node.removeEventListener('scroll', remember);
  }

  let pageResult = $state.raw<CodexOverview | undefined>(undefined),
    current = $state(''),
    query = $state(''),
    liveOnly = $state(false),
    statusFilters = $state<string[]>([]),
    resultFilter = $state(''),
    projectFilters = $state<string[]>([]),
    accountFilters = $state<string[]>([]),
    modelFilters = $state<string[]>([]),
    deletionFilter = $state(''),
    completedDeletable = $state(false),
    dateFrom = $state(''),
    dateTo = $state(''),
    sort = $state('recent'),
    loadingPage = $state(false),
    pageError = $state(''),
    selectedIds = $state<string[]>([]),
    selectedSnapshots = $state<Record<string, CodexSession>>({}),
    selectionListExpanded = $state(false);
  let pageSize = 50;
  let requestNumber = 0;
  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  let seenOverview: CodexOverview | undefined;

  // During a background refresh keep the filtered page visible. The parent
  // overview contains the unfiltered first page, including protected rows.
  const pageData = $derived(pageResult ?? overview);
  const sessions = $derived(pageData.sessions ?? []);
  const options = $derived(pageData.filters ?? { projects: [], models: [], accounts: [] });
  const selected = $derived(sessions.find((session) => session.id === current) ?? sessions[0]);
  const visibleIds = $derived(new Set(sessions.map((session) => session.id)));
  const selectedRows = $derived(
    selectedIds
      .map((id) => selectedSnapshots[id])
      .filter((session): session is CodexSession => !!session),
  );
  const staleSelectionIds = $derived(
    selectedIds.filter((id) => {
      const saved = selectedSnapshots[id];
      const fresh = sessions.find((session) => session.id === id);
      return (
        !!fresh &&
        (fresh.canDelete !== saved?.canDelete || fresh.deleteReason !== saved?.deleteReason)
      );
    }),
  );
  const selectedCanDelete = $derived(
    selectedRows.filter((session) => session.canDelete && !staleSelectionIds.includes(session.id)),
  );
  const selectedCannotDelete = $derived(
    selectedRows.filter((session) => !session.canDelete || staleSelectionIds.includes(session.id)),
  );
  const selectedInPage = $derived(
    sessions.filter((session) => selectedIds.includes(session.id)).length,
  );
  const availableInPage = $derived(sessions.filter((session) => session.canDelete).length);
  const selectionOutsidePage = $derived(
    selectedRows.filter((session) => !visibleIds.has(session.id)),
  );

  function activeFilters() {
    return !!(
      query.trim() ||
      liveOnly ||
      statusFilters.length ||
      resultFilter ||
      projectFilters.length ||
      accountFilters.length ||
      modelFilters.length ||
      deletionFilter ||
      completedDeletable ||
      dateFrom ||
      dateTo ||
      sort !== 'recent' ||
      offset > 0
    );
  }

  async function loadPage(nextOffset = offset) {
    const request = ++requestNumber;
    loadingPage = true;
    pageError = '';
    try {
      const result = await post<CodexOverview>('codex', {
        query: query.trim(),
        statuses: statusFilters,
        results: resultFilter ? [resultFilter] : [],
        liveOnly,
        deletion: deletionFilter,
        projects: projectFilters,
        accounts: accountFilters.map(Number),
        models: modelFilters,
        from: dateFrom,
        to: dateTo,
        completedDeletable,
        sort,
        offset: nextOffset,
        limit: pageSize,
      });
      if (request !== requestNumber) return;
      pageResult = result;
      offset = result.offset;
      if (current && !result.sessions.some((session) => session.id === current)) current = '';
    } catch (error) {
      if (request === requestNumber) {
        pageError = error instanceof Error ? error.message : '会话列表读取失败';
      }
    } finally {
      if (request === requestNumber) loadingPage = false;
    }
  }

  function clearSelection() {
    selectedIds = [];
    selectedSnapshots = {};
  }

  function filtersChanged() {
    clearTimeout(searchTimer);
    clearSelection();
    offset = 0;
    queueMicrotask(() => void loadPage(0));
  }

  function queryChanged() {
    clearTimeout(searchTimer);
    requestNumber++;
    loadingPage = true;
    clearSelection();
    offset = 0;
    searchTimer = setTimeout(() => void loadPage(0), 250);
  }

  function setSelected(id: string, checked: boolean) {
    const next = { ...selectedSnapshots };
    if (checked) {
      const row = sessions.find((session) => session.id === id);
      if (row) {
        next[id] = { ...row };
        selectedSnapshots = next;
        if (!selectedIds.includes(id)) selectedIds = [...selectedIds, id];
      }
      return;
    }
    delete next[id];
    selectedSnapshots = next;
    selectedIds = selectedIds.filter((selectedId) => selectedId !== id);
  }

  function toggleStatus(status: string, checked: boolean) {
    statusFilters = checked
      ? [...new Set([...statusFilters, status])]
      : statusFilters.filter((value) => value !== status);
    filtersChanged();
  }

  // An accepted deletion may finish only partially. Retire the submitted
  // snapshots so a later batch must use freshly listed, still-existing rows.
  export function retireSelection(items: CodexSession[]) {
    const ids = new Set(items.map((item) => item.id));
    selectedIds = selectedIds.filter((id) => !ids.has(id));
    const next = { ...selectedSnapshots };
    for (const id of ids) delete next[id];
    selectedSnapshots = next;
  }

  function selectVisible() {
    for (const session of sessions) setSelected(session.id, true);
  }

  function clearVisible() {
    for (const session of sessions) setSelected(session.id, false);
  }

  function removeSelected() {
    if (staleSelectionIds.length || selectedCanDelete.length > 100) return;
    if (selectedCanDelete.length) remove(selectedCanDelete);
  }

  $effect(() => {
    const incoming = overview;
    if (incoming !== seenOverview) {
      seenOverview = incoming;
      if (activeFilters()) void loadPage(offset);
      else pageResult = undefined;
    }
  });

  let focused = $state('');
  $effect(() => {
    if (focusId && focused !== focusId) {
      focused = focusId;
      clearSelection();
      statusFilters = [];
      resultFilter = '';
      liveOnly = false;
      projectFilters = [];
      accountFilters = [];
      modelFilters = [];
      deletionFilter = '';
      completedDeletable = false;
      dateFrom = dateTo = '';
      sort = 'recent';
      query = pageData.sessions.some((session) => session.id === focusId) ? '' : focusId;
      offset = 0;
      current = focusId;
      void loadPage(0);
    }
  });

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

  const resultNames: Record<string, string> = {
    running: '进行中',
    completed: '已完成',
    stopped: '已停止',
    failed: '已失败',
    unknown: '未知',
  };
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
          <span class="session-count" aria-live="polite">
            {pageData.total} 条 · 当前页 {sessions.length} · 可删 {availableInPage}
          </span>
        </div>
        <div class="search session-search">
          <Search size={16} />
          <Input
            aria-label="筛选会话"
            placeholder="搜索项目、账号、模型或会话编号"
            bind:value={query}
            oninput={queryChanged}
          />
        </div>

        <div class="session-filter-grid" aria-label="会话筛选">
          <fieldset class="session-status-filter" aria-label="会话状态">
            <legend>状态</legend>
            {#each Object.entries(phases).filter( ([key]) => ['managed', 'open', 'idle', 'child-active', 'unknown'].includes(key) ) as [key, label] (key)}
              <label class="session-filter-chip">
                <input
                  type="checkbox"
                  checked={statusFilters.includes(key)}
                  onchange={(event) => toggleStatus(key, event.currentTarget.checked)}
                />
                <span>{label}</span>
              </label>
            {/each}
          </fieldset>
          <label>
            <span>结果</span>
            <select aria-label="会话结果" bind:value={resultFilter} onchange={filtersChanged}>
              <option value="">全部结果</option>
              {#each Object.entries(resultNames) as [key, label] (key)}
                <option value={key}>{label}</option>
              {/each}
            </select>
          </label>
          <label>
            <span>删除资格</span>
            <select aria-label="会话删除资格" bind:value={deletionFilter} onchange={filtersChanged}>
              <option value="">全部</option>
              <option value="eligible">可删除</option>
              <option value="blocked">受保护</option>
            </select>
          </label>
          <label>
            <span>排序</span>
            <select aria-label="会话排序" bind:value={sort} onchange={filtersChanged}>
              <option value="recent">最近活动</option>
              <option value="created">创建时间</option>
              <option value="token">Token 用量</option>
              <option value="duration">执行时长</option>
            </select>
          </label>
        </div>
        <details class="session-advanced-filters">
          <summary>项目、账号、模型和日期</summary>
          <div class="session-filter-grid">
            <label>
              <span>项目</span>
              <select
                aria-label="会话项目"
                multiple
                bind:value={projectFilters}
                onchange={filtersChanged}
              >
                {#each options.projects as project (project)}<option value={project}>
                    {project}
                  </option>{/each}
              </select>
            </label>
            <label>
              <span>账号</span>
              <select
                aria-label="会话账号"
                multiple
                bind:value={accountFilters}
                onchange={filtersChanged}
              >
                {#each options.accounts as account (account)}<option value={String(account)}>
                    #{account}
                  </option>{/each}
              </select>
            </label>
            <label>
              <span>模型</span>
              <select
                aria-label="会话模型"
                multiple
                bind:value={modelFilters}
                onchange={filtersChanged}
              >
                {#each options.models as model (model)}<option value={model}>{model}</option>{/each}
              </select>
            </label>
            <label>
              <span>开始日期</span>
              <input
                aria-label="开始日期"
                type="date"
                bind:value={dateFrom}
                onchange={filtersChanged}
              />
            </label>
            <label>
              <span>结束日期</span>
              <input
                aria-label="结束日期"
                type="date"
                bind:value={dateTo}
                onchange={filtersChanged}
              />
            </label>
          </div>
        </details>
        <div class="session-quick-filters">
          <label class="session-completed-filter">
            <input type="checkbox" bind:checked={liveOnly} onchange={filtersChanged} />
            <span>只看已打开或有活动子会话</span>
          </label>
          <label class="session-completed-filter">
            <input type="checkbox" bind:checked={completedDeletable} onchange={filtersChanged} />
            <span>已完成且可删除</span>
          </label>
        </div>

        {#if pageError}<p class="error session-page-error" role="alert">{pageError}</p>{/if}
        <div class="session-pager">
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={loadingPage || offset === 0}
            onclick={() => void loadPage(Math.max(0, offset - pageSize))}
          >
            上一页
          </Button>
          <span role="status" aria-label="会话分页状态" aria-live="polite">
            {loadingPage
              ? '正在读取…'
              : pageData.total === 0
                ? '0 条'
                : `${offset + 1}–${Math.min(offset + sessions.length, pageData.total)} / ${pageData.total}`}
          </span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={loadingPage || pageData.nextOffset == null}
            onclick={() => void loadPage(pageData.nextOffset ?? offset)}
          >
            下一页
          </Button>
        </div>

        <div class="session-selection-actions" aria-label="批量删除选择">
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={loadingPage ||
              !!pageError ||
              sessions.length === 0 ||
              selectedInPage === sessions.length}
            aria-label="全选本页"
            title="全选本页"
            onclick={selectVisible}
          >
            全选
          </Button>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={selectedInPage === 0}
            aria-label="清除本页选择"
            title="清除本页选择"
            onclick={clearVisible}
          >
            清除
          </Button>
          <Button
            type="button"
            size="sm"
            variant="destructive"
            disabled={loadingPage ||
              !!pageError ||
              selectedCanDelete.length === 0 ||
              selectedCanDelete.length > 100 ||
              staleSelectionIds.length > 0}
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
            {#if staleSelectionIds.length > 0}<p class="session-selection-note">
                {staleSelectionIds.length} 条的删除资格发生变化，请取消选择并重新选择。
              </p>{/if}
            {#if selectedCanDelete.length > 100}<p class="session-selection-note">
                一次最多删除 100 条，请缩小选择范围。
              </p>{/if}
            {#if selectionOutsidePage.length > 0}
              <p class="session-selection-note">
                其他页 {selectionOutsidePage.length} 条仍属于当前筛选并计入批量删除。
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
          <div
            class={['session-row', { chosen: selected?.id === row.id }]}
            data-session-id={row.id}
          >
            <input
              class="session-checkbox"
              type="checkbox"
              disabled={loadingPage || !!pageError}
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
              <small class="session-row-result">
                结果：{resultNames[row.result] ?? resultNames.unknown}
              </small>
              <small class="session-row-usage">
                {row.model || '模型未记录'} · {row.progress?.tokens != null
                  ? row.progress.tokens.toLocaleString('zh-CN') + ' tokens'
                  : '用量未上报'}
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
                  row.phase === 'managed' || row.status === 'child-active'
                    ? 'running'
                    : row.phase === 'open'
                      ? 'done'
                      : 'pending',
                ]}
                title={phases[row.status || row.phase] ?? row.status ?? row.phase}
              >
                <i></i><span>{phases[row.status || row.phase] ?? row.status ?? row.phase}</span>
              </span>
              {#if row.phase === 'open' || row.phase === 'managed' || row.status === 'child-active'}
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
    max-height: 66%;
    overflow-y: auto;
    flex-shrink: 0;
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

  .session-checkbox {
    accent-color: var(--brand);
  }

  .session-search {
    width: 100%;
  }

  .session-search :global(input) {
    min-width: 0;
  }

  .session-filter-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 8px;
    margin-top: 10px;
  }

  .session-filter-grid label {
    display: grid;
    min-width: 0;
    gap: 4px;
    color: var(--secondary-ink);
    font-size: 10px;
  }

  .session-status-filter {
    grid-column: 1 / -1;
    display: flex;
    min-width: 0;
    flex-wrap: wrap;
    align-content: start;
    gap: 4px;
    border: 0;
    margin: 0;
    padding: 0;
  }

  .session-status-filter legend {
    width: 100%;
    margin-bottom: 1px;
    color: var(--secondary-ink);
    font-size: 10px;
  }

  .session-filter-grid .session-filter-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border: 1px solid var(--hairline);
    border-radius: 5px;
    padding: 4px 5px;
    color: var(--ink);
    font-size: 11px;
    min-height: 27px;
    white-space: nowrap;
    cursor: pointer;
  }

  .session-filter-chip:has(:checked) {
    color: var(--brand);
    background: color-mix(in srgb, var(--brand) 7%, white);
    border-color: var(--brand);
  }

  .session-filter-chip input {
    width: 14px;
    height: 14px;
    flex-shrink: 0;
    min-height: 0;
    margin: 0;
    accent-color: var(--brand);
  }

  .session-filter-grid select,
  .session-filter-grid input:not([type='checkbox']) {
    width: 100%;
    min-width: 0;
    min-height: 32px;
    border: 1px solid var(--hairline);
    border-radius: 6px;
    padding: 5px 7px;
    background: var(--panel, white);
    color: var(--ink);
    font: inherit;
    font-size: 11px;
  }

  .session-filter-grid select[multiple] {
    height: 58px;
    padding: 3px;
  }

  .session-advanced-filters {
    margin-top: 8px;
    border-top: 1px solid var(--hairline);
    padding-top: 7px;
  }

  .session-advanced-filters summary {
    color: var(--brand);
    font-size: 11px;
    cursor: pointer;
  }

  .session-advanced-filters .session-filter-grid {
    margin-top: 7px;
  }

  .session-quick-filters {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 2px 14px;
  }

  .session-filter-grid select:focus-visible,
  .session-filter-grid input:focus-visible,
  .session-completed-filter input:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }

  .session-completed-filter {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    margin-top: 9px;
    color: var(--ink);
    font-size: 11px;
  }

  .session-completed-filter input {
    width: 15px;
    height: 15px;
    margin: 0;
    accent-color: var(--brand);
  }

  .session-page-error {
    margin: 7px 0 0;
    font-size: 11px;
  }

  .session-pager {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    align-items: center;
    gap: 8px;
    margin-top: 9px;
  }

  .session-pager > span {
    min-width: 0;
    color: var(--secondary-ink);
    font-size: 10px;
    text-align: center;
    font-variant-numeric: tabular-nums;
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
    position: sticky;
    top: 0;
    z-index: 1;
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
  .session-row-result,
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
  .session-row-result,
  .session-row-usage,
  .session-row-reason {
    margin-top: 3px;
    font-size: 10px;
    line-height: 1.4;
  }

  .session-row-result {
    color: var(--secondary-ink);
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

    .session-list-tools {
      max-height: none;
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

    .session-filter-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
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

    .session-filter-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
</style>
