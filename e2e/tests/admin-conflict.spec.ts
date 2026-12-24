import { expect, test } from '@playwright/test';

async function fetchAboutEntity(request: Parameters<typeof test>[0] extends never ? never : any) {
  let slug = 'about-en';
  let res = await request.get(`/api/cms/entities/page/${slug}`);
  if (res.status() === 404) {
    slug = 'about';
    res = await request.get(`/api/cms/entities/page/${slug}`);
  }
  expect(res.ok()).toBe(true);
  const data = await res.json();
  return { slug, data };
}

test('detects concurrent edits via expected_sha / If-Match and supports Overwrite & Reload', async ({
  page,
  request,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  // Ensure canonical about page loads with expected title
  await page.goto('/admin/entities/page/edit/about?tab=all', { waitUntil: 'networkidle' });
  const titleInput = page.locator('#f-title');
  await expect(titleInput).toHaveValue('About Solstice Studio');

  // Editor starts making an unsaved local edit
  await titleInput.fill('Local Editor Unsaved Title');

  // Out-of-band concurrent edit updates the file on Draft
  const { slug, data } = await fetchAboutEntity(request);
  const oob1 = await request.post(`/api/cms/entities/page/${slug}`, {
    data: {
      frontmatter: { ...data.frontmatter, title: 'Out-of-Band Edit 1' },
      body: data.body,
      expected_sha: data.sha,
    },
    headers: { 'If-Match': `"${data.sha}"` },
  });
  expect(oob1.ok()).toBe(true);

  // Local editor clicks Save -> must get 409 Conflict UI and keep unsaved input!
  await page.locator('cms-form button[type="submit"]').first().click();
  const conflictAlert = page.locator('cms-form .cms-conflict-alert');
  await expect(conflictAlert).toBeVisible();
  await expect(titleInput).toHaveValue('Local Editor Unsaved Title');

  // Click "Overwrite with my changes" -> succeeds using latest SHA
  await conflictAlert.locator('button.btn-danger').click();
  await expect(conflictAlert).toBeHidden();
  await expect(page.locator('cms-form .alert-success')).toBeVisible();

  await page.goto('/about/', { waitUntil: 'networkidle' });
  await expect(page.locator('body')).toContainText('Local Editor Unsaved Title');

  // Second conflict -> test "Reload latest version"
  await page.goto('/admin/entities/page/edit/about?tab=all', { waitUntil: 'networkidle' });
  await expect(titleInput).toHaveValue('Local Editor Unsaved Title');
  await titleInput.fill('Stale Edit To Discard');

  const second = await fetchAboutEntity(request);
  const oob2 = await request.post(`/api/cms/entities/page/${second.slug}`, {
    data: {
      frontmatter: { ...second.data.frontmatter, title: 'Out-of-Band Edit 2' },
      body: second.data.body,
      expected_sha: second.data.sha,
    },
    headers: { 'If-Match': `"${second.data.sha}"` },
  });
  expect(oob2.ok()).toBe(true);

  await page.locator('cms-form button[type="submit"]').first().click();
  await expect(conflictAlert).toBeVisible();
  await conflictAlert.locator('button.btn-primary').click();
  await expect(conflictAlert).toBeHidden();
  await expect(titleInput).toHaveValue('Out-of-Band Edit 2');
  expect(pageErrors).toEqual([]);
});
