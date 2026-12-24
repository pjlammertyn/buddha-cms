package renderer

import (
	"buddha-cms/internal/content"
	"bytes"
	"fmt"
	"github.com/yuin/goldmark/parser"
	xhtml "golang.org/x/net/html"
	"html"
	"html/template"
	"sort"
	"strings"
)

// RenderMarkdown converts Markdown to sanitized HTML safe for template embedding.
func (r *Renderer) RenderMarkdown(src string) (template.HTML, error) {
	return r.RenderMarkdownForSite(nil, "", src)
}

// RenderMarkdownForSite converts Markdown to sanitized HTML and resolves any internal .md links
// (e.g. "doctors/dr-jan-peeters.md") to the localized URL for lang.
func (r *Renderer) RenderMarkdownForSite(site *content.SiteData, lang, src string) (template.HTML, error) {
	return r.RenderMarkdownForSiteWithEdit(site, lang, src, "")
}

// RenderMarkdownForSiteWithEdit converts Markdown to sanitized HTML and, when editURL is non-empty
// (Draft preview only), annotates embedded component blocks with hover-edit metadata.
func (r *Renderer) RenderMarkdownForSiteWithEdit(site *content.SiteData, lang, src, editURL string) (template.HTML, error) {
	// Extract component HTML and trusted scoped CSS out-of-band so untrusted Markdown
	// cannot smuggle <style data-scoped-hoist> past bluemonday sanitization.
	src, hoistedStyles, veSlots, veNonce := r.renderComponentsInMarkdownWithEditMeta(site, lang, src, editURL)
	var buf bytes.Buffer
	ctx := parser.NewContext()
	if err := r.md.Convert([]byte(src), &buf, parser.WithContext(ctx)); err != nil {
		return "", fmt.Errorf("renderer: convert markdown: %w", err)
	}
	clean := string(r.sanitizer.SanitizeBytes(buf.Bytes()))
	clean = finalizeSanitizedMarkdownHTML(clean, veSlots, veNonce)
	if site != nil {
		clean = mdHrefPattern.ReplaceAllStringFunc(clean, func(match string) string {
			sub := mdHrefPattern.FindStringSubmatch(match)
			if len(sub) < 2 {
				return match
			}
			resolved := site.ResolveMarkdownLink(lang, html.UnescapeString(sub[1]))
			return `href="` + html.EscapeString(resolved) + `"`
		})
	}
	if len(hoistedStyles) > 0 {
		clean += "<style data-scoped-hoist>" + sanitizeScopedCSS(strings.Join(hoistedStyles, "\n")) + "</style>"
	}
	return template.HTML(clean), nil
}

// finalizeSanitizedMarkdownHTML strips any author-supplied data-cms-* attributes from sanitized
// Markdown HTML and restores trusted server-generated visual-edit attributes only on component
// roots matching the per-render nonce slot.
func finalizeSanitizedMarkdownHTML(sanitized string, veSlots map[string]map[string]string, veNonce string) string {
	if !strings.Contains(strings.ToLower(sanitized), "data-cms-") && len(veSlots) == 0 {
		return sanitized
	}
	z := xhtml.NewTokenizer(strings.NewReader(sanitized))
	var out strings.Builder
	out.Grow(len(sanitized))
	for {
		tt := z.Next()
		switch tt {
		case xhtml.ErrorToken:
			return out.String()
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			tok := z.Token()
			var matchedSlot string
			filtered := tok.Attr[:0]
			for _, attr := range tok.Attr {
				keyLower := strings.ToLower(attr.Key)
				if keyLower == "data-cms-ve-slot" && veNonce != "" && strings.HasPrefix(attr.Val, veNonce+"-") {
					matchedSlot = attr.Val
					continue
				}
				if strings.HasPrefix(keyLower, "data-cms-") {
					continue
				}
				filtered = append(filtered, attr)
			}
			tok.Attr = filtered
			if matchedSlot != "" {
				if attrs, ok := veSlots[matchedSlot]; ok {
					keys := make([]string, 0, len(attrs))
					for k := range attrs {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						tok.Attr = append(tok.Attr, xhtml.Attribute{Key: k, Val: attrs[k]})
					}
				}
			}
			out.WriteString(tok.String())
		default:
			out.Write(z.Raw())
		}
	}
}
