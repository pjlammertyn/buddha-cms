import { LitElement, html } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

interface ChatSource {
  title: string;
  url: string;
}

interface ChatMessage {
  role: 'user' | 'bot';
  text: string;
  sources?: ChatSource[];
  disclaimer?: string;
}

const HISTORY_STORAGE_KEY = 'cms_chatbot_history_v1';
const PENDING_STORAGE_KEY = 'cms_chatbot_pending_v1';
const OPEN_STORAGE_KEY = 'cms_chatbot_open_v1';
const PENDING_TTL_MS = 3 * 60 * 1000; // 3 minutes
const MAX_STORED_MESSAGES = 50;

interface ChatbotStrings {
  fabLabel: string;
  fabAria: string;
  headerTitle: string;
  drawerAria: string;
  closeAria: string;
  welcome: string;
  noAnswer: string;
  unavailable: string;
  networkError: string;
  loadingText: string;
  inputLabel: string;
  inputPlaceholder: string;
  loadingPlaceholder: string;
  sendLabel: string;
  sendingLabel: string;
}

function getStrings(el: HTMLElement): ChatbotStrings {
  const lang = (el.getAttribute('lang') || document.documentElement.lang || 'en')
    .slice(0, 2)
    .toLowerCase();
  const siteName = (el.getAttribute('data-site-name') || '').trim();
  const customWelcome = (el.getAttribute('data-welcome') || '').trim();
  const contactPhone = (el.getAttribute('data-contact-phone') || '').trim();

  if (lang === 'nl') {
    const org = siteName || 'onze website';
    const phoneHint = contactPhone ? ` Bel gerust ${contactPhone} of gebruik de zoekbalk.` : ' Gebruik gerust de zoekbalk of de contactpagina.';
    return {
      fabLabel: 'Vraag stellen',
      fabAria: 'Vraag stellen — open informatie-assistent',
      headerTitle: 'Informatie-assistent',
      drawerAria: siteName ? `${siteName} informatie-assistent` : 'Informatie-assistent',
      closeAria: 'Sluit assistent',
      welcome:
        customWelcome ||
        `Hallo! Stel een praktische vraag over ${org}. Ik antwoord uitsluitend op basis van onze website.`,
      noAnswer: 'Geen antwoord gevonden.',
      unavailable: 'De assistent is tijdelijk niet beschikbaar.',
      networkError: `Kan momenteel geen verbinding maken met de assistent.${phoneHint}`,
      loadingText: 'Even geduld, ik zoek het antwoord op...',
      inputLabel: 'Stel uw vraag',
      inputPlaceholder: 'Stel een praktische vraag...',
      loadingPlaceholder: 'Even geduld op antwoord...',
      sendLabel: 'Verzend',
      sendingLabel: 'Bezig...',
    };
  }

  const org = siteName || 'our website';
  const phoneHint = contactPhone ? ` You can call ${contactPhone} or use the search bar.` : ' Please use the search bar or our contact page.';
  return {
    fabLabel: 'Ask a question',
    fabAria: 'Ask a question — open information assistant',
    headerTitle: 'Information Assistant',
    drawerAria: siteName ? `${siteName} information assistant` : 'Information Assistant',
    closeAria: 'Close assistant',
    welcome:
      customWelcome ||
      `Hello! Ask a practical question about ${org}. I answer strictly based on our website content.`,
    noAnswer: 'No answer found.',
    unavailable: 'The assistant is temporarily unavailable.',
    networkError: `Unable to connect to the assistant right now.${phoneHint}`,
    loadingText: 'One moment, looking up the answer...',
    inputLabel: 'Ask your question',
    inputPlaceholder: 'Ask a practical question...',
    loadingPlaceholder: 'Waiting for answer...',
    sendLabel: 'Send',
    sendingLabel: 'Sending...',
  };
}

function saveDrawerOpen(isOpen: boolean): void {
  try {
    if (isOpen) {
      window.sessionStorage.setItem(OPEN_STORAGE_KEY, '1');
    } else {
      window.sessionStorage.removeItem(OPEN_STORAGE_KEY);
    }
  } catch {
    // Ignore storage errors
  }
}

interface PendingQuestion {
  question: string;
  website: string;
  startedAt: number;
}

