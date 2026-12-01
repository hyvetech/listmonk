import { test, expect } from '@playwright/test';
import { resetDB } from '../helpers.js';

// Fork Phase 11: the sequence report, the subscriber automation panel,
// funnel reports and the funnel map. Counts are covered by Go tests
// (internal/reports).

const BASE = process.env.LISTMONK_URL || 'http://localhost:9000';

async function data(res) {
  expect(res.ok(), await res.text()).toBeTruthy();
  return (await res.json()).data;
}

function inBrand(page, brandID) {
  const headers = { 'X-Listmonk-Brand': String(brandID) };
  return {
    get: (url) => page.request.get(url, { headers }),
    post: (url, body) => page.request.post(url, { headers, data: body }),
    put: (url, body) => page.request.put(url, { headers, data: body }),
  };
}

test.describe.configure({ mode: 'serial' });

test.describe('Reports', () => {
  let brand;
  let list;
  let seq;
  let sub;
  let hot;

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  test.beforeEach(async ({ page }) => {
    if (!brand) {
      brand = (await data(await page.request.get('/api/brands')))[0];
      const api = inBrand(page, brand.id);
      list = (await data(await api.get('/api/lists?minimal=true&per_page=all'))).results[0];
      seq = await data(await api.post('/api/sequences', { name: 'Report me', list_id: list.id, trigger: 'manual' }));
      await data(await api.post(`/api/sequences/${seq.id}/steps`, { subject: 'First', delay_value: 1, delay_unit: 'days' }));
      const s = await data(await api.get(`/api/sequences/${seq.id}`));
      const c = await data(await api.get(`/api/campaigns/${s.steps[0].campaign_id}`));
      await data(await api.put(`/api/campaigns/${c.id}`, { ...c, lists: [list.id], body: 'Hello' }));
      await data(await api.put(`/api/sequences/${seq.id}/status`, { status: 'active' }));
      sub = await data(await api.post('/api/subscribers', { email: 'report@example.com', name: 'R', lists: [list.id], preconfirm_subscriptions: true }));
      await data(await api.post(`/api/sequences/${seq.id}/enrollments`, { subscriber_ids: [sub.id] }));
      hot = await data(await api.post('/api/tags', { name: 'Hot' }));
    }
    await page.context().addCookies([{ name: 'lm_brand', value: String(brand.id), url: BASE }]);
  });

  test('sequence report: from the builder, steps and enrollments', async ({ page }) => {
    await page.goto(`/admin/automations/sequences/${seq.id}`);
    await Promise.all([page.waitForURL(/\/report$/), page.getByTestId('btn-report').click()]);
    await expect(page.getByTestId('report-step')).toHaveCount(1);
    await expect(page.getByTestId('report-step')).toContainText('First');
    await expect(page.getByTestId('report-stat').first()).toHaveText('1'); // Entered.
    await expect(page.getByTestId('enrollment-row')).toContainText('report@example.com');

    // Filters: no one has been sent step 1 yet.
    await page.getByTestId('enrollments-step').selectOption('1');
    await expect(page.getByTestId('enrollment-row')).toHaveCount(0);
    await page.getByTestId('enrollments-step').selectOption('0');
    await expect(page.getByTestId('enrollment-row')).toHaveCount(1);

    // The interval reloads with the range kept.
    await Promise.all([page.waitForURL(/interval=week/), page.locator('#report-interval').selectOption('week')]);
  });

  test('subscriber panel: sequences and actions', async ({ page }) => {
    await page.goto(`/admin/subscribers/${sub.id}`);
    const panel = page.getByTestId('subscriber-automations');
    await expect(panel.getByTestId('sub-enrollment')).toContainText('Report me');
    await expect(panel.getByTestId('sub-enrollment-status')).toHaveText('Active');

    await panel.getByTestId('btn-sub-stop').click();
    await page.locator('dialog[open] [data-confirm-ok]').click();
    await expect(panel.getByTestId('sub-enrollment-status')).toContainText('Stopped');

    // Enroll again from the panel (re-entry is off: refused, with a message).
    await panel.getByTestId('sub-enroll-sequence').selectOption({ label: 'Report me' });
    await panel.getByTestId('btn-sub-enroll').click();
    await expect(page.locator('.toast, [role="status"]').last()).toBeVisible();
  });

  test('subscriber panel: event history', async ({ page }) => {
    const api = inBrand(page, brand.id);
    await data(await api.put('/api/subscribers/tags', { ids: [sub.id], action: 'add', target_tag_ids: [hot.id] }));
    await page.goto(`/admin/subscribers/${sub.id}`);
    const events = page.getByTestId('subscriber-automations').getByTestId('sub-events');
    // Newest first: the tag, then the sequence and the subscription.
    await expect(events.getByTestId('sub-event').first()).toHaveAttribute('data-type', 'tag_added');
    await expect(events.getByTestId('sub-event').first()).toContainText('Hot');
    await expect(events.getByTestId('sub-event').first()).toContainText('manual');
    await expect(events.locator('[data-type="sequence_entered"]').first()).toContainText('Report me');
    await expect(events.locator('[data-type="subscribed"]')).toContainText(list.name);
    await expect(events.getByTestId('btn-more-events')).toHaveCount(0);

    // The API pages back by event ID.
    const all = await data(await api.get(`/api/subscribers/${sub.id}/events`));
    const older = await data(await api.get(`/api/subscribers/${sub.id}/events?before=${all[0].id}&per_page=1`));
    expect(older.map((e) => e.id)).toEqual([all[1].id]);
    // "All brands" has no brand to show.
    expect((await inBrand(page, 0).get(`/api/subscribers/${sub.id}/events`)).status()).toBe(400);
  });

  test('funnel report: build a path and share it', async ({ page }) => {
    await page.goto('/admin/automations/funnel');
    const stages = page.getByTestId('funnel-stage');
    await stages.nth(0).getByTestId('funnel-stage-type').selectOption('list');
    await stages.nth(0).getByTestId('funnel-stage-object').selectOption({ label: list.name });
    await stages.nth(1).getByTestId('funnel-stage-type').selectOption('sequence_entered');
    await stages.nth(1).getByTestId('funnel-stage-object').selectOption({ label: 'Report me' });
    await Promise.all([page.waitForURL(/stages=/), page.getByTestId('btn-funnel-run').click()]);
    await expect(page.getByTestId('funnel-result')).toHaveCount(2);
    await expect(page).toHaveURL(new RegExp(`stages=list%3A${list.id}%2Csequence_entered%3A${seq.id}`));

    // The same URL shows the same funnel.
    await page.reload();
    await expect(page.getByTestId('funnel-result')).toHaveCount(2);

    // Another brand's object is refused.
    const res = await inBrand(page, brand.id).get('/api/funnel?stages=list:999999,tag:1');
    expect(res.status()).toBe(400);
  });

  test('funnel map: nodes, a loop, click through', async ({ page }) => {
    const api = inBrand(page, brand.id);
    await data(await api.post('/api/rules', {
      name: 'Loop', enabled: true, confirm_cycle: true, trigger_type: 'tag_added', trigger_tag_id: hot.id,
      actions: [{ type: 'add_tag', tag_id: hot.id }],
    }));

    await page.goto('/admin/automations/funnel-map');
    await expect(page.getByTestId('funnel-map-loops')).toBeVisible();
    const diagram = page.getByTestId('funnel-map-diagram');
    await expect(diagram.locator('svg')).toBeVisible({ timeout: 15_000 });
    await expect(diagram).toContainText('Report me');
    await expect(diagram).toContainText('Loop');

    const node = page.getByTestId('funnel-map-node').filter({ hasText: 'Report me' });
    await Promise.all([page.waitForURL(new RegExp(`/automations/sequences/${seq.id}$`)), node.click()]);
  });
});
