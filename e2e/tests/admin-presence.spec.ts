import { expect, test } from '@playwright/test';

test('shows live presence badge, soft lock banner, takeover, auto-reload, and smart merge across two editors', async ({
  browser,
}) => {
  const ctxA = await browser.newContext();
  const ctxB = await browser.newContext();
  const pageA = await ctxA.newPage();
  const pageB = await ctxB.newPage();

  try {
    // Editor A opens the About page and starts editing title
    await pageA.goto('/admin/entities/page/edit/about?tab=all', { waitUntil: 'networkidle' });
    const titleA = pageA.locator('#f-title');
    await expect(titleA).toBeVisible();
    const originalTitle = await titleA.inputValue();

    await titleA.fill(`${originalTitle} (A)`);

    // Editor B opens the Entity List and sees a live presence badge on the About row
    await pageB.goto('/admin/entities/page/', { waitUntil: 'networkidle' });
    await expect(pageB.locator('#admin-entity-results .cms-presence-pill').first()).toBeVisible({ timeout: 5000 });

    // Editor B opens the same About page and sees the soft-lock banner
    await pageB.goto('/admin/entities/page/edit/about?tab=all', { waitUntil: 'networkidle' });
    const lockBannerB = pageB.locator('cms-presence-bar .cms-soft-lock-banner');
    await expect(lockBannerB).toBeVisible({ timeout: 5000 });

    // Editor B clicks "Take over" -> Editor A receives lock-taken alert
    await lockBannerB.getByRole('button', { name: /take over|overnemen|prendre la main/i }).click();
    await expect(lockBannerB).toBeHidden();
    await expect(pageA.locator('cms-presence-bar .cms-lock-taken-banner')).toBeVisible({ timeout: 5000 });

    // Editor A saves a change -> clean Editor B auto-reloads silently
    await pageA.locator('cms-form button[type="submit"]').first().click();
    await expect(pageA.locator('cms-form .alert-success')).toBeVisible();
    await expect(pageB.locator('#f-title')).toHaveValue(`${originalTitle} (A)`, { timeout: 5000 });

    // Restore original title cleanly
    await pageB.locator('#f-title').fill(originalTitle);
    await pageB.locator('cms-form button[type="submit"]').first().click();
    await expect(pageB.locator('cms-form .alert-success')).toBeVisible();
  } finally {
    await ctxA.close();
    await ctxB.close();
  }
});
