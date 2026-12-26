package renderer

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"sort"
	"strings"

	"buddha-cms/internal/content"
)

func safeInlineJSString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	out := strings.ReplaceAll(string(b), "\u2028", `\u2028`)
	out = strings.ReplaceAll(out, "\u2029", `\u2029`)
	return out
}

// formatVisualLabel turns a snake_case or kebab-case identifier (e.g. "quick_actions", "hero")
// into a clean Title Case label (e.g. "Quick Actions", "Hero").
func formatVisualLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "Content"
	}
	s = strings.NewReplacer("_", " ", "-", " ").Replace(s)
	parts := strings.Fields(s)
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// entityEditBaseURL builds the canonical Draft Admin edit URL for an entity.
func entityEditBaseURL(entity *content.Entity) string {
	if entity == nil || entity.Type == "" || entity.ID == "" {
		return ""
	}
	baseSlug := entity.ID
	if entity.Lang != "" {
		baseSlug = strings.TrimSuffix(baseSlug, "-"+entity.Lang)
	}
	if entity.Lang != "" {
		return fmt.Sprintf("/admin/entities/%s/edit/%s?lang=%s", entity.Type, baseSlug, entity.Lang)
	}
	return fmt.Sprintf("/admin/entities/%s/edit/%s", entity.Type, baseSlug)
}

func templateEditURL(relPath string) string {
	clean := strings.TrimSpace(relPath)
	if clean == "" {
		return "/admin/templates/"
	}
	return "/admin/templates/?file=" + url.QueryEscape(clean)
}

func componentEditURL(compName string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(compName), "_", "-")
	if clean == "" {
		return "/admin/components/"
	}
	return "/admin/components/?component=" + url.QueryEscape(clean)
}

// injectCMSAttrs attaches data-cms-* attributes onto the first non-style opening HTML tag
// in rawHTML without adding any wrapper element (so CSS Grid/Flexbox/float layouts stay intact).
func injectCMSAttrs(rawHTML string, attrs map[string]string) string {
	if len(attrs) == 0 || strings.TrimSpace(rawHTML) == "" {
		return rawHTML
	}

	// Deterministic attribute ordering for stable output and tests.
	keys := make([]string, 0, len(attrs))
	for k, v := range attrs {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return rawHTML
	}
	sort.Strings(keys)

	var attrBuf strings.Builder
	for _, k := range keys {
		attrBuf.WriteByte(' ')
		attrBuf.WriteString(k)
		attrBuf.WriteString(`="`)
		attrBuf.WriteString(html.EscapeString(attrs[k]))
		attrBuf.WriteByte('"')
	}
	attrStr := attrBuf.String()

	// Scan for the first opening tag that is not a comment, doctype, closing tag, or <style>/<script>.
	i := 0
	n := len(rawHTML)
	for i < n {
		lt := strings.IndexByte(rawHTML[i:], '<')
		if lt < 0 {
			return rawHTML
		}
		pos := i + lt
		rest := rawHTML[pos:]

		if strings.HasPrefix(rest, "<!--") {
			end := strings.Index(rest, "-->")
			if end < 0 {
				return rawHTML
			}
			i = pos + end + 3
			continue
		}
		if strings.HasPrefix(rest, "<!") || strings.HasPrefix(rest, "<?") || strings.HasPrefix(rest, "</") {
			gt := strings.IndexByte(rest, '>')
			if gt < 0 {
				return rawHTML
			}
			i = pos + gt + 1
			continue
		}

		// Extract tag name
		nameStart := pos + 1
		nameEnd := nameStart
		for nameEnd < n {
			c := rawHTML[nameEnd]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == ':' {
				nameEnd++
				continue
			}
			break
		}
		tagName := strings.ToLower(rawHTML[nameStart:nameEnd])
		if tagName == "" {
			i = pos + 1
			continue
		}
		if tagName == "style" || tagName == "script" {
			closeTag := "</" + tagName
			lowerRest := strings.ToLower(rawHTML[nameEnd:])
			closeIdx := strings.Index(lowerRest, closeTag)
			if closeIdx < 0 {
				return rawHTML
			}
			afterClose := nameEnd + closeIdx + len(closeTag)
			gt := strings.IndexByte(rawHTML[afterClose:], '>')
			if gt < 0 {
				return rawHTML
			}
			i = afterClose + gt + 1
			continue
		}

		// Avoid duplicating if already annotated
		gt := strings.IndexByte(rawHTML[nameEnd:], '>')
		if gt < 0 {
			return rawHTML
		}
		openTag := rawHTML[pos : nameEnd+gt+1]
		if strings.Contains(openTag, "data-cms-edit=") {
			return rawHTML
		}

		return rawHTML[:nameEnd] + attrStr + rawHTML[nameEnd:]
	}
	return rawHTML
}

