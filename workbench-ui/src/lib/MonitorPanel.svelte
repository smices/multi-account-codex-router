<script lang="ts">
  import { AlarmClock, Plus, X } from '@lucide/svelte';
  import { Button } from '$lib/components/ui/button';
  import type { State, Project, MonitorRule } from './operations';

  let { data, post, reload, focus }: {
    data: State;
    post: <T>(path: string, payload: object) => Promise<T>;
    reload: () => Promise<void>;
    focus: (id: string) => void;
  } = $props();

  let dialog: HTMLDialogElement;
  let project = $state('');
  let extra = $state<Project>();
  let directory = $state('');
  let branch = $state('main');
  let minutes = $state(30);
  let executor = $state('local');
  let issues = $state(false);
  let initial = $state(false);
  let push = $state(false);
  let goal = $state('');
  let busy = $state(false);
  let error = $state('');
  let adding = $state(false);
  let plan = $state<{id: string; summary: string}>();
  const rules = $derived(data.monitors ?? []);
  const projects = $derived(extra && !data.projects.some((p) => p.id === extra?.id)
    ? [...data.projects, extra] : data.projects);
  const when = (t: number) => new Date(t * 1000).toLocaleString('zh-CN', { hour12: false });
  const explain = (e: unknown) => e instanceof Error ? e.message : '操作未完成，请刷新后重试。';

  function open(create: boolean) {
    if (busy) return;
    adding = create;
    plan = undefined;
    error = '';
    if (create) {
      project = data.project || data.projects[0]?.id || '';
      branch = 'main'; minutes = 30; goal = ''; directory = '';
      issues = initial = push = false;
      executor = 'local';
    }
    dialog.showModal();
    dialog.scrollTop = 0;
  }

  async function pick(manual: boolean) {
    busy = true;
    error = '';
    try {
      const selected = await post<Project>(manual ? 'project' : 'pick', manual ? { path: directory.trim() } : {});
      extra = selected;
      project = selected.id;
      directory = '';
    } catch (e) { error = explain(e); }
    finally { busy = false; }
  }

  async function preview(action: string, rule?: MonitorRule) {
    if (rule) open(false);
    busy = true;
    error = '';
    try {
      plan = await post('preview', {
        action: 'monitor-' + action,
        project: rule?.projectId ?? project,
        target: rule?.id,
        monitor: rule ? undefined : { branch, minutes, goal, issues, initial, executor, push },
      });
    } catch (e) { error = explain(e); }
    finally { busy = false; }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (busy || data.readOnly) return;
    if (!plan) {
      if (adding) await preview('add');
      return;
    }
    busy = true;
    try {
      await post('confirm', { id: plan.id });
      dialog.close();
      await reload();
    } catch (e) { error = explain(e); plan = undefined; }
    finally { busy = false; }
  }
</script>

