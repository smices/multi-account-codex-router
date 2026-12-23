export async function verifyWorkflowConsole({ page, btn, shot, ready, url, assert, existingWorkflowIds }) {
  let phase = 'running';
  let targetId = '';
  let stateSnapshots = 0;
  let listedWorkflows = 0;
  let watches = 0;
  const watchParams = [];
  const waiters = [];
  const at = Math.floor(Date.now() / 1000);
  const entries = Array.from({ length: 205 }, (_, index) => {
    const seq = index + 1;
    const step = seq % 10 === 0 ? 0 : (seq % 2) + 1;
    const event = {
      seq,
      at: at - (205 - seq),
      step,
      stage: step === 0 ? 'integrate' : step === 1 ? 'develop' : 'review',
      attempt: step === 0 ? 'offline-final' : `offline-${step}-a1`,
      kind: step === 0 ? 'check' : 'output',
      text: `合成历史输出 ${seq}`,
      node: step === 2 ? '合成节点 B' : '合成节点 A',
      truncated: seq === 100,
    };
    if (seq === 203)
      Object.assign(event, {
        step: 1,
        stage: 'develop',
        kind: 'output',
        text: '合成步骤一输出：检查通过。',
        tokens: 128,
        input: 80,
        output: 48,
        model: 'synthetic-model',
        effort: 'medium',
      });
    if (seq === 204)
      Object.assign(event, {
        step: 2,
        stage: 'review',
        kind: 'output',
        text: '合成步骤二输出：审核通过。',
        tokens: 96,
        model: 'synthetic-model',
        effort: 'low',
      });
    if (seq === 205)
      Object.assign(event, {
        step: 0,
        stage: 'integrate',
        kind: 'check',
        text: '合成联合验收：通过。',
      });
    return event;
  });
  const api = `${url}/api/v1/state`;
  const stateHandler = async (route) => {
    const response = await route.fetch();
    const state = await response.json();
    stateSnapshots++;
    listedWorkflows = state.workflows?.length ?? 0;
    const candidate = (state.workflows ?? [])
      .filter((workflow) => !existingWorkflowIds.includes(workflow.id))
      .sort((a, b) => b.created - a.created)[0];
    if (!candidate) {
      await route.fulfill({ response, json: state });
      return;
    }
    targetId = candidate.id;
    const updated = Math.floor(Date.now() / 1000);
    state.workflows = state.workflows.map((workflow) => {
      if (workflow.id !== targetId) return workflow;
      const steps = (workflow.spec.steps ?? []).slice(0, 2).map((step, index) => ({
        ...step,
        goal: `合成并行任务 ${index + 1}`,
        needs: [],
      }));
      const jobs = steps.map((_, index) => ({
        ...(workflow.jobs[index] ?? {}),
        phase: phase === 'passed' ? 'passed' : 'running',
        progress: { ...(workflow.jobs[index]?.progress ?? {}), stage: index ? 'review' : 'develop', elapsed: 19 },
      }));
      return {
        ...workflow,
        phase,
        updated,
        spec: { ...workflow.spec, mode: 'parallel', steps },
        jobs,
      };
    });
    await route.fulfill({ response, json: state });
  };

  const notify = (count) => {
    for (let i = waiters.length - 1; i >= 0; i--) {
      if (watches >= waiters[i].count) {
        waiters[i].resolve();
        waiters.splice(i, 1);
      }
    }
  };
  const waitForWatch = (count) =>
    watches >= count ? Promise.resolve() : new Promise((resolve) => waiters.push({ count, resolve }));
  const wsUrl = url.replace(/^http:/, 'ws:') + '/api/v1/terminal';

  try {
    await page.route(api, stateHandler);
    await page.routeWebSocket(wsUrl, (ws) => {
      ws.onMessage((raw) => {
        const request = JSON.parse(String(raw));
        assert.equal(request.method, 'workflow.watch');
        assert.equal(request.params.target, targetId);
        assert(request.params.token, 'watch request should use the paired workbench token');
        watchParams.push(request.params);
        watches++;
        notify(watches);
        ws.send(JSON.stringify({ jsonrpc: '2.0', id: request.id, result: { ok: true } }));
        const received = entries.filter((entry) => entry.seq > request.params.after);
        ws.send(
          JSON.stringify({
            jsonrpc: '2.0',
            method: 'workflow.output',
            params: {
              after: received.at(-1)?.seq ?? request.params.after,
              entries: received,
              truncated: true,
              done: phase === 'passed',
            },
          }),
        );
        if (watches === 1) void ws.close({ code: 1011, reason: 'synthetic reconnect check' });
      });
    });

    const deadline = Date.now() + 15_000;
    while (!targetId && Date.now() < deadline) {
      const loaded = page.waitForResponse(
        (response) =>
          response.url().endsWith('/api/v1/state') && response.request().method() === 'GET',
      );
      await btn('刷新', page.locator('header')).click();
      await loaded;
      if (!targetId) await page.waitForTimeout(500);
    }
    assert(
      targetId,
      `console acceptance needs the newly submitted workflow; ${stateSnapshots} snapshots listed ${listedWorkflows} workflows`,
    );
    const fixtureRow = page.locator('.wf-list button').filter({ hasText: '合成并行任务 1' });
    await fixtureRow.click();
    await page.getByRole('button', { name: '实时控制台', exact: true }).waitFor();
    await page.setViewportSize({ width: 1440, height: 960 });
    const firstWatch = waitForWatch(1);
    await btn('实时控制台').click();
    await firstWatch;
    const console = page.getByRole('region', { name: '实时控制台' });
    await console.getByText('合成步骤一输出：检查通过。', { exact: true }).waitFor();
    await console.getByText('合成步骤二输出：审核通过。', { exact: true }).waitFor();
    await console.getByText('合成联合验收：通过。', { exact: true }).waitFor();
    await console.getByText('synthetic-model').first().waitFor();
    assert.equal(watchParams[0].after, 0, 'initial watch must start at sequence zero');
    assert.equal(await console.locator('.entries li').count(), 100, 'DOM should render only one bounded output page');
    const reconnectWatch = waitForWatch(2);
    await reconnectWatch;
    assert.equal(watchParams[1].after, 205, 'automatic reconnect should resume from the last received sequence');
    assert.equal(await console.locator('.entries li').count(), 100, 'reconnect must not duplicate rendered output');
    const desktop = await console.locator('.step-panel').nth(0).evaluate((panel) => {
      const bounds = panel.getBoundingClientRect();
      return { left: bounds.left, top: bounds.top, width: bounds.width };
    });
    const desktopSecond = await console.locator('.step-panel').nth(1).evaluate((panel) => {
      const bounds = panel.getBoundingClientRect();
      return { left: bounds.left, top: bounds.top };
    });
    assert(desktop.width > 300 && desktopSecond.left > desktop.left, 'parallel step panels should be side by side on desktop');
    await shot('workflow-console-running');

    await console.getByLabel('按类型筛选').selectOption('check');
    assert.equal(await console.locator('.entries li').count(), 21, 'kind filter should isolate joint verification');
    await console.getByLabel('按类型筛选').selectOption('all');
    await console.getByLabel('搜索执行输出').fill('合成步骤二输出');
    assert.equal(await console.locator('.entries li').count(), 1, 'search should filter output text');
    await console.getByLabel('搜索执行输出').fill('');
    await btn('查看较早输出', console).click();
    await console.getByText('合成历史输出 105', { exact: true }).waitFor();
    await console.getByText('本条输出已截断', { exact: true }).waitFor();
    await btn('查看较新输出', console).click();

    await page.setViewportSize({ width: 320, height: 740 });
    await ready('workflow console narrow');
    const narrowFirst = await console.locator('.step-panel').nth(0).evaluate((panel) => panel.getBoundingClientRect().top);
    const narrowSecond = await console.locator('.step-panel').nth(1).evaluate((panel) => panel.getBoundingClientRect().top);
    assert(narrowSecond > narrowFirst, 'step panels should stack on a narrow viewport');
    await shot('workflow-console-mobile');
    await btn('关闭执行控制台', console).click();
    await console.waitFor({ state: 'detached' });

    const secondWatch = waitForWatch(3);
    await btn('实时控制台').click();
    await secondWatch;
    const reopened = page.getByRole('region', { name: '实时控制台' });
    await reopened.getByText('合成步骤一输出：检查通过。', { exact: true }).waitFor();
    assert.equal(await reopened.getByText('合成步骤一输出：检查通过。', { exact: true }).count(), 1);
    assert.equal(watchParams[2].after, 0, 're-opening should request retained output without duplicates');
    await btn('关闭执行控制台', reopened).click();
    await reopened.waitFor({ state: 'detached' });

    await page.setViewportSize({ width: 1440, height: 960 });
    phase = 'passed';
    const finishedLoad = page.waitForResponse(
      (response) =>
        response.url().endsWith('/api/v1/state') && response.request().method() === 'GET',
    );
    await btn('刷新', page.locator('header')).click();
    await finishedLoad;
    await btn('执行回放').waitFor();
    const thirdWatch = waitForWatch(4);
    await btn('执行回放').click();
    await thirdWatch;
    const replay = page.getByRole('region', { name: '执行回放' });
    await replay.getByText('合成步骤一输出：检查通过。', { exact: true }).waitFor();
    await replay.getByText('输出已结束').waitFor();
    assert.equal(await replay.getByText('合成步骤二输出：审核通过。', { exact: true }).count(), 1);
    assert.equal(watchParams[3].after, 0);
    await shot('workflow-console-replay');
    await btn('关闭执行控制台', replay).click();
    await replay.waitFor({ state: 'detached' });
    const fourthWatch = waitForWatch(5);
    await btn('执行回放').click();
    await fourthWatch;
    const reopenedReplay = page.getByRole('region', { name: '执行回放' });
    await reopenedReplay.getByText('输出已结束').waitFor();
    assert.equal(await reopenedReplay.getByText('合成步骤一输出：检查通过。', { exact: true }).count(), 1);
    assert.equal(watchParams[4].after, 0, 'finished replay should also reopen from its retained log');
    await btn('关闭执行控制台', reopenedReplay).click();
    await reopenedReplay.waitFor({ state: 'detached' });
    assert.deepEqual(watchParams.map((params) => params.after), [0, 205, 0, 0, 0]);
    await page.unroute(api, stateHandler);

    const restored = page.waitForResponse(
      (response) =>
        response.url().endsWith('/api/v1/state') && response.request().method() === 'GET',
    );
    await btn('刷新', page.locator('header')).click();
    await restored;
    await btn('执行下一阶段').waitFor();
    globalThis.console.log('Verified live workflow output, replay reopen, filters and narrow parallel panels.');
  } finally {
    await page.unroute(api, stateHandler).catch(() => {});
  }
}
