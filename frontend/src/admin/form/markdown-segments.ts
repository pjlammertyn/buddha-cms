import { componentsSignal } from '../../stores/cms-store';
import { localized } from '../../stores/admin-i18n';

export type MarkdownSegment =
  | { kind: 'text'; raw: string; start: number; end: number }
  | { kind: 'component'; name: string; rawProps: string; raw: string; start: number; end: number };

export type MarkdownFormatKind =
  | 'h2'
  | 'h3'
  | 'bold'
  | 'italic'
  | 'strike'
  | 'code'
  | 'ul'
  | 'ol'
  | 'quote'
  | 'table'
  | 'hr';

export function parseComponentYamlProps(raw: string): Record<string, any> {
  const props: Record<string, any> = {};
  const lines = (raw || '').split(/\r?\n/);
  let currentObjKey: string | null = null;
  const unquote = (v: string) => {
    const t = v.trim();
    if (t.startsWith('"') && t.endsWith('"')) {
      try {
        return JSON.parse(t);
      } catch {
        return t.slice(1, -1).replace(/\\n/g, '\n').replace(/\\"/g, '"').replace(/\\\\/g, '\\');
      }
    }
    if (t.startsWith("'") && t.endsWith("'")) {
      return t.slice(1, -1).replace(/''/g, "'");
    }
    return t;
  };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (!line.trim()) continue;
    if (currentObjKey && /^\s{2,}/.test(line)) {
      const subM = line.trim().match(/^([a-zA-Z0-9_-]+):\s*(.*)$/);
      if (subM) {
        props[currentObjKey][subM[1]] = unquote(subM[2]);
      }
      continue;
    }
    currentObjKey = null;
    const m = line.match(/^([a-zA-Z0-9_-]+):\s*(.*)$/);
    if (m) {
      const rhs = m[2].trim();
      if (rhs === '|' || rhs === '|-' || rhs === '|+' || rhs === '>' || rhs === '>-') {
        const isFolded = rhs.startsWith('>');
        const blockLines: string[] = [];
        let baseIndent = '';
        let j = i + 1;
        for (; j < lines.length; j++) {
          const bl = lines[j];
          if (bl.trim() === '') {
            blockLines.push('');
            continue;
          }
          const indentMatch = bl.match(/^(\s+)/);
          if (!indentMatch) {
            break;
          }
          if (!baseIndent) {
            baseIndent = indentMatch[1];
          }
          blockLines.push(bl.startsWith(baseIndent) ? bl.slice(baseIndent.length) : bl.trimStart());
        }
        while (blockLines.length > 0 && blockLines[blockLines.length - 1] === '') {
          blockLines.pop();
        }
        if (isFolded) {
          props[m[1]] = blockLines
            .map((l) => (l === '' ? '\n\n' : l))
            .join(' ')
            .replace(/ *\n\n */g, '\n\n')
            .trim();
        } else {
          props[m[1]] = blockLines.join('\n');
        }
        i = j - 1;
      } else if (!rhs) {
        currentObjKey = m[1];
        props[currentObjKey] = {};
      } else {
        props[m[1]] = unquote(m[2]);
      }
    } else {
      // Fallback for inline key="value" syntax
      for (const am of line.matchAll(/([a-zA-Z0-9_-]+)="([^"]*)"/g)) {
        props[am[1]] = am[2];
      }
    }
  }
  return props;
}

export function parseMarkdownSegments(text: string): MarkdownSegment[] {
  const segs: MarkdownSegment[] = [];
  const re =
    /:::component:([a-zA-Z0-9_-]+)(?:[ \t]+([^\r\n]*?):::|\r?\n([\s\S]*?)\r?\n[ \t]*:::[ \t]*$)/gm;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) {
      segs.push({ kind: 'text', raw: text.slice(last, m.index), start: last, end: m.index });
    }
    segs.push({
      kind: 'component',
      name: m[1],
      rawProps: (m[2] ?? m[3] ?? '').trim(),
      raw: m[0],
      start: m.index,
      end: m.index + m[0].length,
    });
    last = m.index + m[0].length;
  }
  if (last < text.length || segs.length === 0) {
    segs.push({ kind: 'text', raw: text.slice(last), start: last, end: text.length });
  }
  return segs;
}