<section class="panel monitors" aria-label="定时巡检">
  <div class="controls-row">
    <h2><AlarmClock size={17} />定时巡检 <small>{rules.length}</small></h2>
    <Button variant="outline" size="sm" disabled={busy} onclick={() => open(true)}><Plus size={15} />新建巡检</Button>
  </div>
  {#if data.monitorError}<p class="error" role="alert">巡检规则读取失败，请核对任务库解锁状态。</p>
  {:else if !rules.length}<small>按间隔监控分支与新增 Issue。没有变化时跳过，不调用模型。</small>{/if}
  {#each rules as r (r.id)}
    <article>
      <b>{r.project} · {r.spec.branch}</b>
      <small>{r.paused ? '已暂停' : '每 ' + r.spec.minutes + ' 分钟'} · {r.spec.executor === 'fleet' ? '双机' : '本机'} · {r.spec.issues ? '提交与新 Issue' : '新提交'} · {r.spec.push ? '验收后自动推送' : '仅生成候选'}</small>
      <p>{r.spec.goal}</p>
      <p role="status">{r.status}</p>
      <small>上次检查 {when(r.checked)}{#if !r.paused} · 下次检查 {when(r.next)}{/if}</small>
      <div class="controls-row">
        {#if r.lastRun}<Button size="sm" variant="outline" onclick={() => focus(r.lastRun)}>查看工作流</Button>{/if}
        {#if !r.paused}<Button size="sm" variant="outline" disabled={busy} onclick={() => preview('check',r)}>立即检查</Button>{/if}
        <Button size="sm" variant="outline" disabled={busy} onclick={() => preview(r.paused ? 'resume' : 'pause', r)}>{r.paused ? '恢复巡检' : '暂停巡检'}</Button>
        <Button size="sm" variant="destructive" disabled={busy} onclick={() => preview('delete', r)}>删除规则</Button>
      </div>
    </article>
  {/each}
</section>

<dialog bind:this={dialog} aria-labelledby="monitor-title">
  <form onsubmit={submit}>
    <div class="controls-row">
      <h2 id="monitor-title">{plan ? '确认巡检操作' : adding ? '新建定时巡检' : '管理定时巡检'}</h2>
      <Button type="button" variant="ghost" aria-label="关闭巡检设置" onclick={() => dialog.close()}><X size={17}/></Button>
    </div>
    {#if error}<p role="alert" class="error">{error}</p>{/if}
    {#if plan}<p class="summary">{plan.summary}</p>
    {:else if adding}
      <label>项目<select required bind:value={project}>
        <option value="" disabled>选择 Git 项目</option>
        {#each projects as p (p.id)}<option value={p.id}>{p.name} · {p.id.slice(0,6)}</option>{/each}
      </select></label>
      <div class="controls-row picker">
        <input aria-label="巡检项目路径" placeholder="本机项目路径" bind:value={directory}/>
        <Button type="button" size="sm" variant="outline" disabled={busy || !directory.trim()} onclick={() => pick(true)}>使用路径</Button>
        {#if data.canPick}<Button type="button" size="sm" variant="outline" disabled={busy} onclick={() => pick(false)}>选择目录</Button>{/if}
      </div>
      <div class="fields">
        <label>origin 分支<input required maxlength="200" bind:value={branch}/></label>
        <label>间隔（分钟）<input type="number" required min="1" max="10080" bind:value={minutes}/></label>
        <label>执行位置<select bind:value={executor}><option value="local">本机</option>
          <option value="fleet" disabled={(data.workflowNodes?.length ?? 0) !== 2}>常驻双机</option></select></label>
      </div>
      <label>检查和修复要求<textarea required rows="3" maxlength="300" bind:value={goal} placeholder="例如检查导出功能的回归，确认缺陷后修复并补测试。"></textarea></label>
      <label class="choice"><input type="checkbox" bind:checked={issues}/>同时检查 GitHub 新增 Issue（需本机 gh 登录）</label>
      <label class="choice"><input type="checkbox" bind:checked={initial}/>创建后立即检查当前版本</label>
      <label class="choice"><input type="checkbox" bind:checked={push}/>验收通过后自动推送到 origin/{branch}</label>
      <small>默认从当前版本和最新 Issue 开始监控。检查与回推需要本机在线、调度器运行且任务库已解锁。远端前进时停止回推。</small>
      {#if !data.scheduler}<p class="notice">本机调度器尚未运行，规则暂时不会自动执行。</p>{/if}
    {:else if busy}<p role="status">正在核对规则…</p>{/if}
    <div class="controls-row actions">
      <Button type="button" variant="outline" onclick={() => dialog.close()}>取消</Button>
      {#if adding || plan}<Button type="submit" disabled={busy}>{plan ? '确认执行' : '预览巡检规则'}</Button>{/if}
    </div>
  </form>
</dialog>

<style>
  .monitors { padding: 14px 18px; margin-bottom: 16px; min-width:0; }
  h2 { display:flex; align-items:center; gap:8px; margin:0; font-size:15px; }
  article {margin-top:12px; padding-top:12px; border-top:1px solid var(--border); overflow-wrap:anywhere;}
  article b {margin-right:12px;}
  article .controls-row {margin-top:8px;}
  small {color:var(--muted-foreground);}
  dialog {margin:auto;box-shadow:0 18px 60px rgb(15 23 42 / 18%);width:min(600px,94vw); max-height:90dvh; border-radius:14px; padding:0; border:1px solid var(--border); background:var(--background); color:var(--foreground);}
  dialog::backdrop {background:rgb(15 23 42 / 38%);}
  form {display:grid;gap:14px;padding:20px;}
  label {display:grid; gap:6px;min-width:0;font-weight:500;}
  input:not([type="checkbox"]),textarea,select {min-width:0;width:100%; padding:9px;border-radius:8px;border:1px solid var(--border);background:var(--background);}
  .picker input {flex:1 1 160px;}
  .fields {display:grid;gap:10px;grid-template-columns:1.3fr 1fr 1fr;}
  .choice {display:flex;align-items:center;gap:8px;overflow-wrap:anywhere;}
  .summary {white-space:pre-wrap;overflow-wrap:anywhere;line-height:1.7;}
  .actions {justify-content:flex-end;position:sticky;bottom:0;background:var(--background);padding:10px 0;border-top:1px solid var(--border);}
  @media(max-width:540px){.fields {grid-template-columns:1fr;} form{padding:14px;}}
</style>