function loadPendingQuestion(): PendingQuestion | null {
  try {
    const raw = window.sessionStorage.getItem(PENDING_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<PendingQuestion>;
    if (
      !parsed ||
      typeof parsed.question !== 'string' ||
      !parsed.question.trim() ||
      typeof parsed.startedAt !== 'number'
    ) {
      window.sessionStorage.removeItem(PENDING_STORAGE_KEY);
      return null;
    }
    if (Date.now() - parsed.startedAt > PENDING_TTL_MS) {
      window.sessionStorage.removeItem(PENDING_STORAGE_KEY);
      return null;
    }
    return {
      question: parsed.question,
      website: typeof parsed.website === 'string' ? parsed.website : '',
      startedAt: parsed.startedAt,
    };
  } catch {
    return null;
  }
}

function savePendingQuestion(question: string, website: string): void {
  try {
    const payload: PendingQuestion = { question, website, startedAt: Date.now() };
    window.sessionStorage.setItem(PENDING_STORAGE_KEY, JSON.stringify(payload));
  } catch {
    // Ignore storage quota / privacy-mode errors
  }
}

function clearPendingQuestion(): void {
  try {
    window.sessionStorage.removeItem(PENDING_STORAGE_KEY);
  } catch {
    // Ignore storage errors
  }
}

function loadChatHistory(welcomeText: string): ChatMessage[] {
  const defaultWelcome: ChatMessage = { role: 'bot', text: welcomeText };
  try {
    const raw = window.sessionStorage.getItem(HISTORY_STORAGE_KEY);
    if (!raw) return [defaultWelcome];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed) || parsed.length === 0) return [defaultWelcome];
    const valid = parsed.filter(
      (m): m is ChatMessage =>
        m &&
        (m.role === 'user' || m.role === 'bot') &&
        typeof m.text === 'string' &&
        m.text.length > 0
    );
    return valid.length > 0 ? valid : [defaultWelcome];
  } catch {
    return [defaultWelcome];
  }
}

export function safeSourceUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.startsWith('//') || trimmed.startsWith('/\\')) return '#';
  if (trimmed.startsWith('/')) return trimmed;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === 'https:' || parsed.protocol === 'http:') {
      return parsed.href;
    }
  } catch {
    // Fall through to safe default
  }
  return '#';
}

function saveChatHistory(msgs: ChatMessage[]): void {
  try {
    window.sessionStorage.setItem(
      HISTORY_STORAGE_KEY,
      JSON.stringify(msgs.slice(-MAX_STORED_MESSAGES))
    );
  } catch {
    // Ignore storage quota / privacy-mode errors
  }
}

