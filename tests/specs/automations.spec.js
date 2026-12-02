import { test, expect } from '@playwright/test';
import { resetDB } from '../helpers.js';

// Fork Phase 7: the Automations page. Subscription events and the
// click/view collector are covered by Go tests (internal/automation).

const sleep = (ms) => new Promise((r) => { setTimeout(r, ms); });

// setSetting changes one setting. Saving a setting SIGHUPs the server,
// which re-execs; wait for it to boot.
async function setSetting(page, key, value) {
  const res = await page.request.put(`/api/settings/${key}`, { data: value });
  expect(res.ok(), await res.text()).toBeTruthy();
  await sleep(1500);
  await expect.poll(async () => {
    try {
      return (await page.request.get('/health')).ok();
    } catch {
      return false;
    }
  }, { timeout: 15000 }).toBeTruthy();
}

test.describe.configure({ mode: 'serial' });

test.describe('Automations', () => {
  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  test('the sidebar opens the Automations page with its status', async ({ page }) => {
    await page.goto('/admin');
    await page.getByTestId('nav-automations').click();
    await page.getByTestId('nav-automations-overview').click();
    await expect(page).toHaveURL(/\/admin\/automations$/);
    await expect(page.getByTestId('automation-status')).toBeVisible();
    await expect(page.getByTestId('automation-off')).toHaveCount(0);
  });

  test('warns while individual tracking is off', async ({ page }) => {
    await setSetting(page, 'privacy.individual_tracking', false);
    await page.goto('/admin/automations');
    await expect(page.getByTestId('automation-tracking-off')).toBeVisible();

    await setSetting(page, 'privacy.individual_tracking', true);
    await page.goto('/admin/automations');
    await expect(page.getByTestId('automation-tracking-off')).toHaveCount(0);

    await setSetting(page, 'privacy.individual_tracking', false);
  });

  test('says when automation is off', async ({ page }) => {
    await setSetting(page, 'automation.enabled', false);
    await page.goto('/admin/automations');
    await expect(page.getByTestId('automation-off')).toBeVisible();

    await setSetting(page, 'automation.enabled', true);
    await page.goto('/admin/automations');
    await expect(page.getByTestId('automation-off')).toHaveCount(0);
    await expect(page.getByTestId('automation-status')).toContainText('Last ran');
  });

  // Fork: the overview: range picker, headline numbers, the sequences with
  // their step bars, what's due, the rules and recent activity.
  test('shows the sequences, rules and activity for the picked range', async ({ page }) => {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
    await page.context().addCookies([{ name: 'lm_tz', value: encodeURIComponent(tz), url: process.env.LISTMONK_URL || 'http://localhost:9000' }]);
    const brand = (await (await page.request.get('/api/brands')).json()).data[0];
    const headers = { 'X-Listmonk-Brand': String(brand.id) };
    const post = async (url, body) => {
      const res = await page.request.post(url, { headers, data: body });
      expect(res.ok(), await res.text()).toBeTruthy();
      return (await res.json()).data;
    };
    const list = (await (await page.request.get('/api/lists?minimal=true&per_page=all', { headers })).json()).data.results[0];
    const seq = await post('/api/sequences', { name: 'Overview series', list_id: list.id, trigger: 'manual' });
    await post(`/api/sequences/${seq.id}/steps`, { subject: 'First', delay_value: 1, delay_unit: 'days' });
    await post(`/api/sequences/${seq.id}/steps`, { subject: 'Second', delay_value: 2, delay_unit: 'days' });

    await page.goto('/admin/automations?range=7d');
    await expect(page.getByTestId('dash-ranges').locator('[data-range="7d"]')).toHaveAttribute('aria-selected', 'true');
    await expect(page.getByTestId('tile-in-sequence-value')).toHaveText('0');
    await expect(page.getByTestId('tile-entered-value')).toHaveText('0');
    const row = page.getByTestId('auto-sequence').filter({ hasText: 'Overview series' });
    await expect(row).toBeVisible();
    await expect(row.locator('.step-bar')).toHaveCount(2);
    await expect(row.getByRole('link', { name: 'Overview series' })).toHaveAttribute('href', new RegExp(`/admin/automations/sequences/${seq.id}/report$`));
    await expect(page.getByTestId('upcoming-day')).toContainText('0');
    await expect(page.getByTestId('auto-activity')).toBeVisible();

    // The range is remembered.
    await page.getByTestId('dash-ranges').locator('[data-range="30d"]').click();
    await page.goto('/admin/automations');
    await expect(page.getByTestId('dash-ranges').locator('[data-range="30d"]')).toHaveAttribute('aria-selected', 'true');
  });
});
