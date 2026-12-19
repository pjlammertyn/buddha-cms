export type CodeLanguage = 'html-go' | 'yaml' | 'css' | 'ts';

function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

function span(cls: string, text: string): string {
  return `<span class="tok-${cls}">${escapeHtml(text)}</span>`;
}

function highlightGoAction(action: string): string {
  const m = action.match(/^(\{\{-?)([\s\S]*?)(-?\}\})$/);
  if (!m) return span('tpl', action);
  const [, open, inner, close] = m;

  // Highlight Go template comment {{/* ... */}}
  if (/^\s*\/\*[\s\S]*\*\/\s*$/.test(inner)) {
    return span('brace', open) + span('comment', inner) + span('brace', close);
  }

  const tokenRe =
    /("(?:\\.|[^"\\])*"|`[^`]*`|\b(?:if|else|end|range|with|define|template|block|and|or|not|eq|ne|lt|le|gt|ge|len|dict|upper|t|optionLabel|component)\b|\$[a-zA-Z0-9_]+|\.[a-zA-Z0-9_.]+|\b\d+(?:\.\d+)?\b)/g;

  let out = '';
  let last = 0;
  let match: RegExpExecArray | null;
  while ((match = tokenRe.exec(inner)) !== null) {
    if (match.index > last) {
      out += escapeHtml(inner.slice(last, match.index));
    }
    const tok = match[0];
    if (tok.startsWith('"') || tok.startsWith('`')) {
      out += span('string', tok);
    } else if (tok.startsWith('.') || tok.startsWith('$')) {
      out += span('var', tok);
    } else if (/^\d/.test(tok)) {
      out += span('number', tok);
    } else {
      out += span('keyword', tok);
    }
    last = tokenRe.lastIndex;
  }
  if (last < inner.length) {
    out += escapeHtml(inner.slice(last));
  }
  return span('brace', open) + out + span('brace', close);
}

function highlightHtmlTag(tag: string): string {
  const m = tag.match(/^(<\/?)([a-zA-Z0-9:-]+)([\s\S]*?)(\/?>)$/);
  if (!m) return escapeHtml(tag);
  const [, open, name, attrs, close] = m;

  let out = span('punct', open) + span('tag', name);
  const attrRe = /(\{\{[\s\S]*?\}\})|(\s+)([a-zA-Z0-9_:@.-]+)(=)("[^"]*"|'[^']*'|[^\s>]+)?|(\s+)([a-zA-Z0-9_:@.-]+)/g;
  let last = 0;
  let match: RegExpExecArray | null;
  while ((match = attrRe.exec(attrs)) !== null) {
    if (match.index > last) {
      out += escapeHtml(attrs.slice(last, match.index));
    }
    if (match[1]) {
      out += highlightGoAction(match[1]);
    } else if (match[3]) {
      out += escapeHtml(match[2] || '') + span('attr', match[3]) + span('punct', match[4]);
      if (match[5]) {
        // Highlight any {{...}} embedded inside attribute values
        out += match[5].replace(/(\{\{[\s\S]*?\}\})|([^{}]+)/g, (part, goPart) =>
          goPart ? highlightGoAction(goPart) : span('string', part)
        );
      }
    } else if (match[7]) {
      out += escapeHtml(match[6] || '') + span('attr', match[7]);
    }
    last = attrRe.lastIndex;
  }
  if (last < attrs.length) {
    out += escapeHtml(attrs.slice(last));
  }
  out += span('punct', close);
  return out;
}

