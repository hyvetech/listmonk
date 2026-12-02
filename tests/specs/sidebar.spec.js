import { test, expect } from '@playwright/test';

// Fork: the collapsible sidebar (static/admin/assets/js/fork-sidebar.js):
// pinned open, or an icon strip that slides out while hovered.

const app = (page) => page.locator('#app');
const sidebar = (page) => page.locator('aside[data-sidebar]');
const width = async (page) => (await sidebar(page).boundingBox()).width;
const centre = (b) => ({ x: b.x + b.width / 2, y: b.y + b.height / 2 });

test('collapses to a strip that slides out on hover, and remembers it', async ({ page }) => {
  await page.goto('/admin/lists');
  const toggle = page.getByTestId('sidebar-collapse');
  const logo = page.locator('.sidebar-branding svg[aria-label="listmonk"]');
  const mark = page.locator('.sidebar-branding svg.logo-mark');

  // Open: the full logo beside a small arrow, and a border on the right.
  await expect(toggle).toHaveAttribute('aria-label', 'Collapse the menu');
  await expect(logo).toBeVisible();
  expect((await logo.boundingBox()).width).toBeGreaterThan(60);
  await expect(mark).toBeHidden();
  expect((await toggle.boundingBox()).width).toBeLessThan(40);
  await expect(sidebar(page)).toHaveCSS('border-right-width', '1px');

  // Collapsed: it stays shut though the pointer is on the arrow.
  await toggle.click();
  await expect(app(page)).toHaveAttribute('data-sidebar-collapsed', '');
  await expect(toggle).toHaveAttribute('aria-label', 'Expand the menu');
  await expect.poll(() => width(page)).toBeLessThan(90);
  await expect(logo).toBeHidden();
  await expect(mark).toBeVisible();

  // The arrow sits to the right of the circle, on its line.
  const m = centre(await mark.boundingBox());
  const t = centre(await toggle.boundingBox());
  expect(t.x).toBeGreaterThan(m.x);
  expect(Math.abs(t.y - m.y)).toBeLessThan(6);

  // The icons are centred in the strip.
  const strip = centre(await sidebar(page).boundingBox());
  const icon = centre(await sidebar(page).getByRole('link', { name: 'Dashboard' }).locator('.icon').boundingBox());
  expect(Math.abs(icon.x - strip.x)).toBeLessThan(5);

  // The page keeps its background behind the strip.
  const bodyBg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  await expect(sidebar(page)).toHaveCSS('background-color', bodyBg);

  // Hovering the logo row doesn't slide it out; the menu items do, and the
  // arrow stays where it was, so it can be clicked.
  await page.mouse.move(900, 500);
  await mark.hover();
  await page.waitForTimeout(500);
  expect(await width(page)).toBeLessThan(90);
  await sidebar(page).locator('nav').hover();
  await expect.poll(() => width(page)).toBeGreaterThan(180);
  const t2 = centre(await toggle.boundingBox());
  expect(Math.abs(t2.x - t.x)).toBeLessThan(2);
  await toggle.hover();
  await page.waitForTimeout(400);
  expect(await width(page)).toBeGreaterThan(180);
  await expect(sidebar(page).getByRole('link', { name: 'Dashboard' })).toBeVisible();
  await expect(sidebar(page).getByRole('link', { name: 'All lists' })).toBeHidden();
  await page.mouse.move(900, 500);
  await expect.poll(() => width(page)).toBeLessThan(90);

  // A section opens in the slid-out menu; its link navigates; still collapsed after.
  await sidebar(page).locator('nav').hover();
  await expect.poll(() => width(page)).toBeGreaterThan(180);
  await sidebar(page).locator('summary', { hasText: 'Lists' }).click();
  await Promise.all([page.waitForURL(/\/admin\/lists\/forms/), sidebar(page).getByRole('link', { name: 'Forms' }).click()]);
  await expect(app(page)).toHaveAttribute('data-sidebar-collapsed', '');

  // The arrow pins it open, and that's remembered.
  await page.mouse.move(900, 500);
  await page.getByTestId('sidebar-collapse').click();
  await expect(app(page)).not.toHaveAttribute('data-sidebar-collapsed', '');
  await page.mouse.move(900, 500);
  await expect.poll(() => width(page)).toBeGreaterThan(150);
  await page.reload();
  await expect(app(page)).not.toHaveAttribute('data-sidebar-collapsed', '');
  await expect(logo).toBeVisible();
  // Pinned, the current page's section is open.
  await expect(sidebar(page).getByRole('link', { name: 'Forms' })).toBeVisible();
});

test('phones keep the slide-in menu, even when collapsed on a desktop', async ({ page }) => {
  await page.goto('/admin/lists');
  await page.getByTestId('sidebar-collapse').click();
  await expect(app(page)).toHaveAttribute('data-sidebar-collapsed', '');

  await page.setViewportSize({ width: 600, height: 900 });
  await page.goto('/admin/lists');
  await expect(page.getByTestId('sidebar-collapse')).toBeHidden();
  await page.locator('[data-sidebar-toggle]').click();
  await expect(sidebar(page).getByRole('link', { name: 'All lists' })).toBeVisible();
});
