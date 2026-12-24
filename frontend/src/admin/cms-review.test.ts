import { describe, expect, it, vi, beforeEach } from 'vitest';
import { diffSignal } from '../stores/cms-store';
import { adminMessagesSignal } from '../stores/admin-i18n';
import './cms-review';
import type { CmsReview } from './cms-review';

describe('cms-review', () => {
  beforeEach(() => {
    adminMessagesSignal.set({
      'review.title': 'Review',
      'review.refresh': 'Refresh',
      'review.undo': 'Undo',
      'review.undo_all': 'Undo all',
      'review.publish': 'Publish',
      'review.publishing': 'Publishing...',
      'review.undoing': 'Undoing...',
      'review.published_ok': 'Published',
      'review.undo_file_ok': 'Reverted {path}',
      'review.undo_all_ok': 'Reverted {count}',
      'review.confirm_undo_title': 'Confirm Undo',
      'review.confirm_undo_file': 'Revert {path}?',
      'review.confirm_undo_all': 'Revert {count}?',
      'review.confirm_undo_btn': 'Confirm',
      'review.no_changes': 'No changes',
      'review.ahead_by': '{count} changes',
      'common.cancel': 'Cancel',
    });
    diffSignal.set(null);
  });

  it('protects permissions.yaml, reverts individual/all files, and publishes PRs', async () => {
    const initialDiff = {
      base_branch: 'live',
      head_branch: 'draft',
      ahead_by: 2,
      files: [
        { path: 'content/pages/about.md', status: 'modified', additions: 1, deletions: 1, patch: '@@ -1 +1 @@\n-old\n+new' },
        { path: 'content/permissions.yaml', status: 'modified', additions: 1, deletions: 0, patch: '+rule' },
      ],
    };

    const fetchSpy = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (url === '/api/review/diff') {
        return new Response(JSON.stringify(initialDiff), { status: 200 });
      }
      if (url === '/api/review/revert') {
        const body = JSON.parse(String(init?.body));
        return new Response(JSON.stringify({ ok: true, count: body.all ? 1 : body.paths.length }), { status: 200 });
      }
      if (url === '/api/review/publish') {
        return new Response(JSON.stringify({ number: 42 }), { status: 200 });
      }
      return new Response('{}', { status: 404 });
    });
    vi.stubGlobal('fetch', fetchSpy);

    const el = document.createElement('cms-review') as CmsReview;
    document.body.appendChild(el);
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    expect(el.textContent).toContain('content/pages/about.md');
    expect(el.textContent).toContain('content/permissions.yaml');
    expect(el.querySelector('.diff-line-add')?.textContent).toBe('+new');
    expect(el.querySelector('.diff-line-del')?.textContent).toBe('-old');

    // Only about.md has an Undo button; permissions.yaml is protected
    expect(el.querySelector('button[aria-label="Undo content/pages/about.md"]')).not.toBeNull();
    expect(el.querySelector('button[aria-label="Undo content/permissions.yaml"]')).toBeNull();

    // Revert single file
    (el.querySelector('button[aria-label="Undo content/pages/about.md"]') as HTMLButtonElement).click();
    await el.updateComplete;
    const confirmBtn = Array.from(el.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Confirm')!;
    confirmBtn.click();
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    const revertSingleCall = fetchSpy.mock.calls.find(([u]) => u === '/api/review/revert');
    expect(JSON.parse(String(revertSingleCall?.[1]?.body))).toEqual({ paths: ['content/pages/about.md'] });

    // Revert all
    const undoAllBtn = Array.from(el.querySelectorAll('button')).find((b) => b.textContent?.includes('Undo all'))!;
    undoAllBtn.click();
    await el.updateComplete;
    Array.from(el.querySelectorAll('button'))
      .find((b) => b.textContent?.trim() === 'Confirm')!
      .click();
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    const revertCalls = fetchSpy.mock.calls.filter(([u]) => u === '/api/review/revert');
    expect(JSON.parse(String(revertCalls[1]?.[1]?.body))).toEqual({ all: true });

    // Publish
    const publishBtn = Array.from(el.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Publish')!;
    publishBtn.click();
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    expect(fetchSpy).toHaveBeenCalledWith(
      '/api/review/publish',
      expect.objectContaining({ method: 'POST' }),
    );
    expect(el.textContent).toContain('PR #42');
  });
});
