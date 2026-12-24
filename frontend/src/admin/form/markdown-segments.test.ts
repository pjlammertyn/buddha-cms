import { describe, expect, it, beforeEach } from 'vitest';
import { componentsSignal } from '../../stores/cms-store';
import {
  computeMarkdownFormat,
  parseComponentYamlProps,
  parseMarkdownSegments,
  summarizeComponent,
  summarizeMarkdownText,
} from './markdown-segments';

describe('markdown-segments', () => {
  beforeEach(() => {
    componentsSignal.set([]);
  });

  it('parses flat, quoted, nested, block scalar, and inline component YAML props', () => {
    const raw = [
      'heading: "Hello\\nWorld"',
      "sub: 'It''s fine'",
      'meta:',
      '  author: Alice',
      '  role: Engineer',
      'body: |',
      '  Line 1',
      '  Line 2',
      'note: >',
      '  Wrapped',
      '  sentence',
      'inline="val"',
    ].join('\n');

    expect(parseComponentYamlProps(raw)).toEqual({
      heading: 'Hello\nWorld',
      sub: "It's fine",
      meta: { author: 'Alice', role: 'Engineer' },
      body: 'Line 1\nLine 2',
      note: 'Wrapped sentence',
      inline: 'val',
    });
  });

  it('splits markdown into text and component segments preserving offsets', () => {
    const md = 'Intro\n\n:::component:hero\nheading: "Hi"\n:::\n\nOutro';
    const segs = parseMarkdownSegments(md);
    expect(segs).toHaveLength(3);
    expect(segs[0].kind).toBe('text');
    expect(segs[1]).toMatchObject({ kind: 'component', name: 'hero', rawProps: 'heading: "Hi"' });
    expect(segs[2].kind).toBe('text');
    expect(md.slice(segs[1].start, segs[1].end)).toBe(segs[1].raw);

    const inline = 'A :::component:cta label="Go"::: B';
    const inlineSegs = parseMarkdownSegments(inline);
    expect(inlineSegs[1]).toMatchObject({ kind: 'component', name: 'cta', rawProps: 'label="Go"' });
    expect(parseMarkdownSegments('')).toEqual([{ kind: 'text', raw: '', start: 0, end: 0 }]);
  });

  it('summarizes components and markdown text cleanly', () => {
    expect(summarizeComponent('quick_actions', { heading: 'Links', items: 'A::/a||B::/b' })).toBe(
      'Links · 2 items',
    );
    expect(summarizeComponent('accordion', { items: 'Q::A' })).toBe('1 item');
    expect(summarizeComponent('file', { title: 'Brochure', url: '/f.pdf' })).toBe('Brochure');
    expect(summarizeComponent('video', { link: 'https://v.example' })).toBe('https://v.example');
    expect(summarizeComponent('person', { name: 'Ada', role: 'CTO' })).toBe('Ada — CTO');
    expect(summarizeComponent('stat', { number: '99%', label: 'Uptime' })).toBe('99% — Uptime');

    componentsSignal.set([
      {
        name: 'faq_list',
        label: 'FAQ',
        fields: [
          {
            name: 'rows',
            type: 'text',
            list_editor: { row_sep: '|', col_sep: ':', columns: [{ key: 'q' }] },
          },
        ],
      },
    ]);
    expect(summarizeComponent('faq-list', { heading: 'Help', rows: 'a|b|c' })).toBe('Help · 3 items');

    expect(summarizeMarkdownText('## Hello **World** [link](/x)')).toBe('Hello World link');
    expect(summarizeMarkdownText(':::component:faq_list\nheading: "Help"\nrows: "a|b"\n:::')).toBe(
      'FAQ · Help · 2 items',
    );
    expect(summarizeMarkdownText('')).toBe('');
  });

  it('computes markdown formatting edits with accurate cursor positions', () => {
    const bold = computeMarkdownFormat('hello world', 6, 11, 'bold');
    expect(bold.nextValue).toBe('hello **world**');
    expect(bold.cursorPos).toBe(15);

    const h2 = computeMarkdownFormat('alpha\nbeta', 0, 10, 'h2');
    expect(h2.nextValue).toBe('## alpha\n## beta');

    const emptyItalic = computeMarkdownFormat('', 0, 0, 'italic');
    expect(emptyItalic.nextValue).toBe('*cursieve tekst*');
    expect(emptyItalic.cursorPos).toBe(15);

    expect(computeMarkdownFormat('x', 1, 1, 'hr').nextValue).toContain('---');
    expect(computeMarkdownFormat('x', 1, 1, 'table').nextValue).toContain('| Kolom 1 |');
    expect(computeMarkdownFormat('a', 0, 1, 'code').nextValue).toBe('`a`');
    expect(computeMarkdownFormat('a', 0, 1, 'strike').nextValue).toBe('~~a~~');
    expect(computeMarkdownFormat('a', 0, 1, 'h3').nextValue).toBe('### a');
    expect(computeMarkdownFormat('a', 0, 1, 'ul').nextValue).toBe('- a');
    expect(computeMarkdownFormat('a', 0, 1, 'ol').nextValue).toBe('1. a');
    expect(computeMarkdownFormat('a', 0, 1, 'quote').nextValue).toBe('> a');
  });
});