type visualEditLabels struct {
	EditContent    string
	EditMetadata   string
	EditSEO        string
	EditComponent  string
	EditTemplate   string
	AdminDashboard string
	HideOverlay    string
	ShowOverlay    string
	MoreActions    string
}

func defaultVisualEditLabels() visualEditLabels {
	return visualEditLabels{
		EditContent:    "Edit content",
		EditMetadata:   "Edit metadata",
		EditSEO:        "Edit SEO",
		EditComponent:  "Edit component",
		EditTemplate:   "Edit template",
		AdminDashboard: "Admin Dashboard",
		HideOverlay:    "Hide edit overlay",
		ShowOverlay:    "Enable Draft edit mode",
		MoreActions:    "More actions",
	}
}

func visualEditLabelsForLang(i18n *AdminI18n, lang string) visualEditLabels {
	l := defaultVisualEditLabels()
	if i18n == nil {
		return l
	}
	pick := func(key, fallback string) string {
		if v, ok := i18n.Lookup(lang, key); ok {
			return v
		}
		return fallback
	}
	return visualEditLabels{
		EditContent:    pick("visual_edit.edit_content", l.EditContent),
		EditMetadata:   pick("visual_edit.edit_metadata", l.EditMetadata),
		EditSEO:        pick("visual_edit.edit_seo", l.EditSEO),
		EditComponent:  pick("visual_edit.edit_component", l.EditComponent),
		EditTemplate:   pick("visual_edit.edit_template", l.EditTemplate),
		AdminDashboard: pick("visual_edit.admin_dashboard", l.AdminDashboard),
		HideOverlay:    pick("visual_edit.hide_overlay", l.HideOverlay),
		ShowOverlay:    pick("visual_edit.show_overlay", l.ShowOverlay),
		MoreActions:    pick("visual_edit.more_actions", l.MoreActions),
	}
}

