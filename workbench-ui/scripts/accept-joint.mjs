import { mkdir } from 'node:fs/promises';
import { dirname } from 'node:path';

export async function verifyJoint({ page, btn, open, response, assert: check }) {
  const fixture = process.env.ROUTER_JOINT_FIXTURE;
  if (!fixture) throw Error('Set ROUTER_JOINT_FIXTURE to the aggregate project fixture path');

  const discoveries = new Map();
  const waiters = new Map();
  page.on('response', async (res) => {
    if (!res.url().endsWith('/api/v1/joint-discover')) return;
    const project = res.request().postDataJSON()?.project;
    if (typeof project !== 'string') return;
    try {
      const result = await res.json();
      discoveries.set(project, result);
      waiters.get(project)?.(result);
      waiters.delete(project);
    } catch {
      // The visible UI error is the useful failure if discovery is rejected.
    }
  });
  const discoveryFor = (id) =>
    discoveries.has(id)
      ? Promise.resolve(discoveries.get(id))
      : new Promise((resolve) => waiters.set(id, resolve));

  await btn('新建工作流').waitFor();
  await btn('新建工作流').click();
  await open.waitFor();
  await open.getByLabel('输入项目路径').fill(fixture);
  const picked = await response('project', () => btn('使用路径', open).click(), (payload) => payload.path === fixture);
  check.equal(picked.result.aggregate, true, 'fixture should be identified as an aggregate project');

  const discovery = await discoveryFor(picked.result.id);
  check.equal(discovery.aggregate, true);
  check.deepEqual(
    discovery.repos.map((repo) => repo.name).sort(),
    ['api', 'client', 'vendor/types'],
    'discovery should include the aggregate and linked repositories',
  );
  check.equal(await open.getByLabel('工作流模板').inputValue(), 'joint');
  await btn('下一步', open).click();
  for (const repo of discovery.repos) {
    const row = open.locator('.joint-repo').filter({ hasText: repo.name });
    await row.first().waitFor();
    const text = await row.first().innerText();
    check(typeof repo.base === 'string' && repo.base.length > 0, `${repo.name} should report a base SHA`);
    check(text.includes(repo.base), `${repo.name} base SHA should be visible`);
    const verification = repo.verify || (repo.readOnly ? '无独立验证，由使用方项目检查' : '未配置');
    check(text.includes(verification), `${repo.name} verification status should be visible`);
    check(text.includes(repo.readOnly ? '只读' : '可写'), `${repo.name} access role should be visible`);
  }
  check.equal(await open.getByLabel('全部自动识别仓库').isChecked(), true);

  const goal = '完成聚合项目功能并验证所有关联仓库';
  const criterion = '验证后端、客户端与共享类型';
  await open.locator('textarea').first().fill(goal);
  await open.locator('textarea').nth(1).fill(criterion);
  await btn('下一步', open).click();
  check.equal(await open.getByLabel('开发节点').inputValue(), 'a');
  check.equal(await open.getByLabel('审查节点').inputValue(), 'b');

  let confirmations = 0;
  const onRequest = (req) => {
    if (req.url().endsWith('/api/v1/confirm') && req.method() === 'POST') confirmations++;
  };
  page.on('request', onRequest);
  const preview = await response('preview', () => btn('预览操作', open).click());
  check.equal(preview.payload.project, picked.result.id);
  check.deepEqual(preview.payload.workflow, {
    joint: true,
    executor: 'fleet',
    mode: 'parallel',
    limit: 1,
    steps: [{ goal, criteria: [criterion] }],
    developer: 'a',
    reviewer: 'b',
  });
  check(typeof preview.result.summary === 'string' && preview.result.summary.length > 0);
  check.equal(await open.locator('.plan').innerText(), preview.result.summary);
  await page.waitForTimeout(100);
  check.equal(confirmations, 0, 'preview must not dispatch work before explicit confirmation');
  await btn('上一步', open).click();
  await response('joint-accounts', () => open.getByLabel('终审策略').selectOption('auto'));
  await open.getByLabel('节点终审模型').fill('fixture-v2');
  const automatic = await response('preview', () => btn('预览操作', open).click());
  check.deepEqual(automatic.payload.workflow.finalPolicy, { mode: 'auto', node: 'b', account: 0, model: 'fixture-v2' });
  check.match(automatic.result.summary, /10 分钟/);
  await btn('上一步', open).click();
  await response('joint-accounts', () => open.getByLabel('终审策略').selectOption('assigned'));
  await open.getByLabel('终审账号').selectOption({ label: '#3' });
  const assigned = await response('preview', () => btn('预览操作', open).click());
  check.deepEqual(assigned.payload.workflow.finalPolicy, { mode: 'assigned', node: 'b', account: 3, model: 'fixture-v2' });
  check.match(assigned.result.summary, /指定节点终审/);
  check.equal(confirmations, 0);
  page.off('request', onRequest);

  const screen = process.env.ROUTER_JOINT_SCREEN;
  if (screen) {
    await mkdir(dirname(screen), { recursive: true });
    await page.screenshot({ path: screen });
  }
  check.equal(
    await page.getByRole('button', { name: /确认提交工作流/ }).count(),
    1,
    'confirmation is available only after reviewing the server preview',
  );
  console.log('Verified aggregate repository discovery, read-only vendor scope, fleet roles, and preview-only confirmation boundary.');
}
