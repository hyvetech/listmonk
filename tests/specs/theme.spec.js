import { test, expect } from '@playwright/test';

// Fork: the sidebar logo's text follows the theme (it was black on dark).

test('the logo text is light on the dark theme and dark on the light one', async ({ page }) => {
  const fill = () => page.locator('.sidebar-branding svg path').evaluate((el) => getComputedStyle(el).fill);

  await page.emulateMedia({ colorScheme: 'dark' });
  await page.goto('/admin');
  const dark = await fill();
  expect(dark).not.toBe('rgb(0, 0, 0)');

  await page.emulateMedia({ colorScheme: 'light' });
  await page.goto('/admin');
  expect(await fill()).not.toBe(dark);

  // The theme switch (not only the system setting) changes it too.
  await page.evaluate(() => { document.documentElement.style.colorScheme = 'dark'; });
  expect(await fill()).toBe(dark);
});

test('the sidebar credits Hyvetech', async ({ page }) => {
  await page.goto('/admin');
  const credit = page.getByTestId('sidebar-credit');
  await expect(credit).toHaveText('hyvetech');
  await expect(credit).toHaveAttribute('title', 'Built by hyvetech');
  await expect(credit).toHaveAttribute('href', 'https://www.hyvetech.com');
  await expect(credit).toHaveAttribute('target', '_blank');
});

test('the Hyvetech mark turns Hyvetech yellow on hover', async ({ page }) => {
  await page.goto('/admin');
  const mark = page.getByTestId('sidebar-credit').locator('svg');
  await page.getByTestId('sidebar-credit').hover();
  await expect(mark).toHaveCSS('color', 'rgb(255, 224, 0)');
});

test('the credit and the render time share one line', async ({ page }) => {
  await page.goto('/admin');
  const credit = await page.getByTestId('sidebar-credit').boundingBox();
  const time = await page.locator('#footer > span').boundingBox();
  expect(Math.abs((credit.y + credit.height / 2) - (time.y + time.height / 2))).toBeLessThan(4);
  expect(time.x).toBeGreaterThan(credit.x + credit.width);
  // Nothing cut off: the name is shown in full.
  expect(await page.getByTestId('sidebar-credit').locator('span').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
