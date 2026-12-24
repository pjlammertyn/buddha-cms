import { describe, expect, it, vi } from 'vitest';

vi.mock('altcha/external', () => ({}));
vi.mock('altcha/altcha.css', () => ({}));
vi.mock('altcha/workers/sha?worker', () => ({
  default: class MockWorker {},
}));

import './cms-public-form';
import type { CmsPublicForm, PublicFormDef } from './cms-public-form';

const baseDef: PublicFormDef = {
  id: 'contact',
  title: 'Contact Us',
  submit_label: 'Send',
  success_message: 'Thanks for reaching out!',
  require_captcha: false,
  fields: [
    { name: 'name', label: 'Name', type: 'text', required: true },
    { name: 'email', label: 'Email', type: 'email', required: true },
    {
      name: 'topics',
      label: 'Topics',
      type: 'checkbox',
      required: true,
      options: [
        { value: 'security', label: 'Security' },
        { value: 'migration', label: 'Migration' },
      ],
    },
  ],
};

async function mountForm(def: PublicFormDef, preview = false): Promise<CmsPublicForm> {
  const el = document.createElement('cms-public-form') as CmsPublicForm;
  if (preview) {
    el.previewForm = def;
  } else {
    el.formId = def.id;
    el.setAttribute('data-form', JSON.stringify(def));
  }
  document.body.appendChild(el);
  for (let i = 0; i < 4; i++) {
    await new Promise((r) => setTimeout(r, 5));
    await el.updateComplete;
    if (el.querySelector('form')) break;
  }
  return el;
}

describe('cms-public-form', () => {
  it('validates required inputs and checkbox groups before submitting', async () => {
    const el = await mountForm(baseDef, true);
    const form = el.querySelector('form') as HTMLFormElement;
    expect(form.hasAttribute('novalidate')).toBe(true);
    form.dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await el.updateComplete;

    const visibleErrors = el.querySelectorAll('.cms-form-error.is-visible');
    expect(visibleErrors.length).toBeGreaterThanOrEqual(2);
    expect(el.querySelector('input[name="name"]')?.getAttribute('aria-invalid')).toBe('true');
  });

  it('opens preview dialog without calling fetch when previewForm is set', async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal('fetch', fetchSpy);

    const el = await mountForm(
      {
        ...baseDef,
        fields: [{ name: 'name', label: 'Name', type: 'text', required: true }],
      },
      true,
    );

    const input = el.querySelector('input[name="name"]') as HTMLInputElement;
    input.value = 'Alice';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    const form = el.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await new Promise((r) => setTimeout(r, 5));
    await el.updateComplete;

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(el.querySelector('dialog.cms-form-dialog')?.textContent).toContain('PREVIEW');
  });

  it('blocks submit when captcha is required and not verified', async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal('fetch', fetchSpy);

    const el = await mountForm({
      id: 'captcha-form',
      title: 'Captcha Form',
      require_captcha: true,
      fields: [{ name: 'name', label: 'Name', type: 'text', required: true }],
    });

    const input = el.querySelector('input[name="name"]') as HTMLInputElement;
    input.value = 'Bob';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    const form = el.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await el.updateComplete;

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(el.textContent).toContain('captcha');
  });

  it('posts JSON payload to /api/forms/{id} and handles server responses', async () => {
    const fetchSpy = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true, reference_id: 'REF-1', message: 'Received!' }), {
        status: 200,
      }),
    );
    vi.stubGlobal('fetch', fetchSpy);

    const el = await mountForm({
      id: 'contact',
      title: 'Contact',
      require_captcha: false,
      fields: [{ name: 'name', label: 'Name', type: 'text', required: true }],
    });

    const input = el.querySelector('input[name="name"]') as HTMLInputElement;
    input.value = 'Carol';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    const form = el.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/forms/contact');
    expect(init.method).toBe('POST');
    expect(JSON.parse(String(init.body))).toMatchObject({
      fields: { name: 'Carol' },
      website: '',
      altcha: '',
      lang: 'en',
    });
    expect(el.querySelector('dialog.cms-form-dialog')?.textContent).toContain('Received!');
  });
});
