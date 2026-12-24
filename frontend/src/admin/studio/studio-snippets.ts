import type { Schema, SchemaField } from '../../stores/cms-store';
import { localized, t } from '../../stores/admin-i18n';
import type { CodeLanguage } from '../../utils/code-highlight';
import type {
  AdminComponentBundle,
  AdminFileItem,
  DraggableSnippet,
  ValidationState,
} from './studio-types';

export function toPascalCase(name: string): string {
  return name
    .split(/[_-]+/)
    .filter(Boolean)
    .map((p) => p.charAt(0).toUpperCase() + p.slice(1))
    .join('');
}

export function buildBlockSnippet(blockName: string): string {
  switch (blockName) {
    case 'hero':
      return '{{template "block_hero" (dict "Block" $blk "Site" $.Site)}}';
    case 'rich_text':
      return '{{template "block_rich_text" (dict "Block" $blk "Site" $.Site "IsDraft" $.IsDraft)}}';
    default:
      return `{{template "block_${blockName}" .}}`;
  }
}

export function buildComponentSnippet(compName: string): string {
  return `{{component "${compName}" .${compName}}}`;
}

export function buildFieldSnippet(
  field: SchemaField,
  schemaName: string,
  isComponentTemplate: boolean,
): string {
  if (isComponentTemplate) {
    return `{{.${field.name}}}`;
  }
  if (field.name === 'title') {
    return '{{.Current.Title}}';
  }
  if (field.name === 'lang') {
    return '{{.Current.Lang}}';
  }
  if (field.name === 'url') {
    return '{{.Current.Route}}';
  }
  switch (field.type) {
    case 'select':
    case 'radio':
      if (schemaName) {
        return `{{optionLabel "${schemaName}" "${field.name}" (.Current.Field "${field.name}") .Current.Lang}}`;
      }
      return `{{.Current.Field "${field.name}"}}`;
    case 'image':
      return `{{$img := .Current.Image "${field.name}"}}{{if $img}}{{component "image" $img "alt_fallback" .Current.Title}}{{end}}`;
    case 'file':
    case 'media':
      return `{{$file := .Current.Field "${field.name}"}}{{if $file}}<a href="{{$file}}" target="_blank" rel="noopener">{{$file}}</a>{{end}}`;
    case 'markdown':
      return `<div class="markdown-body">{{.Current.ContentHTML}}</div>`;
    case 'multiselect':
      if (field.relation) {
        return `{{$rel := .Current.Related "${field.name}"}}\n{{if $rel}}\n<ul>\n  {{range $rel}}\n  <li><a href="{{.Route}}">{{.Title}}</a></li>\n  {{end}}\n</ul>\n{{end}}`;
      }
      return `{{.Current.Field "${field.name}"}}`;
    default:
      return `{{.Current.Field "${field.name}"}}`;
  }
}

export function langForFilePath(p: string): CodeLanguage {
  if (p.endsWith('.css')) return 'css';
  if (p.endsWith('.yaml') || p.endsWith('.yml')) return 'yaml';
  if (p.endsWith('.ts')) return 'ts';
  return 'html-go';
}

export function dragSnippetForTemplate(relName: string): string | null {
  if (relName.startsWith('components/')) {
    const name = relName.replace(/^.*\//, '').replace(/\.html$/i, '');
    return name ? buildComponentSnippet(name) : null;
  }
  if (relName.startsWith('blocks/')) {
    const name = relName.slice('blocks/'.length).replace(/\.html$/i, '');
    return name ? buildBlockSnippet(name) : null;
  }
  return null;
}

export function getTemplatePaneErrorLines(
  pane: 'html' | 'css',
  valState: ValidationState | null,
): number[] | undefined {
  if (!valState || valState.ok) return undefined;
  const isCSSPhase = valState.phase === 'css';
  if ((pane === 'css') !== isCSSPhase) return undefined;
  const rawLines =
    valState.issues && valState.issues.length > 0
      ? valState.issues.map((i) => i.line)
      : valState.line
        ? [valState.line]
        : [];
  const mapped = rawLines.filter((line) => line > 0);
  return mapped.length > 0 ? mapped : undefined;
}

export function groupTemplates(
  list: AdminFileItem[],
): Array<{ title: string; items: Array<{ item: AdminFileItem; displayName: string }> }> {
  const pagesAndLayout: Array<{ item: AdminFileItem; displayName: string }> = [];
  const blocks: Array<{ item: AdminFileItem; displayName: string }> = [];
  const components: Array<{ item: AdminFileItem; displayName: string }> = [];
  const search: Array<{ item: AdminFileItem; displayName: string }> = [];

  for (const item of list) {
    if (item.name.startsWith('blocks/')) {
      blocks.push({ item, displayName: item.name.slice('blocks/'.length) });
    } else if (item.name.startsWith('components/')) {
      components.push({ item, displayName: item.name.slice('components/'.length) });
    } else if (item.name.startsWith('search/')) {
      search.push({ item, displayName: item.name.slice('search/'.length) });
    } else {
      pagesAndLayout.push({ item, displayName: item.name });
    }
  }

  const groups = [
    { title: t('studio.group_layout_pages'), items: pagesAndLayout },
    { title: t('studio.group_blocks'), items: blocks },
    { title: t('studio.group_search'), items: search },
    { title: t('studio.group_components'), items: components },
  ];
  return groups.filter((g) => g.items.length > 0);
}

export function buildDraggableSnippets(
  activeSchema: Schema | undefined,
  isComp: boolean,
): DraggableSnippet[] {
  const items: DraggableSnippet[] = [];

  if (activeSchema) {
    for (const f of activeSchema.fields) {
      items.push({
        label: `${localized(f.label, f.labels) || f.name} (${f.name})`,
        type: f.type,
        snippet: buildFieldSnippet(f, activeSchema.name, isComp),
      });
    }
  }

  if (!isComp) {
    items.push(
      { label: 'Route URL', type: 'meta', snippet: '{{.Current.Route}}' },
      { label: 'Site Title', type: 'settings', snippet: '{{.Settings.SiteTitle}}' },
      { label: 'Conditional Block', type: 'logic', snippet: '{{if .Current.Title}}\n  ...\n{{end}}' },
    );
  }
  return items;
}

export function buildDraggableComponents(
  schemaLabels: Map<string, string>,
  siteComponents: AdminComponentBundle[],
  siteWidgets: AdminComponentBundle[],
): DraggableSnippet[] {
  const seen = new Set<string>();
  const items: DraggableSnippet[] = [];

  for (const bundle of [...siteComponents, ...siteWidgets]) {
    const hasHtml = bundle.files.some((f) => f.name.endsWith('.html'));
    if (!hasHtml || seen.has(bundle.name)) continue;
    seen.add(bundle.name);
    items.push({
      label: `${schemaLabels.get(bundle.name) || toPascalCase(bundle.name)} (${bundle.name})`,
      type: 'component',
      snippet: buildComponentSnippet(bundle.name),
    });
  }
  return items;
}

export function buildDraggableBlocks(templates: AdminFileItem[]): DraggableSnippet[] {
  const items: DraggableSnippet[] = [];
  for (const tmpl of templates) {
    if (!tmpl.name.startsWith('blocks/')) continue;
    const name = tmpl.name.slice('blocks/'.length).replace(/\.html$/i, '');
    if (!name) continue;
    items.push({
      label: `${toPascalCase(name)} (block_${name})`,
      type: 'block',
      snippet: buildBlockSnippet(name),
    });
  }
  return items;
}
