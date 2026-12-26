package renderer

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"buddha-cms/internal/content"
	"buddha-cms/internal/forms"
)

var (
	// Matches either single-line `:::component:name key="val" :::` or multi-line YAML blocks
	// closed by `:::` on its own line (so `::::` inside YAML values never prematurely closes the block).
	componentBlockRegex    = regexp.MustCompile(`(?m):::component:([a-zA-Z0-9_-]+)(?:[ \t]+([^\r\n]*?):::|\r?\n([\s\S]*?)\r?\n[ \t]*:::[ \t]*$)`)
	componentAttrRegex     = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)
	validHTMLAttrNameRegex = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// RenderComponentsInMarkdown parses all :::component:<name> ... ::: blocks in src
// and converts them to rendered component HTML before Markdown conversion.
func (r *Renderer) RenderComponentsInMarkdown(src string) string {
	return r.RenderComponentsInMarkdownWithEdit(src, "")
}

// RenderComponentsInMarkdownWithEdit renders :::component:<name> blocks and, when editURL is
// non-empty (Draft preview only), attaches Primo-style data-cms-* hover-edit attributes to each component.
func (r *Renderer) RenderComponentsInMarkdownWithEdit(src, editURL string) string {
	expanded, hoistedStyles, veSlots, veNonce := r.renderComponentsInMarkdownWithEditMeta(nil, "", src, editURL)
	if len(veSlots) > 0 {
		for slotID, attrs := range veSlots {
			expanded = strings.ReplaceAll(expanded, fmt.Sprintf(`data-cms-ve-slot="%s"`, html.EscapeString(slotID)), formatCMSAttrString(attrs))
		}
	}
	_ = veNonce
	if len(hoistedStyles) > 0 {
		expanded += "<style data-scoped-hoist>" + sanitizeScopedCSS(strings.Join(hoistedStyles, "\n")) + "</style>"
	}
	return expanded
}

func formatCMSAttrString(attrs map[string]string) string {
	keys := make([]string, 0, len(attrs))
	for k, v := range attrs {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k)
		b.WriteString(`="`)
		b.WriteString(html.EscapeString(attrs[k]))
		b.WriteByte('"')
	}
	return b.String()
}

func randomSlotNonce() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "slot"
	}
	return hex.EncodeToString(b[:])
}

func (r *Renderer) renderComponentsInMarkdownWithEditMeta(site *content.SiteData, lang, src, editURL string) (expanded string, hoistedStyles []string, veSlots map[string]map[string]string, veNonce string) {
	if editURL != "" {
		veNonce = randomSlotNonce()
		veSlots = make(map[string]map[string]string)
	}
	slotIdx := 0
	expanded = componentBlockRegex.ReplaceAllStringFunc(src, func(match string) string {
		sub := componentBlockRegex.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		compName := strings.TrimSpace(sub[1])
		rawProps := strings.TrimSpace(sub[2])
		if rawProps == "" {
			rawProps = strings.TrimSpace(sub[3])
		}

		props := make(map[string]any)
		if rawProps != "" {
			// First attempt YAML parsing for structured / nested components
			if err := yaml.Unmarshal([]byte(rawProps), &props); err != nil || len(props) == 0 {
				// Fallback to inline attribute key="value" parsing
				attrMatches := componentAttrRegex.FindAllStringSubmatch(rawProps, -1)
				for _, am := range attrMatches {
					if len(am) == 3 {
						props[am[1]] = am[2]
					}
				}
			}
		}

		r.enrichComponentProps(site, lang, compName, props)

		rendered, css := r.renderSingleComponent(compName, props)
		if css != "" {
			hoistedStyles = append(hoistedStyles, css)
		}
		if editURL != "" {
			slotID := fmt.Sprintf("%s-%d", veNonce, slotIdx)
			slotIdx++
			veSlots[slotID] = map[string]string{
				"data-cms-label":         formatVisualLabel(compName),
				"data-cms-edit":          r.adminURL(editURL),
				"data-cms-component-url": r.adminURL(componentEditURL(compName)),
			}
			rendered = injectCMSAttrs(rendered, map[string]string{
				"data-cms-ve-slot": slotID,
			})
		}
		return rendered
	})
	return expanded, hoistedStyles, veSlots, veNonce
}

