import { test, expect } from '@playwright/test';
import { resetDB, psql } from '../helpers.js';

// Fork Phase 8: sequences (data, guards and the builder). The store, its
// rules and the guards on upstream's campaign SQL are covered by Go tests
// (internal/sequences).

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
    delete: (url) => page.request.delete(url, { headers }),
  };
}

test.describe.configure({ mode: 'serial' });

test.describe('Sequences', () => {
  let brand;
  let list;
  let seq;

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  test.beforeEach(async ({ page }) => {
    if (!brand) {
      brand = (await data(await page.request.get('/api/brands')))[0];
      list = (await data(await inBrand(page, brand.id).get('/api/lists?minimal=true&per_page=all'))).results[0];
    }
    await page.context().addCookies([{ name: 'lm_brand', value: String(brand.id), url: BASE }]);
  });

  test('create a sequence from the index', async ({ page }) => {
    await page.goto('/admin/automations/sequences');
    await page.getByTestId('btn-new-sequence').click();
    await page.getByTestId('seq-name').fill('Welcome');
    await page.getByTestId('seq-list').selectOption({ label: list.name });
    await Promise.all([page.waitForURL(/\/automations\/sequences\/\d+$/), page.getByTestId('btn-create-sequence').click()]);
    await expect(page.getByTestId('seq-status')).toHaveText('Draft');
    seq = Number(page.url().split('/').pop());
  });

  test('add steps, reorder them, and see what blocks activation', async ({ page }) => {
    await page.goto(`/admin/automations/sequences/${seq}`);
    for (const subject of ['First', 'Second']) {
      await page.getByTestId('btn-add-step').click();
      await page.getByTestId('step-subject-input').fill(subject);
      // Saving a step reloads the page.
      await Promise.all([page.waitForEvent('load'), page.getByTestId('btn-save-step').click()]);
    }
    await expect(page.getByTestId('step-subject')).toHaveText(['First', 'Second']);

    await page.getByTestId('btn-step-down').first().click();
    await expect(page.getByTestId('step-subject')).toHaveText(['Second', 'First']);

    // Neither e-mail has content yet.
    await page.getByTestId('btn-activate').click();
    await expect(page.getByTestId('seq-problems')).toContainText('no content');
    await expect(page.getByTestId('seq-status')).toHaveText('Draft');
  });

  test('step e-mails are edited in the campaign editor and guarded', async ({ page }) => {
    const api = inBrand(page, brand.id);
    const s = await data(await api.get(`/api/sequences/${seq}`));
    const campID = s.steps[0].campaign_id;

    await page.goto(`/admin/automations/sequences/${seq}`);
    await Promise.all([page.waitForURL(new RegExp(`/admin/campaigns/${campID}#tab=content`)), page.getByTestId('btn-edit-content').first().click()]);
    await expect(page.getByTestId('btn-back-to-sequence')).toBeVisible();

    // The broadcast controls are refused for step e-mails.
    expect((await api.put(`/api/campaigns/${campID}/status`, { status: 'running' })).status()).toBe(400);
    expect((await api.delete(`/api/campaigns/${campID}`)).status()).toBe(400);
    expect((await api.put(`/api/campaigns/${campID}/archive`, { archive: true })).status()).toBe(400);

    // Saving content through the campaign API keeps the sequence's list.
    for (const st of s.steps) {
      const c = await data(await api.get(`/api/campaigns/${st.campaign_id}`));
      await data(await api.put(`/api/campaigns/${st.campaign_id}`, {
        ...c, lists: [], body: '<p>Hello</p>', archive: true, archive_slug: `x-${st.id}`,
      }));
      const after = await data(await api.get(`/api/campaigns/${st.campaign_id}`));
      expect(after.lists.map((l) => l.id)).toEqual([list.id]);
      expect(after.archive).toBe(false);
    }

    await page.getByTestId('btn-back-to-sequence').click();
    await expect(page).toHaveURL(new RegExp(`/automations/sequences/${seq}$`));
  });

  test('activate, pause and resume', async ({ page }) => {
    await page.goto(`/admin/automations/sequences/${seq}`);
    // Activating offers to enroll the list's current subscribers.
    await page.getByTestId('btn-activate').click();
    await expect(page.getByTestId('activate-enroll-existing')).toBeVisible();
    await page.getByTestId('activate-enroll-existing').check();
    await page.getByTestId('activate-stagger').fill('0');
    await page.getByTestId('btn-confirm-activate').click();
    await expect(page.getByTestId('seq-status')).toHaveText('Active');

    await page.getByTestId('btn-pause').click();
    await expect(page.getByTestId('seq-status')).toHaveText('Paused');

    // Resuming asks what to do with e-mails due meanwhile (the choice is
    // sent as chosen, after changing it back and forth).
    await page.getByTestId('btn-activate').click();
    await expect(page.getByTestId('btn-confirm-activate')).toHaveText('Resume');
    await page.getByTestId('resume-shift').check();
    await page.getByTestId('resume-send-now').check();
    await page.getByTestId('resume-shift').check();
    const put = page.waitForRequest((r) => r.method() === 'PUT' && r.url().endsWith(`/api/sequences/${seq}/status`));
    await page.getByTestId('btn-confirm-activate').click();
    expect((await put).postDataJSON()).toEqual({ status: 'active', shift: true });
    await expect(page.getByTestId('seq-status')).toHaveText('Active');
    await page.getByTestId('btn-pause').click();
    await expect(page.getByTestId('seq-status')).toHaveText('Paused');
  });

  test('enrollments API', async ({ page }) => {
    const api = inBrand(page, brand.id);
    const sub = await data(await api.post('/api/subscribers', { email: 'enrol@example.com', name: 'E', lists: [list.id], preconfirm_subscriptions: true }));
    const res = await data(await api.post(`/api/sequences/${seq}/enrollments`, { subscriber_ids: [sub.id] }));
    expect(Array.isArray(res.enrolled)).toBeTruthy();
    // Enrolled now, or already by its subscription (the sequence triggers
    // on subscribe, once the worker reads the event): exactly one current
    // enrollment either way.
    await expect.poll(async () => {
      const l = await data(await api.get(`/api/sequences/${seq}/enrollments?subscriber_id=${sub.id}`));
      return l.results.filter((e) => ['active', 'paused'].includes(e.status)).length;
    }, { timeout: 70000 }).toBe(1);
  });

  test('automation alerts show until dismissed', async ({ page }) => {
    psql(`INSERT INTO fork_alerts (kind, message) VALUES ('smtp_auth', '535 Authentication failed (test)') ON CONFLICT DO NOTHING`);
    await page.goto('/admin/automations/sequences');
    await expect(page.getByTestId('automation-alert')).toContainText('Authentication failed');
    await page.getByTestId('btn-dismiss-alert').click();
    await expect(page.getByTestId('automation-alert')).toHaveCount(0);
    await page.reload();
    await expect(page.getByTestId('automation-alert')).toHaveCount(0);
  });

  test('campaigns hide step e-mails unless asked', async ({ page }) => {
    await page.goto('/admin/campaigns');
    await expect(page.getByText('Sequence step', { exact: true })).toHaveCount(0);
    await page.getByTestId('btn-sequence-steps').click();
    await expect(page.getByText('Sequence step', { exact: true })).toHaveCount(2);
  });

  test('a sequence\'s list can\'t be deleted', async ({ page }) => {
    const res = await inBrand(page, brand.id).delete(`/api/lists/${list.id}`);
    expect(res.status()).toBe(409);
    expect(await res.text()).toContain('Welcome');
  });

  test('a step\'s e-mail can be tested from its card', async ({ page }) => {
    const api = inBrand(page, brand.id);
    const q = await data(await api.get(`/api/sequences/${seq}`));
    const st = q.steps.find((x) => x.status !== 'archived');
    const c = await data(await api.get(`/api/campaigns/${st.campaign_id}`));
    await data(await api.put(`/api/campaigns/${c.id}`, { ...c, lists: [list.id], body: '<p>Test me</p>' }));
    await data(await api.post('/api/subscribers', { email: 'steptest@example.com', name: 'T', lists: [list.id], preconfirm_subscriptions: true }));

    await page.goto(`/admin/automations/sequences/${seq}`);
    await page.getByTestId('btn-step-test').first().click();
    const email = page.getByTestId('step-test-email');
    await expect(email).not.toHaveValue(''); // The admin's own address.
    await email.fill('steptest@example.com');
    const [res] = await Promise.all([
      page.waitForResponse((r) => r.url().endsWith(`/api/campaigns/${st.campaign_id}/test`)),
      page.getByTestId('btn-step-test-send').click(),
    ]);
    expect(res.ok(), await res.text()).toBeTruthy();

    // An address that isn't a subscriber is refused.
    await page.getByTestId('btn-step-test').first().click();
    await email.fill('nobody@example.com');
    const [bad] = await Promise.all([
      page.waitForResponse((r) => r.url().endsWith(`/api/campaigns/${st.campaign_id}/test`)),
      page.getByTestId('btn-step-test-send').click(),
    ]);
    expect(bad.status()).toBe(400);
  });

  test('condition hints are muted and on their own line', async ({ page }) => {
    await page.goto(`/admin/automations/sequences/${seq}`);
    const entry = page.getByTestId('seq-entry');
    const label = entry.locator('label').filter({ has: page.getByTestId('seq-use-entry') });
    const hint = entry.locator('[data-hint]').first();
    const color = (l) => l.evaluate((el) => getComputedStyle(el).color);
    expect(await color(hint)).not.toBe(await color(label));
    const [lb, hb] = [await label.boundingBox(), await hint.boundingBox()];
    expect(hb.y).toBeGreaterThanOrEqual(lb.y + lb.height - 1);
  });

  test('settings: conditions, trigger and window', async ({ page }) => {
    await page.goto(`/admin/automations/sequences/${seq}`);
    await page.getByTestId('seq-use-exit').check();
    const exit = page.getByTestId('seq-exit');
    await exit.getByTestId('btn-add-condition').click();
    await exit.getByTestId('cond-type').selectOption('in_sequence');
    await exit.getByTestId('cond-sequence').selectOption({ label: 'Welcome' });
    await page.getByTestId('seq-use-window').check();
    await page.getByTestId('seq-window-start').fill('09:00');
    await page.getByTestId('seq-window-end').fill('17:00');
    await Promise.all([
      page.waitForResponse((r) => r.request().method() === 'PUT' && r.url().endsWith(`/api/sequences/${seq}`)),
      page.getByTestId('btn-save-sequence').click(),
    ]);

    const s = await data(await inBrand(page, brand.id).get(`/api/sequences/${seq}`));
    expect(s.exit_conditions).toEqual({ type: 'in_sequence', sequence_id: seq });
    expect([s.send_window_start, s.send_window_end]).toEqual(['09:00', '17:00']);
  });
});
