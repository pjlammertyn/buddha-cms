package renderer

import (
	"buddha-cms/internal/content"
	"bytes"
	"fmt"
	"html/template"
	"sort"
	"strings"
)

// ContentTypeCard represents a content type summary card on the CMS Studio landing page.
type ContentTypeCard struct {
	Name        string
	Label       string
	Description string
	Count       int
}

// AdminAccess controls which CMS Studio sections are visible to the signed-in user.
type AdminAccess struct {
	Media           bool
	Forms           bool
	Templates       bool
	Schemas         bool
	CSS             bool
	Publish         bool
	Settings        bool
	NoRolesAssigned bool
	CSPNonce        string
}

// DefaultAdminAccess grants access to all admin sections (used when OIDC is disabled).
func DefaultAdminAccess() AdminAccess {
	return AdminAccess{
		Media:     true,
		Forms:     true,
		Templates: true,
		Schemas:   true,
		CSS:       true,
		Publish:   true,
		Settings:  true,
	}
}

func resolveAdminAccess(access []AdminAccess) AdminAccess {
	if len(access) > 0 {
		return access[0]
	}
	return DefaultAdminAccess()
}

// AdminLayoutData holds parameters passed to templates_admin/layout.html.
type AdminLayoutData struct {
	PageTitle     string
	BodyHTML      template.HTML
	Settings      content.SiteSettings
	Schemas       []*content.Schema
	UserEmail     string
	AdminLang     string
	AdminLangs    []AdminLangOption
	AdminI18nJSON template.JS
	Access        AdminAccess
	Breadcrumbs   []Breadcrumb
	MainCSS       string
	AdminCSS      string
	AdminJS       string
	ImportMapHTML template.HTML
	PreloadJS     []string
}

func (r *Renderer) resolveAdminLang(settings content.SiteSettings, adminLang string) string {
	pref := strings.TrimSpace(adminLang)
	if pref == "" {
		if settings.DefaultLanguage != "" {
			pref = settings.DefaultLanguage
		} else {
			pref = "nl"
		}
	}
	return r.adminI18n.ResolveLang(pref)
}

func (r *Renderer) renderAdminPage(pageName, title string, data any, settings content.SiteSettings, schemas []*content.Schema, userEmail, adminLang string, access AdminAccess, breadcrumbs []Breadcrumb) ([]byte, error) {
	if r.adminLayout == nil {
		return nil, fmt.Errorf("renderer: admin layout not loaded from templates_admin/layout.html")
	}
	pageTmpl, ok := r.adminPages[pageName]
	if !ok {
		return nil, fmt.Errorf("renderer: unknown admin template %q in templates_admin/", pageName)
	}

	var bodyBuf bytes.Buffer
	if err := pageTmpl.Execute(&bodyBuf, data); err != nil {
		return nil, fmt.Errorf("renderer: execute admin page %s: %w", pageName, err)
	}

	resolvedLang := r.adminI18n.ResolveLang(adminLang)
	adminJS := r.assets.EntryJS("src/admin.ts", "/static/assets/admin.js")
	navSchemas := make([]*content.Schema, 0, len(schemas))
	for _, sc := range schemas {
		if sc != nil && !sc.IsSingleton() {
			navSchemas = append(navSchemas, sc)
		}
	}
	var out bytes.Buffer
	err := r.adminLayout.ExecuteTemplate(&out, "layout.html", AdminLayoutData{
		PageTitle:     title,
		BodyHTML:      template.HTML(bodyBuf.String()),
		Settings:      settings,
		Schemas:       navSchemas,
		UserEmail:     userEmail,
		AdminLang:     resolvedLang,
		AdminLangs:    r.adminI18n.Languages(),
		AdminI18nJSON: r.adminI18n.BundleJSON(resolvedLang),
		Access:        access,
		Breadcrumbs:   breadcrumbs,
		MainCSS:       "/styles/themes/light.css",
		AdminCSS:      r.assets.EntryCSS("src/admin.ts", "/static/assets/admin.css"),
		AdminJS:       adminJS,
		ImportMapHTML: r.assets.ImportMapTagWithNonce(access.CSPNonce, "src/admin.ts"),
		PreloadJS:     r.assets.ModulePreloads([]string{adminJS}, "src/admin.ts"),
	})
	if err != nil {
		return nil, fmt.Errorf("renderer: execute admin layout for %s: %w", pageName, err)
	}
	return injectGeneratorMeta(out.Bytes()), nil
}

func countUniqueEntities(list []*content.Entity) int {
	seen := make(map[string]struct{}, len(list))
	for _, e := range list {
		key := e.BaseID
		if key == "" {
			key = e.ID
		}
		seen[key] = struct{}{}
	}
	return len(seen)
}