func propStr(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func parseComponentRawProps(rawProps string) map[string]any {
	props := make(map[string]any)
	if rawProps == "" {
		return props
	}
	if err := yaml.Unmarshal([]byte(rawProps), &props); err != nil || len(props) == 0 {
		for _, am := range componentAttrRegex.FindAllStringSubmatch(rawProps, -1) {
			if len(am) == 3 {
				props[am[1]] = am[2]
			}
		}
	}
	return props
}

func siteSettingsOrDefault(site *content.SiteData) content.SiteSettings {
	if site != nil {
		return site.Settings
	}
	return content.DefaultSettings()
}

// enrichComponentProps injects schema-driven directory data or search_page metadata
// into component props before rendering.
func (r *Renderer) enrichComponentProps(site *content.SiteData, lang, compName string, props map[string]any) {
	if props == nil {
		return
	}
	settings := siteSettingsOrDefault(site)
	resolvedLang := strings.TrimSpace(lang)
	if resolvedLang == "" {
		resolvedLang = settings.DefaultLanguage
	}
	if resolvedLang == "" {
		resolvedLang = "en"
	}
	labels := r.labelsForLang(settings, resolvedLang)
	props["CurrentLang"] = resolvedLang
	props["Labels"] = labels

	_, hasTemplate := r.lookupComponentTemplate(compName)
	if hasTemplate {
		if _, alreadySet := props["BodyHTML"]; !alreadySet {
			if bodyStr := propStr(props["body"]); bodyStr != "" {
				var rendered template.HTML
				var err error
				if site != nil {
					rendered, err = r.RenderMarkdownForSite(site, resolvedLang, bodyStr)
				} else {
					rendered, err = r.RenderMarkdown(bodyStr)
				}
				if err == nil {
					singleLineSafe := strings.ReplaceAll(strings.ReplaceAll(string(rendered), "\r\n", "\n"), "\n\n", "\n")
					props["BodyHTML"] = template.HTML(singleLineSafe)
				}
			}
		}
	}

	normComp := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(compName)), "-", "_")
	if site == nil {
		return
	}
	if normComp == "search_page" {
		r.enrichSearchPageProps(site, resolvedLang, props)
		return
	}

	if strings.HasPrefix(normComp, "latest_") {
		schemaRef := propStr(props["schema"])
		if schemaRef == "" {
			schemaRef = strings.TrimPrefix(normComp, "latest_")
		}
		if sc := content.FindSchema(site.Schemas, schemaRef); sc != nil && !sc.IsSingleton() {
			limit := 3
			if rawCount := propStr(props["count"]); rawCount != "" {
				if n, convErr := strconv.Atoi(rawCount); convErr == nil && n > 0 {
					limit = n
				}
			}
			items := site.EntitiesByTypeAndLang(sc.Name, resolvedLang)
			if len(items) > limit {
				items = items[:limit]
			}
			_, allURL := r.buildPageSearchTabs(site, resolvedLang, sc.Name)
			if allURL == "" && sc.Overview.Enabled {
				allURL = sc.OverviewRoute(resolvedLang)
			}
			props["SchemaName"] = sc.Name
			props["Schema"] = sc
			props["Items"] = items
			props["AllURL"] = allURL
		}
		return
	}

	schemaRef := propStr(props["schema"])
	if schemaRef == "" && strings.HasSuffix(normComp, "_list") {
		schemaRef = strings.TrimSuffix(normComp, "_list")
	}
	if schemaRef == "" {
		return
	}
	sc := content.FindSchema(site.Schemas, schemaRef)
	if sc == nil || sc.IsSingleton() {
		return
	}
	searchTabs, actionURL := r.buildPageSearchTabs(site, resolvedLang, sc.Name)
	if actionURL == "" {
		actionURL = r.searchRoute(settings, resolvedLang)
	}
	placeholder := propStr(props["placeholder"])
	if placeholder == "" {
		placeholder = labels.SearchPlaceholder
	}
	facetLabel := propStr(props["facet_label"])
	if facetLabel == "" {
		facetLabel = labels.Filter
	}
	props["SchemaName"] = sc.Name
	props["Schema"] = sc
	props["Items"] = site.EntitiesByTypeAndLang(sc.Name, resolvedLang)
	props["Scope"] = sc.Name
	props["ActionURL"] = actionURL
	props["Placeholder"] = placeholder
	props["FacetLabel"] = facetLabel
	props["SearchTabs"] = searchTabs
}

