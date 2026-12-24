import { expect, test } from '@playwright/test';

const LIVE_URL = 'http://127.0.0.1:18082';

test.describe('live static site invariants', () => {
  test('pure static pages ship zero main/lit JS bundles and zero console errors', async ({ page }) => {
    for (const route of ['/', '/services/cloud-modernization/']) {
      const consoleErrors: string[] = [];
      const pageErrors: string[] = [];
      const jsBundles: string[] = [];

      const onConsole = (msg: { type(): string; text(): string }) => {
        if (msg.type() === 'error') consoleErrors.push(msg.text());
      };
      const onPageError = (err: Error) => pageErrors.push(err.message);
      const onRequest = (req: { url(): string }) => {
        if (/\/assets\/(main|lit-runtime)-.*\.js$/.test(req.url())) {
          jsBundles.push(req.url());
        }
      };

      page.on('console', onConsole);
      page.on('pageerror', onPageError);
      page.on('request', onRequest);

      const res = await page.goto(`${LIVE_URL}${route}`, { waitUntil: 'networkidle' });
      expect(res?.status()).toBe(200);
      expect(jsBundles, `Expected 0 KB external JS on ${route}`).toEqual([]);
      expect(pageErrors).toEqual([]);
      expect(consoleErrors).toEqual([]);

      page.off('console', onConsole);
      page.off('pageerror', onPageError);
      page.off('request', onRequest);
    }
  });

  test('header search stays zero-JS until focused, then lazy-loads cleanly', async ({ page }) => {
    const jsBundles: string[] = [];
    page.on('request', (req) => {
      if (/\/assets\/cms-search-.*\.js$/.test(req.url())) {
        jsBundles.push(req.url());
      }
    });

    await page.goto(`${LIVE_URL}/`, { waitUntil: 'networkidle' });
    expect(jsBundles).toEqual([]);

    const searchInput = page.locator('.header-search-form input[type="search"]');
    await searchInput.focus();
    await expect.poll(() => jsBundles.length, { timeout: 5_000 }).toBeGreaterThan(0);
  });

  test('about page accordion hydrates and toggles without errors', async ({ page }) => {
    const pageErrors: string[] = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.goto(`${LIVE_URL}/about/`, { waitUntil: 'networkidle' });
    const trigger = page.locator('cms-accordion .cms-accordion-trigger').first();
    await expect(trigger).toBeVisible();
    await expect(trigger).toHaveAttribute('aria-expanded', 'true');
    await trigger.click();
    await expect(trigger).toHaveAttribute('aria-expanded', 'false');
    await trigger.click();
    await expect(trigger).toHaveAttribute('aria-expanded', 'true');
    expect(pageErrors).toEqual([]);
  });
});
