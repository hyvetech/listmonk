import { test, expect } from '@playwright/test';
import { resetDB, clearMail, getMail, psql, signedURL } from '../helpers.js';

// Fork Phase 4: public pages on brand hosts. The default brand is served on
// LISTMONK_URL's host (localhost); a second brand, Beta, on 127.0.0.1 with
// the same port. LISTMONK_URL must not itself use 127.0.0.1.
//
// Subscriber links are signed (security.signed_links is on in a new
// install): specs open them through signedURL, as the e-mails would.

const BASE = new URL(process.env.LISTMONK_URL || 'http://localhost:9000');
if (BASE.hostname === '127.0.0.1') throw new Error('brand-public.spec.js: LISTMONK_URL must not use 127.0.0.1 (the second brand\'s host)');
const B = Object.assign(new URL(BASE.origin), { hostname: '127.0.0.1' }).origin;
const BETA = {
  name: 'Beta', root_url: B, site_url: 'https://beta.example.com', from_addresses: ['Beta <hi@beta.test>'],
};
const DUMMY = '00000000-0000-0000-0000-000000000000';

async function data(res) {
  expect(res.ok(), await res.text()).toBeTruthy();
  return (await res.json()).data;
}

// Undo quoted-printable soft breaks and escapes in a MailHog body.
function decode(m) {
  return m.Content.Body.replace(/=\r?\n/g, '')
    .replace(/=([0-9A-F]{2})/g, (_, h) => String.fromCharCode(parseInt(h, 16)));
}

// Serial: later tests build on the subscribers earlier ones create.
test.describe.configure({ mode: 'serial' });