func (r *Renderer) buildPageSearchTabs(site *content.SiteData, resolvedLang, activeScope string) ([]NavLink, string) {
	settings := siteSettingsOrDefault(site)
	labels := r.labelsForLang(settings, resolvedLang)
	actionURL := r.searchRoute(settings, resolvedLang)
	var globalTab *NavLink
	type scopedEntry struct {
		link           NavLink
		fromSearchPage bool
	}
	scopedByScope := make(map[string]scopedEntry)

	if site != nil {
		for _, page := range site.EntityLists["page"] {
			if page == nil || page.Lang != resolvedLang || !strings.Contains(page.Markdown, ":::component:") {
				continue
			}
			for _, sub := range componentBlockRegex.FindAllStringSubmatch(page.Markdown, -1) {
				if len(sub) < 4 {
					continue
				}
				cName := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(sub[1])), "-", "_")
				raw := strings.TrimSpace(sub[2])
				if raw == "" {
					raw = strings.TrimSpace(sub[3])
				}
				tabProps := parseComponentRawProps(raw)
				tabRoute := content.NormalizeRoute(page.Route)

				if cName == "search_page" {
					tabScope := propStr(tabProps["scope"])
					if tabScope == "" {
						tabScope = "global"
					}
					tabLabel := propStr(tabProps["tab_label"])
					if tabLabel == "" {
						if tabScope == "global" {
							tabLabel = labels.AllResults
						} else if sc := content.FindSchema(site.Schemas, tabScope); sc != nil {
							tabLabel = sc.LabelForLang(resolvedLang)
						} else {
							tabLabel = page.Title
						}
					}
					link := NavLink{
						Label:  tabLabel,
						URL:    tabRoute,
						Active: tabScope == activeScope,
					}
					if tabScope == activeScope {
						actionURL = tabRoute
					}
					if tabScope == "global" && globalTab == nil {
						globalTab = &link
					} else if tabScope != "global" {
						scopedByScope[tabScope] = scopedEntry{link: link, fromSearchPage: true}
					}
					break
				}

				schemaRef := propStr(tabProps["schema"])
				if schemaRef == "" && strings.HasSuffix(cName, "_list") {
					schemaRef = strings.TrimSuffix(cName, "_list")
				}
				if schemaRef == "" {
					continue
				}
				sc := content.FindSchema(site.Schemas, schemaRef)
				if sc == nil || sc.IsSingleton() {
					continue
				}
				tabScope := sc.Name
				tabLabel := propStr(tabProps["tab_label"])
				if tabLabel == "" {
					tabLabel = strings.TrimSpace(page.Title)
				}
				if tabLabel == "" {
					tabLabel = sc.LabelForLang(resolvedLang)
				}
				link := NavLink{
					Label:  tabLabel,
					URL:    tabRoute,
					Active: tabScope == activeScope,
				}
				if tabScope == activeScope {
					actionURL = tabRoute
				}
				if prev, exists := scopedByScope[tabScope]; !exists || !prev.fromSearchPage {
					scopedByScope[tabScope] = scopedEntry{link: link, fromSearchPage: false}
				}
				break
			}
		}
	}

	scopedTabs := make([]NavLink, 0, len(scopedByScope))
	for _, entry := range scopedByScope {
		scopedTabs = append(scopedTabs, entry.link)
	}
	sort.Slice(scopedTabs, func(i, j int) bool {
		return scopedTabs[i].URL < scopedTabs[j].URL
	})
	var searchTabs []NavLink
	if globalTab != nil {
		searchTabs = append(searchTabs, *globalTab)
	}
	searchTabs = append(searchTabs, scopedTabs...)
	return searchTabs, actionURL
}