// visualEditOverlaySnippet returns a self-contained, Draft-only style + script snippet
// implementing a Primo.build-style hover frame and floating Edit button over [data-cms-edit] blocks.
// It is never injected into Live builds.
func visualEditOverlaySnippet(i18n *AdminI18n, lang, adminOrigin, scriptNonce string) string {
	l := visualEditLabelsForLang(i18n, lang)
	nonceAttr := ""
	if n := strings.TrimSpace(scriptNonce); n != "" {
		nonceAttr = ` nonce="` + html.EscapeString(n) + `"`
	}
	return fmt.Sprintf(`
<style data-cms-ve>
.cms-ve-frame {
  position: fixed;
  z-index: 9990;
  pointer-events: none;
  border: 2px solid var(--primary, #1668a5);
  border-radius: 4px;
  box-sizing: border-box;
  opacity: 0;
  transition: opacity 110ms ease, top 60ms ease, left 60ms ease, width 60ms ease, height 60ms ease;
}
.cms-ve-frame.is-visible {
  opacity: 1;
}
.cms-ve-badge {
  position: absolute;
  top: -2px;
  left: -2px;
  background: var(--primary, #1668a5);
  color: #ffffff;
  font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  font-size: 12px;
  font-weight: 600;
  line-height: 1;
  padding: 5px 10px;
  border-radius: 4px 0 6px 0;
  white-space: nowrap;
  box-shadow: 0 2px 8px rgba(15, 23, 42, 0.16);
}
.cms-ve-toolbar {
  position: fixed;
  z-index: 9995;
  display: none;
  align-items: center;
  gap: 6px;
  font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
}
.cms-ve-toolbar.is-visible {
  display: flex;
}
.cms-ve-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 34px;
  padding: 0 12px;
  border-radius: 8px;
  border: 1px solid rgba(15, 23, 42, 0.14);
  background: #ffffff;
  color: #0f172a;
  font: inherit;
  font-size: 13px;
  font-weight: 600;
  text-decoration: none;
  cursor: pointer;
  box-shadow: 0 4px 14px rgba(15, 23, 42, 0.14);
  transition: background-color 120ms ease, transform 120ms ease;
}
.cms-ve-btn:hover,
.cms-ve-btn:focus-visible {
  background: #f8fafc;
  color: var(--primary, #1668a5);
  outline: none;
}
.cms-ve-btn-dots {
  width: 34px;
  padding: 0;
  justify-content: center;
}
.cms-ve-menu {
  position: absolute;
  top: calc(100%% + 6px);
  right: 0;
  min-width: 190px;
  padding: 5px;
  border-radius: 8px;
  border: 1px solid rgba(15, 23, 42, 0.12);
  background: #ffffff;
  box-shadow: 0 12px 28px rgba(15, 23, 42, 0.18);
  display: none;
  flex-direction: column;
  gap: 2px;
}
.cms-ve-menu.is-open {
  display: flex;
}
.cms-ve-menu a,
.cms-ve-menu button {
  display: flex;
  align-items: center;
  width: 100%%;
  box-sizing: border-box;
  border: 0;
  background: transparent;
  color: #0f172a;
  font: inherit;
  font-size: 13px;
  font-weight: 500;
  text-align: left;
  text-decoration: none;
  padding: 7px 10px;
  border-radius: 6px;
  cursor: pointer;
  white-space: nowrap;
}
.cms-ve-menu a:hover,
.cms-ve-menu button:hover {
  background: #f1f5f9;
  color: var(--primary, #1668a5);
}
.cms-ve-menu-sep {
  height: 1px;
  background: rgba(15, 23, 42, 0.08);
  margin: 4px 0;
}
.cms-ve-restore {
  position: fixed;
  left: 14px;
  bottom: 14px;
  z-index: 9995;
  display: none;
  align-items: center;
  gap: 6px;
  padding: 7px 12px;
  border-radius: 999px;
  border: 1px solid rgba(15, 23, 42, 0.14);
  background: #ffffff;
  color: #0f172a;
  font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
  box-shadow: 0 4px 14px rgba(15, 23, 42, 0.16);
}
.cms-ve-restore.is-visible {
  display: inline-flex;
}
@media (prefers-reduced-motion: reduce) {
  .cms-ve-frame,
  .cms-ve-btn {
    transition: none;
  }
}
</style>
<script data-cms-ve%s>
(function () {
  if (window.__cmsVisualEditInit) return;
  window.__cmsVisualEditInit = true;
  const ADMIN_ORIGIN = %s;
  const L = {
    editContent: %s,
    editMetadata: %s,
    editSEO: %s,
    editComponent: %s,
    editTemplate: %s,
    adminDashboard: %s,
    hideOverlay: %s,
    showOverlay: %s,
    moreActions: %s
  };
  const STORAGE_KEY = 'cms_draft_visual_edit_hidden';
  let hidden = false;
  try { hidden = sessionStorage.getItem(STORAGE_KEY) === '1'; } catch (_) {}

  const frame = document.createElement('div');
  frame.className = 'cms-ve-frame';
  const badge = document.createElement('span');
  badge.className = 'cms-ve-badge';
  frame.appendChild(badge);

  const toolbar = document.createElement('div');
  toolbar.className = 'cms-ve-toolbar';

  const editLink = document.createElement('a');
  editLink.className = 'cms-ve-btn';
  editLink.setAttribute('data-no-router', '');
  editLink.innerHTML = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"></path><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"></path></svg>';
  const editLabel = document.createElement('span');
  editLabel.textContent = L.editContent;
  editLink.appendChild(editLabel);

  const dotsBtn = document.createElement('button');
  dotsBtn.type = 'button';
  dotsBtn.className = 'cms-ve-btn cms-ve-btn-dots';
  dotsBtn.setAttribute('aria-label', L.moreActions);
  dotsBtn.setAttribute('aria-haspopup', 'menu');
  dotsBtn.setAttribute('aria-expanded', 'false');
  dotsBtn.innerHTML = '<svg width="16" height="16" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><circle cx="3" cy="8" r="1.3"></circle><circle cx="8" cy="8" r="1.3"></circle><circle cx="13" cy="8" r="1.3"></circle></svg>';

  const menu = document.createElement('div');
  menu.className = 'cms-ve-menu';
  menu.setAttribute('role', 'menu');

  toolbar.appendChild(editLink);
  toolbar.appendChild(dotsBtn);
  toolbar.appendChild(menu);

  const restoreBtn = document.createElement('button');
  restoreBtn.type = 'button';
  restoreBtn.className = 'cms-ve-restore';
  restoreBtn.innerHTML = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"></path><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"></path></svg>';
  const restoreLabel = document.createElement('span');
  restoreLabel.textContent = L.showOverlay;
  restoreBtn.appendChild(restoreLabel);

  const veStyle = document.querySelector('style[data-cms-ve]');
  if (veStyle && veStyle.parentElement !== document.head) {
    document.head.appendChild(veStyle);
  }

  function ensureMounted() {
    if (!document.body) return;
    document.body.querySelectorAll('style[data-cms-ve]').forEach((el) => el.remove());
    if (!document.body.contains(frame)) document.body.appendChild(frame);
    if (!document.body.contains(toolbar)) document.body.appendChild(toolbar);
    if (!document.body.contains(restoreBtn)) document.body.appendChild(restoreBtn);
  }
  ensureMounted();

  let activeEl = null;
  let rafId = 0;

  function syncRestoreBtn() {
    restoreBtn.classList.toggle('is-visible', hidden);
  }
  syncRestoreBtn();

  function closeMenu() {
    menu.classList.remove('is-open');
    dotsBtn.setAttribute('aria-expanded', 'false');
  }

  function hideOverlay() {
    activeEl = null;
    closeMenu();
    frame.classList.remove('is-visible');
    toolbar.classList.remove('is-visible');
  }

  function safeAdminHref(raw) {
    if (!raw || typeof raw !== 'string') return '';
    const s = raw.trim();
    if (s.startsWith('/admin/') && !s.startsWith('//')) {
      return ADMIN_ORIGIN ? (ADMIN_ORIGIN + s) : s;
    }
    if (ADMIN_ORIGIN && s.startsWith(ADMIN_ORIGIN + '/admin/')) {
      return s;
    }
    return '';
  }

  const adminHomeHref = ADMIN_ORIGIN ? (ADMIN_ORIGIN + '/admin/') : '/admin/';

  function buildMenu(el) {
    menu.innerHTML = '';
    const addLink = (label, rawHref) => {
      const href = safeAdminHref(rawHref);
      if (!href) return;
      const a = document.createElement('a');
      a.href = href;
      a.textContent = label;
      a.setAttribute('role', 'menuitem');
      a.setAttribute('data-no-router', '');
      menu.appendChild(a);
    };
    addLink(L.editMetadata, el.getAttribute('data-cms-meta-url'));
    addLink(L.editSEO, el.getAttribute('data-cms-seo-url'));
    addLink(L.editComponent, el.getAttribute('data-cms-component-url'));
    addLink(L.editTemplate, el.getAttribute('data-cms-template-url'));
    addLink(L.adminDashboard, adminHomeHref);

    const sep = document.createElement('div');
    sep.className = 'cms-ve-menu-sep';
    menu.appendChild(sep);

    const hideBtn = document.createElement('button');
    hideBtn.type = 'button';
    hideBtn.textContent = L.hideOverlay;
    hideBtn.setAttribute('role', 'menuitem');
    hideBtn.addEventListener('click', () => {
      hidden = true;
      try { sessionStorage.setItem(STORAGE_KEY, '1'); } catch (_) {}
      hideOverlay();
      syncRestoreBtn();
    });
    menu.appendChild(hideBtn);
  }

  function positionOverlay() {
    rafId = 0;
    ensureMounted();
    if (!activeEl || !document.contains(activeEl) || hidden) {
      hideOverlay();
      return;
    }
    const r = activeEl.getBoundingClientRect();
    if (r.width < 12 || r.height < 12) {
      hideOverlay();
      return;
    }
    frame.style.top = r.top + 'px';
    frame.style.left = r.left + 'px';
    frame.style.width = r.width + 'px';
    frame.style.height = r.height + 'px';
    frame.classList.add('is-visible');

    const topClamped = Math.max(8, Math.min(r.top + 8, window.innerHeight - 48));
    const rightClamped = Math.max(8, window.innerWidth - r.right + 8);
    toolbar.style.top = topClamped + 'px';
    toolbar.style.right = rightClamped + 'px';
    toolbar.classList.add('is-visible');
  }

  function schedulePosition() {
    if (!rafId) rafId = requestAnimationFrame(positionOverlay);
  }

  dotsBtn.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = menu.classList.toggle('is-open');
    dotsBtn.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
  });

  restoreBtn.addEventListener('click', () => {
    hidden = false;
    try { sessionStorage.removeItem(STORAGE_KEY); } catch (_) {}
    syncRestoreBtn();
  });

  document.addEventListener('pointermove', (e) => {
    if (hidden) return;
    ensureMounted();
    const t = e.target;
    if (!(t instanceof Element)) return;
    if (toolbar.contains(t)) return;
    if (menu.classList.contains('is-open')) return;

    const match = t.closest('[data-cms-edit]');
    if (!match) {
      if (activeEl) hideOverlay();
      return;
    }
    if (match !== activeEl) {
      activeEl = match;
      badge.textContent = match.getAttribute('data-cms-label') || 'Content';
      editLink.href = safeAdminHref(match.getAttribute('data-cms-edit')) || adminHomeHref;
      buildMenu(match);
    }
    schedulePosition();
  }, { passive: true });

  document.addEventListener('click', (e) => {
    if (menu.classList.contains('is-open') && e.target instanceof Node && !toolbar.contains(e.target)) {
      closeMenu();
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeMenu();
  });

  window.addEventListener('scroll', schedulePosition, { passive: true, capture: true });
  window.addEventListener('resize', schedulePosition, { passive: true });
  window.addEventListener('cms:navigate', () => {
    hideOverlay();
    ensureMounted();
    syncRestoreBtn();
  });
  window.addEventListener('popstate', () => {
    hideOverlay();
    ensureMounted();
    syncRestoreBtn();
  });
})();
</script>
`, nonceAttr,
		safeInlineJSString(strings.TrimRight(strings.TrimSpace(adminOrigin), "/")),
		safeInlineJSString(l.EditContent),
		safeInlineJSString(l.EditMetadata),
		safeInlineJSString(l.EditSEO),
		safeInlineJSString(l.EditComponent),
		safeInlineJSString(l.EditTemplate),
		safeInlineJSString(l.AdminDashboard),
		safeInlineJSString(l.HideOverlay),
		safeInlineJSString(l.ShowOverlay),
		safeInlineJSString(l.MoreActions))
}
