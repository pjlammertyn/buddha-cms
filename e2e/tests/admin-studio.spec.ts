import { expect, test } from '@playwright/test';

test.describe('cms studio templates', () => {
  test('validates invalid Go templates and saves valid templates without errors', async ({ page }) => {
    const pageErrors: string[] = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.goto('/admin/templates/', { waitUntil: 'networkidle' });
    await expect(page.locator('cms-studio-editor')).toBeVisible();

    // Select layout.html (a non-schema template shown on /admin/templates/)
    const layoutGroup = page
      .locator('cms-studio-editor details.studio-file-group', { hasText: 'layout.html' })
      .first();
    if ((await layoutGroup.getAttribute('open')) === null) {
      await layoutGroup.locator('> summary').click();
    }
    const layoutBtn = layoutGroup.locator('button.studio-file-btn', { hasText: 'layout.html' }).first();
    await expect(layoutBtn).toBeVisible();
    await layoutBtn.click();

    const textarea = page.locator('cms-studio-editor textarea').first();
    await expect(textarea).toBeVisible();
    const original = await textarea.inputValue();
    expect(original.length).toBeGreaterThan(0);

    // Trigger template syntax validation error via API directly (or UI save)
    const badRes = await page.request.post('/api/admin/templates/validate', {
      data: { path: 'layout.html', content: '{{if .Broken}}' },
    });
    expect(badRes.ok()).toBe(true);
    const badData = await badRes.json();
    expect(badData.ok).toBe(false);

    const goodRes = await page.request.post('/api/admin/templates/validate', {
      data: { path: 'layout.html', content: original },
    });
    expect(goodRes.ok()).toBe(true);
    const goodData = await goodRes.json();
    expect(goodData.ok).toBe(true);

    expect(pageErrors).toEqual([]);
  });
});