func (r *Renderer) enrichSearchPageProps(site *content.SiteData, lang string, props map[string]any) {
	settings := siteSettingsOrDefault(site)
	resolvedLang := strings.TrimSpace(lang)
	if resolvedLang == "" {
		resolvedLang = settings.DefaultLanguage
	}
	if resolvedLang == "" {
		resolvedLang = "en"
	}
	labels := r.labelsForLang(settings, resolvedLang)
	scope := propStr(props["scope"])
	if scope == "" {
		scope = "global"
	}
	placeholder := propStr(props["placeholder"])
	if placeholder == "" {
		placeholder = labels.SearchPlaceholder
	}
	pageSize := propStr(props["page_size"])
	if pageSize == "" {
		pageSize = "5"
	}
	badge := propStr(props["badge"])
	if badge == "" && scope != "global" && site != nil {
		if sc := content.FindSchema(site.Schemas, scope); sc != nil {
			badge = sc.LabelForLang(resolvedLang)
		}
	}

	searchTabs, actionURL := r.buildPageSearchTabs(site, resolvedLang, scope)

	props["Scope"] = scope
	props["CurrentLang"] = resolvedLang
	props["Labels"] = labels
	props["Placeholder"] = placeholder
	props["PageSize"] = pageSize
	props["Badge"] = badge
	props["ActionURL"] = actionURL
	props["SearchTabs"] = searchTabs
}

func (r *Renderer) lookupComponentTemplate(name string) (*template.Template, bool) {
	if tmpl, ok := r.componentTemplates[name]; ok {
		return tmpl, true
	}
	if kebab := strings.ReplaceAll(name, "_", "-"); kebab != name {
		if tmpl, ok := r.componentTemplates[kebab]; ok {
			return tmpl, true
		}
	}
	if snake := strings.ReplaceAll(name, "-", "_"); snake != name {
		if tmpl, ok := r.componentTemplates[snake]; ok {
			return tmpl, true
		}
	}
	return nil, false
}

// RenderComponentHTML executes a nested component template from site/components/<name>/<name>.html
// with the given props map or typed asset (such as *content.ImageAsset), plus optional key/value overrides
// (e.g. {{component "image" .Current.Photo}} or {{component "image" .Current.Photo "class" "doctor-photo"}}).
func (r *Renderer) RenderComponentHTML(name string, data any, extra ...any) template.HTML {
	if r == nil || data == nil {
		return ""
	}
	var props map[string]any
	switch v := data.(type) {
	case map[string]any:
		if len(v) == 0 {
			return ""
		}
		props = make(map[string]any, len(v)+len(extra)/2)
		for k, val := range v {
			props[k] = val
		}
	case *content.ImageAsset:
		if v == nil || len(v.Widths) == 0 || v.DefaultSrc() == "" {
			return ""
		}
		props = map[string]any{
			"url":    v.DefaultSrc(),
			"srcset": v.SrcSet(),
			"sizes":  "(max-width: 768px) 100vw, 320px",
			"alt":    v.Alt,
		}
	case content.ImageAsset:
		if len(v.Widths) == 0 || v.DefaultSrc() == "" {
			return ""
		}
		props = map[string]any{
			"url":    v.DefaultSrc(),
			"srcset": v.SrcSet(),
			"sizes":  "(max-width: 768px) 100vw, 320px",
			"alt":    v.Alt,
		}
	default:
		return ""
	}

	for i := 0; i+1 < len(extra); i += 2 {
		key, ok := extra[i].(string)
		if !ok || key == "" {
			continue
		}
		// Treat "alt_fallback" as fallback only when alt is empty
		if key == "alt_fallback" {
			if cur, _ := props["alt"].(string); strings.TrimSpace(cur) == "" {
				props["alt"] = extra[i+1]
			}
			continue
		}
		props[key] = extra[i+1]
	}

	normComp := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	if normComp == "form" || normComp == "cms_public_form" || normComp == "public_form" {
		return template.HTML(scopeFragmentWithHoistMarker("component_"+name, r.renderPublicFormComponent(name, props)))
	}

	tmpl, exists := r.lookupComponentTemplate(name)
	if !exists {
		if tagName, ok := r.lookupLitComponentTag(name); ok {
			return template.HTML(scopeFragmentWithHoistMarker("component_"+name, r.renderLitComponent(name, tagName, props)))
		}
		return ""
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, props); err != nil {
		return ""
	}
	return template.HTML(scopeFragmentWithHoistMarker("component_"+name, strings.TrimSpace(buf.String())))
}

