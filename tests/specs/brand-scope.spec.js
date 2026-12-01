import { test, expect } from '@playwright/test';
import { resetDB, selectList } from '../helpers.js';

// Fork Phase 3: the brand switcher and per-brand admin scoping.

const BASE = process.env.LISTMONK_URL || 'http://localhost:9000';
const BETA = { name: 'Beta', root_url: 'https://mail.beta.test', from_addresses: ['Beta <hi@beta.test>'] };

async function data(res) {
  expect(res.ok(), await res.text()).toBeTruthy();
  return (await res.json()).data;
}

// API calls in a brand (0 = all brands).
function inBrand(page, brandID) {
  const headers = { 'X-Listmonk-Brand': String(brandID) };
  return {
    get: (url) => page.request.get(url, { headers }),
    post: (url, body) => page.request.post(url, { headers, data: body }),
    put: (url, body) => page.request.put(url, { headers, data: body }),
    patch: (url, body) => page.request.patch(url, { headers, data: body }),
    del: (url) => page.request.delete(url, { headers }),
  };
}

// Switching brands opens the dashboard.
async function selectBrand(page, name) {
  await Promise.all([page.waitForURL(/\/admin\/?$/), page.getByTestId('brand-select').selectOption({ label: name })]);
}

test.describe.configure({ mode: 'serial' });

