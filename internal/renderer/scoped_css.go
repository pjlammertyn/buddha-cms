package renderer

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	scopedStyleTagRe = regexp.MustCompile(`(?is)<style\b[^>]*\bscoped\b[^>]*>(.*?)</style>`)
	hoistedStyleRe   = regexp.MustCompile(`(?is)<style\s+data-scoped-hoist>(.*?)</style>`)
	styleCloseTagRe  = regexp.MustCompile(`(?i)</style`)
	htmlOpenTagRe    = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9-]*)(\s[^>]*?)?(/?)>`)
)

// sanitizeScopedCSS prevents CSS text embedded in an HTML5 <style> element from breaking
// out via a closing </style> tag (including whitespace variants like </style >).
func sanitizeScopedCSS(css string) string {
	return styleCloseTagRe.ReplaceAllString(css, `<\/style`)
}

// scopeFragment extracts any <style scoped>...</style> blocks from htmlFragment,
// computes a deterministic data-s-<hash8> attribute, injects that attribute onto all
// HTML elements inside htmlFragment, and rewrites the CSS selectors to match [data-s-<hash8>].
// If no <style scoped> block is present, it returns (htmlFragment, "") untouched.
func scopeFragment(templateKey, htmlFragment string) (string, string) {
	return scopeFragmentWithExternalCSS(templateKey, htmlFragment, "")
}

// scopeFragmentWithExternalCSS behaves like scopeFragment, merging any inline <style scoped>
// blocks with an external sibling CSS string (e.g. from template.css). When the combined CSS
// is empty or strippedHTML contains only whitespace, no scope attribute or CSS is emitted.
func scopeFragmentWithExternalCSS(templateKey, htmlFragment, externalCSS string) (string, string) {
	matches := scopedStyleTagRe.FindAllStringSubmatch(htmlFragment, -1)

	var rawCSS strings.Builder
	for _, m := range matches {
		if len(m) >= 2 {
			if trimmed := strings.TrimSpace(m[1]); trimmed != "" {
				if rawCSS.Len() > 0 {
					rawCSS.WriteByte('\n')
				}
				rawCSS.WriteString(trimmed)
			}
		}
	}
	if ext := strings.TrimSpace(externalCSS); ext != "" {
		if rawCSS.Len() > 0 {
			rawCSS.WriteByte('\n')
		}
		rawCSS.WriteString(ext)
	}

	strippedHTML := htmlFragment
	if len(matches) > 0 {
		strippedHTML = scopedStyleTagRe.ReplaceAllString(htmlFragment, "")
	}
	cssText := strings.TrimSpace(rawCSS.String())
	if cssText == "" || strings.TrimSpace(strippedHTML) == "" {
		return strippedHTML, ""
	}

	sum := sha256.Sum256([]byte(templateKey + "\n" + cssText))
	scopeAttr := "data-s-" + hex.EncodeToString(sum[:])[:8]

	scopedHTML := injectScopeAttr(strippedHTML, scopeAttr)
	scopedCSS := sanitizeScopedCSS(scopeCSS(cssText, scopeAttr))
	return scopedHTML, scopedCSS
}

// scopeFragmentWithHoistMarker scopes a nested fragment (block or component) and appends a
// <style data-scoped-hoist> marker so the outer layout renderer can deduplicate and hoist it into <head>.
func scopeFragmentWithHoistMarker(templateKey, htmlFragment string) string {
	return scopeFragmentWithExternalCSSAndHoistMarker(templateKey, htmlFragment, "")
}

// scopeFragmentWithExternalCSSAndHoistMarker scopes a nested fragment using both inline
// <style scoped> blocks and an optional external sibling CSS string.
func scopeFragmentWithExternalCSSAndHoistMarker(templateKey, htmlFragment, externalCSS string) string {
	scopedHTML, scopedCSS := scopeFragmentWithExternalCSS(templateKey, htmlFragment, externalCSS)
	if scopedCSS == "" {
		return scopedHTML
	}
	return scopedHTML + "<style data-scoped-hoist>" + sanitizeScopedCSS(scopedCSS) + "</style>"
}

// collectScopedStyles extracts all hoisted scoped styles (from nested blocks/components) AND
// scopes any top-level <style scoped> blocks or external sibling CSS on the page itself,
// returning the clean body HTML and deduplicated CSS ready for <head>.
func collectScopedStyles(pageName, bodyHTML string, extraPageCSS ...string) (string, string) {
	var collected []string
	seen := make(map[string]bool)
	addCSS := func(css string) {
		trimmed := strings.TrimSpace(css)
		if trimmed == "" || seen[trimmed] {
			return
		}
		seen[trimmed] = true
		collected = append(collected, trimmed)
	}

	// 1. Extract already-scoped styles hoisted from blocks/components
	withoutHoisted := hoistedStyleRe.ReplaceAllStringFunc(bodyHTML, func(full string) string {
		m := hoistedStyleRe.FindStringSubmatch(full)
		if len(m) >= 2 {
			addCSS(m[1])
		}
		return ""
	})

	// 2. Scope any <style scoped> or external sibling CSS declared for the page template
	var extraParts []string
	for _, css := range extraPageCSS {
		if trimmed := strings.TrimSpace(css); trimmed != "" {
			extraParts = append(extraParts, trimmed)
		}
	}
	scopedBody, pageCSS := scopeFragmentWithExternalCSS(pageName, withoutHoisted, strings.Join(extraParts, "\n"))
	addCSS(pageCSS)

	return scopedBody, sanitizeScopedCSS(strings.Join(collected, "\n"))
}

// injectScopeAttr adds scopeAttr (e.g. "data-s-a1b2c3d4") to every HTML opening tag in src,
// skipping <script>, <style>, and <template> tags and avoiding duplicate attributes.
func injectScopeAttr(src, scopeAttr string) string {
	var out strings.Builder
	out.Grow(len(src) + 64)

	i := 0
	n := len(src)
	for i < n {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			out.WriteString(src[i:])
			break
		}
		out.WriteString(src[i : i+lt])
		i += lt

		// Skip HTML comments <!-- ... -->
		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+4+end+3])
			i += 4 + end + 3
			continue
		}

		// Find end of tag respecting quoted attribute values
		gt := findTagEnd(src, i)
		if gt < 0 {
			out.WriteString(src[i:])
			break
		}
		tag := src[i : gt+1]
		i = gt + 1

		// Skip closing tags, doctype, processing instructions
		if len(tag) < 3 || tag[1] == '/' || tag[1] == '!' || tag[1] == '?' {
			out.WriteString(tag)
			continue
		}

		m := htmlOpenTagRe.FindStringSubmatch(tag)
		if len(m) < 4 {
			out.WriteString(tag)
			continue
		}
		tagName := strings.ToLower(m[1])
		attrs := m[2]
		selfClose := m[3]

		// Skip raw-text / non-rendered containers
		if tagName == "script" || tagName == "style" || tagName == "template" {
			out.WriteString(tag)
			closeToken := "</" + tagName
			lowerRest := strings.ToLower(src[i:])
			if idx := strings.Index(lowerRest, closeToken); idx >= 0 {
				endClose := strings.IndexByte(src[i+idx:], '>')
				if endClose >= 0 {
					out.WriteString(src[i : i+idx+endClose+1])
					i += idx + endClose + 1
				}
			}
			continue
		}

		if strings.Contains(attrs, scopeAttr) {
			out.WriteString(tag)
			continue
		}

		out.WriteByte('<')
		out.WriteString(m[1])
		out.WriteString(attrs)
		out.WriteByte(' ')
		out.WriteString(scopeAttr)
		if selfClose != "" {
			out.WriteString(selfClose)
		}
		out.WriteByte('>')
	}
	return out.String()
}

func findTagEnd(s string, start int) int {
	var quote byte
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

// scopeCSS rewrites CSS selectors in cssText so every rule is scoped to [scopeAttr],
// preserving @media/@supports/@container/@layer nesting, @keyframes/@font-face verbatim,
// pseudo-elements/classes, and :global(...) escape hatches.
func scopeCSS(cssText, scopeAttr string) string {
	var out strings.Builder
	i := 0
	n := len(cssText)

	for i < n {
		// Copy whitespace & comments verbatim
		if isSpace(cssText[i]) {
			out.WriteByte(cssText[i])
			i++
			continue
		}
		if i+1 < n && cssText[i] == '/' && cssText[i+1] == '*' {
			end := strings.Index(cssText[i+2:], "*/")
			if end < 0 {
				out.WriteString(cssText[i:])
				break
			}
			out.WriteString(cssText[i : i+2+end+2])
			i += 2 + end + 2
			continue
		}

		// Handle at-rules (@media, @supports, @container, @layer, @keyframes, @font-face, @import, ...)
		if cssText[i] == '@' {
			headerEnd := findNextTopLevel(cssText, i, '{', ';')
			if headerEnd < 0 {
				out.WriteString(cssText[i:])
				break
			}
			header := cssText[i:headerEnd]
			if cssText[headerEnd] == ';' {
				out.WriteString(header)
				out.WriteByte(';')
				i = headerEnd + 1
				continue
			}
			blockEnd := findMatchingBrace(cssText, headerEnd)
			if blockEnd < 0 {
				out.WriteString(cssText[i:])
				break
			}
			inner := cssText[headerEnd+1 : blockEnd]
			lowerHeader := strings.ToLower(strings.TrimSpace(header))
			out.WriteString(header)
			out.WriteByte('{')
			if strings.HasPrefix(lowerHeader, "@media") ||
				strings.HasPrefix(lowerHeader, "@supports") ||
				strings.HasPrefix(lowerHeader, "@container") ||
				strings.HasPrefix(lowerHeader, "@layer") ||
				strings.HasPrefix(lowerHeader, "@scope") {
				out.WriteString(scopeCSS(inner, scopeAttr))
			} else {
				// @keyframes, @font-face, @property, etc. — preserve untouched
				out.WriteString(inner)
			}
			out.WriteByte('}')
			i = blockEnd + 1
			continue
		}

		// Standard style rule: selectorList { declarations }
		braceOpen := findNextTopLevel(cssText, i, '{', 0)
		if braceOpen < 0 {
			out.WriteString(cssText[i:])
			break
		}
		blockEnd := findMatchingBrace(cssText, braceOpen)
		if blockEnd < 0 {
			out.WriteString(cssText[i:])
			break
		}
		selList := strings.TrimSpace(cssText[i:braceOpen])
		decls := cssText[braceOpen : blockEnd+1]
		out.WriteString(scopeSelectorList(selList, scopeAttr))
		out.WriteByte(' ')
		out.WriteString(decls)
		i = blockEnd + 1
	}

	return strings.TrimSpace(out.String())
}

func scopeSelectorList(selList, scopeAttr string) string {
	parts := splitTopLevelComma(selList)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		scoped := scopeSingleSelector(strings.TrimSpace(p), scopeAttr)
		if scoped != "" {
			out = append(out, scoped)
		}
	}
	return strings.Join(out, ", ")
}

func scopeSingleSelector(sel, scopeAttr string) string {
	if sel == "" {
		return ""
	}
	// Support :global(...) escape hatch
	if strings.HasPrefix(sel, ":global(") && strings.HasSuffix(sel, ")") {
		return strings.TrimSpace(sel[len(":global(") : len(sel)-1])
	}
	// Preserve :root / html / body unscoped
	lower := strings.ToLower(sel)
	if lower == ":root" || lower == "html" || lower == "body" {
		return sel
	}

	// Insert [scopeAttr] before any trailing pseudo-element (::...) or pseudo-class (:...)
	// on the rightmost compound selector.
	attr := "[" + scopeAttr + "]"
	insertAt := len(sel)
	parenDepth := 0
	bracketDepth := 0
	// Scan backward to find the start of trailing pseudos on the final compound selector
	for idx := len(sel) - 1; idx >= 0; idx-- {
		c := sel[idx]
		switch c {
		case ')':
			parenDepth++
		case '(':
			if parenDepth > 0 {
				parenDepth--
			}
		case ']':
			bracketDepth++
		case '[':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case ' ', '>', '+', '~':
			if parenDepth == 0 && bracketDepth == 0 {
				goto doneScan
			}
		case ':':
			if parenDepth == 0 && bracketDepth == 0 {
				if idx > 0 && sel[idx-1] == ':' {
					insertAt = idx - 1
					idx--
				} else {
					insertAt = idx
				}
			}
		}
	}
doneScan:
	return sel[:insertAt] + attr + sel[insertAt:]
}

func splitTopLevelComma(s string) []string {
	var parts []string
	start := 0
	paren, bracket := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote && (i == 0 || s[i-1] != '\\') {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case ',':
			if paren == 0 && bracket == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func findNextTopLevel(s string, start int, target1, target2 byte) int {
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote && (i == 0 || s[i-1] != '\\') {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if i+1 < len(s) && c == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += 2 + end + 1
			continue
		}
		if c == target1 || (target2 != 0 && c == target2) {
			return i
		}
	}
	return -1
}

func findMatchingBrace(s string, openIdx int) int {
	depth := 0
	var quote byte
	for i := openIdx; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote && (i == 0 || s[i-1] != '\\') {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if i+1 < len(s) && c == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += 2 + end + 1
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}
