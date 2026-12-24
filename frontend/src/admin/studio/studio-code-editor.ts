import { html } from 'lit';
import { unsafeHTML } from 'lit/directives/unsafe-html.js';
import { highlightCode, type CodeLanguage } from '../../utils/code-highlight';

export interface CodeEditorDropHandlers {
  onDragOver: (e: DragEvent) => void;
  onDragLeave: () => void;
  onDrop: (e: DragEvent) => void;
  isDragOver: boolean;
}

export function renderCodeEditor(
  id: string,
  lang: CodeLanguage,
  value: string,
  errorLine: number | number[] | undefined,
  onInput: (val: string) => void,
  dropHandlers?: CodeEditorDropHandlers,
  readOnly = false,
) {
  const lines = value.split('\n');
  const lineCount = Math.max(lines.length, 15);
  const highlighted = highlightCode(value, lang);
  const errorLines = new Set<number>(
    Array.isArray(errorLine)
      ? errorLine
      : typeof errorLine === 'number' && errorLine > 0
        ? [errorLine]
        : [],
  );
  return html`
    <div class="studio-code-editor ${dropHandlers?.isDragOver ? 'drag-over' : ''} ${readOnly ? 'is-readonly' : ''}">
      <div class="studio-line-gutter" aria-hidden="true">
        ${Array.from({ length: lineCount }, (_, i) => {
          const num = i + 1;
          const isErr = errorLines.has(num);
          return html`<div class="studio-line-num ${isErr ? 'error-line' : ''}">${num}</div>`;
        })}
      </div>
      <div class="studio-code-stage">
        <pre class="studio-code-highlight" aria-hidden="true"><code>${unsafeHTML(highlighted)}</code></pre>
        <textarea
          id=${id}
          class="studio-code-textarea"
          aria-label=${`${lang.toUpperCase()} editor`}
          spellcheck="false"
          autocapitalize="off"
          autocomplete="off"
          ?readonly=${readOnly}
          aria-readonly=${readOnly ? 'true' : 'false'}
          .value=${value}
          @scroll=${(e: Event) => {
            const ta = e.target as HTMLTextAreaElement;
            const stage = ta.parentElement;
            const gutter = stage?.previousElementSibling as HTMLElement | null;
            const pre = stage?.querySelector('.studio-code-highlight') as HTMLElement | null;
            if (gutter) gutter.scrollTop = ta.scrollTop;
            if (pre) {
              pre.scrollTop = ta.scrollTop;
              pre.scrollLeft = ta.scrollLeft;
            }
          }}
          @blur=${(e: Event) => {
            delete (e.target as HTMLElement).dataset.tabReleased;
          }}
          @keydown=${(e: KeyboardEvent) => {
            if (readOnly) return;
            const ta = e.target as HTMLTextAreaElement;
            if (e.key === 'Escape') {
              ta.dataset.tabReleased = 'true';
              return;
            }
            if (e.key === 'Tab') {
              if (ta.dataset.tabReleased === 'true') {
                delete ta.dataset.tabReleased;
                return;
              }
              e.preventDefault();
              const start = ta.selectionStart ?? 0;
              const end = ta.selectionEnd ?? start;
              const next = ta.value.slice(0, start) + '  ' + ta.value.slice(end);
              onInput(next);
              requestAnimationFrame(() => {
                ta.setSelectionRange(start + 2, start + 2);
              });
            } else if (ta.dataset.tabReleased) {
              delete ta.dataset.tabReleased;
            }
          }}
          @input=${(e: Event) => {
            if (readOnly) return;
            onInput((e.target as HTMLTextAreaElement).value);
          }}
          @dragover=${dropHandlers?.onDragOver}
          @dragleave=${dropHandlers?.onDragLeave}
          @drop=${dropHandlers?.onDrop}
        ></textarea>
      </div>
    </div>
  `;
}