@customElement('site-chatbot')
export class SiteChatbot extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private open = signal(true);
  private input = signal('');
  private website = signal(''); // Honeypot
  private loading = signal(false);
  private messages = signal<ChatMessage[]>([]);
  private lastMessageCount = 0;
  private unloading = false;
  private initializedHistory = false;

  private appendMessage(msg: ChatMessage) {
    const next = [...this.messages.get(), msg];
    this.messages.set(next);
    saveChatHistory(next);
  }

  private closeDrawer() {
    this.open.set(false);
    saveDrawerOpen(false);
    void this.updateComplete.then(() => {
      this.querySelector<HTMLButtonElement>('.chatbot-fab')?.focus();
    });
  }

  private openDrawer() {
    this.open.set(true);
    saveDrawerOpen(true);
    void this.updateComplete.then(() => {
      this.querySelector<HTMLInputElement>('#cb-input')?.focus();
    });
  }

  private onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'Escape' && this.open.get()) {
      this.closeDrawer();
    }
  };

  private onPageHide = () => {
    this.unloading = true;
  };

  connectedCallback() {
    const strings = getStrings(this);
    if (!this.initializedHistory) {
      this.messages.set(loadChatHistory(strings.welcome));
      this.initializedHistory = true;
    }

    // Ensure lazy-loaded chatbot drawer stylesheet is present in document.head
    const cssHref = this.getAttribute('data-chatbot-css');
    if (cssHref && !document.querySelector(`link[rel="stylesheet"][href="${CSS.escape(cssHref)}"]`)) {
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = cssHref;
      document.head.appendChild(link);
    }
    // Clear server-rendered fallback toggle button once before Lit's first render
    // (must not run again when a [data-persist] element is re-attached by the router).
    if (!this.hasUpdated) {
      this.replaceChildren();
    }
    saveDrawerOpen(this.open.get());
    super.connectedCallback();
    document.addEventListener('keydown', this.onKeyDown);
    window.addEventListener('pagehide', this.onPageHide);

    // Resume an unanswered question if the visitor navigated from another page mid-request
    const pending = loadPendingQuestion();
    if (pending && !this.loading.get()) {
      const current = this.messages.get();
      const last = current[current.length - 1];
      if (!last || last.role !== 'user' || last.text !== pending.question) {
        this.appendMessage({ role: 'user', text: pending.question });
      }
      void this.fetchAnswer(pending.question, pending.website);
    }
  }

  disconnectedCallback() {
    super.disconnectedCallback();
    document.removeEventListener('keydown', this.onKeyDown);
    window.removeEventListener('pagehide', this.onPageHide);
  }

  private async ask(e: Event) {
    e.preventDefault();
    const q = this.input.get().trim();
    if (!q || this.loading.get()) return;

    const website = this.website.get();
    this.appendMessage({ role: 'user', text: q });
    this.input.set('');
    savePendingQuestion(q, website);
    await this.fetchAnswer(q, website);
  }

  private async fetchAnswer(q: string, website: string) {
    const strings = getStrings(this);
    this.loading.set(true);

    try {
      const res = await fetch('/api/chat', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ question: q, website }),
      });
      const data = await res.json();
      clearPendingQuestion();
      if (res.ok && data.ok) {
        this.appendMessage({
          role: 'bot',
          text: data.answer || strings.noAnswer,
          sources: Array.isArray(data.sources) ? data.sources : undefined,
          disclaimer: data.disclaimer || '',
        });
      } else {
        this.appendMessage({
          role: 'bot',
          text: data.error || strings.unavailable,
        });
      }
    } catch {
      if (this.unloading) return;
      clearPendingQuestion();
      this.appendMessage({
        role: 'bot',
        text: strings.networkError,
      });
    } finally {
      if (!this.unloading) {
        this.loading.set(false);
        await this.updateComplete;
        const list = this.querySelector('.chatbot-messages');
        if (list) list.scrollTop = list.scrollHeight;
        const inp = this.querySelector('#cb-input') as HTMLInputElement | null;
        if (inp) inp.focus();
      }
    }
  }

  updated() {
    const count = this.messages.get().length;
    if (count !== this.lastMessageCount) {
      this.lastMessageCount = count;
      const list = this.querySelector('.chatbot-messages');
      if (list) list.scrollTop = list.scrollHeight;
    }
  }

  render() {
    const strings = getStrings(this);
    const isOpen = this.open.get();
    const isLoading = this.loading.get();
    return html`
      ${!isOpen
        ? html`
            <button
              type="button"
              class="chatbot-fab"
              aria-expanded="false"
              aria-label=${strings.fabAria}
              @click=${() => this.openDrawer()}
            >
              ${strings.fabLabel}
            </button>
          `
        : html`
            <section class="chatbot-drawer" role="dialog" aria-label=${strings.drawerAria}>
              <header class="chatbot-header">
                <strong>${strings.headerTitle}</strong>
                <button
                  type="button"
                  class="chatbot-close"
                  aria-label=${strings.closeAria}
                  @click=${() => this.closeDrawer()}
                >
                  &times;
                </button>
              </header>
              <div class="chatbot-messages" aria-live="polite" aria-busy=${isLoading ? 'true' : 'false'}>
                ${this.messages.get().map(
                  (m) => html`
                    <div class="chatbot-msg chatbot-msg-${m.role}">
                      <p>${m.text}</p>
                      ${m.disclaimer ? html`<p class="chatbot-disclaimer">${m.disclaimer}</p>` : ''}
                      ${m.sources && m.sources.length > 0
                        ? html`
                            <ul class="chatbot-sources">
                              ${m.sources.map(
                                (s) => html`<li><a href=${safeSourceUrl(s.url)}>${s.title}</a></li>`
                              )}
                            </ul>
                          `
                        : ''}
                    </div>
                  `
                )}
                ${isLoading
                  ? html`
                      <div class="chatbot-msg chatbot-msg-bot chatbot-msg-loading" role="status">
                        <span class="chatbot-hourglass" aria-hidden="true">⏳</span>
                        <span>${strings.loadingText}</span>
                      </div>
                    `
                  : ''}
              </div>
              <form class="chatbot-form" aria-busy=${isLoading ? 'true' : 'false'} @submit=${(e: Event) => this.ask(e)}>
                <label class="visually-hidden" for="cb-input">${strings.inputLabel}</label>
                <input
                  id="cb-input"
                  type="text"
                  maxlength="400"
                  required
                  ?readonly=${isLoading}
                  ?disabled=${isLoading}
                  placeholder=${isLoading ? strings.loadingPlaceholder : strings.inputPlaceholder}
                  .value=${this.input.get()}
                  @input=${(e: Event) => {
                    if (!this.loading.get()) {
                      this.input.set((e.target as HTMLInputElement).value);
                    }
                  }}
                />
                <input
                  class="honeypot"
                  type="text"
                  tabindex="-1"
                  autocomplete="off"
                  aria-hidden="true"
                  .value=${this.website.get()}
                  @input=${(e: Event) => this.website.set((e.target as HTMLInputElement).value)}
                />
                <button type="submit" class="btn btn-primary" ?disabled=${isLoading}>
                  ${isLoading ? strings.sendingLabel : strings.sendLabel}
                </button>
              </form>
            </section>
          `}
    `;
  }
}
