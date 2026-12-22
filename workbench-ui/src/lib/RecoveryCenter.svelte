<script lang="ts">
  import { Button } from '$lib/components/ui/button';
  import { RefreshCw, CircleAlert, Check } from '@lucide/svelte';
  import type { Fleet, State } from './operations';

  let {
    data,
    post,
    reload,
    onTask,
    onWorkflow,
    onFleet,
  }: {
    data: State;
    post: <T>(path: string, payload: object) => Promise<T>;
    reload: () => Promise<void>;
    onTask: (id: string) => void;
    onWorkflow: (id: string) => void;
    onFleet: (id: string) => void;
  } = $props();
  let fleet = $state<Fleet>(),
    checking = $state(false),
    error = $state('');
  const tasks = $derived(
    data.tasks.filter((t) => t.group === 'attention' || (!!t.waitingReason && !t.history)),
  );
  const flows = $derived(
    (data.workflows ?? []).filter(
      (w) =>
        ['blocked', 'waiting', 'unconfirmed'].includes(w.phase) ||
        (w.phase === 'queued' && !data.scheduler && w.spec.executor !== 'fleet'),
    ),
  );
  const remote = $derived(
    (fleet?.jobs ?? []).filter(
      (j) =>
        !j.offline &&
        (['waiting', 'retry', 'blocked', 'failed', 'rejected'].includes(j.phase) ||
          !!j.integration?.reason),
    ),
  );
  async function inspect() {
    if (checking) return;
    checking = true;
    error = '';
    fleet = undefined;
    try {
      fleet = await post<Fleet>('fleet', {});
      const tracking = (data.workflows ?? []).filter(
        (w) => w.spec.executor === 'fleet' && w.phase !== 'passed',
      );
      let failures = 0;
      for (const w of tracking) {
        try {
          await post('workflow-refresh', { id: w.id });
        } catch {
          failures++;
        }
      }
      if (tracking.length) await reload();
      if (failures) error = failures + ' 个工作流暂未取得远端回执，请检查节点连接后重新核对。';
    } catch (e) {
      error = e instanceof Error ? e.message : '多机检查未完成，请核对调度器和网络连接。';
    } finally {
      checking = false;
    }
  }
</script>

<section class="panel center" aria-label="本机任务和工作流">
  <h2>本机任务和工作流 <span>{tasks.length + flows.length}</span></h2>
  {#if data.workflowError}<p class="attention">工作流读取失败，请核对任务库后刷新。</p>{/if}
  {#each tasks as task (task.id)}
    <article>
      <div>
        <h3>{task.project} · {task.title}</h3>
        <strong class="attention">
          {task.waitingReason || task.recovery?.title || task.phase}
        </strong>
        <p>{task.recovery?.detail || task.reason || '检查运行记录、账号可用性及项目基准。'}</p>
        {#if task.recovery?.next || task.advice}<p>{task.recovery?.next || task.advice}</p>{/if}
      </div>
      <Button variant="outline" size="sm" onclick={() => onTask(task.id)}>处理任务</Button>
    </article>
  {/each}
  {#each flows as w (w.id)}
    <article>
      <div>
        <h3>{w.project} · {w.spec.steps[0].goal}</h3>
        <strong class="attention">{w.reason || '本机调度器未运行'}</strong>
        <p>
          {w.phase === 'unconfirmed'
            ? '先刷新回执，确认是否已送达，避免重复提交。'
            : w.phase === 'queued'
              ? '打开工作流手动执行下一阶段，或启动调度器。'
              : w.phase === 'waiting'
                ? '检查执行节点和账号额度。资源恢复后调度器将重试。'
                : '查看失败步骤和最近的执行记录，再决定重试或重建。'}
        </p>
      </div>
      <Button size="sm" variant="outline" onclick={() => onWorkflow(w.id)}>查看步骤</Button>
    </article>
  {/each}
  {#if !tasks.length && !flows.length && !data.workflowError}
    <p class="done"><Check size={16} />当前没有待处理的本机记录。</p>
  {/if}
</section>
<section class="panel center" aria-label="多机检查">
  <div class="controls-row">
    <h2>多机队列</h2>
    <Button size="sm" variant="outline" disabled={checking} onclick={inspect}>
      <RefreshCw size={14} />{checking ? '检查中…' : '检查多机'}
    </Button>
  </div>
  {#if error}<p role="alert" class="attention"><CircleAlert size={16} />{error}</p>{/if}
  {#if fleet}
    <p role="status">
      {fleet.service} · {fleet.nodes.filter((n) => n.online).length}/{fleet.nodes.length} 台在线 · {remote.length}
      项待处理
    </p>
    {#each remote as j (j.id)}
      <article>
        <div>
          <h3>{j.title || j.id}</h3>
          <strong class="attention">
            {j.integration?.reason || j.recovery?.title || j.reason || j.phase}
          </strong>
          <p>{j.recovery?.next || '核对项目基准、子任务和联合验证结果。'}</p>
        </div>
        <Button size="sm" variant="outline" onclick={() => onFleet(j.id)}>定位任务</Button>
      </article>
    {/each}
  {:else if !checking && !error}
    <p>按需检查已登记节点、正式任务和常驻工作流回执。不会派发任务。</p>
  {/if}
</section>

<style>
  .center {
    padding: clamp(14px, 2vw, 24px);
    margin-bottom: 16px;
  }
  h2,
  h3,
  p {
    overflow-wrap: anywhere;
  }
  h2 {
    font-size: 16px;
    font-weight: 650;
  }
  h2 span {
    color: var(--secondary-ink);
    font-size: 14px;
  }
  article {
    display: flex;
    flex-wrap: wrap;
    gap: 12px;
    justify-content: space-between;
    align-items: center;
    border-top: 1px solid var(--hairline);
    margin-top: 16px;
    padding-top: 16px;
  }
  article div {
    flex: 1 1 32rem;
    min-width: 0;
  }
  h3 {
    font-size: 15px;
    font-weight: 600;
    margin-bottom: 6px;
  }
  p {
    display: flex;
    gap: 6px;
    align-items: center;
    margin-top: 8px;
    font-size: 14px;
    line-height: 1.6;
    color: var(--secondary-ink);
  }
  p.done {
    color: var(--done, var(--brand));
  }
  p.attention {
    color: var(--attention, #a24406);
  }
</style>
