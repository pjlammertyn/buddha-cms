package renderer

import (
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type viteManifestEntry struct {
	File           string   `json:"file"`
	Name           string   `json:"name"`
	Src            string   `json:"src"`
	IsEntry        bool     `json:"isEntry"`
	Imports        []string `json:"imports"`
	DynamicImports []string `json:"dynamicImports"`
	CSS            []string `json:"css"`
}

// AssetManifest resolves Vite content-hashed asset URLs, transitive modulepreload dependencies,
// and optional stable logical import maps (.vite/importmap.json).
type AssetManifest struct {
	entries   map[string]viteManifestEntry
	byName    map[string]string
	importMap map[string]string
}

// LoadAssetManifest reads a Vite .vite/manifest.json file from disk.
func LoadAssetManifest(manifestPath string) (*AssetManifest, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("renderer: read vite manifest: %w", err)
	}
	var raw map[string]viteManifestEntry
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("renderer: parse vite manifest: %w", err)
	}
	byName := make(map[string]string, len(raw))
	for k, v := range raw {
		if v.Name != "" {
			if _, exists := byName[v.Name]; !exists || v.IsEntry {
				byName[v.Name] = k
			}
		}
	}
	var importMap map[string]string
	importMapPath := filepath.Join(filepath.Dir(manifestPath), "importmap.json")
	if imData, imErr := os.ReadFile(importMapPath); imErr == nil {
		var parsed struct {
			Imports map[string]string `json:"imports"`
		}
		if err := json.Unmarshal(imData, &parsed); err != nil {
			return nil, fmt.Errorf("renderer: parse vite importmap: %w", err)
		}
		if len(parsed.Imports) > 0 {
			importMap = parsed.Imports
		}
	} else if !os.IsNotExist(imErr) {
		return nil, fmt.Errorf("renderer: read vite importmap: %w", imErr)
	}
	return &AssetManifest{
		entries:   raw,
		byName:    byName,
		importMap: importMap,
	}, nil
}

func (m *AssetManifest) lookup(keyOrName string) (string, viteManifestEntry, bool) {
	if m == nil {
		return "", viteManifestEntry{}, false
	}
	if e, ok := m.entries[keyOrName]; ok {
		return keyOrName, e, true
	}
	if key, ok := m.byName[keyOrName]; ok {
		if e, ok := m.entries[key]; ok {
			return key, e, true
		}
	}
	return "", viteManifestEntry{}, false
}

// EntryJS returns the hashed /static/... URL for a JS entry, or fallback when unavailable.
func (m *AssetManifest) EntryJS(keyOrName, fallback string) string {
	_, e, ok := m.lookup(keyOrName)
	if !ok || e.File == "" || !strings.HasSuffix(e.File, ".js") {
		return fallback
	}
	return "/static/" + strings.TrimPrefix(e.File, "/")
}

// EntryCSS returns the hashed /static/... URL for an entry's CSS asset, or fallback when unavailable.
func (m *AssetManifest) EntryCSS(keyOrName, fallback string) string {
	_, e, ok := m.lookup(keyOrName)
	if !ok {
		return fallback
	}
	if len(e.CSS) > 0 && e.CSS[0] != "" {
		return "/static/" + strings.TrimPrefix(e.CSS[0], "/")
	}
	if strings.HasSuffix(e.File, ".css") {
		return "/static/" + strings.TrimPrefix(e.File, "/")
	}
	return fallback
}

// ModulePreloads collects deduplicated /static/... JS URLs for the given entries and their static imports.
func (m *AssetManifest) ModulePreloads(fallbacks []string, keysOrNames ...string) []string {
	if m == nil {
		return fallbacks
	}
	seenKeys := make(map[string]bool)
	seenURLs := make(map[string]bool)
	var urls []string

	var visit func(keyOrName string)
	visit = func(keyOrName string) {
		key, e, ok := m.lookup(keyOrName)
		if !ok || seenKeys[key] {
			return
		}
		seenKeys[key] = true
		if e.File != "" && strings.HasSuffix(e.File, ".js") {
			u := "/static/" + strings.TrimPrefix(e.File, "/")
			if !seenURLs[u] {
				seenURLs[u] = true
				urls = append(urls, u)
			}
		}
		for _, imp := range e.Imports {
			visit(imp)
		}
	}

	for _, k := range keysOrNames {
		visit(k)
	}
	if len(urls) == 0 {
		return fallbacks
	}
	return urls
}

