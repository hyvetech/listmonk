import { test, expect } from '@playwright/test';
import { resetDB } from '../helpers.js';

// Fork Phase 6: conditions (the condition builder and the subscribers
// filter). The evaluator itself is covered by Go tests
// (internal/conditions).

const BASE = process.env.LISTMONK_URL || 'http://localhost:9000';
const BETA = { name: 'Beta', root_url: 'https://mail.beta.test', from_addresses: ['Beta <hi@beta.test>'] };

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

test.describe('Conditions', () => {
  let def;
  let beta;
  let vip;
  let betaTag;

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  async function setup(page) {
    if (def) return;
    def = (await data(await page.request.get('/api/brands')))[0];
    beta = await data(await page.request.post('/api/brands', { data: BETA }));
    const api = inBrand(page, def.id);
    vip = await data(await api.post('/api/tags', { name: 'VIP' }));
    betaTag = await data(await inBrand(page, beta.id).post('/api/tags', { name: 'Beta tag' }));

    const subs = [];
    for (const [email, attribs] of [['c1@example.com', { plan: { tier: 'gold' }, age: 40 }],
      ['c2@example.com', { plan: { tier: 'free' }, age: 20 }], ['c3@example.com', {}]]) {
      subs.push(await data(await api.post('/api/subscribers', { email, name: email, lists: [1], attribs })));
    }
    await data(await api.put('/api/subscribers/tags', { ids: [subs[0].id, subs[1].id], action: 'add', target_tag_ids: [vip.id] }));
  }

  test.beforeEach(async ({ page }) => {
    await setup(page);
  });

  const preview = async (page, brandID, condition) => inBrand(page, brandID).post('/api/conditions/preview', { condition });

  test('preview counts the brand\'s matching subscribers', async ({ page }) => {
    const out = await data(await preview(page, def.id, {
      all: [{ type: 'has_tag', tag_id: vip.id }, { type: 'attribute', key: 'age', op: 'gt', value: 30 }],
    }));
    expect(out.total).toBe(1);
    expect(out.results.map((s) => s.email)).toEqual(['c1@example.com']);

    // Another brand's tag is unknown here; conditions need a brand.
    expect((await preview(page, def.id, { type: 'has_tag', tag_id: betaTag.id })).status()).toBe(400);
    expect((await preview(page, 0, { all: [] })).status()).toBe(400);
    // Malformed conditions are refused.
    expect((await preview(page, def.id, { type: 'attribute', key: 'x;y', op: 'eq', value: 1 })).status()).toBe(400);
  });

  test('subscriber search and bulk actions take a condition', async ({ page }) => {
    const cond = JSON.stringify({ type: 'attribute', key: 'plan.tier', op: 'eq', value: 'gold' });
    const res = await data(await inBrand(page, def.id).get(`/api/subscribers?cond=${encodeURIComponent(cond)}`));
    expect(res.results.map((s) => s.email)).toEqual(['c1@example.com']);

    // "Select all" with the condition only touches matching subscribers.
    const out = await data(await inBrand(page, def.id).put('/api/subscribers/query/tags', {
      all: true, cond: JSON.parse(cond), action: 'remove', target_tag_ids: [vip.id],
    }));
    expect(out.changed).toBe(1);
    await data(await inBrand(page, def.id).put('/api/subscribers/query/tags', {
      all: true, cond: JSON.parse(cond), action: 'add', target_tag_ids: [vip.id],
    }));
  });

  test('the builder filters the subscribers page', async ({ page }) => {
    await page.context().addCookies([{ name: 'lm_brand', value: String(def.id), url: BASE }]);
    await page.goto('/admin/subscribers');

    await page.getByTestId('btn-cond-filter').click();
    const dialog = page.locator('dialog[open]');
    await dialog.getByTestId('btn-add-condition').click();
    await dialog.getByTestId('cond-type').selectOption('has_tag');
    await dialog.getByTestId('cond-tag').selectOption({ label: 'VIP' });
    await dialog.getByTestId('btn-add-condition').click();
    await dialog.getByTestId('cond-type').nth(1).selectOption('attribute');
    await dialog.getByTestId('cond-key').fill('age');
    await dialog.getByTestId('cond-op').selectOption('lt');
    await dialog.getByTestId('cond-value').fill('30');

    await dialog.getByTestId('btn-cond-preview').click();
    await expect(dialog.getByTestId('cond-preview')).toContainText('1 subscriber');

    await Promise.all([page.waitForURL(/cond=/), dialog.getByTestId('btn-cond-apply').click()]);
    await expect(page.getByTestId('sub-row')).toHaveCount(1);
    await expect(page.getByTestId('sub-row')).toContainText('c2@example.com');
    await expect(page.getByTestId('cond-filter-badge')).toBeVisible();

    // Reopening shows the condition; opens get the "unreliable" note.
    await page.getByTestId('btn-cond-filter').click();
    await expect(dialog.getByTestId('cond-row')).toHaveCount(2);
    await dialog.getByTestId('btn-add-condition').click();
    await dialog.getByTestId('cond-type').nth(2).selectOption('opened');
    await expect(dialog.getByTestId('cond-opens-unreliable')).toBeVisible();
  });

  test('the filter needs a brand', async ({ page }) => {
    await page.context().clearCookies({ name: 'lm_brand' });
    await page.goto('/admin/subscribers');
    await expect(page.getByTestId('btn-cond-filter')).toHaveCount(0);
  });
});
