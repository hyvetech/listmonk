import { test, expect } from '@playwright/test';
import { openMenu, confirm, resetDB, clearMail, getMail, mailHeader } from '../helpers.js';

const BRANDS = '/admin/settings/brands';

function brandRow(page, name) {
  const rows = page.getByTestId('brand-row');
  return name ? rows.filter({ hasText: name }) : rows;
}

// Run `action` and wait for the brands API response.
async function withBrandAPI(page, method, action) {
  const [res] = await Promise.all([
    page.waitForResponse((r) => /\/api\/brands(\/|\?|$)/.test(r.url()) && r.request().method() === method),
    action(),
  ]);
  return res;
}

async function addFrom(page, address) {
  const input = page.getByTestId('brand-from');
  await input.fill(address);
  await input.press('Enter');
}

test.describe.configure({ mode: 'serial' });

test.describe('Brands', () => {
  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
  });

  test('shows the default brand created from the install settings', async ({ page }) => {
    await page.goto(BRANDS);

    await expect(brandRow(page)).toHaveCount(1);
    const row = brandRow(page, 'Mailing list');
    await expect(row).toContainText('http://localhost:9000');
    // Both sample lists belong to it.
    await expect(row.locator('td[data-label="Lists"]')).toHaveText('2');

    // The last brand can't be deleted.
    await openMenu(row);
    await expect(row.getByTestId('btn-delete')).toHaveCount(0);

    // No admin URL yet: the admin shares the default brand's host.
    await expect(page.getByTestId('single-host-notice')).toBeVisible();
  });

  test('has an admin URL setting', async ({ page }) => {
    await page.goto('/admin/settings');
    // Wait until the form is bound to the loaded settings before checking
    // the (empty) admin URL. Saving one would move the admin off localhost.
    await expect(page.locator('input[name="app.root_url"]')).toHaveValue('http://localhost:9000');
    await expect(page.getByTestId('admin-url')).toBeVisible();
    await expect(page.getByTestId('admin-url')).toHaveValue('');
  });

  test('creates a brand and shows its DNS and SMTP routing', async ({ page }) => {
    await page.goto(`${BRANDS}/new`);
    await page.getByTestId('brand-name').fill('Beta Co');
    await page.getByTestId('brand-root-url').fill('https://mail.beta.test/');
    await addFrom(page, 'Beta <hi@beta.test>');

    const res = await withBrandAPI(page, 'POST', () => page.getByTestId('btn-save').click());
    expect(res.ok()).toBeTruthy();
    await page.waitForURL(/\/admin\/settings\/brands\/\d+$/);

    // Slug is derived and the root URL normalised.
    await expect(page.getByTestId('brand-slug')).toHaveValue('beta-co');
    await expect(page.getByTestId('brand-root-url')).toHaveValue('https://mail.beta.test');

    const dns = page.getByTestId('brand-dns');
    await expect(dns).toContainText('CNAME');
    await expect(dns).toContainText('mail.beta.test');
    await expect(dns).toContainText('localhost');

    const smtp = page.getByTestId('brand-smtp');
    await expect(smtp).toContainText('hi@beta.test');
    await expect(smtp).toContainText('Default pool');
  });

  test('rejects a host already used by another brand', async ({ page }) => {
    await page.goto(`${BRANDS}/new`);
    await page.getByTestId('brand-name').fill('Gamma');
    await page.getByTestId('brand-root-url').fill('https://MAIL.beta.test:8443');

    const res = await withBrandAPI(page, 'POST', () => page.getByTestId('btn-save').click());
    expect(res.status()).toBe(400);
    await expect(page.getByText('is already used by another brand').first()).toBeVisible();
  });

  test('edits a brand', async ({ page }) => {
    await page.goto(BRANDS);
    await brandRow(page, 'Beta Co').locator('a.avatar-label').click();

    // The slug is fixed after creation.
    await expect(page.getByTestId('brand-slug')).toHaveAttribute('readonly', '');

    await page.getByTestId('brand-name').fill('Beta Company');
    await page.locator('textarea[name="footer"]').fill('1 Beta Way, Springfield');
    const res = await withBrandAPI(page, 'PUT', () => page.getByTestId('btn-save').click());
    expect(res.ok()).toBeTruthy();

    // Saving reloads the page and shows a toast; wait for it before asserting.
    await expect(page.getByText('"Beta Company" updated')).toBeVisible();
    await expect(page.getByTestId('brand-name')).toHaveValue('Beta Company');
    await expect(page.locator('textarea[name="footer"]')).toHaveValue('1 Beta Way, Springfield');
  });

  test('requires a brand when creating a list with more than one brand', async ({ page }) => {
    const res = await page.request.post('/api/lists', { data: { name: 'No brand', type: 'public', optin: 'single' } });
    expect(res.status()).toBe(400);
    expect((await res.json()).message).toContain('Select a brand');
  });

  test('sends one opt-in e-mail per brand, with its own From, URLs and lists', async ({ page }) => {
    const { data: all } = await (await page.request.get('/api/brands')).json();
    const beta = all.find((b) => b.name === 'Beta Company');

    const { data: betaList } = await (await page.request.post('/api/lists', {
      data: { name: 'Beta news', type: 'public', optin: 'double', brand_id: beta.id },
    })).json();
    const { data: lists } = await (await page.request.get('/api/lists?per_page=all')).json();
    const defaultOptin = lists.results.find((l) => l.name === 'Opt-in list');

    await clearMail();
    const sub = await page.request.post('/api/subscribers', {
      data: { email: 'both@example.com', name: 'Both', status: 'enabled', lists: [betaList.id, defaultOptin.id] },
    });
    expect(sub.ok()).toBeTruthy();

    // Only this subscriber's mail (other specs' mail may still arrive).
    const toBoth = async () => (await getMail()).filter((m) => m.Content.Headers.To[0].includes('both@example.com'));
    await expect.poll(async () => (await toBoth()).length, { timeout: 10000 }).toBe(2);
    // Undo quoted-printable soft breaks and escapes.
    const decode = (m) => m.Content.Body.replace(/=\r?\n/g, '')
      .replace(/=([0-9A-F]{2})/g, (_, h) => String.fromCharCode(parseInt(h, 16)));
    const mails = await toBoth();
    const betaMail = mails.find((m) => m.Content.Headers.From[0].includes('hi@beta.test'));
    const defMail = mails.find((m) => !m.Content.Headers.From[0].includes('hi@beta.test'));
    expect(betaMail).toBeTruthy();
    expect(defMail).toBeTruthy();

    const betaBody = decode(betaMail);
    expect(betaBody).toContain('https://mail.beta.test/subscription/optin/');
    expect(betaBody).toContain('Beta news');
    expect(betaBody).not.toContain('Opt-in list');
    expect(betaBody).not.toContain('localhost:9000');
    expect(mailHeader(betaMail, 'List-Unsubscribe')).toContain('<https://mail.beta.test/');

    const defBody = decode(defMail);
    expect(defBody).toContain('http://localhost:9000/subscription/optin/');
    expect(defBody).toContain('Opt-in list');
    expect(defBody).not.toContain('Beta news');
    expect(defBody).not.toContain('mail.beta.test');

    // Clean up so the brand can be deleted later.
    expect((await page.request.delete(`/api/lists/${betaList.id}`)).ok()).toBeTruthy();
  });

  test('blocks deleting a brand that has lists, then deletes it once empty', async ({ page }) => {
    const { data: all } = await (await page.request.get('/api/brands')).json();
    const beta = all.find((b) => b.name === 'Beta Company');

    const created = await page.request.post('/api/lists', {
      data: { name: 'Beta list', type: 'public', optin: 'single', brand_id: beta.id },
    });
    expect(created.ok()).toBeTruthy();
    const { data: list } = await created.json();
    expect(list.brand_id).toBe(beta.id);

    // A campaign can't mix lists of two brands.
    const { data: lists } = await (await page.request.get('/api/lists?per_page=all')).json();
    const defaultList = lists.results.find((l) => l.name === 'Default list');
    const mixed = await page.request.post('/api/campaigns', {
      data: {
        name: 'Mixed', subject: 'Hi', lists: [defaultList.id, list.id], from_email: 'Beta <hi@beta.test>',
        content_type: 'richtext', body: 'Hello', messenger: 'email',
      },
    });
    expect(mixed.status()).toBe(400);
    expect((await mixed.json()).message).toContain('same brand');

    // No delete action while the brand has lists, and the API refuses too.
    await page.goto(BRANDS);
    await openMenu(brandRow(page, 'Beta Company'));
    await expect(brandRow(page, 'Beta Company').getByTestId('btn-delete')).toHaveCount(0);
    const blocked = await page.request.delete(`/api/brands/${beta.id}`);
    expect(blocked.status()).toBe(400);

    expect((await page.request.delete(`/api/lists/${list.id}`)).ok()).toBeTruthy();

    await page.goto(BRANDS);
    const row = brandRow(page, 'Beta Company');
    await openMenu(row);
    await row.getByTestId('btn-delete').click();
    const res = await withBrandAPI(page, 'DELETE', () => confirm(page));
    expect(res.ok()).toBeTruthy();
    await expect(brandRow(page)).toHaveCount(1);
  });
});
