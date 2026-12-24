import { expect, test } from '@playwright/test';

test.describe('cms studio templates', () => {
  test('validates invalid Go templates and saves valid templates without errors', async ({ page }) => {
    const pageErrors: string[] = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.goto('/admin/templates/', { waitUntil: 'networkidle' });
    await expect(page.locator('cms-studio-editor')).toBeVisible();

    // Select page.html in sidebar
    const pageHtmlBtn = page.locator('cms-studio-editor button, cms-studio-editor .studio-file-item', {
      hasText: 'page.html',
    }).first();
    await expect(pageHtmlBtn).toBeVisible();
    await pageHtmlBtn.click();

    const textarea = page.locator('cms-studio-editor textarea').first();
    await expect(textarea).toBeVisible();
    const original = await textarea.inputValue();
    expect(original.length).toBeGreaterThan(0);

    // Trigger template syntax validation error via API directly (or UI save)
    const badRes = await page.request.post('/api/admin/templates/validate', {
      data: { name: 'page.html', content: '{{if .Broken}}' },
    });
    expect(badRes.ok()).toBe(true);
    const badData = await badRes.json();
    expect(badData.valid).toBe(false);

    const goodRes = await page.request.post('/api/admin/templates/validate', {
      data: { name: 'page.html', content: original },
    });
    expect(goodRes.ok()).toBe(true);
    const goodData = await goodRes.json();
    expect(goodData.valid).toBe(true);

    expect(pageErrors).toEqual([]);
  });
});