func (r *Renderer) lookupLitComponentTag(name string) (string, bool) {
	if r == nil || len(r.litComponentTags) == 0 {
		return "", false
	}
	if tag, ok := r.litComponentTags[name]; ok {
		return tag, true
	}
	if kebab := strings.ReplaceAll(name, "_", "-"); kebab != name {
		if tag, ok := r.litComponentTags[kebab]; ok {
			return tag, true
		}
	}
	if snake := strings.ReplaceAll(name, "-", "_"); snake != name {
		if tag, ok := r.litComponentTags[snake]; ok {
			return tag, true
		}
	}
	return "", false
}

func (r *Renderer) renderLitComponent(name, tagName string, props map[string]any) string {
	kebabName := strings.ReplaceAll(strings.TrimSpace(name), "_", "-")
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var attrs strings.Builder
	for _, k := range keys {
		v := props[k]
		if v == nil {
			continue
		}
		var valStr string
		switch tv := v.(type) {
		case map[string]any, []any:
			b, err := json.Marshal(tv)
			if err != nil {
				continue
			}
			valStr = string(b)
		default:
			valStr = fmt.Sprint(tv)
		}
		if valStr == "" {
			continue
		}
		attr := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-")
		if !validHTMLAttrNameRegex.MatchString(attr) || !isSafeCustomElementAttr(attr) || strings.HasPrefix(attr, "data-cms-") {
			continue
		}
		attrs.WriteString(fmt.Sprintf(` %s="%s"`, attr, html.EscapeString(valStr)))
	}

	return fmt.Sprintf("<div class=\"cms-component cms-component-%s\">\n  <%s%s></%s>\n</div>",
		html.EscapeString(kebabName),
		html.EscapeString(tagName),
		attrs.String(),
		html.EscapeString(tagName),
	)
}

func publicFormSelectPlaceholder(lang string) string {
	switch strings.ToLower(strings.SplitN(strings.TrimSpace(lang), "-", 2)[0]) {
	case "fr":
		return "-- Sélectionner --"
	case "en":
		return "-- Select --"
	default:
		return "-- Maak een keuze --"
	}
}

func publicFormSubmitFallback(lang string) string {
	switch strings.ToLower(strings.SplitN(strings.TrimSpace(lang), "-", 2)[0]) {
	case "fr":
		return "Envoyer"
	case "en":
		return "Submit"
	default:
		return "Verzenden"
	}
}