func (r *Renderer) buildContentTypeCards(site *content.SiteData, schemas []*content.Schema, adminLang string) []ContentTypeCard {
	cards := make([]ContentTypeCard, 0, len(schemas))
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		count := countUniqueEntities(site.EntityLists[sc.Name])

		schemaLabel := sc.LabelForLang(adminLang)
		desc := strings.TrimSpace(sc.DescriptionForLang(adminLang))
		if desc == "" {
			i18nKey := "content_types.desc_" + sc.Name
			if tr := r.T(adminLang, i18nKey); tr != i18nKey {
				desc = tr
			} else {
				desc = r.T(adminLang, "content_types.desc_default", "label", schemaLabel)
			}
		}

		cards = append(cards, ContentTypeCard{
			Name:        sc.Name,
			Label:       schemaLabel,
			Description: desc,
			Count:       count,
		})
	}
	return cards
}

// RenderAdminDashboard renders the CMS Studio landing page with a combined Content Types tile and review panel.
func (r *Renderer) RenderAdminDashboard(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	cards := r.buildContentTypeCards(site, schemas, lang)
	labels := make([]string, 0, len(cards))
	for _, c := range cards {
		labels = append(labels, c.Label)
	}

	data := struct {
		Settings         content.SiteSettings
		Schemas          []*content.Schema
		ContentCards     []ContentTypeCard
		ContentTypeCount int
		ContentTypeList  string
		UserEmail        string
		AdminLang        string
		Access           AdminAccess
	}{
		Settings:         site.Settings,
		Schemas:          schemas,
		ContentCards:     cards,
		ContentTypeCount: len(cards),
		ContentTypeList:  strings.Join(labels, ", "),
		UserEmail:        userEmail,
		AdminLang:        lang,
		Access:           acc,
	}

	return r.renderAdminPage("index.html", r.T(lang, "dashboard.title"), data, site.Settings, schemas, userEmail, lang, acc, nil)
}

