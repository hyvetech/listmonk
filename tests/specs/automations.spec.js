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
});