func renderPublicFormFieldHTML(uid string, fld forms.Field, selectPlaceholder string) string {
	fid := uid + "-" + fld.Name
	hintID := ""
	if fld.HelpText != "" {
		hintID = fid + "-hint"
	}
	errID := fid + "-err"
	describedByAttr := ""
	if hintID != "" {
		describedByAttr = fmt.Sprintf(` aria-describedby="%s"`, html.EscapeString(hintID))
	}
	reqMark := ""
	reqAttr := ""
	if fld.Required {
		reqMark = `<span class="cms-form-req" aria-hidden="true">*</span>`
		reqAttr = " required"
	}
	hintHTML := ""
	if hintID != "" {
		hintHTML = fmt.Sprintf(`<span id="%s" class="cms-form-hint">%s</span>`, html.EscapeString(hintID), html.EscapeString(fld.HelpText))
	}
	errHTML := fmt.Sprintf(`<div id="%s" class="cms-form-error"></div>`, html.EscapeString(errID))

	switch fld.Type {
	case "radio":
		var b strings.Builder
		b.WriteString(`<div class="field-group">`)
		b.WriteString(fmt.Sprintf(`<fieldset class="cms-form-fieldset"%s>`, describedByAttr))
		b.WriteString(fmt.Sprintf(`<legend class="cms-form-legend">%s%s</legend>`, html.EscapeString(fld.Label), reqMark))
		b.WriteString(hintHTML)
		for idx, opt := range fld.Options {
			oid := fmt.Sprintf("%s-%d", fid, idx)
			b.WriteString(fmt.Sprintf(
				`<div class="cms-form-choice"><input id="%s" type="radio" name="%s" value="%s"%s aria-invalid="false" /><label for="%s">%s</label></div>`,
				html.EscapeString(oid),
				html.EscapeString(fld.Name),
				html.EscapeString(opt.Value),
				reqAttr,
				html.EscapeString(oid),
				html.EscapeString(opt.Label),
			))
		}
		b.WriteString(`</fieldset>`)
		b.WriteString(errHTML)
		b.WriteString(`</div>`)
		return b.String()

	case "checkbox":
		var b strings.Builder
		b.WriteString(`<div class="field-group">`)
		if len(fld.Options) > 0 {
			b.WriteString(fmt.Sprintf(`<fieldset class="cms-form-fieldset"%s>`, describedByAttr))
			b.WriteString(fmt.Sprintf(`<legend class="cms-form-legend">%s%s</legend>`, html.EscapeString(fld.Label), reqMark))
			b.WriteString(hintHTML)
			for idx, opt := range fld.Options {
				oid := fmt.Sprintf("%s-%d", fid, idx)
				b.WriteString(fmt.Sprintf(
					`<div class="cms-form-choice"><input id="%s" type="checkbox" name="%s" value="%s" /><label for="%s">%s</label></div>`,
					html.EscapeString(oid),
					html.EscapeString(fld.Name),
					html.EscapeString(opt.Value),
					html.EscapeString(oid),
					html.EscapeString(opt.Label),
				))
			}
			b.WriteString(`</fieldset>`)
		} else {
			b.WriteString(hintHTML)
			b.WriteString(fmt.Sprintf(
				`<div class="cms-form-choice"><input id="%s" type="checkbox" name="%s"%s aria-invalid="false"%s /><label for="%s">%s%s</label></div>`,
				html.EscapeString(fid),
				html.EscapeString(fld.Name),
				reqAttr,
				describedByAttr,
				html.EscapeString(fid),
				html.EscapeString(fld.Label),
				reqMark,
			))
		}
		b.WriteString(errHTML)
		b.WriteString(`</div>`)
		return b.String()

	case "select":
		var b strings.Builder
		b.WriteString(`<div class="field-group">`)
		b.WriteString(fmt.Sprintf(`<label for="%s">%s%s</label>`, html.EscapeString(fid), html.EscapeString(fld.Label), reqMark))
		b.WriteString(hintHTML)
		b.WriteString(fmt.Sprintf(`<select id="%s" name="%s"%s aria-invalid="false"%s>`, html.EscapeString(fid), html.EscapeString(fld.Name), reqAttr, describedByAttr))
		b.WriteString(fmt.Sprintf(`<option value="">%s</option>`, html.EscapeString(selectPlaceholder)))
		for _, opt := range fld.Options {
			b.WriteString(fmt.Sprintf(`<option value="%s">%s</option>`, html.EscapeString(opt.Value), html.EscapeString(opt.Label)))
		}
		b.WriteString(`</select>`)
		b.WriteString(errHTML)
		b.WriteString(`</div>`)
		return b.String()

	case "textarea":
		var extra strings.Builder
		if fld.Placeholder != "" {
			extra.WriteString(fmt.Sprintf(` placeholder="%s"`, html.EscapeString(fld.Placeholder)))
		}
		if fld.MaxLength > 0 {
			extra.WriteString(fmt.Sprintf(` maxlength="%d"`, fld.MaxLength))
		}
		return fmt.Sprintf(
			`<div class="field-group"><label for="%s">%s%s</label>%s<textarea id="%s" name="%s" rows="4"%s%s aria-invalid="false"%s></textarea>%s</div>`,
			html.EscapeString(fid),
			html.EscapeString(fld.Label),
			reqMark,
			hintHTML,
			html.EscapeString(fid),
			html.EscapeString(fld.Name),
			extra.String(),
			reqAttr,
			describedByAttr,
			errHTML,
		)

	default:
		inputType := "text"
		switch fld.Type {
		case "text", "email", "tel", "number", "date":
			inputType = fld.Type
		}
		var extra strings.Builder
		switch inputType {
		case "email":
			extra.WriteString(` inputmode="email" autocomplete="email" autocorrect="off" autocapitalize="none" spellcheck="false"`)
		case "tel":
			extra.WriteString(` inputmode="tel" autocomplete="tel" autocorrect="off" autocapitalize="none" spellcheck="false"`)
		case "number":
			extra.WriteString(` inputmode="decimal"`)
		default:
			if strings.Contains(strings.ToLower(fld.Name), "name") {
				extra.WriteString(` autocomplete="name"`)
			}
		}
		if fld.Placeholder != "" {
			extra.WriteString(fmt.Sprintf(` placeholder="%s"`, html.EscapeString(fld.Placeholder)))
		}
		if fld.MaxLength > 0 {
			extra.WriteString(fmt.Sprintf(` maxlength="%d"`, fld.MaxLength))
		}
		return fmt.Sprintf(
			`<div class="field-group"><label for="%s">%s%s</label>%s<input id="%s" name="%s" type="%s"%s%s aria-invalid="false"%s />%s</div>`,
			html.EscapeString(fid),
			html.EscapeString(fld.Label),
			reqMark,
			hintHTML,
			html.EscapeString(fid),
			html.EscapeString(fld.Name),
			inputType,
			extra.String(),
			reqAttr,
			describedByAttr,
			errHTML,
		)
	}
}

