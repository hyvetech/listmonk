import { test, expect } from '@playwright/test';
import { resetDB, signedURL } from '../helpers.js';

// Fork Phase 5: brand-scoped subscriber tags.

const BASE = process.env.LISTMONK_URL || 'http://localhost:9000';
const TAGS = '/admin/subscribers/tags';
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
  };
}

// Select a brand for the admin pages.
async function useBrand(page, brandID) {
  await page.context().addCookies([{ name: 'lm_brand', value: String(brandID), url: BASE }]);
}

test.describe.configure({ mode: 'serial' });

test.describe('Tags', () => {
  let def; // The default brand.
  let beta;
  let betaList;
  let subs; // Subscribers seeded in the default brand, by e-mail.

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser, { publicAPI: true }); // fork: specs post to /api/public/subscription
  });

  async function setup(page) {
    if (def) return;
    def = (await data(await page.request.get('/api/brands')))[0];
    beta = await data(await page.request.post('/api/brands', { data: BETA }));
    betaList = await data(await inBrand(page, beta.id).post('/api/lists', { name: 'Beta news', type: 'public', optin: 'single' }));

    subs = {};
    for (const email of ['t1@example.com', 't2@example.com', 't3@example.com']) {
      subs[email] = await data(await page.request.post('/api/subscribers', { data: { email, name: email, lists: [1] } }));
    }
    // Only in Beta.
    subs['beta@example.com'] = await data(await page.request.post('/api/subscribers', {
      data: { email: 'beta@example.com', name: 'Beta only', lists: [betaList.id] },
    }));
  }

  // The names of a subscriber's tags in a brand (0 = all).
  async function tagNames(page, subID, brandID) {
    return (await data(await inBrand(page, brandID).get(`/api/subscribers/${subID}/tags`))).map((t) => t.name).sort();
  }

  test.beforeEach(async ({ page }) => {
    await setup(page);
  });

  test('tags are created in the selected brand from the Tags page', async ({ page }) => {
    // "All brands" can't create.
    await page.goto(TAGS);
    await expect(page.getByTestId('tags-all-brands')).toBeVisible();
    await expect(page.getByTestId('btn-new-tag')).toHaveCount(0);

    await useBrand(page, def.id);
    await page.goto(TAGS);
    for (const name of ['VIP', 'Buyer']) {
      await page.getByTestId('btn-new-tag').click();
      await page.getByTestId('tag-name').fill(name);
      if (name === 'Buyer') {
        await page.getByTestId('tag-public').check();
      }
      await Promise.all([page.waitForEvent('load'), page.getByTestId('btn-save-tag').click()]);
    }
    await expect(page.getByTestId('tag-row')).toHaveCount(2);

    // Same name (by slug) again is refused.
    await page.getByTestId('btn-new-tag').click();
    await page.getByTestId('tag-name').fill('vip');
    await page.getByTestId('btn-save-tag').click();
    await expect(page.locator('body')).toContainText('already has a tag with this name');

    // Beta's tags don't show in the default brand.
    await data(await inBrand(page, beta.id).post('/api/tags', { name: 'Beta VIP' }));
    expect((await data(await inBrand(page, def.id).get('/api/tags'))).map((t) => t.name).sort()).toEqual(['Buyer', 'VIP']);
    expect((await data(await inBrand(page, 0).get('/api/tags'))).map((t) => t.name).sort()).toEqual(['Beta VIP', 'Buyer', 'VIP']);
  });

  test('the subscriber page adds and removes tags', async ({ page }) => {
    const sub = subs['t1@example.com'];
    await useBrand(page, def.id);
    await page.goto(`/admin/subscribers/${sub.id}`);

    const box = page.getByTestId('subscriber-tags');
    await expect(box).toContainText('No tags');
    await box.getByTestId('tag-add').selectOption({ label: 'VIP' });
    await expect(box.getByTestId('tag-chip')).toHaveText(['VIP']);
    expect(await tagNames(page, sub.id, def.id)).toEqual(['VIP']);

    await box.getByTestId('btn-remove-tag').click();
    await expect(box.getByTestId('tag-chip')).toHaveCount(0);
    expect(await tagNames(page, sub.id, def.id)).toEqual([]);
  });

  test('bulk actions tag the selection, and the filter narrows the list', async ({ page }) => {
    await useBrand(page, def.id);
    await page.goto('/admin/subscribers');

    await page.getByTestId('sub-row').filter({ hasText: 't1@example.com' }).locator('input[type=checkbox]').check();
    await page.getByTestId('sub-row').filter({ hasText: 't2@example.com' }).locator('input[type=checkbox]').check();
    await page.getByTestId('btn-bulk-actions').click();
    await page.getByTestId('btn-manage-tags').click();
    const dialog = page.locator('dialog[open]');
    await dialog.getByTestId('bulk-tags-select').selectOption({ label: 'Buyer' });
    await Promise.all([page.waitForEvent('load'), dialog.getByTestId('btn-save-bulk-tags').click()]);

    await page.getByTestId('tag-filter-select').selectOption({ label: 'Buyer' });
    await page.waitForURL(/tag_id=/);
    await expect(page.getByTestId('sub-row')).toHaveCount(2);
    await expect(page.getByTestId('tag-filter-badge')).toContainText('Buyer');

    // Remove via "select all" on the filtered list: only the filtered
    // subscribers are touched.
    const vip = (await data(await inBrand(page, def.id).get('/api/tags'))).find((t) => t.name === 'VIP');
    await data(await inBrand(page, def.id).put('/api/subscribers/tags', {
      ids: [subs['t3@example.com'].id], action: 'add', target_tag_ids: [vip.id],
    }));
    const buyer = (await data(await inBrand(page, def.id).get('/api/tags'))).find((t) => t.name === 'Buyer');
    const out = await data(await inBrand(page, def.id).put('/api/subscribers/query/tags', {
      all: true, tag_ids: [buyer.id], action: 'add', target_tag_ids: [vip.id],
    }));
    expect(out.changed).toBe(2);
    expect(await tagNames(page, subs['t3@example.com'].id, def.id)).toEqual(['VIP']);
  });

  test('a brand can only tag its own subscribers with its own tags', async ({ page }) => {
    const vip = (await data(await inBrand(page, def.id).get('/api/tags'))).find((t) => t.name === 'VIP');
    const betaVIP = (await data(await inBrand(page, beta.id).get('/api/tags')))[0];
    const betaOnly = subs['beta@example.com'];

    // Another brand's tag in a brand view: not found.
    expect((await inBrand(page, def.id).put('/api/subscribers/tags', {
      ids: [subs['t1@example.com'].id], action: 'add', target_tag_ids: [betaVIP.id],
    })).status()).toBe(404);

    // In "All brands", a subscriber outside the tag's brand is skipped.
    const out = await data(await inBrand(page, 0).put('/api/subscribers/tags', {
      ids: [betaOnly.id], action: 'add', target_tag_ids: [vip.id, betaVIP.id],
    }));
    expect(out).toEqual({ changed: 1, skipped: 1 });
    expect(await tagNames(page, betaOnly.id, 0)).toEqual(['Beta VIP']);

    // A brand view sees only its own tags on a shared subscriber.
    await data(await page.request.put('/api/subscribers/lists', {
      data: { ids: [betaOnly.id], action: 'add', target_list_ids: [1], status: 'confirmed' },
    }));
    await data(await inBrand(page, 0).put('/api/subscribers/tags', { ids: [betaOnly.id], action: 'add', target_tag_ids: [vip.id] }));
    expect(await tagNames(page, betaOnly.id, def.id)).toEqual(['VIP']);
    expect(await tagNames(page, betaOnly.id, beta.id)).toEqual(['Beta VIP']);

    // Filtering by another brand's tag is refused.
    expect((await inBrand(page, def.id).get(`/api/subscribers?tag_id=${betaVIP.id}`)).status()).toBe(404);
  });

  test('the subscriber API takes tag names', async ({ page }) => {
    const api = inBrand(page, def.id);
    const sub = await data(await api.post('/api/subscribers', {
      email: 'api-tags@example.com', name: 'API', lists: [1], tags: ['VIP', 'From API'],
    }));
    expect(await tagNames(page, sub.id, def.id)).toEqual(['From API', 'VIP']);

    // Update sets the brand's tags exactly; without "tags" they're kept.
    await data(await api.put(`/api/subscribers/${sub.id}`, {
      email: 'api-tags@example.com', name: 'API', status: 'enabled', lists: [1], tags: ['Buyer'],
    }));
    expect(await tagNames(page, sub.id, def.id)).toEqual(['Buyer']);
    await data(await api.patch(`/api/subscribers/${sub.id}`, { name: 'API 2' }));
    expect(await tagNames(page, sub.id, def.id)).toEqual(['Buyer']);

    // Tags need a brand, and a subscriber in it.
    expect((await inBrand(page, 0).post('/api/subscribers', {
      email: 'x1@example.com', name: 'X', lists: [1], tags: ['VIP'],
    })).status()).toBe(400);
    expect((await inBrand(page, beta.id).patch(`/api/subscribers/${sub.id}`, { tags: ['Beta VIP'] })).status()).toBe(400);
  });

  test('imports read a "tags" column', async ({ page }) => {
    const csv = 'email,name,tags\nimp1@example.com,Imp One,VIP|Imported\nimp2@example.com,Imp Two,\n';
    await data(await page.request.post('/api/import/subscribers', {
      headers: { 'X-Listmonk-Brand': String(def.id) },
      multipart: {
        params: JSON.stringify({ mode: 'subscribe', subscription_status: 'confirmed', delim: ',', lists: [1] }),
        file: { name: 'tags.csv', mimeType: 'text/csv', buffer: Buffer.from(csv) },
      },
    }));
    await expect.poll(async () => (await data(await inBrand(page, def.id).get('/api/import/subscribers'))).status,
      { timeout: 10000 }).toBe('finished');

    const imp1 = (await data(await page.request.get('/api/subscribers', { params: { query: "subscribers.email = 'imp1@example.com'" } }))).results[0];
    expect(await tagNames(page, imp1.id, def.id)).toEqual(['Imported', 'VIP']);
  });

  test('exports carry the brand\'s tags', async ({ page }) => {
    const sub = subs['t1@example.com'];
    const vip = await data(await inBrand(page, def.id).post('/api/tags', { name: 'Export VIP' }));
    await data(await inBrand(page, def.id).put('/api/subscribers/tags', { ids: [sub.id], action: 'add', target_tag_ids: [vip.id] }));

    // CSV: a "tags" column, names in a brand, "brand:name" in "All brands".
    const inDef = await (await inBrand(page, def.id).get(`/api/subscribers/export?id=${sub.id}`)).text();
    expect(inDef.split('\n')[0]).toMatch(/,tags$/);
    expect(inDef).toContain('Export VIP');
    expect(inDef).not.toContain(`${def.slug}:Export VIP`);
    const all = await (await inBrand(page, 0).get(`/api/subscribers/export?id=${sub.id}`)).text();
    expect(all).toContain(`${def.slug}:Export VIP`);

    // The data export lists them with how they were added.
    const exp = await (await inBrand(page, def.id).get(`/api/subscribers/${sub.id}/export`)).json();
    expect(exp.tags.map((t) => t.name)).toContain('Export VIP');
    expect(exp.tags.find((t) => t.name === 'Export VIP').source).toBe('manual');
    // Another brand's export doesn't show them.
    const inBeta = await inBrand(page, beta.id).get(`/api/subscribers/${subs['beta@example.com'].id}/export`);
    expect((await inBeta.json()).tags.map((t) => t.name)).not.toContain('Export VIP');
  });

  test('public forms only apply the brand\'s public tags', async ({ page }) => {
    const optin = (await data(await page.request.get('/api/lists?per_page=all'))).results.find((l) => l.name === 'Opt-in list');
    const res = await page.request.post('/api/public/subscription', {
      data: { email: 'form-tags@example.com', list_uuids: [optin.uuid], tags: ['Buyer', 'VIP', 'Beta VIP', 'Unknown'] },
    });
    expect(res.ok()).toBeTruthy();

    // "Opt-in list" is double opt-in: the tags are held until the subscriber
    // confirms, so submitting someone else's address can't tag them.
    const sub = (await data(await page.request.get('/api/subscribers', { params: { query: "subscribers.email = 'form-tags@example.com'" } }))).results[0];
    expect(await tagNames(page, sub.id, 0)).toEqual([]);

    const confirmed = await page.request.post(signedURL(`/subscription/optin/${sub.uuid}?l=${optin.uuid}`), { form: { confirm: 'true' } });
    expect(confirmed.ok()).toBeTruthy();
    expect(await tagNames(page, sub.id, 0)).toEqual(['Buyer']);
    expect((await data(await inBrand(page, def.id).get('/api/tags'))).map((t) => t.name)).not.toContain('Unknown');
  });

  test('tags are renamed, merged and deleted', async ({ page }) => {
    await useBrand(page, def.id);
    await page.goto(TAGS);

    // Rename "Imported" to "Imported 2025".
    const row = (name) => page.getByTestId('tag-row').filter({
      has: page.getByTestId('tag-chip').filter({ hasText: new RegExp(`^${name}$`) }),
    });
    await row('Imported').locator('.more').click();
    await row('Imported').getByTestId('btn-edit-tag').click();
    await page.getByTestId('tag-name').fill('Imported 2025');
    await Promise.all([page.waitForEvent('load'), page.getByTestId('btn-save-tag').click()]);
    await expect(row('Imported 2025')).toHaveCount(1);

    // Merge it into VIP.
    await row('Imported 2025').locator('.more').click();
    await row('Imported 2025').getByTestId('btn-merge-tag').click();
    await page.locator('dialog[open]').getByTestId('merge-into').selectOption({ label: 'VIP' });
    await Promise.all([page.waitForEvent('load'), page.locator('dialog[open]').getByTestId('btn-merge').click()]);
    await expect(row('Imported 2025')).toHaveCount(0);

    // Delete "From API".
    await row('From API').locator('.more').click();
    await row('From API').getByTestId('btn-delete-tag').click();
    await Promise.all([page.waitForEvent('load'), page.locator('dialog[open] [data-confirm-ok]').click()]);
    await expect(row('From API')).toHaveCount(0);
  });
});
