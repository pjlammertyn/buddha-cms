import { expect, test } from '@playwright/test';

test.describe('cms admin authoring & review', () => {
  test('searches, edits, previews, reviews, and reverts an existing page', async ({ page }) => {
    const pageErrors: string[] = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.goto('/admin/', { waitUntil: 'networkidle' });
    await expect(page.locator('h1')).toContainText('CMS Studio Dashboard');

    await page.goto('/admin/entities/page/', { waitUntil: 'networkidle' });
    await expect(page.locator('#admin-entity-results')).toContainText('About');

    await page.goto('/admin/entities/page/edit/about?tab=all', { waitUntil: 'networkidle' });
    const titleInput = page.locator('#f-title');
    await expect(titleInput).toHaveValue('About Solstice Studio');

    await titleInput.fill('About Solstice E2E Edited');
    await page.locator('cms-form button[type="submit"]').first().click();
    await expect(page.locator('cms-form .alert-success')).toBeVisible();

    await page.goto('/about/', { waitUntil: 'networkidle' });
    await expect(page.locator('body')).toContainText('About Solstice E2E Edited');

    // Review shows pending change and allows reverting back to Live baseline
    await page.goto('/admin/', { waitUntil: 'networkidle' });
    const review = page.locator('cms-review');
    await expect(review).toContainText('content/pages/about');

    const undoBtn = review.locator('button[aria-label*="about"]').first();
    await undoBtn.click();
    const dialog = review.locator('cms-dialog dialog[open]');
    await expect(dialog).toBeVisible();
    await dialog.locator('button.btn-danger').click();
    await expect(review.locator('.alert-success')).toBeVisible();

    await page.goto('/about/', { waitUntil: 'networkidle' });
    await expect(page.locator('body')).toContainText('About Solstice Studio');
    expect(pageErrors).toEqual([]);
  });

  test('creates a new page and renders it on Draft preview', async ({ page }) => {
    const pageErrors: string[] = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.goto('/admin/entities/page/new?tab=all', { waitUntil: 'networkidle' });
    await expect(page.locator('#f-title')).toBeVisible();

    await page.locator('#f-url').fill('/e2e-created-page');
    await page.locator('#f-title').fill('E2E Created Page');

    // Switch markdown editor to raw textarea so filling works deterministically
    const rawBtn = page.locator('cms-form button[aria-pressed]').first();
    if ((await rawBtn.getAttribute('aria-pressed')) !== 'true') {
      await rawBtn.click();
    }
    await page.locator('cms-form textarea#f-body').fill('Created during Playwright E2E test.');

    await page.locator('cms-form button[type="submit"]').first().click();
    await expect(page.locator('cms-form .alert-success')).toBeVisible();

    await page.goto('/e2e-created-page/', { waitUntil: 'networkidle' });
    await expect(page.locator('body')).toContainText('E2E Created Page');
    await expect(page.locator('body')).toContainText('Created during Playwright E2E test.');
    expect(pageErrors).toEqual([]);
  });
});
