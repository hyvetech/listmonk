import { execSync, execFileSync, spawn } from 'node:child_process';
import { createHmac } from 'node:crypto';
import { openSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';
import { expect } from '@playwright/test';

const BASE_URL = process.env.LISTMONK_URL || 'http://localhost:9000';
const MAILHOG_URL = process.env.MAILHOG_URL || 'http://localhost:8025';
const ROOT = '..';
const CONFIG = process.env.LISTMONK_CONFIG || process.env.DEV_CONFIG || 'config.toml';
const AUTH_FILE = new URL('.auth/admin.json', import.meta.url).pathname;
const ENV = { ...process.env, LISTMONK_ADMIN_USER: 'admin', LISTMONK_ADMIN_PASSWORD: 'listmonk' };

// fork: the output of the listmonk servers that resetDB starts, appended to
// tests/listmonk-server.log (not committed), so a failing run can be read.
const SERVER_LOG = new URL('listmonk-server.log', import.meta.url).pathname;
const serverOut = () => {
  const fd = openSync(SERVER_LOG, 'a');
  return ['ignore', fd, fd];
};

// A single SMTP server pointing at MailHog so tests capture (and can assert on) mail.
const MAILHOG_SMTP = JSON.stringify([{
  enabled: true, host: process.env.MAILHOG_SMTP_HOST || 'localhost',
  port: Number(process.env.MAILHOG_SMTP_PORT || 1025), auth_protocol: 'none',
  username: '', password: '', hello_hostname: '', max_conns: 10,
  idle_timeout: '15s', wait_timeout: '5s', max_msg_retries: 2, msg_retry_delay: '10ms',
  tls_type: 'none', tls_skip_verify: false, email_headers: [], from_addresses: [],
}]);

// Open a table row's "More" actions dropdown.
export async function openMenu(row) {
  await row.getByRole('button', { name: 'More' }).click();
}

// Click the "Ok" button on the confirmation dialog.
export async function confirm(page) {
  await page.locator('dialog[open] [data-confirm-ok]').click();
}

// Pick a list by name from the <ot-taginput> autocomplete suggestions.
export async function selectList(scope, name) {
  const input = scope.locator('ot-taginput input');
  await input.click();
  await input.fill(name);
  await scope.getByRole('option', { name, exact: true }).click();
  await expect(scope.locator('ot-taginput .badge').filter({ hasText: name })).toBeVisible();
}

// Log in and persist the session to the shared storage state file.
export async function login(context) {
  const page = await context.newPage();
  await page.goto(`${BASE_URL}/admin/login?next=/admin/lists`);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('listmonk');
  await page.getByRole('button', { name: 'Login' }).click();
  await page.waitForURL('**/admin/lists');
  await context.storageState({ path: AUTH_FILE });
  await page.close();
}

// Delete all mail captured by MailHog.
export async function clearMail() {
  // fork: MailHog deletes all messages on its v1 API (v2 has no DELETE, so
  // nothing was cleared).
  const response = await fetch(`${MAILHOG_URL}/api/v1/messages`, { method: 'DELETE' });
  if (!response.ok) throw new Error(`MailHog returned HTTP ${response.status}`);
}

// All mail captured by MailHog, newest first.
export async function getMail() {
  const response = await fetch(`${MAILHOG_URL}/api/v2/messages`, { signal: AbortSignal.timeout(10000) });
  if (!response.ok) throw new Error(`MailHog returned HTTP ${response.status}`);
  return (await response.json()).items;
}

// mailHeader returns a header of a MailHog message from its raw source, or
// undefined. MailHog's parsed headers drop a header folded right after its
// colon, as smtppool (v2.3.2) folds long ones such as a signed
// List-Unsubscribe URL.
export function mailHeader(m, name) {
  const head = m.Raw.Data.split(/\r?\n\r?\n/, 1)[0].replace(/\r?\n[ \t]+/g, ' ');
  const prefix = `${name.toLowerCase()}:`;
  const line = head.split(/\r?\n/).find((l) => l.toLowerCase().startsWith(prefix));
  return line === undefined ? undefined : line.slice(prefix.length).trim();
}

// Run a SQL statement against the listmonk DB. Credentials come from the
// LISTMONK_db__* env, falling back to config.toml defaults.
export function psql(sql) {
  const args = [
    '-h', process.env.LISTMONK_db__host || 'localhost',
    '-p', process.env.LISTMONK_db__port || '5432',
    '-U', process.env.LISTMONK_db__user || 'listmonk',
    '-d', process.env.LISTMONK_db__database || 'listmonk',
    '-v', 'ON_ERROR_STOP=1', '-c', sql,
  ];
  const env = { ...process.env, PGPASSWORD: process.env.LISTMONK_db__password || 'listmonk' };
  const options = { env, stdio: ['ignore', 'ignore', 'inherit'] };
  if (process.env.PSQL_CONTAINER) {
    execFileSync('docker', ['exec', '-e', 'PGPASSWORD', process.env.PSQL_CONTAINER, 'psql', ...args], options);
  } else {
    execFileSync('psql', args, options);
  }
}

// fork: psqlValue runs a query and returns its single value as text.
export function psqlValue(sql) {
  const args = [
    '-h', process.env.LISTMONK_db__host || 'localhost',
    '-p', process.env.LISTMONK_db__port || '5432',
    '-U', process.env.LISTMONK_db__user || 'listmonk',
    '-d', process.env.LISTMONK_db__database || 'listmonk',
    '-v', 'ON_ERROR_STOP=1', '-tA', '-c', sql,
  ];
  const env = { ...process.env, PGPASSWORD: process.env.LISTMONK_db__password || 'listmonk' };
  const options = { env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] };
  const out = process.env.PSQL_CONTAINER
    ? execFileSync('docker', ['exec', '-e', 'PGPASSWORD', process.env.PSQL_CONTAINER, 'psql', ...args], options)
    : execFileSync('psql', args, options);
  return out.trim();
}