// RenderAdminContentTypes renders the dedicated Content Types overview page listing all schemas and their item counts.
func (r *Renderer) RenderAdminContentTypes(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	cards := r.buildContentTypeCards(site, schemas, lang)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "content_types.title"), Current: true},
	}

	data := struct {
		Settings     content.SiteSettings
		Schemas      []*content.Schema
		ContentCards []ContentTypeCard
		UserEmail    string
		AdminLang    string
	}{
		Settings:     site.Settings,
		Schemas:      schemas,
		ContentCards: cards,
		UserEmail:    userEmail,
		AdminLang:    lang,
	}

	return r.renderAdminPage("content_types.html", r.T(lang, "content_types.title"), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// AdminEntityRow represents an item in the admin entity list table.
type AdminEntityRow struct {
	ID           string
	BaseID       string
	Lang         string
	Title        string
	Route        string
	ExtraInfo    string
	Translations map[string]string
}

func dedupeAdminRowsByBaseID(rows []AdminEntityRow, defaultLang string) []AdminEntityRow {
	order := make([]string, 0, len(rows))
	byKey := make(map[string]AdminEntityRow, len(rows))
	for _, row := range rows {
		key := row.BaseID
		if key == "" {
			key = row.ID
		}
		existing, exists := byKey[key]
		if !exists {
			order = append(order, key)
			byKey[key] = row
			continue
		}
		if row.Lang == defaultLang && existing.Lang != defaultLang {
			byKey[key] = row
		}
	}
	out := make([]AdminEntityRow, 0, len(order))
	for _, key := range order {
		out = append(out, byKey[key])
	}
	return out
}

// AdminListOptions configures server-side filtering and pagination for RenderAdminEntityList.
type AdminListOptions struct {
	Query          string
	Page           int
	PageSize       int
	UsePreloaded   bool
	PreloadedRows  []AdminEntityRow
	PreloadedTotal int
}

// FormatEntityExtraInfo builds the compact secondary summary string for an entity row in admin list tables.
func (r *Renderer) FormatEntityExtraInfo(schema *content.Schema, e *content.Entity) string {
	return r.formatEntityExtraInfo(schema, e)
}

func (r *Renderer) formatEntityExtraInfo(schema *content.Schema, e *content.Entity) string {
	if schema == nil || e == nil {
		return ""
	}
	fields := schema.ListSummary
	if len(fields) == 0 {
		// Fall back to the first select/radio field that isn't lang
		for _, f := range schema.Fields {
			if (f.Type == "select" || f.Type == "radio") && f.Name != "lang" {
				fields = []string{f.Name}
				break
			}
		}
	}
	var parts []string
	for _, fname := range fields {
		val := e.Field(fname)
		if val == "" {
			continue
		}
		if f := schema.FieldByName(fname); f != nil && (f.Type == "select" || f.Type == "radio") {
			val = r.OptionLabel(schema.Name, fname, val, e.Lang)
		}
		parts = append(parts, val)
	}
	return strings.Join(parts, " · ")
}

// RenderAdminEntityList renders a filtered, paginated list of unique items for any content type.
func (r *Renderer) RenderAdminEntityList(site *content.SiteData, schema *content.Schema, schemas []*content.Schema, opts AdminListOptions, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	query := strings.TrimSpace(opts.Query)
	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}

	var (
		totalItems int
		totalPages int
		page       int
		startIdx   int
		endIdx     int
		pagedRows  []AdminEntityRow
	)
	if opts.UsePreloaded && !schema.IsSingleton() {
		totalItems = opts.PreloadedTotal
		totalPages = 1
		if totalItems > 0 {
			totalPages = (totalItems + pageSize - 1) / pageSize
		}
		page = opts.Page
		if page < 1 {
			page = 1
		}
		if page > totalPages {
			page = totalPages
		}
		startIdx = (page - 1) * pageSize
		if startIdx > totalItems {
			startIdx = totalItems
		}
		pagedRows = opts.PreloadedRows
		endIdx = startIdx + len(pagedRows)
	} else {
		var rows []AdminEntityRow
		if schema.IsSingleton() {
			extraInfo := fmt.Sprintf("Layout: %s", site.Settings.EntityLayout)
			if len(site.Settings.HomeBlocks) > 0 {
				extraInfo = fmt.Sprintf("%d home blocks", len(site.Settings.HomeBlocks))
			}
			rows = append(rows, AdminEntityRow{
				ID:        schema.Name,
				BaseID:    schema.Name,
				Lang:      site.Settings.DefaultLanguage,
				Title:     site.Settings.SiteTitle,
				Route:     "/",
				ExtraInfo: extraInfo,
			})
		} else {
			for _, e := range site.EntityLists[schema.Name] {
				rows = append(rows, AdminEntityRow{
					ID:           e.ID,
					BaseID:       e.BaseID,
					Lang:         e.Lang,
					Title:        e.Title,
					Route:        e.Route,
					ExtraInfo:    r.formatEntityExtraInfo(schema, e),
					Translations: e.Translations,
				})
			}
			rows = dedupeAdminRowsByBaseID(rows, site.Settings.DefaultLanguage)
		}

		if query != "" {
			qLower := strings.ToLower(query)
			filtered := make([]AdminEntityRow, 0, len(rows))
			for _, row := range rows {
				if strings.Contains(strings.ToLower(row.Title), qLower) ||
					strings.Contains(strings.ToLower(row.BaseID), qLower) ||
					strings.Contains(strings.ToLower(row.ID), qLower) {
					filtered = append(filtered, row)
				}
			}
			rows = filtered
		}

		totalItems = len(rows)
		totalPages = 1
		if totalItems > 0 {
			totalPages = (totalItems + pageSize - 1) / pageSize
		}
		page = opts.Page
		if page < 1 {
			page = 1
		}
		if page > totalPages {
			page = totalPages
		}

		startIdx = (page - 1) * pageSize
		if startIdx > totalItems {
			startIdx = totalItems
		}
		endIdx = startIdx + pageSize
		if endIdx > totalItems {
			endIdx = totalItems
		}
		pagedRows = rows[startIdx:endIdx]
	}

	startItem := 0
	if totalItems > 0 {
		startItem = startIdx + 1
	}
	pageNumbers := make([]int, 0, totalPages)
	for p := 1; p <= totalPages; p++ {
		pageNumbers = append(pageNumbers, p)
	}

	data := struct {
		Settings    content.SiteSettings
		Schema      *content.Schema
		Schemas     []*content.Schema
		Items       []AdminEntityRow
		Query       string
		Page        int
		PageSize    int
		TotalItems  int
		TotalPages  int
		StartItem   int
		EndItem     int
		HasPrev     bool
		HasNext     bool
		PrevPage    int
		NextPage    int
		PageNumbers []int
		UserEmail   string
		AdminLang   string
	}{
		Settings:    site.Settings,
		Schema:      schema,
		Schemas:     schemas,
		Items:       pagedRows,
		Query:       query,
		Page:        page,
		PageSize:    pageSize,
		TotalItems:  totalItems,
		TotalPages:  totalPages,
		StartItem:   startItem,
		EndItem:     endIdx,
		HasPrev:     page > 1,
		HasNext:     page < totalPages,
		PrevPage:    page - 1,
		NextPage:    page + 1,
		PageNumbers: pageNumbers,
		UserEmail:   userEmail,
		AdminLang:   lang,
	}

	schemaLabel := schema.LabelForLang(lang)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "nav.content_types"), URL: "/admin/content-types/"},
		{Label: schemaLabel, Current: true},
	}

	return r.renderAdminPage("list.html", r.T(lang, "list.title", "label", schemaLabel), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdminEntityEdit renders the dedicated edit or create page for a content type.
func (r *Renderer) RenderAdminEntityEdit(site *content.SiteData, schema *content.Schema, schemas []*content.Schema, slug, lang, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	uiLang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	if lang == "" {
		lang = site.Settings.DefaultLanguage
	}
	isNew := slug == "" || slug == "new"
	if isNew {
		slug = ""
	}
	if schema.IsSingleton() {
		isNew = false
		if slug == "" {
			slug = "site"
		}
	}

	schemaLabel := schema.LabelForLang(uiLang)
	title := r.T(uiLang, "edit.title_existing", "label", schemaLabel, "slug", slug)
	leafLabel := slug
	if isNew {
		title = r.T(uiLang, "edit.title_new", "label", schemaLabel)
		leafLabel = strings.TrimPrefix(r.T(uiLang, "common.new"), "+ ")
	}
	crumbs := []Breadcrumb{
		{Label: r.T(uiLang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(uiLang, "nav.content_types"), URL: "/admin/content-types/"},
		{Label: schemaLabel, URL: "/admin/entities/" + schema.Name + "/"},
		{Label: leafLabel, Current: true},
	}
	if schema.IsSingleton() {
		title = schemaLabel
		crumbs = []Breadcrumb{
			{Label: r.T(uiLang, "nav.dashboard"), URL: "/admin/", IsHome: true},
			{Label: schemaLabel, Current: true},
		}
	}

	data := struct {
		Settings  content.SiteSettings
		Schema    *content.Schema
		Schemas   []*content.Schema
		Slug      string
		Lang      string
		IsNew     bool
		UserEmail string
		AdminLang string
	}{
		Settings:  site.Settings,
		Schema:    schema,
		Schemas:   schemas,
		Slug:      slug,
		Lang:      lang,
		IsNew:     isNew,
		UserEmail: userEmail,
		AdminLang: uiLang,
	}

	return r.renderAdminPage("edit.html", title, data, site.Settings, schemas, userEmail, uiLang, acc, crumbs)
}

// RenderAdminMedia renders the dedicated Media Library admin page.
func (r *Renderer) RenderAdminMedia(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "media.title"), Current: true},
	}
	data := struct {
		Site      *content.SiteData
		Schemas   []*content.Schema
		UserEmail string
		AdminLang string
	}{
		Site:      site,
		Schemas:   schemas,
		UserEmail: userEmail,
		AdminLang: lang,
	}
	return r.renderAdminPage("media.html", r.T(lang, "media.title"), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdminForms renders the dedicated Form Builder & Live Results admin page.
func (r *Renderer) RenderAdminForms(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "forms.title"), Current: true},
	}
	data := struct {
		Site      *content.SiteData
		Schemas   []*content.Schema
		UserEmail string
		AdminLang string
	}{
		Site:      site,
		Schemas:   schemas,
		UserEmail: userEmail,
		AdminLang: lang,
	}
	return r.renderAdminPage("forms.html", r.T(lang, "forms.title"), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdminStudioSection renders a dedicated Templates, Schema's, or Site CSS admin page.
func (r *Renderer) RenderAdminStudioSection(site *content.SiteData, schemas []*content.Schema, section, heading, subtitle, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: heading, Current: true},
	}
	data := struct {
		Site      *content.SiteData
		Schemas   []*content.Schema
		Section   string
		Heading   string
		Subtitle  string
		UserEmail string
		AdminLang string
	}{
		Site:      site,
		Schemas:   schemas,
		Section:   section,
		Heading:   heading,
		Subtitle:  subtitle,
		UserEmail: userEmail,
		AdminLang: lang,
	}
	return r.renderAdminPage("studio.html", heading, data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdmin renders the CMS Studio workspace (legacy fallback).
func (r *Renderer) RenderAdmin(settings content.SiteSettings) ([]byte, error) {
	return r.renderWithLayout("admin.html", "CMS Studio", nil, settings, settings.DefaultLanguage, nil, nil, true)
}

// Ensure sort import is used if needed in future.
var _ = sort.Strings
