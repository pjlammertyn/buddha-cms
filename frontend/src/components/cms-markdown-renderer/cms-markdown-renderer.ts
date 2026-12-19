import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { unsafeHTML } from 'lit/directives/unsafe-html.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { componentTemplatesSignal, componentsSignal, entitiesByTypeSignal, schemasSignal, type SelectOption } from '../../stores/cms-store';
import { localized } from '../../stores/admin-i18n';

function escapeHtml(str: string): string {
  return str
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function getNestedValue(obj: any, path: string): any {
  const parts = path.replace(/^\./, '').split('.');
  let curr = obj;
  for (const part of parts) {
    if (curr === null || curr === undefined || typeof curr !== 'object') {
      return undefined;
    }
    curr = curr[part];
  }
  return curr;
}

function evaluateGoTemplate(templateHtml: string, data: Record<string, any>, depth = 0): string {
  let output = templateHtml;

  // Process conditional blocks: {{if ...}}...{{else}}...{{end}} (with optional - whitespace trimmers)
  // Evaluates innermost blocks first to safely support nested conditionals
  const ifRegex = /\{\{-?\s*if\s+([^}]+?)\s*-?\}\}((?:(?!\{\{-?\s*if)[\s\S])*?)(?:\{\{-?\s*else\s*-?\}\}((?:(?!\{\{-?\s*if)[\s\S])*?))?\{\{-?\s*end\s*-?\}\}/;
  let guard = 0;
  while (ifRegex.test(output) && guard < 50) {
    guard++;
    output = output.replace(ifRegex, (_, condition: string, thenBlock: string, elseBlock = '') => {
      condition = condition.trim();
      let truthy = false;
      if (condition.startsWith('.')) {
        const val = getNestedValue(data, condition);
        truthy = val !== undefined && val !== null && val !== '' && val !== false;
      } else if (condition.startsWith('eq ')) {
        const parts = condition.slice(3).trim().split(/\s+/);
        const a = parts[0]?.startsWith('.') ? getNestedValue(data, parts[0]) : parts[0]?.replace(/^["']|["']$/g, '');
        const b = parts[1]?.startsWith('.') ? getNestedValue(data, parts[1]) : parts[1]?.replace(/^["']|["']$/g, '');
        truthy = a === b;
      }
      return truthy ? thenBlock : elseBlock;
    });
  }

  // Process nested component embeds: {{component "child" .child}} or {{component "image" .image "class" "media-photo"}}
  if (depth < 5) {
    const templates = componentTemplatesSignal.get();
    output = output.replace(
      /\{\{component\s+["']([a-zA-Z0-9_-]+)["']\s+\.([a-zA-Z0-9_.]+)([^}]*)\}\}/g,
      (_, compName: string, path: string, extraArgs: string) => {
        const childData = getNestedValue(data, path);
        const childTmpl = templates[compName];
        if (!childTmpl || !childData || typeof childData !== 'object') {
          return '';
        }
        const merged: Record<string, any> = { ...(childData as Record<string, any>) };
        const extraRe = /["']([a-zA-Z0-9_-]+)["']\s+(?:"([^"]*)"|'([^']*)'|\.([a-zA-Z0-9_.]+))/g;
        let em: RegExpExecArray | null;
        while ((em = extraRe.exec(extraArgs || '')) !== null) {
          const key = em[1];
          const val = em[4] ? getNestedValue(data, em[4]) : (em[2] ?? em[3] ?? '');
          if (key === 'alt_fallback') {
            if (!merged.alt) merged.alt = val;
          } else {
            merged[key] = val;
          }
        }
        return evaluateGoTemplate(childTmpl, merged, depth + 1);
      }
    );
  }

  // Process variable placeholders: {{.property}} or {{.nested.property}}
  output = output.replace(/\{\{\.([a-zA-Z0-9_.]+)\}\}/g, (_, path: string) => {
    const val = getNestedValue(data, path);
    return val !== undefined && val !== null ? escapeHtml(String(val)) : '';
  });

  return output.trim();
}

function parseComponentProps(raw: string): Record<string, any> {
  const result: Record<string, any> = {};
  const trimmed = raw.trim();
  if (!trimmed) return result;

  const lines = trimmed.split('\n');
  let isYaml = false;
  for (const line of lines) {
    if (line.includes(':')) {
      isYaml = true;
      break;
    }
  }

  if (isYaml) {
    let currentKey = '';
    let currentObj: Record<string, any> | null = null;

    for (const line of lines) {
      const matchNested = line.match(/^\s+([a-zA-Z0-9_-]+):\s*(.*)$/);
      const matchKeyVal = line.match(/^([a-zA-Z0-9_-]+):\s*(.*)$/);

      if (matchNested && currentKey && currentObj) {
        const subKey = matchNested[1];
        const subVal = matchNested[2].trim().replace(/^["']|["']$/g, '');
        currentObj[subKey] = subVal;
      } else if (matchKeyVal) {
        currentKey = matchKeyVal[1];
        const val = matchKeyVal[2].trim().replace(/^["']|["']$/g, '');
        if (val === '') {
          currentObj = {};
          result[currentKey] = currentObj;
        } else {
          currentObj = null;
          result[currentKey] = val;
        }
      }
    }
    if (Object.keys(result).length > 0) {
      return result;
    }
  }

  const attrRegex = /([a-zA-Z0-9_-]+)="([^"]*)"/g;
  let match: RegExpExecArray | null;
  while ((match = attrRegex.exec(raw)) !== null) {
    result[match[1]] = match[2];
  }
  return result;
}

const UNSUPPORTED_GO_TMPL_RE = /\{\{-?\s*(?:range|with|define|template|block)\b|\{\{-?\s*\$[a-zA-Z0-9_]+\s*:=/;

function renderDirectoryPreview(schemaKey: string, props: Record<string, any>): string {
  const entitiesByType = entitiesByTypeSignal.get();
  const schemas = schemasSignal.get();
  const matchedSchema = schemas.find((s) => s.name === schemaKey);
  const items: SelectOption[] = entitiesByType[schemaKey] ?? [];
  const total = items.length;
  const maxShow = 6;
  const visible = items.slice(0, maxShow);
  const remaining = Math.max(0, total - visible.length);

  const placeholder = String(props.placeholder || '').trim();
  const facetLabel = String(props.facet_label || '').trim();
  const pageSize = String(props.page_size || '').trim();
  const schemaLabel = localized(matchedSchema?.label, matchedSchema?.labels) || schemaKey;

  const cards = visible
    .map(
      (it) =>
        `<li class="cms-preview-dir-card"><strong>${escapeHtml(localized(it.label, it.labels) || it.value)}</strong>${it.route ? `<small>${escapeHtml(it.route)}</small>` : ''}</li>`
    )
    .join('');
  const moreCard =
    remaining > 0 ? `<li class="cms-preview-dir-card cms-preview-dir-more">+ ${remaining} ${escapeHtml(schemaLabel)}</li>` : '';

  const barParts: string[] = [];
  if (placeholder) {
    barParts.push(`<span class="cms-preview-dir-search">${escapeHtml(placeholder)}</span>`);
  }
  if (facetLabel) {
    barParts.push(`<span class="cms-preview-dir-pill">${escapeHtml(facetLabel)}</span>`);
  }
  const metaParts = [`${total} items`];
  if (pageSize) {
    metaParts.push(`${pageSize} / p.`);
  }
  barParts.push(`<span class="cms-preview-dir-meta">${escapeHtml(metaParts.join(' · '))}</span>`);

  const listBody =
    visible.length > 0
      ? `<ul class="cms-preview-dir-grid">${cards}${moreCard}</ul>`
      : `<p class="cms-preview-dir-empty">${escapeHtml(schemaLabel)} (${total})</p>`;

  return `\n\n<div class="cms-component cms-preview-directory"><div class="cms-preview-dir-bar">${barParts.join('')}</div>${listBody}</div>\n\n`;
}

function renderComponentHtml(name: string, props: Record<string, any>): string {
  // Client-side preview for structured list components that use Go range/split templates
  if (name === 'quick_actions' && props.items) {
    const cards = String(props.items)
      .split('||')
      .map((chunk) => chunk.split('::').map((p) => p.trim()))
      .filter((parts) => parts.length >= 2 && parts[0] && parts[1])
      .map(
        ([label, href, icon, desc]) =>
          `<li class="cms-preview-qa-card">${icon ? `<img src="${escapeHtml(icon)}" alt="" width="28" height="28" />` : ''}<strong>${escapeHtml(label)}</strong>${desc ? `<span>${escapeHtml(desc)}</span>` : ''}<small>${escapeHtml(href)}</small></li>`
      )
      .join('');
    return `\n\n<div class="cms-component cms-component-quick-actions">${props.heading ? `<h4>${escapeHtml(String(props.heading))}</h4>` : ''}<ul class="cms-preview-qa-grid">${cards}</ul></div>\n\n`;
  }
  if (name === 'accordion' && props.items) {
    const rows = String(props.items)
      .split('||')
      .map((chunk) => chunk.split('::').map((p) => p.trim()))
      .filter((parts) => parts[0])
      .map(([q, a]) => `<div class="cms-preview-acc-item"><strong>▸ ${escapeHtml(q)}</strong>${a ? `<p>${escapeHtml(a)}</p>` : ''}</div>`)
      .join('');
    return `\n\n<div class="cms-component cms-component-accordion">${props.heading ? `<h4>${escapeHtml(String(props.heading))}</h4>` : ''}${rows}</div>\n\n`;
  }
  const norm = name.replace(/-/g, '_');
  const compSchema = (componentsSignal.get() || []).find((c) => c.name === name || c.name === norm);
  const listField = compSchema?.fields?.find((fld) => fld.list_editor?.columns?.length && props[fld.name]);
  if (listField && listField.list_editor) {
    const rowSep = listField.list_editor.row_sep || '|';
    const colSep = listField.list_editor.col_sep || ':';
    const rows = String(props[listField.name])
      .split(rowSep)
      .map((s) => {
        const idx = s.indexOf(colSep);
        return idx > 0 ? [s.slice(0, idx).trim(), s.slice(idx + colSep.length).trim()] : [s.trim(), ''];
      })
      .filter(([first]) => first)
      .map(([first, rest]) => `<li><strong>${escapeHtml(first)}${rest ? ':' : ''}</strong>${rest ? ' ' + escapeHtml(rest) : ''}</li>`)
      .join('');
    const kebab = escapeHtml(name.replace(/_/g, '-'));
    return `\n\n<div class="cms-component cms-component-${kebab}">${props.heading ? `<h4>${escapeHtml(String(props.heading))}</h4>` : ''}<ul>${rows}</ul></div>\n\n`;
  }

  const templates = componentTemplatesSignal.get();
  const tmpl = templates[name] || templates[norm];
  if (norm === 'search_page') {
    const scope = escapeHtml(String(props.scope || 'global').trim() || 'global');
    const placeholder = escapeHtml(String(props.placeholder || 'Zoeken...').trim());
    const pageSize = String(props.page_size || '5').trim();
    return `\n\n<div class="cms-component cms-preview-directory"><div class="cms-preview-dir-bar"><span class="cms-preview-dir-search">${placeholder}</span><span class="cms-preview-dir-pill">${scope}</span><span class="cms-preview-dir-meta">${escapeHtml(pageSize)} / p.</span></div></div>\n\n`;
  }

  const loadedSchemas = schemasSignal.get();
  let inferredSchema = String(props.schema || '').trim();
  if (!inferredSchema && norm.endsWith('_list')) {
    const candidate = norm.slice(0, -5);
    if (loadedSchemas.some((s) => s.name === candidate && !s.singleton)) {
      inferredSchema = candidate;
    }
  }
  const isDirectoryComponent =
    Boolean(inferredSchema) &&
    (norm.endsWith('_list') || Boolean(tmpl && /\{\{-?\s*range\s+\.Items\b/.test(tmpl)));
  if (isDirectoryComponent) {
    return renderDirectoryPreview(inferredSchema, props);
  }

  if (tmpl && !UNSUPPORTED_GO_TMPL_RE.test(tmpl)) {
    const evaluated = evaluateGoTemplate(tmpl, props);
    if (!/\{\{[\s\S]*?\}\}/.test(evaluated)) {
      return '\n\n' + evaluated + '\n\n';
    }
  }

  // Generic fallback for any component without a template
  let html = `\n\n<div class="cms-component cms-component-${escapeHtml(name)}">\n  <strong>${escapeHtml(name)}</strong>\n  <ul>\n`;
  for (const [k, v] of Object.entries(props)) {
    if (typeof v === 'object' && v !== null) {
      html += `    <li><em>${escapeHtml(k)}</em>: ${escapeHtml(JSON.stringify(v))}</li>\n`;
    } else {
      html += `    <li><em>${escapeHtml(k)}</em>: ${escapeHtml(String(v))}</li>\n`;
    }
  }
  html += '  </ul>\n</div>\n\n';
  return html;
}

function preprocessComponents(md: string): string {
  const compRegex = /:::component:([a-zA-Z0-9_-]+)(?:[ \t]+([^\r\n]*?):::|\r?\n([\s\S]*?)\r?\n[ \t]*:::[ \t]*$)/gm;
  return md.replace(compRegex, (_, name, inlineProps, blockProps) => {
    const props = parseComponentProps(inlineProps || blockProps || '');
    return renderComponentHtml(name, props);
  });
}

@customElement('cms-markdown-renderer')
export class MarkdownRenderer extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private markdownSignal = signal<string | null>(null);
  private renderedHtmlSignal = signal<string | null>(null);
  private lastTemplatesRef: Record<string, string> | null = null;
  private lastEntitiesRef: Record<string, SelectOption[]> | null = null;
  private ssrNodes: ChildNode[] = [];
  private hasCapturedInitial = false;

  @property({ type: String })
  set markdown(value: string) {
    if (value !== undefined && value !== null && value !== this.markdownSignal.get()) {
      this.markdownSignal.set(value);
      void this.parseAndSanitize(value);
    }
  }
  get markdown(): string {
    return this.markdownSignal.get() ?? '';
  }

  private async parseAndSanitize(md: string) {
    const [{ marked }, { default: DOMPurify }] = await Promise.all([
      import('marked'),
      import('dompurify'),
    ]);
    if (this.markdownSignal.get() !== md) {
      return;
    }
    const withComponents = preprocessComponents(md);
    const rawHtml = marked.parse(withComponents, { async: false }) as string;
    this.renderedHtmlSignal.set(
      DOMPurify.sanitize(rawHtml, {
        ADD_TAGS: ['figure', 'figcaption', 'cms-map', 'cms-video', 'cms-podcast', 'cms-public-form'],
        ADD_ATTR: ['loading', 'link', 'description', 'type', 'height', 'form-id'],
      })
    );
  }

  connectedCallback() {
    if (!this.hasCapturedInitial) {
      this.ssrNodes = Array.from(this.childNodes);
      this.hasCapturedInitial = true;
    }
    super.connectedCallback();
  }

  render() {
    const templates = componentTemplatesSignal.get();
    const entities = entitiesByTypeSignal.get();
    const md = this.markdownSignal.get();
    if (md !== null && (templates !== this.lastTemplatesRef || entities !== this.lastEntitiesRef)) {
      this.lastTemplatesRef = templates;
      this.lastEntitiesRef = entities;
      void this.parseAndSanitize(md);
    }

    const cleanHtml = this.renderedHtmlSignal.get();
    if (cleanHtml === null) {
      // Preserve Go-prerendered Light DOM children untouched until a client signal updates.
      return nothing;
    }
    if (this.ssrNodes.length > 0) {
      for (const node of this.ssrNodes) {
        node.remove();
      }
      this.ssrNodes = [];
    }
    return html`<div class="markdown-body">${unsafeHTML(cleanHtml)}</div>`;
  }
}
