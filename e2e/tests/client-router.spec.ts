import { expect, test } from '@playwright/test';

const LIVE_ROUTER_URL = 'http://127.0.0.1:18083';

test('client router swaps body and preserves [data-persist] element identity', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await page.goto(`${LIVE_ROUTER_URL}/`, { waitUntil: 'networkidle' });
  await expect(page.locator('html')).toHaveAttribute('data-client-router', 'true');

  // Inject persistent probe node with JS object identity
  await page.evaluate(() => {
    const el = document.createElement('div');
    el.setAttribute('data-persist', 'e2e-probe');
    el.textContent = 'PERSISTED';
    document.body.appendChild(el);
    (window as unknown as { __persistProbe: HTMLDivElement }).__persistProbe = el;
  });

  await page.locator('header nav a[href="/about/"]').click();
  await expect(page).toHaveURL(`${LIVE_ROUTER_URL}/about/`);
  await expect(page.locator('#main-content')).toContainText('About Solstice Studio');

  const preserved = await page.evaluate(() => {
    const current = document.querySelector('[data-persist="e2e-probe"]');
    return current === (window as unknown as { __persistProbe: HTMLDivElement }).__persistProbe;
  });
  expect(preserved).toBe(true);
  expect(pageErrors).toEqual([]);
});
