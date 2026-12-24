import { describe, expect, it, beforeEach } from 'vitest';
import { componentTemplatesSignal, entitiesByTypeSignal, schemasSignal } from '../../stores/cms-store';
import './cms-markdown-renderer';
import type { MarkdownRenderer } from './cms-markdown-renderer';

async function flushRender(el: MarkdownRenderer): Promise<void> {
  // Wait for dynamic imports (marked, dompurify) and Lit update cycles
  for (let i = 0; i < 6; i++) {
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;
    if (el.querySelector('.markdown-body')) return;
  }
}

describe('cms-markdown-renderer', () => {
  beforeEach(() => {
    componentTemplatesSignal.set({});
    entitiesByTypeSignal.set({});
    schemasSignal.set([]);
  });

  it('preserves SSR Light DOM content until markdown is assigned, then replaces it', async () => {
    const el = document.createElement('cms-markdown-renderer') as MarkdownRenderer;
    el.innerHTML = '<p class="ssr-initial">Server rendered</p>';
    document.body.appendChild(el);
    await el.updateComplete;

    expect(el.querySelector('.ssr-initial')?.textContent).toBe('Server rendered');

    el.markdown = 'Hello **world**';
    await flushRender(el);

    expect(el.querySelector('.ssr-initial')).toBeNull();
    expect(el.querySelector('.markdown-body strong')?.textContent).toBe('world');
  });

  it('sanitizes XSS payloads via DOMPurify', async () => {
    const el = document.createElement('cms-markdown-renderer') as MarkdownRenderer;
    document.body.appendChild(el);
    el.markdown = [
      '<script>alert(1)</script>',
      '<img src="x" onerror="alert(2)">',
      '[click](javascript:alert(3))',
      '<iframe srcdoc="<p>evil</p>"></iframe>',
      'Safe paragraph',
    ].join('\n\n');
    await flushRender(el);

    const html = el.innerHTML;
    expect(html).not.toMatch(/<script/i);
    expect(html).not.toMatch(/onerror/i);
    expect(html).not.toMatch(/javascript:/i);
    expect(html).not.toMatch(/srcdoc/i);
    expect(html).not.toMatch(/<iframe/i);
    expect(html).toContain('Safe paragraph');
  });

  it('previews quick_actions, accordion, search_page, and Go-template components safely', async () => {
    componentTemplatesSignal.set({
      hero: '<section><h1>{{.title}}</h1>{{if .subtitle}}<p>{{.subtitle}}</p>{{else}}<p>Default</p>{{end}}</section>',
    });

    const el = document.createElement('cms-markdown-renderer') as MarkdownRenderer;
    document.body.appendChild(el);
    el.markdown = [
      ':::component:hero',
      'title: "<img src=x onerror=alert(1)>"',
      ':::',
      '',
      ':::component:quick_actions',
      'heading: "Links"',
      'items: "Services::/services/::::Our work||About::/about/::::Who we are"',
      ':::',
      '',
      ':::component:accordion',
      'heading: "FAQ"',
      'items: "Q1::A1||Q2::A2"',
      ':::',
      '',
      ':::component:search_page',
      'scope: "articles"',
      'placeholder: "Find..."',
      'page_size: "10"',
      ':::',
    ].join('\n');
    await flushRender(el);

    const html = el.innerHTML;
    expect(html).not.toContain('<img src=x onerror=');
    expect(html).toContain('&lt;img src=x onerror=alert(1)&gt;');
    expect(html).toContain('<p>Default</p>');
    expect(html).toContain('cms-component-quick-actions');
    expect(html).toContain('Services');
    expect(html).toContain('cms-component-accordion');
    expect(html).toContain('Q1');
    expect(html).toContain('Find...');
    expect(html).toContain('articles');
  });
});