test.describe('Brand scope', () => {
  let beta;
  let betaList;
  let defaultBrand;

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  // Runs once, in the first test (with the logged-in page's API context).
  async function setup(page) {
    if (beta) return;
    defaultBrand = (await data(await page.request.get('/api/brands')))[0];
    beta = await data(await page.request.post('/api/brands', { data: BETA }));
    betaList = await data(await inBrand(page, beta.id).post('/api/lists', { name: 'Beta news', type: 'public', optin: 'single' }));
  }

  test.beforeEach(async ({ page }) => {
    await setup(page);
  });

  test.afterEach(async ({ page }) => {
    // Back to "All brands" for the next test.
    await page.context().clearCookies({ name: 'lm_brand' });
  });

  test('the switcher scopes the lists page', async ({ page }) => {
    expect(betaList.brand_id).toBe(beta.id);

    await page.goto('/admin/lists');
    await expect(page.getByTestId('brand-select')).toHaveValue('0');
    await expect(page.getByText('Beta news')).toBeVisible();
    await expect(page.getByText('Default list')).toBeVisible();

    await selectBrand(page, 'Beta');
    await page.goto('/admin/lists');
    await expect(page.getByTestId('brand-select')).toHaveValue(String(beta.id));
    await expect(page.getByText('Beta news')).toBeVisible();
    await expect(page.getByText('Default list')).toHaveCount(0);
  });

  test('switching brands on another brand\'s list opens the dashboard', async ({ page }) => {
    await page.goto(`/admin/lists/${betaList.id}`);
    await selectBrand(page, defaultBrand.name);
    await expect(page.getByTestId('brand-select')).toHaveValue(String(defaultBrand.id));
  });

  test('"All brands" lists show each list\'s brand', async ({ page }) => {
    await page.goto('/admin/lists');
    const row = page.getByTestId('list-row').filter({ hasText: 'Beta news' });
    await expect(row.getByTestId('list-brand-cell')).toHaveText('Beta');

    await page.context().addCookies([{ name: 'lm_brand', value: String(beta.id), url: BASE }]);
    await page.goto('/admin/lists');
    await expect(page.getByTestId('list-brand-cell')).toHaveCount(0);
  });

  test('new campaigns start on the brand\'s default template, and it shows the footer', async ({ page }) => {
    const api = inBrand(page, beta.id);
    const tpl = await data(await api.post('/api/templates', {
      name: 'Beta default', type: 'campaign', body: '<main>{{ template "content" . }}</main><footer>{{ BrandFooter }}</footer>',
    }));
    await data(await api.put(`/api/brands/${beta.id}`, { ...BETA, default_template_id: tpl.id, footer: 'Beta Ltd\n1 <Beta> Way' }));

    // API: no template given.
    const camp = await data(await api.post('/api/campaigns', {
      name: 'Default tpl', subject: 'Hi', lists: [betaList.id], from_email: 'Beta <hi@beta.test>', content_type: 'richtext', body: 'Hello', messenger: 'email',
    }));
    expect(camp.template_id).toBe(tpl.id);
    // The footer keeps its lines, escaped.
    const html = await (await api.get(`/api/campaigns/${camp.id}/preview`)).text();
    expect(html).toContain('Beta Ltd<br>\n1 &lt;Beta&gt; Way');

    // Editor: the new-campaign form sends no template (upstream's), so the
    // server gives the campaign its brand's default; the Content tab, which
    // opens after creating, shows it.
    await page.context().addCookies([{ name: 'lm_brand', value: String(beta.id), url: BASE }]);
    await page.goto('/admin/campaigns/new');
    await page.getByLabel('Name', { exact: true }).fill('Editor default tpl');
    await page.getByLabel('Subject', { exact: true }).fill('Hi');
    await selectList(page.locator('fieldset').filter({ has: page.locator('#campaign-lists') }), 'Beta news');
    await page.getByRole('button', { name: 'Continue', exact: true }).click();
    await page.waitForURL(/\/campaigns\/\d+/);
    const id = Number(new URL(page.url()).pathname.split('/').pop());
    expect((await data(await api.get(`/api/campaigns/${id}`))).template_id).toBe(tpl.id);
    await expect(page.locator('select[name="template"]')).toHaveValue(String(tpl.id));
    await inBrand(page, 0).del(`/api/campaigns/${id}`);

    await inBrand(page, 0).del(`/api/campaigns/${camp.id}`);
    await data(await api.put(`/api/brands/${beta.id}`, { ...BETA, default_template_id: null, footer: '' }));
  });

  test('a brand logo can be picked from the media library', async ({ page }) => {
    await page.goto(`/admin/settings/brands/${beta.id}`);
    await expect(page.getByTestId('btn-pick-logo-url')).toBeVisible();
    await page.getByTestId('btn-pick-logo-url').click();
    await expect(page.locator('dialog.media-picker-modal[open] iframe')).toBeVisible();
  });

  test('a new list takes the selected brand; "All brands" asks for one', async ({ page }) => {
    await page.goto('/admin/lists/new');
    await expect(page.getByTestId('list-brand')).toBeVisible();

    await selectBrand(page, 'Beta');
    await page.goto('/admin/lists/new');
    await expect(page.getByTestId('list-brand-name')).toHaveValue('Beta');

    const res = await inBrand(page, 0).post('/api/lists', { name: 'No brand', type: 'public', optin: 'single' });
    expect(res.status()).toBe(400);
    const mismatch = await inBrand(page, beta.id).post('/api/lists', { name: 'X', type: 'public', optin: 'single', brand_id: defaultBrand.id });
    expect(mismatch.status()).toBe(400);
  });

  test('campaigns: lists and From addresses are the brand\'s', async ({ page }) => {
    await page.goto('/admin/campaigns/new');
    await selectBrand(page, 'Beta');
    await page.goto('/admin/campaigns/new');
    await expect(page.locator('#campaign-from-emails option')).toHaveCount(1);
    await expect(page.locator('#campaign-from-emails option')).toHaveAttribute('value', 'Beta <hi@beta.test>');

    const api = inBrand(page, beta.id);
    const base = { name: 'Beta camp', subject: 'Hi', lists: [betaList.id], content_type: 'richtext', body: 'Hello', messenger: 'email' };
    expect((await api.post('/api/campaigns', { ...base, from_email: 'Other <x@other.test>' })).status()).toBe(400);
    const camp = await data(await api.post('/api/campaigns', { ...base, from_email: 'Beta <hi@beta.test>' }));

    // Not visible from the default brand.
    expect((await inBrand(page, defaultBrand.id).get(`/api/campaigns/${camp.id}`)).status()).toBe(403);
    expect((await data(await inBrand(page, defaultBrand.id).get('/api/campaigns'))).results.map((c) => c.id)).not.toContain(camp.id);
    await inBrand(page, 0).del(`/api/campaigns/${camp.id}`);
  });

  test('templates created in a brand are hidden from other brands', async ({ page }) => {
    const tpl = await data(await inBrand(page, beta.id).post('/api/templates', {
      name: 'Beta only', type: 'campaign', body: '{{ template "content" . }} {{ BrandFooter }}',
    }));
    expect(tpl.brand_id).toBe(beta.id);
    expect((await inBrand(page, defaultBrand.id).get(`/api/templates/${tpl.id}`)).status()).toBe(404);
    expect((await data(await inBrand(page, 0).get('/api/templates'))).map((t) => t.id)).toContain(tpl.id);
    await inBrand(page, beta.id).del(`/api/templates/${tpl.id}`);
  });

  test('subscribers: brand-view delete, blocklist and create only touch the brand', async ({ page }) => {
    const all = inBrand(page, 0);
    const api = inBrand(page, beta.id);
    const lists = (await data(await all.get('/api/lists?per_page=all'))).results;
    const defaultList = lists.find((l) => l.name === 'Default list');

    // In both brands.
    const sub = await data(await all.post('/api/subscribers', {
      email: 'shared@example.com', name: 'Shared', status: 'enabled', lists: [defaultList.id, betaList.id],
    }));
    const listIDs = async () => (await data(await all.get(`/api/subscribers/${sub.id}`))).lists.map((l) => l.id).sort();

    // The brand view shows only the brand's list.
    expect((await data(await api.get(`/api/subscribers/${sub.id}`))).lists.map((l) => l.id)).toEqual([betaList.id]);

    // Shared fields can't change from a brand; lists can.
    expect((await api.patch(`/api/subscribers/${sub.id}`, { name: 'Renamed' })).status()).toBe(400);
    expect((await api.patch(`/api/subscribers/${sub.id}`, { status: 'blocklisted' })).status()).toBe(400);

    // Blocklist = unsubscribe from the brand's lists.
    await data(await api.put(`/api/subscribers/${sub.id}/blocklist`));
    const after = await data(await all.get(`/api/subscribers/${sub.id}`));
    expect(after.status).toBe('enabled');
    expect(after.lists.find((l) => l.id === betaList.id).subscription_status).toBe('unsubscribed');
    expect(after.lists.find((l) => l.id === defaultList.id).subscription_status).not.toBe('unsubscribed');

    // Delete = remove from the brand; the record stays for the other brand.
    await data(await api.del(`/api/subscribers/${sub.id}`));
    expect(await listIDs()).toEqual([defaultList.id]);

    // Create with an existing e-mail adds the subscription, keeps the name.
    const again = await data(await api.post('/api/subscribers', {
      email: 'shared@example.com', name: 'Other name', status: 'enabled', lists: [betaList.id],
    }));
    expect(again.id).toBe(sub.id);
    expect((await data(await all.get(`/api/subscribers/${sub.id}`))).name).toBe('Shared');

    // "All brands" delete warns about every brand.
    const brands = await data(await all.get(`/api/subscribers/brands?id=${sub.id}`));
    expect(brands.map((b) => b.name).sort()).toEqual([defaultBrand.name, 'Beta'].sort());
  });

  test('advanced (SQL) queries are only available in "All brands"', async ({ page }) => {
    const q = encodeURIComponent("subscribers.name ILIKE '%a%'");
    expect((await inBrand(page, beta.id).get(`/api/subscribers?query=${q}`)).status()).toBe(400);
    expect((await inBrand(page, 0).get(`/api/subscribers?query=${q}`)).ok()).toBeTruthy();
  });

  test('a brand-restricted user sees only their brands', async ({ page, playwright }) => {
    const user = await data(await page.request.post('/api/users', {
      data: { username: 'beta-api', name: 'Beta API', type: 'api', status: 'enabled', user_role_id: 1 },
    }));
    await data(await page.request.put(`/api/users/${user.id}/brands`, { data: { brand_ids: [beta.id] } }));

    await page.goto(`/admin/users/${user.id}`);
    await expect(page.getByTestId(`user-brand-${beta.id}`)).toBeChecked();

    // A request context of its own, without the admin's session cookie:
    // with a session cookie, upstream ignores the Authorization header. The
    // empty storageState is needed because the test runner otherwise gives
    // new contexts the config's (the admin's) storageState.
    const headers = { Authorization: `token beta-api:${user.password}` };
    const api = await playwright.request.newContext({
      baseURL: new URL(page.url()).origin, extraHTTPHeaders: headers, storageState: { cookies: [], origins: [] },
    });
    const lists = (await data(await api.get('/api/lists?per_page=all'))).results;
    expect(lists.length).toBeGreaterThan(0);
    expect(lists.every((l) => l.brand_id === beta.id)).toBeTruthy();
    expect((await api.get('/api/lists', { headers: { 'X-Listmonk-Brand': String(defaultBrand.id) } })).status()).toBe(403);
    expect((await api.get('/api/brands')).status()).toBe(403);
    expect((await api.get('/api/settings')).status()).toBe(403);
    expect((await api.post('/api/users', { data: { username: 'x', type: 'api', status: 'enabled', user_role_id: 1 } })).status()).toBe(403);
    await api.dispose();

    // The brand can't be deleted while a user is restricted to it.
    expect((await page.request.delete(`/api/brands/${beta.id}`)).status()).toBe(400);
    await page.request.delete(`/api/users/${user.id}`);
  });

  test('moves a list to another brand after a dry run', async ({ page }) => {
    const all = inBrand(page, 0);
    const list = await data(await all.post('/api/lists', { name: 'Movable', type: 'public', optin: 'single', brand_id: defaultBrand.id }));
    const camp = await data(await all.post('/api/campaigns', {
      name: 'Blocks the move', subject: 'Hi', lists: [list.id], from_email: (await data(await all.get(`/api/brands/${defaultBrand.id}`))).from_addresses[0],
      content_type: 'richtext', body: 'Hello', messenger: 'email',
    }));

    await page.goto(`/admin/lists/${list.id}/edit`);
    await page.getByTestId('move-brand').selectOption({ label: 'Beta' });
    await page.getByTestId('btn-move-check').click();
    await expect(page.getByTestId('move-blocking')).toContainText('Blocks the move');
    await expect(page.getByTestId('btn-move')).toBeDisabled();

    await all.del(`/api/campaigns/${camp.id}`);
    await page.getByTestId('btn-move-check').click();
    await expect(page.getByTestId('move-blocking')).toHaveCount(0);
    await page.getByTestId('btn-move').click();
    await page.locator('dialog[open] [data-confirm-ok]').click();
    await expect(page.getByText('List moved')).toBeVisible();
    expect((await data(await all.get(`/api/lists/${list.id}`))).brand_id).toBe(beta.id);
  });
});
