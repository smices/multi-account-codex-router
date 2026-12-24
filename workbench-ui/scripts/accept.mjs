import { chromium } from 'playwright-core';
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { join } from 'node:path';

const url = process.argv[2];
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(url) || !/^\d{6}$/.test(process.env.ROUTER_TEST_CODE ?? ''))
  throw Error('Start via scripts/verify release');
const executablePath = [
  process.env.ROUTER_TEST_CHROME,
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  '/usr/bin/chromium',
  '/usr/bin/google-chrome',
].find((v) => v && existsSync(v));
if (!executablePath) throw Error('Set ROUTER_TEST_CHROME to an installed Chromium executable');
const browser = await chromium.launch({
  executablePath,
  headless: true,
  args: ['--disable-background-networking', '--disable-component-update'],
});
const page = await browser.newPage({
  viewport: { width: 1440, height: 960 },
  locale: 'zh-CN',
  reducedMotion: 'reduce',
});
const errors = [];
page.on('pageerror', (e) => errors.push(e.name));
await page.route('**/*', (route) =>
  new URL(route.request().url()).origin === url ? route.continue() : route.abort(),
);
page.setDefaultTimeout(6500);
const shot = async (name) => {
  if (process.env.ROUTER_TEST_SHOTS)
    await page.screenshot({ path: join(process.env.ROUTER_TEST_SHOTS, name + '.png') });
};
const btn = (name, scope = page) => scope.getByRole('button', { name, exact: true });
const open = page.locator('dialog[open]');
const ready = async (label) => {
  await page.evaluate(
    () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))),
  );
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
  assert(overflow <= 1, label + ' overflows by ' + overflow);
};
async function navigate(name) {
  await btn(name, page.locator('nav')).click();
}
async function response(op, fn, match = () => true) {
  const p = page.waitForResponse(
    (r) =>
      r.url().endsWith('/api/v1/' + op) &&
      r.request().method() === 'POST' &&
      match(r.request().postDataJSON()),
  );
  await fn();
  const r = await p;
  assert(r.ok(), op + ' failed ' + r.status());
  return { payload: r.request().postDataJSON(), result: await r.json() };
}
async function verifyBatches() {
  await page.getByRole('checkbox', { name: '子会话使用中', exact: true }).check();
  await page
    .getByText('子会话仍在使用。当前只读，待子会话结束后刷新再接管。', { exact: true })
    .waitFor();
  assert.equal(await btn('在终端接管').count(), 0);
  await page.getByRole('checkbox', { name: '子会话使用中', exact: true }).uncheck();
  await response(
    'codex',
    () => page.getByRole('checkbox', { name: '已完成且可删除' }).check(),
    (p) => p.completedDeletable && !p.statuses.length,
  );
  const del = page.getByRole('button', { name: /删除所选/ });
  for (const expected of [53, 51]) {
    const boxes = page.locator('[data-session-id] input.session-checkbox');
    await boxes.nth(0).check();
    await boxes.nth(1).check();
    const removal = await response('preview', () => del.click());
    assert.equal(removal.payload.targets.length, 2);
    await response('confirm', () => btn('确认删除会话', open).click());
    await page.waitForFunction(
      (n) =>
        document
          .querySelector('.session-count')
          ?.textContent.trim()
          .startsWith(n + ' 条'),
      expected,
    );
    assert(await del.isDisabled(), 'a completed batch retained stale selections');
    assert.equal(await page.locator('.session-selection-summary').count(), 0);
  }
  assert.deepEqual(errors, []);
  console.log('Verified live child diagnosis and two consecutive synthetic batch deletions.');
}
async function verifyPreview() {
  await shot('sessions');
  assert(
    await page.locator('.session-rows').evaluate((e) => e.clientHeight >= 190),
    'too little space for session list',
  );
  const chipHeights = await page
    .locator('.session-filter-chip')
    .evaluateAll((els) => els.map((e) => e.getBoundingClientRect().height));
  assert(
    chipHeights.length >= 4 && chipHeights.every((h) => h <= 40),
    'session statuses should stay on one line',
  );
  const idle = page.getByRole('checkbox', { name: '可接管', exact: true });
  const idleResult = await response(
    'codex',
    () => idle.check(),
    (p) => p.statuses?.includes('idle'),
  );
  assert.equal(idleResult.result.total, 57);
  await idle.uncheck();
  const header = page.locator('.session-list-heading');
  const y = await header.evaluate((e) => e.getBoundingClientRect().top);
  const scrolled = await page.locator('.session-rows').evaluate((e) => {
    e.scrollTop = 540;
    return e.scrollTop;
  });
  assert(scrolled > 0, 'session list should scroll independently');
  assert.equal(
    await header.evaluate((e) => e.getBoundingClientRect().top),
    y,
    'heading scrolled with rows',
  );
  const live = page.getByRole('checkbox', { name: /只看已打开/ });
  const opened = await response(
    'codex',
    () => live.check(),
    (p) => p.liveOnly,
  );
  assert.equal(opened.result.total, 1, 'expected a single active session');
  assert.equal(opened.result.sessions[0].canDelete, false);
  await live.uncheck();
  const quick = page.getByRole('checkbox', { name: '已完成且可删除' });
  const safe = await response(
    'codex',
    () => quick.check(),
    (p) => p.completedDeletable && !p.liveOnly,
  );
  assert.equal(safe.result.total, 56);
  assert(safe.result.sessions.every((v) => v.canDelete));
  await quick.uncheck();
  const picks = page.getByLabel('会话结果', { exact: true });
  if (!(await picks.isVisible()))
    await page
      .getByText(/更多筛选|展开筛选/)
      .first()
      .click();
  const filtered = await response(
    'codex',
    () => picks.selectOption('completed'),
    (p) => p.results?.[0] === 'completed' && !p.completedDeletable,
  );
  assert.deepEqual(filtered.payload.results, ['completed']);
  assert(filtered.result.total > 50);
  const pager = page.getByLabel('会话分页状态');
  await pager.waitFor();
  const firstPick = page.locator('[data-session-id] input.session-checkbox').first();
  await firstPick.check();
  const firstId = await page.locator('[data-session-id]').first().getAttribute('data-session-id');
  const next = await response(
    'codex',
    () => btn('下一页').click(),
    (p) => p.offset > 0,
  );
  assert(next.result.offset >= 40);
  await btn('全选本页').click();
  const del = page.getByRole('button', { name: /删除所选/ });
  assert(await del.isEnabled());
  const preview = await response('preview', () => del.click());
  assert.equal(preview.payload.action, 'codex-delete');
  assert.deepEqual(
    preview.payload.targets.sort(),
    [firstId, ...next.result.sessions.filter((v) => v.canDelete).map((v) => v.id)].sort(),
  );
  await open.waitFor();
  await page.keyboard.press('Escape');
  await open.waitFor({ state: 'hidden' });
  const stopped = await response(
    'codex',
    () => picks.selectOption('stopped'),
    (p) => p.results?.[0] === 'stopped',
  );
  assert.equal(stopped.result.total, 1);
  await page.waitForFunction(() => document.querySelectorAll('[data-session-id]').length === 1);
  assert(await del.isDisabled(), 'filter changes must clear previous selections');
  await page.evaluate(() => {
    const rows = document.querySelector('.session-rows');
    window.wrongPage = false;
    window.sessionObserver = new MutationObserver(() => {
      if (rows.querySelectorAll('[data-session-id]').length > 1) window.wrongPage = true;
    });
    window.sessionObserver.observe(rows, { childList: true });
  });
  await response(
    'codex',
    () => btn('刷新', page.locator('header')).click(),
    (p) => p.results?.[0] === 'stopped',
  );
  assert(
    await page.evaluate(() => {
      window.sessionObserver.disconnect();
      return !window.wrongPage;
    }),
    'refresh displayed unfiltered sessions',
  );
  await shot('filtered');
  for (const width of [320, 390, 720, 1440]) {
    await page.setViewportSize({ width, height: width < 500 ? 740 : 900 });
    await ready('sessions ' + width);
    if (width === 320) await shot('mobile');
  }
  await navigate('工作流');
  await btn('新建巡检').click();
  await open.getByLabel('检查和修复要求').fill('检查合成项目的空输入行为');
  assert.equal(await open.getByLabel('间隔（分钟）').inputValue(), '30');
  assert.equal(await open.getByLabel('验收通过后自动推送', { exact: false }).isChecked(), false);
  await shot('monitor-setup');
  await page.setViewportSize({ width: 320, height: 740 });
  await ready('narrow monitor wizard');
  assert(await open.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), 'monitor dialog overflow');
  await shot('monitor-mobile');
  await page.setViewportSize({ width: 1440, height: 900 });
  const schedulePlan = await response('preview', () => btn('预览巡检规则', open).click());
  assert.equal(schedulePlan.payload.monitor.push, false);
  assert.equal(schedulePlan.payload.monitor.minutes, 30);
  await response('confirm', () => btn('确认执行', open).click());
  await btn('暂停巡检').waitFor();
  await response('preview', () => btn('暂停巡检').click());
  await response('confirm', () => btn('确认执行', open).click());
  await btn('恢复巡检').waitFor();
  await response('preview', () => btn('删除规则').click());
  await response('confirm', () => btn('确认执行', open).click());
  await btn('恢复巡检').waitFor({state:'hidden'});
  // A pending discovery must not eat a click or reset an offline template.
  let releaseDiscovery;
  const discoveryGate = new Promise((resolve) => { releaseDiscovery = resolve; });
  await page.route('**/api/v1/joint-discover', async (route) => {
    await discoveryGate;
    await route.fallback();
  });
  const create = btn('新建工作流');
  await create.focus();
  await page.keyboard.press('Enter');
  await open.waitFor();
  await page.keyboard.press('Tab');
  assert(await open.evaluate((e) => e.contains(document.activeElement)), 'focus escaped dialog');
  await page.keyboard.press('Escape');
  await open.waitFor({ state: 'hidden' });
  assert(
    await create.evaluate((e) => e === document.activeElement),
    'focus not restored after dismiss',
  );
  await page.keyboard.press('Enter');
  await open.getByLabel('工作流模板').selectOption('custom');
  await open.getByLabel(/离线演练/).check();
  await btn('下一步', open).click();
  await open.getByLabel('第 1 项').check();
  releaseDiscovery();
  await open.getByText(/第 2 步.*自定义依赖/).waitFor();
  await btn('添加任务', open).click();
  await open.getByLabel('第 2 项').check();
  const criteria = open.getByLabel(/结构化验收标准/).first();
  for (const value of [
    '长'.repeat(241),
    Array.from({ length: 11 }, (_, i) => String(i)).join('\n'),
    '重复\n重复',
  ]) {
    await criteria.fill(value);
    assert.equal(await criteria.getAttribute('aria-invalid'), 'true');
  }
  await criteria.fill(
    Array.from({ length: 10 }, (_, i) => String(i) + '验'.repeat(239)).join('\n'),
  );
  assert.equal(await criteria.getAttribute('aria-invalid'), 'false');
  await criteria.fill('完成快速验证\n记录审核结论');
  await shot('wizard');
  for (const width of [320, 720, 1440]) {
    await page.setViewportSize({ width, height: 740 });
    await ready('wizard ' + width);
    assert(await open.evaluate((e) => e.scrollWidth <= e.clientWidth + 1), 'dialog overflow');
    if (width === 320) await shot('wizard-mobile');
  }
  await btn('下一步', open).click();
  assert.equal(await open.getByLabel('执行位置').inputValue(), 'local');
  const plan = await response('preview', () => btn('预览操作', open).click());
  assert.deepEqual(
    plan.payload.workflow.steps.map((v) => v.needs),
    [[], [1], [2]],
  );
  assert.equal(plan.payload.workflow.offline, true);
  assert.equal(plan.payload.workflow.steps[0].criteria.length, 2);
  const existingWorkflowIds = await page
    .locator('.wf-list button')
    .evaluateAll((buttons) => buttons.map((button) => button.getAttribute('data-workflow-id')).filter(Boolean));
  await response('confirm', () => btn('确认提交工作流', open).click());
  const { verifyWorkflowConsole } = await import('./accept-workflow-console.mjs');
  await verifyWorkflowConsole({ page, btn, shot, ready, url, assert, existingWorkflowIds });
  await btn('执行下一阶段').waitFor();
  await btn('执行下一阶段').click();
  await btn('确认执行下一阶段', open).click();
  await page.getByText('等待审核', { exact: true }).first().waitFor();
  await shot('queue');
  await response('preview', () => btn('请求暂停').click());
  await response('confirm', () => btn('确认暂停工作流', open).click());
  await btn('恢复工作流').waitFor();
  await shot('paused');
  await response('preview', () => btn('恢复工作流').click());
  await response('confirm', () => btn('确认恢复工作流', open).click());
  await btn('请求暂停').waitFor();
  await navigate('恢复中心');
  await btn('查看步骤').waitFor();
  await shot('recovery');
  await btn('查看步骤').click();
  await page.getByText('等待审核', { exact: true }).first().waitFor();
  await page.locator('html').evaluate((e) => (e.dir = 'rtl'));
  await page.setViewportSize({ width: 320, height: 740 });
  await ready('workflow rtl');
  await shot('queue-rtl');
  assert.deepEqual(errors, []);
  console.log(
    'Verified pairing, status filter, paging, delete preview scope, dependency wizard, local execution and responsive layout.',
  );
}
try {
  await page.goto(url);
  await page.locator('#pair').fill(process.env.ROUTER_TEST_CODE);
  await btn('连接工作台').click();
  if (process.argv[3] === 'fleet') {
    const { verifyFleet } = await import('./accept-fleet.mjs');
    await verifyFleet({ page, btn, open, shot, ready, url, assert });
  } else if (process.argv[3] === 'lifecycle') {
    await navigate('工作流');
    await response('preview', () => btn('取消工作流').click());
    await response('confirm', () => btn('确认取消工作流', open).click());
    const remove = page.getByRole('button', { name: /^删除工作流/ });
    await remove.waitFor();
    await response('preview', () => remove.click());
    await response('confirm', () => btn('确认删除工作流', open).click());
    await page.waitForFunction(() => !document.querySelector('.wf-list'));
    assert.deepEqual(errors, []);
    console.log('Verified cancel and scoped deletion of synthetic workflow.');
  } else if (process.argv[3] === 'live-console') {
    await navigate('工作流');
    await btn('实时控制台').click();
    const view = page.locator('.workflow-console');
    await view.getByText('已连接', { exact: true }).waitFor();
    await view.getByText('开始开发', { exact: true }).first().waitFor();
    await response('preview', () => btn('执行下一阶段').click());
    await response('confirm', () => btn('确认执行下一阶段', open).click());
    await view.getByText('联合验收通过', { exact: true }).waitFor({ timeout: 15000 });
    await view.getByText('输出已结束', { exact: true }).waitFor();
    await btn('执行回放').waitFor();
    await view.locator('.summary').getByText('已通过', { exact: true }).waitFor();
    await shot('workflow-live-complete');
    const count = await view.locator('.entries li').count();
    assert(count > 10);
    await btn('关闭执行控制台', view).click();
    await btn('执行回放').click();
    await view.getByText('联合验收通过', { exact: true }).waitFor();
    assert.equal(await view.locator('.entries li').count(), count);
    assert.deepEqual(errors, []);
    console.log('Verified real WebSocket output, independent review and replay.');
  } else if (process.argv[3] === 'joint-advance') {
    await navigate('工作流');
    const final = page.getByRole('region', { name: '本机独立终审' });
    await btn('立即终审', final).waitFor();
    await ready('joint manual final');
    const buttonBox = await btn('立即终审', final).boundingBox();
    assert(buttonBox && buttonBox.y + buttonBox.height <= page.viewportSize().height);
    assert.equal(await page.getByText(/核对下方失败阶段/).count(), 0);
    assert.equal(await btn('刷新常驻节点回执').count(), 0);
    await shot('joint-advance');
    const preview = await response('preview', () => btn('立即终审', final).click());
    assert.equal(preview.payload.action, 'workflow-advance');
    assert.match(preview.result.summary, /本机调度器.*一次/);
    assert.match(preview.result.summary, /内存压力严重/);
    await response('confirm', () => btn('确认立即终审', open).click());
    await final.getByText(/已申请立即终审/).waitFor();
    assert.equal(await btn('立即终审', final).count(), 0);
    assert.deepEqual(errors, []);
  } else if (process.argv[3] === 'joint') {
    if (!process.env.ROUTER_JOINT_FIXTURE)
      throw Error('Set ROUTER_JOINT_FIXTURE to the aggregate project fixture path');
    await navigate('工作流');
    const { verifyJoint } = await import('./accept-joint.mjs');
    await verifyJoint({ page, btn, open, response, assert });
    assert.deepEqual(errors, []);
  } else if (process.argv[3] === 'viewer') {
    await page.getByRole('heading', { name: '工作流看板' }).waitFor();
    await page.getByText('等待审核', { exact: true }).first().waitFor();
    for (const title of [
      '请求暂停',
      '新建工作流',
      '取消工作流',
      '执行下一阶段',
      'Web 控制台',
      '恢复工作流',
      '删除工作流',
    ]) {
      assert.equal(await btn(title).count(), 0);
    }
    await shot('viewer');
    await page.setViewportSize({ width: 320, height: 740 });
    await ready('viewer narrow');
    await shot('viewer-mobile');
    await btn('断开连接').click();
    await page.locator('#pair').waitFor();
    assert.deepEqual(errors, []);
    console.log('Verified read-only workflow viewer and logout.');
  } else {
    await navigate('本地 Codex');
    await page.locator('[data-session-id]').first().waitFor();
    if (process.argv[3] === 'delete') await verifyBatches();
    else await verifyPreview();
  }
} catch (e) {
  if (process.argv[3] !== 'joint') await shot('failure');
  const message = String(e.message)
    .replaceAll(process.env.ROUTER_TEST_CODE, '[test]')
    .replaceAll(process.env.HOME, '[test]')
    .slice(0, 360);
  console.error(message);
  process.exitCode = 1;
} finally {
  await browser.close();
}
