import { defineConfig, devices } from '@playwright/test';
import { launchOptions } from './browser.js';

// listmonk root address (see ../config.toml).
const BASE_URL = process.env.LISTMONK_URL || 'http://localhost:9000';
const MAILHOG_URL = process.env.MAILHOG_URL || 'http://localhost:8025';

export default defineConfig({
  testDir: './specs',
  workers: 1,
  // fork: 60s per test (Playwright's default is 30s). In the Docker dev
  // container, page loads take 2-3s, so the longer upstream tests (four
  // imports, settings saves that restart the app) ran out of time. Override
  // with PW_TIMEOUT (ms).
  timeout: Number(process.env.PW_TIMEOUT) || 60000,
  // fork: 15s for each expect() (Playwright's default is 5s). In the same
  // container a POST can take 3-4s, so an assertion on the page a form
  // submit navigates to could time out while the navigation was still
  // running. Override with PW_EXPECT_TIMEOUT (ms).
  expect: { timeout: Number(process.env.PW_EXPECT_TIMEOUT) || 15000 },
  reporter: process.env.CI ? 'list' : [['list'], ['html', { open: 'never' }]],

  // Log in once and save the session before any tests run.
  globalSetup: './global-setup.js',

  // Kill the listmonk instance resetDB().
  globalTeardown: './global-teardown.js',

  webServer: [
    // Run mailhog local SMTP test server.
    ...(process.env.MAILHOG_EXTERNAL === '1' ? [] : [{
      command: 'pkill -9 -- "${MAILHOG:-mailhog}"; "${MAILHOG:-mailhog}"',
      url: MAILHOG_URL,
      reuseExistingServer: false,
    }]),
    // Create a fresh listmonk DB instance for every test run.
    {
      command: 'pkill -9 listmonk; ./listmonk --config "${LISTMONK_CONFIG:-${DEV_CONFIG:-config.toml}}" --install --yes && ./listmonk --config "${LISTMONK_CONFIG:-${DEV_CONFIG:-config.toml}}" --static-dir static',
      cwd: '..',
      stdout: 'pipe',
      stderr: 'pipe',
      url: `${BASE_URL}/health`,
      reuseExistingServer: false,
      env: { LISTMONK_ADMIN_USER: 'admin', LISTMONK_ADMIN_PASSWORD: 'listmonk' },
    },
  ],

  use: {
    launchOptions,
    baseURL: BASE_URL,
    storageState: './.auth/admin.json',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },

  projects: [
    { name: 'chromium', use: { ...devices['Desktop Chrome'], viewport: { width: 1400, height: 950 } } },
  ],
});
