import { describe, expect, it, beforeEach } from 'vitest';
import { adminLangSignal, adminMessagesSignal } from '../../stores/admin-i18n';
import type { Schema } from '../../stores/cms-store';
import {
  buildBlockSnippet,
  buildComponentSnippet,
  buildDraggableBlocks,
  buildDraggableComponents,
  buildDraggableSnippets,
  buildFieldSnippet,
  dragSnippetForTemplate,
  getTemplatePaneErrorLines,
  groupTemplates,
  langForFilePath,
  toPascalCase,
} from './studio-snippets';

describe('studio-snippets', () => {
  beforeEach(() => {
    adminLangSignal.set('en');
    adminMessagesSignal.set({
      'studio.group_layout_pages': 'Pages',
      'studio.group_blocks': 'Blocks',
      'studio.group_search': 'Search',
      'studio.group_components': 'Components',
    });
  });

  it('converts kebab/snake names to PascalCase and builds block/component snippets', () => {
    expect(toPascalCase('my-hero_banner')).toBe('MyHeroBanner');
    expect(buildBlockSnippet('hero')).toContain('block_hero');
    expect(buildBlockSnippet('rich_text')).toContain('block_rich_text');
    expect(buildBlockSnippet('cta')).toBe('{{template "block_cta" .}}');
    expect(buildComponentSnippet('card')).toBe('{{component "card" .card}}');
  });

  it('builds field snippets for component and entity templates', () => {
    expect(buildFieldSnippet({ name: 'heading', type: 'text' }, 'page', true)).toBe('{{.heading}}');
    expect(buildFieldSnippet({ name: 'title', type: 'text' }, 'page', false)).toBe('{{.Current.Title}}');
    expect(buildFieldSnippet({ name: 'lang', type: 'select' }, 'page', false)).toBe('{{.Current.Lang}}');
    expect(buildFieldSnippet({ name: 'url', type: 'text' }, 'page', false)).toBe('{{.Current.Route}}');
    expect(buildFieldSnippet({ name: 'kind', type: 'select' }, 'page', false)).toContain('optionLabel "page" "kind"');
    expect(buildFieldSnippet({ name: 'photo', type: 'image' }, 'page', false)).toContain('component "image"');
    expect(buildFieldSnippet({ name: 'doc', type: 'file' }, 'page', false)).toContain('target="_blank"');
    expect(buildFieldSnippet({ name: 'body', type: 'markdown' }, 'page', false)).toContain('ContentHTML');
    expect(buildFieldSnippet({ name: 'tags', type: 'multiselect', relation: 'tag' }, 'page', false)).toContain(
      '.Current.Related "tags"',
    );
    expect(buildFieldSnippet({ name: 'tags', type: 'multiselect' }, 'page', false)).toBe(
      '{{.Current.Field "tags"}}',
    );
  });

  it('maps file paths to highlight languages and drag snippets', () => {
    expect(langForFilePath('styles/main.css')).toBe('css');
    expect(langForFilePath('schemas/page.yaml')).toBe('yaml');
    expect(langForFilePath('schemas/page.yml')).toBe('yaml');
    expect(langForFilePath('widgets/foo/foo.ts')).toBe('ts');
    expect(langForFilePath('templates/page.html')).toBe('html-go');

    expect(dragSnippetForTemplate('components/card/card.html')).toBe('{{component "card" .card}}');
    expect(dragSnippetForTemplate('blocks/hero.html')).toContain('block_hero');
    expect(dragSnippetForTemplate('page.html')).toBeNull();
  });

  it('filters validation error lines by active pane phase', () => {
    expect(getTemplatePaneErrorLines('html', null)).toBeUndefined();
    expect(getTemplatePaneErrorLines('html', { ok: true, line: 3 })).toBeUndefined();
    expect(
      getTemplatePaneErrorLines('html', {
        ok: false,
        phase: 'html',
        issues: [{ line: 2, message: 'a' }, { line: 0, message: 'b' }, { line: 5, message: 'c' }],
      }),
    ).toEqual([2, 5]);
    expect(getTemplatePaneErrorLines('css', { ok: false, phase: 'html', line: 2 })).toBeUndefined();
    expect(getTemplatePaneErrorLines('css', { ok: false, phase: 'css', line: 7 })).toEqual([7]);
  });

  it('groups templates and builds draggable snippet/component/block lists', () => {
    const templates = [
      { name: 'page.html', path: 'site/templates/page.html', content: '' },
      { name: 'blocks/hero.html', path: 'site/templates/blocks/hero.html', content: '' },
      { name: 'search/global.html', path: 'site/templates/search/global.html', content: '' },
    ];
    const groups = groupTemplates(templates);
    expect(groups.map((g) => g.title)).toEqual(['Pages', 'Blocks', 'Search']);
    expect(groups[1].items[0].displayName).toBe('hero.html');

    const schema: Schema = {
      name: 'page',
      folder: 'content/pages',
      fields: [{ name: 'title', label: 'Title', type: 'text' }],
    };
    const snippets = buildDraggableSnippets(schema, false);
    expect(snippets.length).toBe(4);
    expect(buildDraggableSnippets(schema, true)).toHaveLength(1);

    const comps = buildDraggableComponents(
      new Map([['hero', 'Hero Banner']]),
      [
        {
          name: 'hero',
          scope: 'site',
          files: [{ name: 'hero.html', path: 'p', content: '' }],
        },
        {
          name: 'hero',
          scope: 'site',
          files: [{ name: 'hero.html', path: 'p', content: '' }],
        },
        {
          name: 'ts-only',
          scope: 'widget',
          files: [{ name: 'ts-only.ts', path: 'p', content: '' }],
        },
      ],
      [],
    );
    expect(comps).toEqual([
      { label: 'Hero Banner (hero)', type: 'component', snippet: '{{component "hero" .hero}}' },
    ]);

    expect(buildDraggableBlocks(templates)).toEqual([
      { label: 'Hero (block_hero)', type: 'block', snippet: buildBlockSnippet('hero') },
    ]);
  });
});