// ImportMapJSON returns the JSON body of an import map scoped to JS modules reachable from roots.
// Returns "" when no import map is loaded.
func (m *AssetManifest) ImportMapJSON(roots ...string) string {
	if m == nil || len(m.importMap) == 0 {
		return ""
	}
	var filtered map[string]string
	if len(roots) > 0 {
		seenKeys := make(map[string]bool)
		reachableURLs := make(map[string]bool)
		var visit func(keyOrName string)
		visit = func(keyOrName string) {
			key, e, ok := m.lookup(keyOrName)
			if !ok || seenKeys[key] {
				return
			}
			seenKeys[key] = true
			if e.File != "" && strings.HasSuffix(e.File, ".js") {
				reachableURLs["/static/"+strings.TrimPrefix(e.File, "/")] = true
			}
			for _, imp := range e.Imports {
				visit(imp)
			}
			for _, dyn := range e.DynamicImports {
				visit(dyn)
			}
		}
		for _, root := range roots {
			visit(root)
		}
		if len(reachableURLs) > 0 {
			filtered = make(map[string]string, len(reachableURLs))
			for spec, url := range m.importMap {
				if reachableURLs[url] {
					filtered[spec] = url
				}
			}
		}
	}
	if len(filtered) == 0 {
		filtered = m.importMap
	}
	raw, err := json.Marshal(struct {
		Imports map[string]string `json:"imports"`
	}{Imports: filtered})
	if err != nil {
		return ""
	}
	return string(raw)
}

// ImportMapTagWithNonce returns an inline <script type="importmap"> element scoped to JS
// modules reachable from roots, optionally carrying a CSP nonce attribute.
func (m *AssetManifest) ImportMapTagWithNonce(nonce string, roots ...string) template.HTML {
	raw := m.ImportMapJSON(roots...)
	if raw == "" {
		return ""
	}
	nonceAttr := ""
	if n := strings.TrimSpace(nonce); n != "" {
		nonceAttr = ` nonce="` + template.HTMLEscapeString(n) + `"`
	}
	return template.HTML(`<script type="importmap"` + nonceAttr + `>` + raw + `</script>`)
}

// ImportMapTag returns an inline <script type="importmap">...</script> element scoped to JS
// modules reachable from roots (via static imports and dynamicImports). Returns "" when no
// import map is loaded. Returning template.HTML avoids Go html/template escaping quotes inside
// <script type="importmap">, while encoding/json escapes <, >, and & safely.
func (m *AssetManifest) ImportMapTag(roots ...string) template.HTML {
	return m.ImportMapTagWithNonce("", roots...)
}

// SetAssetManifest loads Vite's .vite/manifest.json from frontendDistDir if present.
func (r *Renderer) SetAssetManifest(frontendDistDir string) error {
	if frontendDistDir == "" {
		return nil
	}
	manifestPath := filepath.Join(frontendDistDir, ".vite", "manifest.json")
	if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
		return nil
	}
	m, err := LoadAssetManifest(manifestPath)
	if err != nil {
		return err
	}
	r.assets = m
	return nil
}

// EntryMainCSS returns the resolved Vite main stylesheet URL (or fallback).
func (r *Renderer) EntryMainCSS() string {
	return r.assets.EntryCSS("src/main.ts", "/static/assets/main.css")
}

// SetMergedMainCSSURL overrides the main stylesheet URL with a prerendered stylesheet that already
// merges light.css + @media (prefers-color-scheme: dark) dark.css into a single hashed file,
// suppressing the separate dark.css <link>.
func (r *Renderer) SetMergedMainCSSURL(u string) {
	r.mergedMainCSSURL = u
}

// SetComponentStylesDir dynamically discovers all per-component CSS files under dir
// (supporting both legacy flat dir/*.css and co-located dir/<name>/*.css).
func (r *Renderer) SetComponentStylesDir(dir string) {
	r.SetComponentStyleDirs(dir)
}