// fork: signedURL signs a subscriber link (unsubscribe, opt-in, campaign
// view, preferences) as listmonk's internal/urlsign does, with the
// install's secret key, so specs can open these pages on any brand host
// without fishing the link out of an e-mail. auth=true signs an e-mailed
// management link (export, wipe, preferences), valid for an hour.
// url is a path (on LISTMONK_URL) or a full URL; the result keeps that form.
export function signedURL(url, { auth = false } = {}) {
  const key = Buffer.from(psqlValue("SELECT value#>>'{}' FROM settings WHERE key = 'internal.secret_key'"), 'hex');
  const u = new URL(url, BASE_URL);
  const q = u.searchParams;
  q.delete('auth');
  q.delete('sig');
  if (auth) q.set('auth', '1');
  q.set('exp', String(auth ? Math.floor(Date.now() / 1000) + 3600 : 0));

  // Go's url.Values.Encode(): the signed keys in sorted order.
  const signed = new URLSearchParams();
  for (const k of ['auth', 'exp', 'l', 'manage']) {
    for (const v of q.getAll(k)) signed.append(k, v);
  }
  const mac = createHmac('sha256', key).update(`listmonk-url-v2\n${u.pathname}?${signed.toString()}`).digest('base64url');
  q.set('sig', mac);

  return /^https?:/.test(url) ? u.toString() : `${u.pathname}${u.search}`;
}

// Point listmonk's SMTP config at MailHog on the freshly installed DB.
function configureSMTP() {
  psql(`UPDATE settings SET value = '${MAILHOG_SMTP}' WHERE key = 'smtp';`);
}

// Fork: campaigns must send from one of their brand's From addresses. Add
// extra addresses to the default brand (read at boot, so before start).
function addDefaultBrandFrom(addresses) {
  const list = addresses.map((a) => `'${a.replaceAll("'", "''")}'`).join(', ');
  psql(`UPDATE brands SET from_addresses = from_addresses || ARRAY[${list}] WHERE id = (SELECT MIN(id) FROM brands);`);
}

// Enable bounce processing + the webhook endpoint, and delete on complaints.
// Bounce settings are read into config at boot, so this must run before start.
function configureBounces() {
  const actions = JSON.stringify({
    soft: { count: 2, action: 'none' },
    hard: { count: 1, action: 'blocklist' },
    complaint: { count: 1, action: 'delete' },
  });
  psql(`UPDATE settings SET value = 'true' WHERE key = 'bounce.enabled';
        UPDATE settings SET value = 'true' WHERE key = 'bounce.webhooks_enabled';
        UPDATE settings SET value = '${actions}' WHERE key = 'bounce.actions';`);
}

// Wipe and reinstall the DB by restarting listmonk, then refresh the login
// session (a reinstall clears the DB-backed session). The schema can't be
// reinstalled under a running server, so the process is killed and relaunched.
export async function resetDB(browser, { bounces = false, brandFrom = [], publicAPI = false } = {}) {
  try { execSync('pkill -9 listmonk', { stdio: 'ignore' }); } catch { /* none running */ }
  execFileSync('./listmonk', ['--config', CONFIG, '--install', '--yes'], { cwd: ROOT, env: ENV, stdio: 'inherit' });
  configureSMTP();
  // Fork specs that subscribe through POST /api/public/subscription, off by
  // default since beta.3 (read at boot).
  if (publicAPI) {
    psql(`UPDATE settings SET value = 'true' WHERE key = 'app.enable_public_subscription_api';`);
  }
  if (bounces) {
    configureBounces();
  }
  if (brandFrom.length) {
    addDefaultBrandFrom(brandFrom);
  }
  spawn('./listmonk', ['--config', CONFIG, '--static-dir', 'static'], {
    cwd: ROOT, env: ENV, detached: true, stdio: serverOut(),
  }).unref();

  for (let i = 0; i < 100; i += 1) {
    try {
      if ((await fetch(`${BASE_URL}/health`)).ok) break;
    } catch { /* not up yet */ }
    await sleep(200);
  }

  await clearMail();

  const context = await browser.newContext();
  await login(context);
  await context.close();
}

// Reinstall the DB with no admin user so the app boots into first-time user
// setup mode. Unlike resetDB, it doesn't create a session (there's no user yet).
export async function resetDBBlank() {
  try { execSync('pkill -9 listmonk', { stdio: 'ignore' }); } catch { /* none running */ }

  const env = { ...process.env };
  delete env.LISTMONK_ADMIN_USER;
  delete env.LISTMONK_ADMIN_PASSWORD;

  execFileSync('./listmonk', ['--config', CONFIG, '--install', '--yes'], { cwd: ROOT, env, stdio: 'inherit' });
  configureSMTP();
  spawn('./listmonk', ['--config', CONFIG, '--static-dir', 'static'], {
    cwd: ROOT, env, detached: true, stdio: serverOut(),
  }).unref();

  for (let i = 0; i < 100; i += 1) {
    try {
      if ((await fetch(`${BASE_URL}/health`)).ok) break;
    } catch { /* not up yet */ }
    await sleep(200);
  }
}
