import { expect, test } from '@playwright/test';

test.describe('public form & draft visual edit', () => {
  test('submits contact form end-to-end against cmd/api with ALTCHA', async ({ page }) => {
    const pageErrors: string[] = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.goto('/contact/', { waitUntil: 'networkidle' });
    const form = page.locator('cms-public-form form.form-stack');
    await expect(form).toBeVisible();

    // Empty submit triggers validation errors
    await form.locator('button[type="submit"]').click();
    await expect(form.locator('.cms-form-error.is-visible').first()).toBeVisible();

    await form.locator('input[name="name"]').fill('E2E Tester');
    await form.locator('input[name="email"]').fill('e2e@example.com');
    await form.locator('textarea[name="message"]').fill('Hello from Playwright E2E!');

    // Wait for ALTCHA widget to load & solve proof-of-work
    const altchaCheckbox = form.locator('altcha-widget input[type="checkbox"]');
    await expect(altchaCheckbox).toBeVisible({ timeout: 10_000 });
    await altchaCheckbox.click();
    await expect(form.locator('altcha-widget [data-state="verified"]')).toBeVisible({
      timeout: 20_000,
    });

    await form.locator('button[type="submit"]').click();
    const dialog = page.locator('dialog.cms-form-dialog');
    await expect(dialog).toBeVisible({ timeout: 10_000 });
    await expect(dialog).toContainText('Thank you! We received your message');
    expect(pageErrors).toEqual([]);
  });

  test('draft preview annotates editable elements with /admin/ links', async ({ page }) => {
    await page.goto('/about/', { waitUntil: 'networkidle' });
    const editMarkers = page.locator('[data-cms-edit^="/admin/"]');
    await expect(editMarkers.first()).toBeAttached();
  });
});
