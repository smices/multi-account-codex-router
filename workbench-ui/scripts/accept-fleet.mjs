export async function verifyFleet({ page, btn, open, shot, ready, url, assert }) {
  let baseWorkflow;
  let phase = 'running';
  let compatible = true;
  let pending;
  let refreshCalls = 0;
  let inFlight = 0;
  let maxInFlight = 0;
  const errors = [];
  const onPageError = (error) => errors.push(error.name);
  page.on('pageerror', onPageError);

  const check = {
    criterion: '审核证据应绑定当前候选提交',
    sha: 'a'.repeat(40),
    status: 'passed',
    evidence: '审核记录确认候选提交和验证结果一致。',
  };
  const findings = [{ severity: 'info', detail: '当前审核结果已通过。' }];
  const fixtureWorkflow = (source) => {
    const now = Math.floor(Date.now() / 1000);
    const job = {
      ...(source.jobs?.[0] ?? {}),
      phase: 'passed',
      sha: check.sha,
      parent: source.base,
      checks: [check],
      findings,
      feedback: [],
      revise: false,
      progress: { stage: 'review', round: 2, elapsed: 7, updated: now },
      attempts: [
        {
          id: 'fleet-fixture-old',
          stage: 'review',
          at: now - 90,
          end: now - 82,
          status: 'failed',
          sha: 'b'.repeat(40),
          reason: '旧候选未满足验收标准。',
          review: [{ severity: 'major', detail: '历史审查：缺少提交绑定证据。' }],
          checks: [
            {
              criterion: check.criterion,
              sha: 'b'.repeat(40),
              status: 'failed',
              evidence: '旧候选缺少审核记录。',
            },
          ],
        },
        {
          id: 'fleet-fixture-latest',
          stage: 'review',
          at: now - 12,
          end: now - 5,
          status: 'passed',
          sha: check.sha,
          review: findings,
          checks: [check],
        },
      ],
    };
    return {
      ...source,
      phase,
      pending,
      compatible,
      storageBytes: 8192,
      spec: {
        ...source.spec,
        executor: 'fleet',
        steps: [
          {
            ...(source.spec?.steps?.[0] ?? { goal: '验证远端回执' }),
            criteria: [check.criterion],
          },
        ],
      },
      jobs: [job],
    };
  };
  const apiRoute = (path) => `${url}/api/v1/${path}`;
  const stateHandler = async (route) => {
    const response = await route.fetch();
    const state = await response.json();
    if (!baseWorkflow) {
      assert(state.workflows?.length, 'fleet fixture needs one existing workflow');
      baseWorkflow = structuredClone(state.workflows[0]);
    }
    state.workflows = state.workflows.map((workflow) =>
      workflow.id === baseWorkflow.id ? fixtureWorkflow(baseWorkflow) : workflow,
    );
    await route.fulfill({ response, json: state });
  };

  try {
    await page.route(apiRoute('state'), stateHandler);
    await page.route(apiRoute('workflow-refresh'), async (route) => {
      refreshCalls++;
      inFlight++;
      maxInFlight = Math.max(maxInFlight, inFlight);
      try {
        await page.waitForTimeout(1500);
        if (refreshCalls === 1) {
          await route.fulfill({
            status: 503,
            contentType: 'application/json',
            body: JSON.stringify({ error: '合成的临时回执错误' }),
          });
        } else {
          await route.fulfill({ status: 200, json: { ok: true } });
        }
      } finally {
        inFlight--;
      }
    });
    await page.route(apiRoute('preview'), async (route) => {
      const payload = route.request().postDataJSON();
      assert.equal(payload.action, 'workflow-upgrade');
      assert.equal(payload.target, baseWorkflow.id);
      await route.fulfill({
        status: 200,
        json: {
          id: 'fleet-fixture-preview',
          summary: '合成预览：绑定当前版本，保留已通过步骤；暂停状态需手动恢复。',
        },
      });
    });
    await page.route(apiRoute('confirm'), async (route) => {
      await route.fulfill({ status: 200, json: { ok: true } });
    });

    const stateLoad = page.waitForResponse(
      (response) =>
        response.url().endsWith('/api/v1/state') && response.request().method() === 'GET',
    );
    await btn('刷新', page.locator('header')).click();
    await stateLoad;
    await btn('工作流', page.locator('nav')).click();
    await page.getByRole('heading', { name: '工作流', exact: true }).waitFor();
    await ready('fleet workflow');
    await shot('fleet-refresh-start');

    const firstRefresh = page.waitForRequest((request) =>
      request.url().endsWith('/api/v1/workflow-refresh'),
    );
    await firstRefresh;
    const refreshButton = btn('核对中…');
    await refreshButton.waitFor();
    assert(await refreshButton.isDisabled(), 'refresh button must disable during a request');
    await page.getByText(/下次自动重试/).waitFor();
    assert.equal(maxInFlight, 1, 'refresh calls overlapped before first failure');
    await page.getByText(/最近一次回执核对/).waitFor({ timeout: 19_000 });
    assert.equal(refreshCalls, 2, 'automatic refresh did not recover after the transient error');
    assert.equal(maxInFlight, 1, 'automatic retry started a duplicate request');
    assert.equal(inFlight, 0);
    await shot('fleet-refresh-recovered');

    const reloadSnapshot = async () => {
      const loaded = page.waitForResponse(
        (response) =>
          response.url().endsWith('/api/v1/state') && response.request().method() === 'GET',
      );
      await btn('刷新', page.locator('header')).click();
      await loaded;
    };

    pending = 'pause';
    await reloadSnapshot();
    await page.getByText('暂停请求已排队，将在当前安全阶段结束后生效。').waitFor();
    assert.equal(await btn('请求暂停').count(), 0);
    assert.equal(await btn('取消工作流').count(), 0);
    pending = 'cancel';
    await reloadSnapshot();
    await page.getByText('取消请求已排队，将在当前安全阶段结束后生效。').waitFor();
    assert.equal(await btn('请求暂停').count(), 0);
    assert.equal(await btn('取消工作流').count(), 0);

    phase = 'paused';
    pending = undefined;
    compatible = true;
    await reloadSnapshot();
    await btn('恢复工作流').waitFor();
    assert.equal(await btn('升级到当前版本').count(), 0);
    compatible = false;
    await reloadSnapshot();
    await btn('升级到当前版本').waitFor();
    assert.equal(await btn('恢复工作流').count(), 0);
    await btn('升级到当前版本').click();
    await open.waitFor();
    await open.getByText(/合成预览：绑定当前版本/).waitFor();
    await btn('确认升级工作流版本', open).waitFor();
    await page.keyboard.press('Escape');
    await open.waitFor({ state: 'hidden' });

    await page.getByText('验收标准与核验结果', { exact: true }).click();
    await page.getByText(check.criterion, { exact: true }).waitFor();
    await page.getByText('审核记录确认候选提交和验证结果一致。', { exact: true }).waitFor();
    await page.getByText('通过', { exact: true }).first().waitFor();
    await page.getByText(/执行记录 · 2 次/).click();
    await page.getByText(/历史审查：缺少提交绑定证据。/).waitFor();
    assert.equal(
      await page.getByText(/当前审核结果已通过。/).count(),
      1,
      'latest review finding was duplicated in attempt history',
    );
    await shot('fleet-evidence');
    await page.setViewportSize({ width: 320, height: 740 });
    await ready('fleet workflow narrow');
    await shot('fleet-mobile');
    assert.deepEqual(errors, []);

    // Leave the mounted workflow paused so its automatic refresher stays idle after cleanup.
    phase = 'paused';
    await reloadSnapshot();
    await page.unroute(apiRoute('workflow-refresh'));
    await page.unroute(apiRoute('preview'));
    await page.unroute(apiRoute('confirm'));
    await page.unroute(apiRoute('state'), stateHandler);
    console.log(
      'Verified synthetic fleet refresh recovery, lifecycle gates, upgrade preview and workflow evidence.',
    );
  } finally {
    page.off('pageerror', onPageError);
    await page.unroute(apiRoute('workflow-refresh')).catch(() => {});
    await page.unroute(apiRoute('preview')).catch(() => {});
    await page.unroute(apiRoute('confirm')).catch(() => {});
    await page.unroute(apiRoute('state'), stateHandler).catch(() => {});
  }
}
