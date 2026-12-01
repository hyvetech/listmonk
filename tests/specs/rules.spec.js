import { test, expect } from '@playwright/test';
import { resetDB } from '../helpers.js';

// Fork Phase 10: rules (the engine, loop limits and the explainer are
// covered by Go tests in internal/automation and internal/rules).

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

test.describe('Rules', () => {
  let brand;
  let list;
  let vip;
  let buyer;
  let rule;
  let camp;
  let sub;

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  test.beforeEach(async ({ page }) => {
    const api = () => inBrand(page, brand.id);
    if (!brand) {
      brand = (await data(await page.request.get('/api/brands')))[0];
      list = (await data(await api().get('/api/lists?minimal=true&per_page=all'))).results[0];
      vip = await data(await api().post('/api/tags', { name: 'Rule VIP' }));
      buyer = await data(await api().post('/api/tags', { name: 'Rule buyer' }));
    }
    await page.context().addCookies([{ name: 'lm_brand', value: String(brand.id), url: BASE }]);
  });

  test('the sidebar has Rules', async ({ page }) => {
    await page.goto('/admin/automations/rules');
    await expect(page.getByTestId('nav-rules')).toBeVisible();
    await expect(page.getByTestId('btn-new-rule')).toBeVisible();
  });

  test('create a rule in the form', async ({ page }) => {
    await page.goto('/admin/automations/rules/new');
    await page.getByTestId('rule-name').fill('VIP becomes buyer');
    await page.getByTestId('rule-trigger-type').selectOption('tag_added');
    await page.getByTestId('rule-trigger-tag').selectOption({ label: vip.name });
    await page.getByTestId('action-type').first().selectOption('add_tag');
    await page.getByTestId('action-target').first().selectOption({ label: buyer.name });
    await page.getByTestId('rule-max-runs').fill('2');
    await Promise.all([page.waitForURL(/\/automations\/rules\/\d+$/), page.getByTestId('btn-save-rule').click()]);
    rule = Number(page.url().split('/').pop());

    const r = await data(await inBrand(page, brand.id).get(`/api/rules/${rule}`));
    expect(r).toMatchObject({
      name: 'VIP becomes buyer', enabled: true, trigger_type: 'tag_added', trigger_tag_id: vip.id,
      max_runs_per_subscriber: 2, actions: [{ type: 'add_tag', tag_id: buyer.id }],
    });
  });

  test('the index describes it and toggles it', async ({ page }) => {
    await page.goto('/admin/automations/rules');
    const row = page.getByTestId('rule-row').filter({ hasText: 'VIP becomes buyer' });
    await expect(row).toContainText(`Tag added: ${vip.name}`);
    await expect(row).toContainText(`Add tag: ${buyer.name}`);

    const put = page.waitForRequest((r) => r.url().endsWith(`/api/rules/${rule}/enabled`));
    await row.getByTestId('rule-enabled').uncheck();
    expect((await put).postDataJSON()).toMatchObject({ enabled: false });
    await expect.poll(async () => (await data(await inBrand(page, brand.id).get(`/api/rules/${rule}`))).enabled).toBe(false);
    await row.getByTestId('rule-enabled').check();
    await expect.poll(async () => (await data(await inBrand(page, brand.id).get(`/api/rules/${rule}`))).enabled).toBe(true);
  });

  test('a loop asks for confirmation', async ({ page }) => {
    await page.goto('/admin/automations/rules/new');
    await page.getByTestId('rule-name').fill('Buyer becomes VIP');
    await page.getByTestId('rule-trigger-tag').selectOption({ label: buyer.name });
    await page.getByTestId('action-target').first().selectOption({ label: vip.name });

    // Cancelled: nothing saved.
    await page.getByTestId('btn-save-rule').click();
    await expect(page.locator('dialog[open] [data-confirm-message]')).toContainText('VIP becomes buyer');
    await page.locator('dialog[open] [data-confirm-cancel]').click();
    await expect(page).toHaveURL(/\/rules\/new$/);

    // The API refuses it unconfirmed too.
    const body = {
      name: 'Loop', enabled: true, trigger_type: 'tag_added', trigger_tag_id: buyer.id, actions: [{ type: 'add_tag', tag_id: vip.id }],
    };
    const res = await inBrand(page, brand.id).post('/api/rules', body);
    expect(res.status()).toBe(409);
    expect((await res.json()).data.cycle.map((a) => a.name)).toContain('VIP becomes buyer');

    // Confirmed: saved.
    await page.getByTestId('btn-save-rule').click();
    await Promise.all([page.waitForURL(/\/automations\/rules\/\d+$/), page.locator('dialog[open] [data-confirm-ok]').click()]);
    const id = Number(page.url().split('/').pop());
    await data(await inBrand(page, brand.id).delete(`/api/rules/${id}`));
  });

  test('test against a subscriber', async ({ page }) => {
    const api = inBrand(page, brand.id);
    sub = await data(await api.post('/api/subscribers', { email: 'rule-test@example.com', name: 'R', lists: [list.id], preconfirm_subscriptions: true }));

    await page.goto(`/admin/automations/rules/${rule}`);
    await page.getByTestId('rule-test-email').fill('nobody@example.com');
    await page.getByTestId('btn-rule-test').click();
    await expect(page.getByTestId('rule-test-notfound')).toBeVisible();

    await page.getByTestId('rule-test-email').fill('rule-test@example.com');
    await page.getByTestId('btn-rule-test').click();
    await expect(page.getByTestId('rule-test-verdict')).toContainText('would fire');
  });

  test('the rule fires on the event (worker)', async ({ page }) => {
    test.setTimeout(150_000);
    const api = inBrand(page, brand.id);
    await data(await api.put('/api/subscribers/tags', { ids: [sub.id], action: 'add', target_tag_ids: [vip.id] }));

    await expect.poll(async () => {
      const tags = await data(await api.get(`/api/subscribers/${sub.id}/tags`));
      return tags.map((t) => t.id);
    }, { timeout: 120_000, intervals: [2000] }).toContain(buyer.id);

    await page.goto(`/admin/automations/rules/${rule}`);
    await expect(page.getByTestId('rule-run')).toHaveCount(1);
    await expect(page.getByTestId('rule-run')).toContainText('rule-test@example.com');
  });

  test('link actions in the campaign editor', async ({ page }) => {
    const api = inBrand(page, brand.id);
    const from = (await data(await api.get(`/api/brands/${brand.id}`))).from_addresses[0];
    camp = await data(await api.post('/api/campaigns', {
      name: 'Links', subject: 'Hi', lists: [list.id], from_email: from, content_type: 'html', messenger: 'email',
      body: '<a href="{{ TrackLink "https://example.com/buy" }}">Buy</a> https://example.com/info@TrackLink',
    }));

    await page.goto(`/admin/campaigns/${camp.id}#tab=link-actions`);
    await page.getByTestId('tab-link-actions').click();
    const urls = page.getByTestId('link-action-url');
    await expect(urls).toHaveCount(2);
    const buy = urls.filter({ hasText: 'https://example.com/buy' });
    await buy.getByTestId('link-action-type').selectOption('add_tag');
    await buy.getByTestId('link-action-target').selectOption({ label: buyer.name });
    await buy.getByTestId('btn-add-link-action').click();
    await expect(buy.getByTestId('link-action-rule')).toContainText(buyer.name);

    const rules = await data(await api.get('/api/rules'));
    const link = rules.find((r) => r.origin === 'link');
    expect(link).toMatchObject({ trigger_type: 'link_clicked', trigger_campaign_id: camp.id, trigger_url: 'https://example.com/buy' });

    // Only the e-mail's tracked links.
    const bad = await api.post(`/api/campaigns/${camp.id}/link-actions`, { url: '', action: { type: 'add_tag', tag_id: buyer.id } });
    expect(bad.status()).toBe(400);
  });

  test('a trigger tag can\'t be deleted', async ({ page }) => {
    const res = await inBrand(page, brand.id).delete(`/api/tags/${vip.id}`);
    expect(res.status()).toBe(409);
    expect(await res.text()).toContain('VIP becomes buyer');
  });

  test('another brand doesn\'t see the rules', async ({ page }) => {
    const beta = await data(await page.request.post('/api/brands', { data: { name: 'Rules Beta', root_url: 'https://mail.rules-beta.test' } }));
    const other = inBrand(page, beta.id);
    expect(await data(await other.get('/api/rules'))).toEqual([]);
    expect((await other.get(`/api/rules/${rule}`)).status()).toBe(404);
    expect((await other.post(`/api/rules/${rule}/test`, { email: 'rule-test@example.com' })).status()).toBe(404);
  });

  test('deleting a rule', async ({ page }) => {
    await page.goto(`/admin/automations/rules/${rule}`);
    await page.getByTestId('btn-delete-rule').click();
    await Promise.all([page.waitForURL(/\/automations\/rules$/), page.locator('dialog[open] [data-confirm-ok]').click()]);
    await expect(page.getByTestId('rule-row').filter({ hasText: 'VIP becomes buyer' })).toHaveCount(0);
  });
});
