import { test, expect } from '@playwright/test';
import { resetDB, psql } from '../helpers.js';

// Fork: the dashboard (static/admin/partials/dashboard-fork.html): the range
// picker, headline numbers, chart tabs, sending health and server card, and
// hidden campaigns.

test.describe.configure({ mode: 'serial' });

const BASE = process.env.LISTMONK_URL || 'http://localhost:9000';
const value = (page, id) => page.getByTestId(`tile-${id}-value`);
const range = (page, key) => page.getByTestId('dash-ranges').locator(`[data-range="${key}"]`);

test.describe('Dashboard', () => {
  let sent;

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  // The page reloads once to tell the server the browser's time zone; set
  // it up front so tests don't race that reload.
  test.beforeEach(async ({ page }) => {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
    await page.context().addCookies([{ name: 'lm_tz', value: encodeURIComponent(tz), url: BASE }]);
  });

  test('starts with nothing sent', async ({ page }) => {
    await page.goto('/admin?range=today');
    await expect(range(page, 'today')).toHaveAttribute('aria-selected', 'true');
    await expect(value(page, 'sent')).toHaveText('0');
    await expect(value(page, 'delivered')).toHaveText('—');
    await expect(page.getByTestId('health-last-sent')).toContainText('Never');
    await expect(page.getByTestId('health-automation')).toContainText('Running');
    await expect(page.getByTestId('dash-audience')).toContainText('subscribers');
  });

  test('counts a campaign sent today', async ({ page }) => {
    const res = await page.request.put('/api/campaigns/1/status', { data: { status: 'running' } });
    expect(res.ok(), await res.text()).toBeTruthy();
    await expect.poll(async () => (await (await page.request.get('/api/campaigns/1')).json()).data.status, { timeout: 30000 })
      .toBe('finished');
    sent = (await (await page.request.get('/api/campaigns/1')).json()).data.sent;
    expect(sent).toBeGreaterThan(0);

    await page.goto('/admin?range=today');
    await expect(value(page, 'sent')).toHaveText(String(sent));
    await expect(page.getByTestId('tile-sent-sub')).toContainText(`${sent} broadcast`);
    await expect(value(page, 'delivered')).toHaveText('100.0%');
    await expect(page.getByTestId('health-last-sent')).toContainText('ago');
    await expect(page.getByTestId('dash-broadcast')).toHaveCount(1);
  });

  test('picks a range, remembers it, and compares with the previous one', async ({ page }) => {
    // Sequence e-mails 3 days ago and broadcasts 10 days ago, on the default brand.
    psql(`INSERT INTO fork_send_counts (hour, brand_id, kind, sent, last_sent_at) VALUES
      (DATE_TRUNC('hour', NOW() - INTERVAL '3 days'), (SELECT MIN(id) FROM brands), 'sequence', 4, NOW() - INTERVAL '3 days'),
      (DATE_TRUNC('hour', NOW() - INTERVAL '10 days'), (SELECT MIN(id) FROM brands), 'broadcast', 2, NOW() - INTERVAL '10 days')`);

    await page.goto('/admin');
    await range(page, '7d').click();
    await expect(page).toHaveURL(/range=7d/);
    await expect(value(page, 'sent')).toHaveText(String(sent + 4));
    // The previous 7 days had 2.
    await expect(page.getByTestId('tile-sent-delta')).toBeVisible();

    // Remembered without the query.
    await page.goto('/admin');
    await expect(range(page, '7d')).toHaveAttribute('aria-selected', 'true');

    await range(page, '30d').click();
    await expect(value(page, 'sent')).toHaveText(String(sent + 6));

    // Custom: just today.
    const today = await page.evaluate(() => {
      const d = new Date();
      return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
    });
    await page.getByTestId('dash-custom').click();
    await page.locator('#dash-custom input[name="from"]').fill(today);
    await page.locator('#dash-custom input[name="to"]').fill(today);
    await page.locator('#dash-custom button[type="submit"]').click();
    await expect(page).toHaveURL(/range=custom/);
    await expect(value(page, 'sent')).toHaveText(String(sent));
  });

  test('switches the chart and opens the server card', async ({ page }) => {
    await page.goto('/admin?range=7d');
    const tab = page.getByTestId('dash-chart-tabs').locator('[data-series="opens"]');
    await tab.click();
    await expect(tab).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#chart-dash')).toHaveAttribute('data-tab', 'opens');

    await page.getByTestId('health-server').getByRole('link').click();
    await expect(page.getByTestId('dash-server')).toHaveAttribute('open', '');
    await expect(page.getByTestId('dash-server')).toContainText('CPU cores');
  });

  test('hides campaigns tagged hidden', async ({ page }) => {
    psql(`UPDATE campaigns SET tags = ARRAY_APPEND(tags, 'hidden') WHERE id = 1`);
    const ids = async (q) => (await (await page.request.get(`/api/campaigns?${q}`)).json()).data.results.map((c) => c.id);
    expect(await ids('')).not.toContain(1);
    expect(await ids('type=all')).toContain(1);
    expect(await ids('tag=hidden')).toContain(1);

    await page.goto('/admin/campaigns');
    await expect(page.locator('tr[data-campaign-id="1"]')).toHaveCount(0);
    await page.goto('/admin/campaigns?tag=hidden');
    await expect(page.locator('tr[data-campaign-id="1"]')).toHaveCount(1);
    await page.goto('/admin?range=today');
    await expect(page.getByTestId('dash-broadcast')).toHaveCount(0);

    // "Delete all" without the tag filter leaves it alone.
    expect((await page.request.delete('/api/campaigns?all=true')).ok()).toBeTruthy();
    expect(await ids('type=all')).toContain(1);
  });

  test('counts only the selected brand', async ({ page }) => {
    const res = await page.request.post('/api/brands', {
      data: { name: 'Dash', root_url: 'https://mail.dash.test', from_addresses: ['Dash <hi@dash.test>'] },
    });
    expect(res.ok(), await res.text()).toBeTruthy();

    await page.goto('/admin?range=all');
    await Promise.all([page.waitForURL(/\/admin\/?$/), page.getByTestId('brand-select').selectOption({ label: 'Dash' })]);
    await expect(value(page, 'sent')).toHaveText('0');
    await expect(page.getByTestId('health-last-sent')).toContainText('Never');

    await Promise.all([page.waitForURL(/\/admin\/?$/), page.getByTestId('brand-select').selectOption({ label: 'All brands' })]);
    await expect(value(page, 'sent')).toHaveText(String(sent + 6));
  });
});