export function summarizeComponent(name: string, props: Record<string, any>): string {
  if (name === 'quick_actions' || name === 'accordion') {
    const count = String(props.items || '')
      .split('||')
      .filter((s) => s.trim()).length;
    return [props.heading, `${count} ${count === 1 ? 'item' : 'items'}`].filter(Boolean).join(' · ');
  }
  const norm = name.replace(/-/g, '_');
  const compSchema = (componentsSignal.get() || []).find((c) => c.name === name || c.name === norm);
  const listField = compSchema?.fields?.find((fld) => fld.list_editor?.columns?.length);
  if (listField && listField.list_editor) {
    const sep = listField.list_editor.row_sep || '|';
    const count = String(props[listField.name] || '')
      .split(sep)
      .filter((s) => s.trim()).length;
    return [props.heading || props.title, `${count} ${count === 1 ? 'item' : 'items'}`]
      .filter(Boolean)
      .join(' · ');
  }
  if (name === 'file') {
    return props.label || props.title || props.url || '';
  }
  if (name === 'video' || name === 'podcast' || name === 'map') {
    return props.title || props.link || '';
  }
  if (props.name && props.role) {
    return `${props.name} — ${props.role}`;
  }
  if (props.number) {
    return [props.number, props.label].filter(Boolean).join(' — ');
  }
  return (
    props.heading ||
    props.title ||
    props.label ||
    props.name ||
    (props.body ? summarizeMarkdownText(String(props.body)) : '') ||
    props.image ||
    ''
  );
}

export function summarizeMarkdownText(raw: string): string {
  const segs = parseMarkdownSegments(raw || '');
  const firstMeaningful = segs.find((s) => s.kind === 'component' || s.raw.trim().length > 0);
  if (firstMeaningful && firstMeaningful.kind === 'component') {
    const compSchema = (componentsSignal.get() || []).find((c) => c.name === firstMeaningful.name);
    const label = localized(compSchema?.label, compSchema?.labels) || firstMeaningful.name;
    const summary = summarizeComponent(
      firstMeaningful.name,
      parseComponentYamlProps(firstMeaningful.rawProps),
    );
    return [label, summary].filter(Boolean).join(' · ');
  }
  const firstLine = (raw || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .find((l) => l.length > 0);
  if (!firstLine) return '';
  const cleaned = firstLine
    .replace(/^#{1,6}\s+/, '')
    .replace(/^[-*+>\d.]+\s+/, '')
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/[*_`~]/g, '')
    .trim();
  return cleaned.length > 96 ? `${cleaned.slice(0, 95)}…` : cleaned;
}

export function computeMarkdownFormat(
  value: string,
  start: number,
  end: number,
  kind: MarkdownFormatKind,
): { nextValue: string; cursorPos: number } {
  const sel = value.slice(start, end);
  let replacement = sel;
  let cursorOffset = 0;
  const wrap = (pre: string, post: string, placeholder: string) => {
    const inner = sel || placeholder;
    replacement = pre + inner + post;
    cursorOffset = sel ? replacement.length : pre.length + inner.length;
  };
  const prefixLines = (prefix: string, placeholder: string) => {
    const text = sel || placeholder;
    replacement = text
      .split('\n')
      .map((l) => (l.startsWith(prefix) ? l : prefix + l))
      .join('\n');
    cursorOffset = replacement.length;
  };

  switch (kind) {
    case 'h2':
      prefixLines('## ', 'Koptekst');
      break;
    case 'h3':
      prefixLines('### ', 'Subkop');
      break;
    case 'bold':
      wrap('**', '**', 'vetgedrukte tekst');
      break;
    case 'italic':
      wrap('*', '*', 'cursieve tekst');
      break;
    case 'strike':
      wrap('~~', '~~', 'doorgehaald');
      break;
    case 'code':
      wrap('`', '`', 'code');
      break;
    case 'ul':
      prefixLines('- ', 'Lijstitem');
      break;
    case 'ol':
      prefixLines('1. ', 'Genummerd item');
      break;
    case 'quote':
      prefixLines('> ', 'Citaat');
      break;
    case 'table':
      replacement = '\n| Kolom 1 | Kolom 2 |\n| --- | --- |\n| Waarde 1 | Waarde 2 |\n';
      cursorOffset = replacement.length;
      break;
    case 'hr':
      replacement = '\n\n---\n\n';
      cursorOffset = replacement.length;
      break;
  }

  return {
    nextValue: value.slice(0, start) + replacement + value.slice(end),
    cursorPos: start + cursorOffset,
  };
}