func (r *Renderer) renderPublicFormComponent(name string, props map[string]any) string {
	formID := propStr(props["form_id"])
	if formID == "" {
		formID = propStr(props["form-id"])
	}
	def := r.lookupForm(formID)
	if def == nil {
		return r.renderLitComponent(name, "cms-public-form", props)
	}
	formJSON, err := json.Marshal(def)
	if err != nil {
		return r.renderLitComponent(name, "cms-public-form", props)
	}

	heading := propStr(props["heading"])
	lang := propStr(props["lang"])
	if lang == "" {
		lang = propStr(props["CurrentLang"])
	}
	if lang == "" {
		lang = "nl"
	}

	var hostAttrs strings.Builder
	hostAttrs.WriteString(fmt.Sprintf(` form-id="%s"`, html.EscapeString(def.ID)))
	if heading != "" {
		hostAttrs.WriteString(fmt.Sprintf(` heading="%s"`, html.EscapeString(heading)))
	}
	hostAttrs.WriteString(fmt.Sprintf(` lang="%s"`, html.EscapeString(lang)))
	hostAttrs.WriteString(fmt.Sprintf(` data-form="%s"`, html.EscapeString(string(formJSON))))

	uid := "pf-ssr-" + def.ID
	titleText := strings.TrimSpace(heading)
	if titleText == "" {
		titleText = strings.TrimSpace(def.Title)
	}
	titleID := uid + "-heading"
	submitLabel := strings.TrimSpace(def.SubmitLabel)
	if submitLabel == "" {
		submitLabel = publicFormSubmitFallback(lang)
	}

	var inner strings.Builder
	inner.WriteString(`<div class="cms-public-form cms-public-form-card">`)
	if titleText != "" {
		inner.WriteString(fmt.Sprintf(`<h2 id="%s">%s</h2>`, html.EscapeString(titleID), html.EscapeString(titleText)))
	}
	if strings.TrimSpace(def.Description) != "" {
		inner.WriteString(fmt.Sprintf(`<p class="cms-public-form-desc">%s</p>`, html.EscapeString(def.Description)))
	}
	ariaLabelledBy := ""
	if titleText != "" {
		ariaLabelledBy = fmt.Sprintf(` aria-labelledby="%s"`, html.EscapeString(titleID))
	}
	inner.WriteString(fmt.Sprintf(`<form class="form-stack" method="post" action="/api/forms/%s"%s>`, html.EscapeString(url.PathEscape(def.ID)), ariaLabelledBy))
	selectPH := publicFormSelectPlaceholder(lang)
	for _, fld := range def.Fields {
		inner.WriteString(renderPublicFormFieldHTML(uid, fld, selectPH))
	}
	honeypotID := uid + "-website"
	inner.WriteString(fmt.Sprintf(
		`<div class="field-group honeypot" aria-hidden="true"><label for="%s">Website</label><input id="%s" name="website" type="text" tabindex="-1" autocomplete="off" /></div>`,
		html.EscapeString(honeypotID),
		html.EscapeString(honeypotID),
	))
	inner.WriteString(fmt.Sprintf(`<div><button class="btn btn-primary" type="submit">%s</button></div>`, html.EscapeString(submitLabel)))
	inner.WriteString(`</form></div>`)

	return fmt.Sprintf("<div class=\"cms-component cms-component-form\">\n  <cms-public-form%s>%s</cms-public-form>\n</div>",
		hostAttrs.String(),
		inner.String(),
	)
}

