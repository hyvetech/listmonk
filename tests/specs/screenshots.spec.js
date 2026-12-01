import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test, expect } from '@playwright/test';
import { resetDB } from '../helpers.js';

// Screenshots of the fork's features for the README, taken on sample data:
//   SCREENSHOTS=1 npx playwright test screenshots
// They're written to docs/screenshots/ (light theme) and
// docs/screenshots/dark/ (dark theme). Skipped in normal test runs.

const BASE = process.env.LISTMONK_URL || 'http://localhost:9000';
const OUT = fileURLToPath(new URL('../../docs/screenshots/', import.meta.url));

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

async function shot(page, dir, name) {
  await page.waitForLoadState('networkidle');
  await page.screenshot({ path: join(dir, `${name}.png`), fullPage: false });
}

test.describe.configure({ mode: 'serial' });

test.describe('README screenshots', () => {
  test.skip(!process.env.SCREENSHOTS, 'set SCREENSHOTS=1 to take the README screenshots');

  const s = {};

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser);
    mkdirSync(join(OUT, 'dark'), { recursive: true });
  });

  test('seed sample data', async ({ page }) => {
    test.setTimeout(180000);

    // Individual tracking on, as a real automation setup has it (and no
    // "tracking is off" warnings in the pictures). Saving settings reloads
    // the app.
    const set = await data(await page.request.get('/api/settings'));
    await data(await page.request.put('/api/settings', { data: { ...set, 'privacy.individual_tracking': true } }));
    // Wait for the restart to begin (listmonk forces it within 3s), then end.
    const up = async () => {
      try { return (await page.request.get('/api/health', { timeout: 1000 })).ok(); } catch { return false; }
    };
    for (let t = 0; t < 3000 && await up(); t += 100) await page.waitForTimeout(100);
    await expect.poll(up, { timeout: 30000 }).toBe(true);

    // Two brands; the install's default brand becomes the first.
    const def = (await data(await page.request.get('/api/brands')))[0];
    s.acme = await data(await page.request.put(`/api/brands/${def.id}`, {
      data: {
        name: 'Acme Coffee', slug: def.slug, root_url: def.root_url, site_url: 'https://acme.example',
        from_addresses: ['Acme Coffee <hello@acme.example>'], footer: 'Acme Coffee Roasters\n12 Bean Street, Springfield',
      },
    }));
    s.north = await data(await page.request.post('/api/brands', {
      data: { name: 'Northwind Books', root_url: 'https://mail.northwind.example', from_addresses: ['Northwind <news@northwind.example>'] },
    }));

    const acme = inBrand(page, s.acme.id);
    const lists = (await data(await acme.get('/api/lists?minimal=true&per_page=all'))).results;
    s.list = lists[0];
    await data(await inBrand(page, s.north.id).post('/api/lists', { name: 'Northwind readers', type: 'public', optin: 'single' }));

    // Tags.
    s.tags = {};
    for (const [name, color] of [['Prospect', '#2563eb'], ['Clicked offer', '#d97706'], ['Customer', '#16a34a'], ['VIP', '#9333ea']]) {
      s.tags[name] = await data(await acme.post('/api/tags', { name, color }));
    }

    // Subscribers.
    s.subs = [];
    for (const [email, name] of [['ada@example.com', 'Ada Lovelace'], ['grace@example.com', 'Grace Hopper'],
      ['alan@example.com', 'Alan Turing'], ['edsger@example.com', 'Edsger Dijkstra'], ['barbara@example.com', 'Barbara Liskov']]) {
      s.subs.push(await data(await acme.post('/api/subscribers', {
        email, name, status: 'enabled', lists: [s.list.id], preconfirm_subscriptions: true,
      })));
    }
    await data(await acme.put('/api/subscribers/tags', { ids: s.subs.map((x) => x.id), action: 'add', target_tag_ids: [s.tags.Prospect.id] }));

    // A welcome sequence with three e-mails and a goal.
    s.seq = await data(await acme.post('/api/sequences', { name: 'Welcome series', list_id: s.list.id, trigger: 'on_subscribe' }));
    for (const [i, subject] of ['Welcome to Acme Coffee', 'How we roast our beans', '20% off your first bag'].entries()) {
      await data(await acme.post(`/api/sequences/${s.seq.id}/steps`, { subject, delay_value: i === 0 ? 0 : 2, delay_unit: 'days' }));
    }
    const q = await data(await acme.get(`/api/sequences/${s.seq.id}`));
    for (const st of q.steps) {
      const c = await data(await acme.get(`/api/campaigns/${st.campaign_id}`));
      await data(await acme.put(`/api/campaigns/${c.id}`, {
        ...c, lists: [s.list.id], from_email: 'Acme Coffee <hello@acme.example>',
        body: `<p>Hi {{ .Subscriber.FirstName }},</p><p>${c.subject}.</p><p><a href="https://acme.example/shop">Visit the shop</a></p>`,
      }));
    }
    await data(await acme.put(`/api/sequences/${s.seq.id}`, {
      ...q, goal: { type: 'has_tag', tag_id: s.tags.Customer.id }, stop_on_goal: true,
    }));
    await data(await acme.put(`/api/sequences/${s.seq.id}/status`, { status: 'active' }));
    await data(await acme.post(`/api/sequences/${s.seq.id}/enrollments`, { subscriber_ids: s.subs.map((x) => x.id) }));

    // A follow-up sequence and the rules between them.
    s.offer = await data(await acme.post('/api/sequences', { name: 'Offer follow-up', list_id: s.list.id, trigger: 'manual' }));
    await data(await acme.post(`/api/sequences/${s.offer.id}/steps`, { subject: 'Still thinking it over?', delay_value: 1, delay_unit: 'days' }));
    s.rule = await data(await acme.post('/api/rules', {
      name: 'Clicked the offer: follow up', enabled: true, trigger_type: 'tag_added', trigger_tag_id: s.tags['Clicked offer'].id,
      actions: [{ type: 'stop_sequence', sequence_id: s.seq.id }, { type: 'enroll_in_sequence', sequence_id: s.offer.id }],
    }));
    await data(await acme.post('/api/rules', {
      name: 'Customers become VIPs', enabled: true, trigger_type: 'tag_added', trigger_tag_id: s.tags.Customer.id,
      actions: [{ type: 'add_tag', tag_id: s.tags.VIP.id }, { type: 'stop_sequence', sequence_id: s.offer.id }],
    }));

    // Behaviour after the rules exist, so they fire: two clicked the offer,
    // one bought. Wait for the automation worker to run the rules.
    await data(await acme.put('/api/subscribers/tags', { ids: [s.subs[0].id, s.subs[1].id], action: 'add', target_tag_ids: [s.tags['Clicked offer'].id] }));
    await data(await acme.put('/api/subscribers/tags', { ids: [s.subs[0].id], action: 'add', target_tag_ids: [s.tags.Customer.id] }));
    await expect.poll(async () => (await data(await acme.get(`/api/subscribers/${s.subs[0].id}/automations`))).rule_runs.length,
      { timeout: 120000, intervals: [2000] }).toBeGreaterThan(1);
  });

  test.beforeEach(async ({ page }) => {
    if (s.acme) {
      await page.context().addCookies([{ name: 'lm_brand', value: String(s.acme.id), url: BASE }]);
    }
  });

  for (const theme of ['light', 'dark']) {
    test(`take the screenshots (${theme} theme)`, async ({ page }) => {
      // The admin follows the system theme unless one is picked.
      await page.emulateMedia({ colorScheme: theme });
      const dir = theme === 'dark' ? join(OUT, 'dark') : OUT;

      await page.goto('/admin/automations/sequences');
      await shot(page, dir, 'sequences');

      await page.goto(`/admin/automations/sequences/${s.seq.id}`);
      await shot(page, dir, 'sequence-builder');

      await page.goto(`/admin/automations/sequences/${s.seq.id}/report`);
      await shot(page, dir, 'sequence-report');

      await page.goto(`/admin/automations/rules/${s.rule.id}`);
      await shot(page, dir, 'rule');

      await page.goto('/admin/automations/funnel-map');
      await page.locator('svg').first().waitFor();
      await shot(page, dir, 'funnel-map');

      await page.goto(`/admin/subscribers/${s.subs[0].id}`);
      await page.getByTestId('sub-events').getByTestId('sub-event').first().waitFor();
      await page.getByTestId('subscriber-automations').scrollIntoViewIfNeeded();
      await shot(page, dir, 'subscriber');

      await page.goto('/admin/subscribers/tags');
      await shot(page, dir, 'tags');

      await page.goto(`/admin/settings/brands/${s.north.id}`);
      await shot(page, dir, 'brand');

      await page.goto('/admin');
      await shot(page, dir, 'dashboard');
    });
  }
});