function highlightHtmlGo(code: string): string {
  const re = /(<!--[\s\S]*?-->)|(\{\{[\s\S]*?\}\})|(<\/?[a-zA-Z0-9:-]+(?:\{\{[\s\S]*?\}\}|"[^"]*"|'[^']*'|[^<>])*?\/?>)/g;
  let out = '';
  let last = 0;
  let match: RegExpExecArray | null;
  while ((match = re.exec(code)) !== null) {
    if (match.index > last) {
      out += escapeHtml(code.slice(last, match.index));
    }
    if (match[1]) {
      out += span('comment', match[1]);
    } else if (match[2]) {
      out += highlightGoAction(match[2]);
    } else if (match[3]) {
      out += highlightHtmlTag(match[3]);
    }
    last = re.lastIndex;
  }
  if (last < code.length) {
    out += escapeHtml(code.slice(last));
  }
  return out;
}

function highlightYamlValue(val: string): string {
  const trimmed = val.trim();
  if (!trimmed) return escapeHtml(val);
  // Inline comment
  const commentIdx = val.search(/\s+#/);
  if (commentIdx >= 0 && !val.slice(0, commentIdx).includes('"') && !val.slice(0, commentIdx).includes("'")) {
    return highlightYamlValue(val.slice(0, commentIdx)) + span('comment', val.slice(commentIdx));
  }
  if (/^(?:"(?:\\.|[^"\\])*"|'(?:''|[^'])*')$/.test(trimmed)) {
    return span('string', val);
  }
  if (/^(?:true|false|null|~)$/i.test(trimmed)) {
    return span('number', val);
  }
  if (/^-?\d+(?:\.\d+)?$/.test(trimmed)) {
    return span('number', val);
  }
  if (trimmed.startsWith('[') && trimmed.endsWith(']')) {
    return val.replace(/(\[|\]|,)|([^[\],]+)/g, (part, p) => (p ? span('punct', part) : span('string', part)));
  }
  return span('string', val);
}

function highlightYaml(code: string): string {
  return code
    .split('\n')
    .map((line) => {
      if (/^\s*#/.test(line)) {
        return span('comment', line);
      }
      const kvMatch = line.match(/^(\s*)(-\s+)?([a-zA-Z0-9_.-]+)(:)([\s\S]*)$/);
      if (kvMatch) {
        const [, indent, dash, key, colon, rest] = kvMatch;
        return (
          escapeHtml(indent) +
          (dash ? span('punct', dash) : '') +
          span('tag', key) +
          span('punct', colon) +
          highlightYamlValue(rest)
        );
      }
      const listMatch = line.match(/^(\s*)(-\s+)([\s\S]*)$/);
      if (listMatch) {
        const [, indent, dash, rest] = listMatch;
        return escapeHtml(indent) + span('punct', dash) + highlightYamlValue(rest);
      }
      return escapeHtml(line);
    })
    .join('\n');
}

function highlightCss(code: string): string {
  const re =
    /(\/\*[\s\S]*?\*\/)|("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|(@[a-zA-Z-]+)|(--[a-zA-Z0-9_-]+)|([a-zA-Z-]+)(\s*:)|(#[0-9a-fA-F]{3,8}\b)|(\b-?\d+(?:\.\d+)?(?:px|rem|em|vh|vw|%|ms|s|deg|fr)?\b)|([{}();,])/g;
  let out = '';
  let last = 0;
  let match: RegExpExecArray | null;
  while ((match = re.exec(code)) !== null) {
    if (match.index > last) {
      out += escapeHtml(code.slice(last, match.index));
    }
    if (match[1]) {
      out += span('comment', match[1]);
    } else if (match[2]) {
      out += span('string', match[2]);
    } else if (match[3]) {
      out += span('keyword', match[3]);
    } else if (match[4]) {
      out += span('var', match[4]);
    } else if (match[5]) {
      out += span('tag', match[5]) + span('punct', match[6]);
    } else if (match[7]) {
      out += span('number', match[7]);
    } else if (match[8]) {
      out += span('number', match[8]);
    } else if (match[9]) {
      out += span('punct', match[9]);
    }
    last = re.lastIndex;
  }
  if (last < code.length) {
    out += escapeHtml(code.slice(last));
  }
  return out;
}

function highlightTypeScript(code: string): string {
  const re =
    /(\/\/[^\n]*|\/\*[\s\S]*?\*\/)|('(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*"|`(?:\\.|[^`\\])*`)|(@[a-zA-Z_][a-zA-Z0-9_]*)|\b(import|export|from|default|class|extends|implements|interface|type|const|let|var|function|async|await|return|if|else|for|while|switch|case|break|continue|try|catch|finally|throw|new|typeof|instanceof|in|of|as|private|public|protected|readonly|override|static|void|null|undefined|true|false|this|super)\b|(\b\d+(?:\.\d+)?\b)|([{}()[\];,.])/g;
  let out = '';
  let last = 0;
  let match: RegExpExecArray | null;
  while ((match = re.exec(code)) !== null) {
    if (match.index > last) {
      out += escapeHtml(code.slice(last, match.index));
    }
    if (match[1]) {
      out += span('comment', match[1]);
    } else if (match[2]) {
      out += span('string', match[2]);
    } else if (match[3]) {
      out += span('attr', match[3]);
    } else if (match[4]) {
      out += span('keyword', match[4]);
    } else if (match[5]) {
      out += span('number', match[5]);
    } else if (match[6]) {
      out += span('punct', match[6]);
    }
    last = re.lastIndex;
  }
  if (last < code.length) {
    out += escapeHtml(code.slice(last));
  }
  return out;
}

/**
 * Highlights HTML+Go templates, YAML schemas, CSS, or TypeScript into XSS-safe HTML spans.
 * Always appends a trailing space on trailing newlines so <pre> height matches <textarea>.
 */
export function highlightCode(code: string, lang: CodeLanguage): string {
  let html = '';
  switch (lang) {
    case 'html-go':
      html = highlightHtmlGo(code);
      break;
    case 'yaml':
      html = highlightYaml(code);
      break;
    case 'css':
      html = highlightCss(code);
      break;
    case 'ts':
      html = highlightTypeScript(code);
      break;
  }
  if (code.endsWith('\n')) {
    html += ' ';
  }
  return html;
}