// SetComponentStyleDirs dynamically discovers per-component CSS files across one or more
// directories in priority order (later directories override earlier ones, e.g. site/components
// overrides built-in frontend/src/components). Each directory may contain flat *.css files
// and/or co-located <component>/*.css files.
func (r *Renderer) SetComponentStyleDirs(dirs ...string) {
	if r == nil {
		return
	}
	files := make(map[string]string)
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		// 1. Flat *.css (legacy styles/components/*.css)
		if flat, err := filepath.Glob(filepath.Join(dir, "*.css")); err == nil {
			for _, m := range flat {
				base := strings.TrimSuffix(filepath.Base(m), ".css")
				if base != "" {
					files[base] = m
				}
			}
		}
		// 2. Co-located */*.css (frontend/src/components/<name>/*.css and site/components/<name>/*.css)
		if nested, err := filepath.Glob(filepath.Join(dir, "*", "*.css")); err == nil {
			for _, m := range nested {
				base := strings.TrimSuffix(filepath.Base(m), ".css")
				if base != "" {
					files[base] = m
				}
			}
		}
	}
	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	sort.Strings(names)
	r.componentStyles = names
	r.componentStyleFiles = files
}

// ComponentStylePath returns the resolved local disk path for a discovered component stylesheet
// (site override taking precedence over built-in engine default), or "" if not found.
func (r *Renderer) ComponentStylePath(name string) string {
	if r == nil || r.componentStyleFiles == nil {
		return ""
	}
	return r.componentStyleFiles[name]
}

// SetComponentCSSURLs registers content-hashed Live URLs for per-component stylesheets
// (map[componentName] = "/static/assets/comp-<name>-<hash>.css").
func (r *Renderer) SetComponentCSSURLs(urls map[string]string) {
	if r == nil {
		return
	}
	r.componentCSSURLs = urls
	if len(r.componentStyles) == 0 && len(urls) > 0 {
		names := make([]string, 0, len(urls))
		for k := range urls {
			names = append(names, k)
		}
		// Keep deterministic order
		for i := 0; i < len(names); i++ {
			for j := i + 1; j < len(names); j++ {
				if names[j] < names[i] {
					names[i], names[j] = names[j], names[i]
				}
			}
		}
		r.componentStyles = names
	}
}

// SetComponentInlineCSS registers small per-component stylesheets to inline into
// <style data-scoped> during Live renders instead of emitting render-blocking <link> tags.
func (r *Renderer) SetComponentInlineCSS(inline map[string]string) {
	if r == nil {
		return
	}
	r.componentInlineCSS = inline
	if len(inline) > 0 {
		seen := make(map[string]bool, len(r.componentStyles))
		for _, s := range r.componentStyles {
			seen[s] = true
		}
		added := false
		for k := range inline {
			if !seen[k] {
				r.componentStyles = append(r.componentStyles, k)
				seen[k] = true
				added = true
			}
		}
		if added {
			sort.Strings(r.componentStyles)
		}
	}
}

func (r *Renderer) hasComponentStyle(name string) bool {
	if r == nil {
		return false
	}
	if r.componentCSSURLs != nil {
		if _, ok := r.componentCSSURLs[name]; ok {
			return true
		}
	}
	if r.componentInlineCSS != nil {
		if strings.TrimSpace(r.componentInlineCSS[name]) != "" {
			return true
		}
	}
	for _, s := range r.componentStyles {
		if s == name {
			return true
		}
	}
	return false
}

func (r *Renderer) componentCSSURL(name string) string {
	if r != nil && r.componentCSSURLs != nil {
		if u, ok := r.componentCSSURLs[name]; ok && u != "" {
			return u
		}
	}
	return "/styles/components/" + name + ".css"
}

// bodyUsesComponentStyle checks whether rendered page body HTML contains a custom element tag
// (<name ...) or CSS class token matching name (e.g. class="cms-quick-actions" or class="cms-component cms-component-file").
func bodyUsesComponentStyle(bodyHTML, name string) bool {
	if name == "" || bodyHTML == "" {
		return false
	}
	if name == "cms-pagination" && (strings.Contains(bodyHTML, "<cms-search-results") || strings.Contains(bodyHTML, "<cms-content-list")) {
		return true
	}
	if strings.Contains(bodyHTML, "<"+name) {
		return true
	}
	if strings.Contains(bodyHTML, "cms-component-"+name) {
		return true
	}
	if snake := strings.ReplaceAll(name, "-", "_"); snake != name && strings.Contains(bodyHTML, "cms-component-"+snake) {
		return true
	}
	if strings.Contains(bodyHTML, `"`+name) || strings.Contains(bodyHTML, " "+name+`"`) || strings.Contains(bodyHTML, " "+name+" ") {
		return true
	}
	return false
}