test.describe('Brand public pages', () => {
  let beta;
  let aList; // The default brand's public double opt-in list ("Opt-in list").
  let bList; // Beta's public double opt-in list.
  let bSingle; // Beta's public single opt-in list.
  let bCamp;
  let A; // The default brand's root URL (app.root_url at install).

  test.beforeAll(async ({ browser }) => {
    await resetDB(browser, { publicAPI: true }); // fork: specs post to /api/public/subscription
  });

  async function setup(page) {
    if (beta) return;
    A = (await data(await page.request.get('/api/brands')))[0].root_url;
    beta = await data(await page.request.post('/api/brands', { data: BETA }));
    const headers = { 'X-Listmonk-Brand': String(beta.id) };
    bList = await data(await page.request.post('/api/lists', { headers, data: { name: 'Beta news', type: 'public', optin: 'double' } }));
    bSingle = await data(await page.request.post('/api/lists', { headers, data: { name: 'Beta deals', type: 'public', optin: 'single' } }));
    aList = (await data(await page.request.get('/api/lists?per_page=all'))).results.find((l) => l.name === 'Opt-in list');
    bCamp = await data(await page.request.post('/api/campaigns', {
      headers,
      data: {
        name: 'Beta camp', subject: 'Beta subject', lists: [bList.id], from_email: 'Beta <hi@beta.test>',
        content_type: 'html', body: '<p>Hello beta</p>', messenger: 'email',
      },
    }));
  }

  // The subscriber's subscriptions as { listName: status }.
  async function subscriptions(page, email) {
    const res = await data(await page.request.get('/api/subscribers', { params: { query: `subscribers.email = '${email}'` } }));
    const sub = res.results[0];
    return sub && { sub, lists: Object.fromEntries(sub.lists.map((l) => [l.name, l.subscription_status])) };
  }

  // A public subscription that must succeed.
  async function subscribe(page, origin, body) {
    const res = await page.request.post(`${origin}/api/public/subscription`, { data: body });
    expect(res.ok(), await res.text()).toBeTruthy();
  }

  test.beforeEach(async ({ page }) => {
    await setup(page);
  });

  test('each host lists only its brand\'s public lists', async ({ page }) => {
    const names = async (origin) => (await (await page.request.get(`${origin}/api/public/lists`)).json()).map((l) => l.name);
    expect(await names(A)).toEqual(['Opt-in list']);
    expect((await names(B)).sort()).toEqual(['Beta deals', 'Beta news']);

    await page.goto(`${B}/subscription/form`);
    await expect(page.locator('ul.lists input[type=checkbox]')).toHaveCount(2);
    await expect(page.locator('body')).not.toContainText('Opt-in list');
  });

  test('the landing page redirects to the brand\'s website', async ({ page }) => {
    const res = await page.request.get(`${B}/`, { maxRedirects: 0 });
    expect(res.status()).toBe(302);
    expect(res.headers().location).toBe(BETA.site_url);
  });

  test('subscribing only accepts the brand\'s lists and never reveals an existing e-mail', async ({ page }) => {
    await clearMail();
    const sub = (origin, body) => page.request.post(`${origin}/api/public/subscription`, { data: body });

    // Another brand's list UUID is dropped like an unknown one.
    for (const uuid of [aList.uuid, '11111111-1111-1111-1111-111111111111']) {
      const res = await sub(B, { email: 'x@example.com', list_uuids: [uuid] });
      expect(res.status()).toBe(400);
    }

    // New on Beta (with the default brand's list mixed in, which is dropped).
    let res = await sub(B, { email: 'shared@example.com', name: 'Original', list_uuids: [bList.uuid, aList.uuid] });
    expect(await res.json()).toEqual({ data: { has_optin: true } });

    // Existing (via Beta) on the default brand: same response as a new
    // address, and the name is kept.
    const existing = await (await sub(A, { email: 'shared@example.com', name: 'Changed', list_uuids: [aList.uuid] })).json();
    const fresh = await (await sub(A, { email: 'fresh@example.com', name: 'Fresh', list_uuids: [aList.uuid] })).json();
    expect(existing).toEqual(fresh);

    const s = await subscriptions(page, 'shared@example.com');
    expect(s.sub.name).toBe('Original');
    expect(s.lists).toEqual({ 'Beta news': 'unconfirmed', 'Opt-in list': 'unconfirmed' });

    // One opt-in e-mail per brand, each with only that brand's list.
    await expect.poll(async () => (await getMail()).filter((m) => m.Content.Headers.To[0].includes('shared@')).length,
      { timeout: 10000 }).toBe(2);
    const mails = (await getMail()).filter((m) => m.Content.Headers.To[0].includes('shared@'));
    expect(mails).toHaveLength(2);
    const betaMail = mails.find((m) => m.Content.Headers.From[0].includes('hi@beta.test'));
    const defMail = mails.find((m) => !m.Content.Headers.From[0].includes('hi@beta.test'));
    expect(decode(betaMail)).toContain('Beta news');
    expect(decode(betaMail)).not.toContain('Opt-in list');
    expect(decode(betaMail)).toContain(`${B}/subscription/`);
    expect(decode(defMail)).toContain('Opt-in list');
    expect(decode(defMail)).not.toContain('Beta news');

    // A blocklisted address gets the same response and no subscription.
    await data(await page.request.post('/api/subscribers', { data: { email: 'blocked@example.com', name: 'B', status: 'blocklisted', lists: [] } }));
    res = await sub(B, { email: 'blocked@example.com', list_uuids: [bList.uuid] });
    expect(await res.json()).toEqual({ data: { has_optin: true } });
    expect((await subscriptions(page, 'blocked@example.com')).lists).toEqual({});
  });

  test('opt-in confirmation only confirms the host brand\'s lists', async ({ page }) => {
    const { sub } = await subscriptions(page, 'shared@example.com');

    // Asking for Beta's list on the default brand's host confirms nothing.
    await page.goto(signedURL(`${A}/subscription/optin/${sub.uuid}?l=${bList.uuid}&confirm=true`));
    await expect(page.locator('body')).toContainText('No subscriptions');

    // A link with both brands' lists confirms only the host brand's.
    const both = signedURL(`${A}/subscription/optin/${sub.uuid}?l=${aList.uuid}&l=${bList.uuid}`);
    expect((await page.request.post(both, { form: { confirm: 'true' } })).ok()).toBeTruthy();
    expect((await subscriptions(page, 'shared@example.com')).lists)
      .toEqual({ 'Beta news': 'unconfirmed', 'Opt-in list': 'confirmed' });

    // A subscriber who isn't in the brand is unknown there.
    const fresh = (await subscriptions(page, 'fresh@example.com')).sub;
    expect((await page.request.get(signedURL(`${B}/subscription/optin/${fresh.uuid}`))).status()).toBe(404);
  });

  test('subscriber links need a valid signature on every host', async ({ page }) => {
    const { sub } = await subscriptions(page, 'shared@example.com');
    const url = `${B}/subscription/${bCamp.uuid}/${sub.uuid}`;
    expect((await page.request.get(url)).status()).toBe(403);
    expect((await page.request.get(`${signedURL(url)}x`)).status()).toBe(403);
    expect((await page.request.get(signedURL(url))).status()).toBe(200);

    // Export and wipe need the e-mailed management link, not just a signature.
    expect((await page.request.post(signedURL(`${B}/subscription/export/${sub.uuid}`))).status()).toBe(403);
  });

  test('campaign, link, pixel and preference URLs 404 on another brand\'s host', async ({ page }) => {
    const { sub } = await subscriptions(page, 'shared@example.com');
    for (const path of [`/campaign/${bCamp.uuid}/${sub.uuid}`, `/campaign/${bCamp.uuid}/${sub.uuid}/px.png`,
      `/subscription/${bCamp.uuid}/${sub.uuid}`]) {
      expect((await page.request.get(signedURL(`${A}${path}`))).status(), path).toBe(404);
      expect((await page.request.get(signedURL(`${B}${path}`))).status(), path).toBe(200);
    }

    // The dummy campaign (opt-in e-mails) only opens the unsubscribe page.
    expect((await page.request.get(signedURL(`${B}/campaign/${DUMMY}/${sub.uuid}`))).status()).toBe(404);

    // A subscriber who isn't in the brand gets no campaign page or pixel,
    // and the 404 page reads as for an unknown UUID.
    const fresh = (await subscriptions(page, 'fresh@example.com')).sub;
    expect((await page.request.get(signedURL(`${B}/campaign/${bCamp.uuid}/${fresh.uuid}`))).status()).toBe(404);
    expect((await page.request.get(`${B}/campaign/${bCamp.uuid}/${fresh.uuid}/px.png`)).status()).toBe(404);
    const unknownUUID = '99999999-9999-9999-9999-999999999999';
    const otherRes = await page.request.get(signedURL(`${B}/subscription/optin/${fresh.uuid}`));
    const unknownRes = await page.request.get(signedURL(`${B}/subscription/optin/${unknownUUID}`));
    expect(otherRes.status()).toBe(404);
    expect(unknownRes.status()).toBe(404);
    const scrub = (t, uuid) => t.replaceAll(uuid, 'X').replace(/sig=[\w-]+/g, 'sig=S');
    expect(scrub(await otherRes.text(), fresh.uuid)).toBe(scrub(await unknownRes.text(), unknownUUID));
  });

  test('preferences and "unsubscribe from all" stay within the brand', async ({ page }) => {
    const { sub } = await subscriptions(page, 'shared@example.com');
    await subscribe(page, B, { email: 'shared@example.com', list_uuids: [bSingle.uuid] });

    // Beta's preferences page (the e-mailed link) shows only Beta's lists.
    const manage = signedURL(`${B}/subscription/${bCamp.uuid}/${sub.uuid}?manage=true`, { auth: true });
    await page.goto(manage);
    await expect(page.locator('ul.lists input')).toHaveCount(2);
    await expect(page.locator('body')).not.toContainText('Opt-in list');

    // "Unsubscribe from all" on Beta: every Beta list, nothing else, and
    // never the global blocklist.
    await page.goto(manage);
    await page.locator('#privacy-blocklist').check();
    await page.locator('#btn-unsub').click();

    const s = await subscriptions(page, 'shared@example.com');
    expect(s.sub.status).toBe('enabled');
    expect(s.lists).toEqual({ 'Beta news': 'unsubscribed', 'Beta deals': 'unsubscribed', 'Opt-in list': 'confirmed' });
  });

  test('the opt-in e-mail\'s unsubscribe link only touches the brand\'s unconfirmed lists', async ({ page }) => {
    await subscribe(page, B, { email: 'dummy@example.com', list_uuids: [bList.uuid] });
    await subscribe(page, A, { email: 'dummy@example.com', list_uuids: [aList.uuid] });
    const { sub } = await subscriptions(page, 'dummy@example.com');

    expect((await page.request.post(signedURL(`${B}/subscription/${DUMMY}/${sub.uuid}`))).ok()).toBeTruthy();
    expect((await subscriptions(page, 'dummy@example.com')).lists)
      .toEqual({ 'Beta news': 'unsubscribed', 'Opt-in list': 'unconfirmed' });

    // The opt-in e-mail's link names its lists: another brand's are ignored.
    await subscribe(page, B, { email: 'dummy@example.com', list_uuids: [bSingle.uuid] });
    const link = signedURL(`${B}/subscription/${DUMMY}/${sub.uuid}?l=${bSingle.uuid}&l=${aList.uuid}`);
    expect((await page.request.post(link)).ok()).toBeTruthy();
    expect((await subscriptions(page, 'dummy@example.com')).lists)
      .toEqual({ 'Beta news': 'unsubscribed', 'Beta deals': 'unsubscribed', 'Opt-in list': 'unconfirmed' });
  });

  test('the e-mailed links are on the brand host, and the management link comes from the brand', async ({ page }) => {
    await clearMail();
    await subscribe(page, B, { email: 'links@example.com', list_uuids: [bList.uuid] });
    const mailTo = async (email, from) => {
      let mail;
      await expect.poll(async () => {
        mail = (await getMail()).find((m) => m.Content.Headers.To[0].includes(email) && m.Content.Headers.From[0].includes(from));
        return !!mail;
      }, { timeout: 10000 }).toBe(true);
      return mail;
    };
    const link = (mail, text) => page.evaluate(({ html, text }) => [...new DOMParser().parseFromString(html, 'text/html').querySelectorAll('a')]
      .find((a) => a.textContent.trim() === text).href, { html: decode(mail), text });

    // The opt-in e-mail's unsubscribe link: Beta's host, signed.
    const optin = await mailTo('links@example.com', 'hi@beta.test');
    const unsub = await link(optin, 'Unsubscribe');
    expect(unsub.startsWith(`${B}/subscription/${DUMMY}/`)).toBeTruthy();
    expect(unsub).toContain('sig=');

    // Asking for the management link e-mails it from Beta, on Beta's host.
    await page.goto(unsub);
    await page.getByRole('link', { name: 'Manage preferences', exact: true }).click();
    await clearMail();
    await page.locator('.manage-req-form button').click();
    const manageMail = await mailTo('links@example.com', 'hi@beta.test');
    const manage = await link(manageMail, 'Manage preferences');
    expect(manage.startsWith(`${B}/subscription/`)).toBeTruthy();
    expect(manage).toContain('auth=1');

    await page.goto(manage);
    await expect(page.locator('.manage-form')).toBeVisible();
    await expect(page.locator('ul.lists input')).toHaveCount(1);
    await expect(page.locator('body')).not.toContainText('Opt-in list');
  });

  test('the archive shows only the brand\'s campaigns, on its own URLs', async ({ page }) => {
    psql(`UPDATE campaigns SET archive = true, status = 'finished', archive_slug = 'beta-news', started_at = NOW() WHERE id = ${bCamp.id};
          UPDATE campaigns SET archive = true, status = 'finished', archive_slug = 'default-news', started_at = NOW() WHERE id = 1;`);

    const results = async (origin) => (await data(await page.request.get(`${origin}/api/public/archive`))).results;
    expect((await results(B)).map((c) => c.url)).toEqual([`${B}/archive/beta-news`]);
    expect((await results(A)).map((c) => c.url)).toEqual([`${A}/archive/default-news`]);
    expect((await page.request.get(`${A}/archive/default-news`)).status()).toBe(200);

    expect((await page.request.get(`${B}/archive/beta-news`)).status()).toBe(200);
    expect((await page.request.get(`${A}/archive/beta-news`)).status()).toBe(404);
    expect((await page.request.get(`${A}/archive/${bCamp.uuid}`)).status()).toBe(404);

    const rss = await (await page.request.get(`${B}/archive.xml`)).text();
    expect(rss).toContain('<title>Beta</title>');
    expect(rss).toContain(`${B}/archive/beta-news`);
    expect(rss).not.toContain('default-news');
  });

  test('wipe removes the subscriber from the brand only', async ({ page }) => {
    const { sub } = await subscriptions(page, 'shared@example.com');

    expect((await page.request.post(signedURL(`${A}/subscription/wipe/${sub.uuid}`, { auth: true }))).ok()).toBeTruthy();
    let s = await subscriptions(page, 'shared@example.com');
    expect(s.lists).toEqual({ 'Beta news': 'unsubscribed', 'Beta deals': 'unsubscribed' });

    // Last brand: the record goes.
    expect((await page.request.post(signedURL(`${B}/subscription/wipe/${sub.uuid}`, { auth: true }))).ok()).toBeTruthy();
    s = await subscriptions(page, 'shared@example.com');
    expect(s).toBeUndefined();
  });
});