func (r *Renderer) renderSingleComponent(name string, props map[string]any) (string, string) {
	normComp := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	if normComp == "form" || normComp == "cms_public_form" || normComp == "public_form" {
		return "\n\n" + r.renderPublicFormComponent(name, props) + "\n\n", ""
	}
	// 1. Explicit HTML template in site/components/<name>/ or frontend/src/components/<name>/
	if tmpl, ok := r.lookupComponentTemplate(name); ok {
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, props); err == nil {
			scopedHTML, scopedCSS := scopeFragment("component_"+name, buf.String())
			return "\n\n" + scopedHTML + "\n\n", sanitizeScopedCSS(scopedCSS)
		}
	}

	// 2. Auto-rendered Light DOM Lit custom element discovered from *.ts
	if tagName, ok := r.lookupLitComponentTag(name); ok {
		return "\n\n" + r.renderLitComponent(name, tagName, props) + "\n\n", ""
	}

	// Generic fallback for any component without a dedicated template
	var out strings.Builder
	out.WriteString(fmt.Sprintf("\n\n<div class=\"cms-component cms-component-%s\">\n", html.EscapeString(name)))
	out.WriteString(fmt.Sprintf("  <strong>%s</strong>\n  <ul>\n", html.EscapeString(strings.Title(name))))
	for k, v := range props {
		if vm, ok := v.(map[string]any); ok {
			out.WriteString(fmt.Sprintf("    <li><em>%s</em>: %s</li>\n", html.EscapeString(k), html.EscapeString(fmt.Sprint(vm))))
		} else {
			out.WriteString(fmt.Sprintf("    <li><em>%s</em>: %s</li>\n", html.EscapeString(k), html.EscapeString(fmt.Sprint(v))))
		}
	}
	out.WriteString("  </ul>\n</div>\n\n")
	return out.String(), ""
}
