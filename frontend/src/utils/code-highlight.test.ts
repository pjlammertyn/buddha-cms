import { describe, expect, it } from 'vitest';
import { highlightCode } from './code-highlight';

describe('highlightCode', () => {
  it('highlights html-go templates including comments, actions, and attributes', () => {
    const src = '<!-- note -->\n{{/* comment */}}<div class="{{.Cls}}">{{if .Ok}}hi{{end}}</div>\n';
    const out = highlightCode(src, 'html-go');

    expect(out).toContain('tok-comment');
    expect(out).toContain('tok-tag');
    expect(out).toContain('tok-attr');
    expect(out).toContain('tok-keyword');
    expect(out).toContain('tok-var');
    expect(out.endsWith(' ')).toBe(true);
  });

  it('escapes raw HTML/script payloads across all languages', () => {
    const payload = '<script>alert(1)</script>';
    for (const lang of ['html-go', 'yaml', 'css', 'ts'] as const) {
      const out = highlightCode(payload, lang);
      expect(out).not.toContain('<script>');
      expect(out).toContain('&lt;');
      expect(out).toContain('&gt;');
    }
  });

  it('highlights yaml keys, booleans, numbers, comments, and arrays', () => {
    const yaml = '# header\nenabled: true\ncount: 42\ntags: [a, b]\n';
    const out = highlightCode(yaml, 'yaml');

    expect(out).toContain('tok-comment');
    expect(out).toContain('tok-tag');
    expect(out).toContain('tok-number');
    expect(out).toContain('tok-punct');
  });

  it('highlights css and typescript tokens safely', () => {
    const css = '@media (min-width: 600px) { .a { --c: #fff; color: var(--c); } }';
    const cssOut = highlightCode(css, 'css');
    expect(cssOut).toContain('tok-keyword');
    expect(cssOut).toContain('tok-var');
    expect(cssOut).toContain('tok-number');

    const ts = `@customElement('x-a')\nexport class A { count = 3; }`;
    const tsOut = highlightCode(ts, 'ts');
    expect(tsOut).toContain('tok-attr');
    expect(tsOut).toContain('tok-keyword');
    expect(tsOut).toContain('tok-string');
    expect(tsOut).toContain('tok-number');
  });
});
