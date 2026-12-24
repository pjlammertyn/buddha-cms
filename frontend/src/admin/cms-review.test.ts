import { describe, expect, it, vi, beforeEach } from 'vitest';
import { diffSignal, publishScheduleSignal } from '../stores/cms-store';
import { adminMessagesSignal } from '../stores/admin-i18n';
import './cms-review';
import type { CmsReview } from './cms-review';

describe('cms-review', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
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
      'review.schedule_btn': 'Schedule Publish',
      'review.reschedule_btn': 'Reschedule',
      'review.scheduling': 'Scheduling...',
      'review.cancel_schedule_btn': 'Cancel Schedule',
      'review.schedule_dismiss_btn': 'Dismiss',
      'review.schedule_modal_title': 'Schedule Publish (Draft → Live)',
      'review.schedule_datetime_label': 'Publish date and time',
      'review.schedule_timezone_hint': 'Local timezone stored in UTC',
      'review.schedule_title_label': 'Release title',
      'review.schedule_note_label': 'Release note',
      'review.schedule_confirm_btn': 'Confirm Schedule',
      'review.schedule_invalid_time': 'Choose a future date and time.',
      'review.schedule_save_error': 'Failed to save schedule.',
      'review.schedule_cancel_error': 'Failed to cancel schedule.',
      'review.scheduled_ok': 'Publish scheduled for {when}.',
      'review.schedule_cancelled_ok': 'Scheduled publish cancelled.',
      'review.scheduled_banner_title': 'Scheduled to publish on {when}',
      'review.scheduled_by': 'Scheduled by {user}',
      'review.schedule_failed_title': 'Scheduled publish failed',
      'common.cancel': 'Cancel',
    });
    diffSignal.set(null);
    publishScheduleSignal.set(null);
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
      if (url === '/api/review/schedule') {
        return new Response(JSON.stringify({ active: false }), { status: 200 });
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

  it('schedules, validates past date, reschedules, cancels, and dismisses failed schedules', async () => {
    const initialDiff = {
      base_branch: 'live',
      head_branch: 'draft',
      ahead_by: 1,
      files: [
        { path: 'content/pages/home.md', status: 'modified', additions: 1, deletions: 0, patch: '+hi' },
      ],
    };

    const futureISO = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString();
    let currentSchedule: Record<string, unknown> = { active: false };

    const fetchSpy = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (url === '/api/review/diff') {
        return new Response(JSON.stringify(initialDiff), { status: 200 });
      }
      if (url === '/api/review/schedule' && (!init?.method || init.method === 'GET')) {
        return new Response(JSON.stringify(currentSchedule), { status: 200 });
      }
      if (url === '/api/review/schedule' && init?.method === 'POST') {
        const body = JSON.parse(String(init.body));
        currentSchedule = {
          active: true,
          status: 'scheduled',
          publish_at: body.publish_at,
          title: body.title,
          body: body.body,
          scheduled_by: 'alice@example.com',
        };
        return new Response(JSON.stringify(currentSchedule), { status: 200 });
      }
      if (url === '/api/review/schedule' && init?.method === 'DELETE') {
        currentSchedule = { active: false };
        return new Response(JSON.stringify({ ok: true, schedule: currentSchedule }), { status: 200 });
      }
      return new Response('{}', { status: 404 });
    });
    vi.stubGlobal('fetch', fetchSpy);

    const el = document.createElement('cms-review') as CmsReview;
    document.body.appendChild(el);
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    // Open schedule modal
    const scheduleBtn = Array.from(el.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Schedule Publish')!;
    scheduleBtn.click();
    await el.updateComplete;

    // Past date triggers client validation error without calling POST
    const dtInput = el.querySelector('#cms-schedule-datetime') as HTMLInputElement;
    dtInput.value = '2020-01-01T10:00';
    dtInput.dispatchEvent(new Event('input'));
    const form = el.querySelector('.review-schedule-form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await el.updateComplete;
    expect(el.textContent).toContain('Choose a future date and time.');
    expect(fetchSpy.mock.calls.filter(([u, i]) => u === '/api/review/schedule' && i?.method === 'POST').length).toBe(0);

    // Valid future date submits schedule
    const d = new Date(futureISO);
    const pad = (n: number) => String(n).padStart(2, '0');
    dtInput.value = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
    dtInput.dispatchEvent(new Event('input'));
    const titleInput = el.querySelector('#cms-schedule-title') as HTMLInputElement;
    titleInput.value = 'Launch Release';
    titleInput.dispatchEvent(new Event('input'));
    const noteInput = el.querySelector('#cms-schedule-note') as HTMLTextAreaElement;
    noteInput.value = 'Scheduled notes';
    noteInput.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    expect(el.querySelector('.review-schedule-active')).not.toBeNull();
    expect(el.textContent).toContain('alice@example.com');
    expect(el.textContent).toContain('Launch Release');

    // Reschedule button opens modal with existing values
    const rescheduleBtn = el.querySelector('.review-schedule-active button.btn-secondary') as HTMLButtonElement;
    rescheduleBtn.click();
    await el.updateComplete;
    expect((el.querySelector('#cms-schedule-title') as HTMLInputElement).value).toBe('Launch Release');
    const cancelModalBtn = Array.from(el.querySelectorAll<HTMLButtonElement>('.review-schedule-form button')).find((b) => b.textContent?.trim() === 'Cancel')!;
    cancelModalBtn.click();
    await el.updateComplete;

    // Cancel active schedule
    const cancelSchedBtn = el.querySelector('.review-schedule-active button.btn-danger') as HTMLButtonElement;
    cancelSchedBtn.click();
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;
    expect(el.querySelector('.review-schedule-active')).toBeNull();
    expect(el.textContent).toContain('Scheduled publish cancelled.');

    // Failed schedule banner & dismiss
    publishScheduleSignal.set({
      active: false,
      status: 'failed',
      publish_at: futureISO,
      last_error: 'Merge conflict detected',
    });
    await el.updateComplete;
    expect(el.querySelector('.review-schedule-failed')).not.toBeNull();
    expect(el.textContent).toContain('Merge conflict detected');

    const dismissBtn = Array.from(el.querySelectorAll<HTMLButtonElement>('.review-schedule-failed button')).find((b) => b.textContent?.trim() === 'Dismiss')!;
    dismissBtn.click();
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;
    expect(el.querySelector('.review-schedule-failed')).toBeNull();
  });
});
