package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
	"gopkg.in/yaml.v3"

	"buddha-cms/internal/content"
	"buddha-cms/internal/forms"
	"buddha-cms/internal/media"
	"buddha-cms/internal/rag"
	"buddha-cms/internal/renderer"
	"buddha-cms/internal/searchindex"
)

// DirtySet tracks which schema-driven routes need to be re-rendered during an incremental build.
type DirtySet struct {
	FullRebuild bool
	Index       bool
	Entities    map[string]map[string]bool // schemaName -> entityID -> true
	Overviews   map[string]bool            // schemaName -> true
}

func newDirtySet() DirtySet {
	return DirtySet{
		Entities:  make(map[string]map[string]bool),
		Overviews: make(map[string]bool),
	}
}

func (ds *DirtySet) MarkEntity(schemaName, entityID string) {
	if ds.Entities[schemaName] == nil {
		ds.Entities[schemaName] = make(map[string]bool)
	}
	ds.Entities[schemaName][entityID] = true
}

func (ds DirtySet) HasDirtyEntities(schemaName string) bool {
	return len(ds.Entities[schemaName]) > 0
}

func (ds DirtySet) AnyEntitiesDirty() bool {
	for _, m := range ds.Entities {
		if len(m) > 0 {
			return true
		}
	}
	return false
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		clean := strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(p)), "./")
		if clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

func computeDirtySet(site *content.SiteData, changed, deleted []string, outDir string) DirtySet {
	ds := newDirtySet()

	if len(changed) == 0 && len(deleted) == 0 {
		ds.FullRebuild = true
		ds.Index = true
		return ds
	}

	allPaths := append(append([]string{}, changed...), deleted...)
	for _, p := range allPaths {
		if strings.HasPrefix(p, "site/templates/") ||
			strings.HasPrefix(p, "site/schemas/") ||
			strings.HasPrefix(p, "site/styles/") ||
			strings.HasPrefix(p, "site/components/") ||
			strings.HasPrefix(p, "site/widgets/") ||
			strings.HasPrefix(p, "components/") ||
			strings.HasPrefix(p, "widgets/") ||
			strings.HasPrefix(p, "site/forms/") ||
			strings.HasPrefix(p, "forms/") ||
			strings.HasPrefix(p, "site/media_lib/") ||
			strings.HasPrefix(p, "templates/") ||
			strings.HasPrefix(p, "schemas/") ||
			strings.HasPrefix(p, "styles/") ||
			strings.HasPrefix(p, "media_lib/") ||
			((strings.HasPrefix(p, "site/static/") || strings.HasPrefix(p, "static/")) && strings.HasSuffix(p, ".css")) ||
			strings.HasPrefix(p, "frontend/") ||
			p == "site/content/settings.yaml" ||
			p == "site/content/media.yaml" ||
			p == "content/settings.yaml" ||
			p == "content/media.yaml" {
			ds.FullRebuild = true
			ds.Index = true
			return ds
		}
	}

	for _, p := range changed {
		if !strings.HasSuffix(p, ".md") {
			continue
		}
		sc, ok := site.SchemasByFolder[path.Dir(p)]
		if !ok || sc == nil {
			continue
		}
		slug := strings.TrimSuffix(path.Base(p), ".md")
		ds.MarkEntity(sc.Name, slug)
		ds.Index = true
		if sc.Overview.Enabled {
			ds.Overviews[sc.Name] = true
		}
		markSchemaComponentEmbeddersDirty(site, &ds, sc)
		if entity, exists := site.Entities[sc.Name][slug]; exists {
			for _, linked := range entity.LinkedEntities() {
				ds.MarkEntity(linked.Type, linked.ID)
				if linkedSchema := site.SchemasByName[linked.Type]; linkedSchema != nil {
					if linkedSchema.Overview.Enabled {
						ds.Overviews[linked.Type] = true
					}
					markSchemaComponentEmbeddersDirty(site, &ds, linkedSchema)
				}
			}
		}
	}

	for _, p := range deleted {
		if !strings.HasSuffix(p, ".md") {
			continue
		}
		sc, ok := site.SchemasByFolder[path.Dir(p)]
		if !ok || sc == nil {
			continue
		}
		ds.Index = true
		if sc.Overview.Enabled {
			ds.Overviews[sc.Name] = true
		}
		markSchemaComponentEmbeddersDirty(site, &ds, sc)
		// Mark any schema whose entities can reference or be referenced by the deleted schema dirty
		for _, other := range site.Schemas {
			if other == nil || other.IsSingleton() || other.Name == sc.Name {
				continue
			}
			related := false
			for _, f := range other.Fields {
				if f.Relation != "" && content.FindSchema(site.Schemas, f.Relation) == sc {
					related = true
					break
				}
			}
			if !related {
				for _, f := range sc.Fields {
					if f.Relation != "" && content.FindSchema(site.Schemas, f.Relation) == other {
						related = true
						break
					}
				}
			}
			if related {
				for _, e := range site.EntityLists[other.Name] {
					ds.MarkEntity(other.Name, e.ID)
				}
			}
		}
	}

	// Ensure missing output files on disk (e.g., cold CI cache) are always rendered.
	if _, err := os.Stat(filepath.Join(outDir, "index.html")); os.IsNotExist(err) {
		ds.Index = true
	}
	for _, sc := range site.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if sc.Overview.Enabled {
			for _, lang := range site.Settings.Languages {
				target := filepath.Join(outDir, filepath.FromSlash(strings.Trim(sc.OverviewRoute(lang), "/")), "index.html")
				if _, err := os.Stat(target); os.IsNotExist(err) {
					ds.Overviews[sc.Name] = true
				}
			}
		}
		for _, e := range site.EntityLists[sc.Name] {
			target := filepath.Join(outDir, filepath.FromSlash(strings.Trim(e.Route, "/")), "index.html")
			if _, err := os.Stat(target); os.IsNotExist(err) {
				ds.MarkEntity(sc.Name, e.ID)
			}
		}
	}

	return ds
}

var (
	schemaComponentBlockRegex = regexp.MustCompile(`(?m):::component:([a-zA-Z0-9_-]+)(?:[ \t]+([^\r\n]*?):::|\r?\n([\s\S]*?)\r?\n[ \t]*:::[ \t]*$)`)
	schemaComponentAttrRegex  = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)
)

func entityEmbedsSchemaComponent(site *content.SiteData, markdown string, target *content.Schema) bool {
	if site == nil || target == nil || !strings.Contains(markdown, ":::component:") {
		return false
	}
	for _, sub := range schemaComponentBlockRegex.FindAllStringSubmatch(markdown, -1) {
		if len(sub) < 4 {
			continue
		}
		compName := strings.TrimSpace(sub[1])
		raw := strings.TrimSpace(sub[2])
		if raw == "" {
			raw = strings.TrimSpace(sub[3])
		}
		var schemaRef string
		if raw != "" {
			var props map[string]any
			if err := yaml.Unmarshal([]byte(raw), &props); err == nil {
				if s, ok := props["schema"].(string); ok {
					schemaRef = strings.TrimSpace(s)
				}
			}
			if schemaRef == "" {
				for _, am := range schemaComponentAttrRegex.FindAllStringSubmatch(raw, -1) {
					if len(am) == 3 && am[1] == "schema" {
						schemaRef = strings.TrimSpace(am[2])
						break
					}
				}
			}
		}
		if schemaRef == "" {
			normComp := strings.ReplaceAll(strings.ToLower(compName), "-", "_")
			if strings.HasSuffix(normComp, "_list") {
				schemaRef = strings.TrimSuffix(normComp, "_list")
			} else if strings.HasPrefix(normComp, "latest_") {
				schemaRef = strings.TrimPrefix(normComp, "latest_")
			}
		}
		if schemaRef != "" && content.FindSchema(site.Schemas, schemaRef) == target {
			return true
		}
	}
	return false
}

func markSchemaComponentEmbeddersDirty(site *content.SiteData, ds *DirtySet, target *content.Schema) {
	if site == nil || ds == nil || target == nil {
		return
	}
	for _, list := range site.EntityLists {
		for _, e := range list {
			if e != nil && entityEmbedsSchemaComponent(site, e.Markdown, target) {
				ds.MarkEntity(e.Type, e.ID)
			}
		}
	}
}

func removeDeletedRoutes(outDir string, schemas []*content.Schema, deleted []string) error {
	byFolder := make(map[string]*content.Schema, len(schemas))
	for _, sc := range schemas {
		if sc != nil && !sc.IsSingleton() {
			byFolder[sc.CleanFolder()] = sc
		}
	}
	for _, p := range deleted {
		if rel, ok := trimMediaLibPrefix(p); ok {
			target := filepath.Join(outDir, "static", "media_lib", filepath.FromSlash(rel))
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove deleted media file %s: %w", target, err)
			}
			continue
		}
		if strings.HasPrefix(p, "site/static/") || strings.HasPrefix(p, "static/") {
			rel := strings.TrimPrefix(strings.TrimPrefix(p, "site/static/"), "static/")
			target := filepath.Join(outDir, "static", filepath.FromSlash(rel))
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove deleted static file %s: %w", target, err)
			}
			continue
		}
		if !strings.HasSuffix(p, ".md") {
			continue
		}
		if sc, ok := byFolder[path.Dir(p)]; ok && sc != nil {
			slug := strings.TrimSuffix(path.Base(p), ".md")
			dir := filepath.Join(outDir, sc.FolderBase(), slug)
			if err := os.RemoveAll(dir); err != nil {
				return fmt.Errorf("remove deleted %s route %s: %w", sc.Name, dir, err)
			}
		}
	}
	return nil
}

var (
	htmlPreservedTagRegex = regexp.MustCompile(`(?is)<(pre|code|textarea|script|style)\b[^>]*>.*?</(?:pre|code|textarea|script|style)>`)
	htmlCommentRegex      = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlInterTagNLRegex   = regexp.MustCompile(`>[ \t]*[\r\n]+\s*<`)
	htmlMultiSpaceRegex   = regexp.MustCompile(`[ \t\r\n]+`)
)

// minifyHTML strips HTML comments and redundant inter-tag/layout whitespace
// while preserving inline spaces and raw contents of pre/code/textarea/script/style.
func minifyHTML(src []byte) []byte {
	var preserved []string
	masked := htmlPreservedTagRegex.ReplaceAllStringFunc(string(src), func(m string) string {
		token := fmt.Sprintf("\x00PRESERVED_%d\x00", len(preserved))
		preserved = append(preserved, m)
		return token
	})
	masked = htmlCommentRegex.ReplaceAllString(masked, "")
	masked = htmlInterTagNLRegex.ReplaceAllString(masked, "><")
	masked = htmlMultiSpaceRegex.ReplaceAllString(masked, " ")
	for i, orig := range preserved {
		token := fmt.Sprintf("\x00PRESERVED_%d\x00", i)
		masked = strings.Replace(masked, token, orig, 1)
	}
	return []byte(strings.TrimSpace(masked))
}

func compressGzip(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(data); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func compressBrotli(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	bw := brotli.NewWriterLevel(&buf, brotli.BestCompression)
	if _, err := bw.Write(data); err != nil {
		_ = bw.Close()
		return nil, err
	}
	if err := bw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeFileIfChanged writes data to dest only if dest does not exist or its
// bytes differ, preserving mtime on unchanged files so incremental SFTP/S3 syncs
// skip them.
func writeFileIfChanged(dest string, data []byte) (bool, error) {
	if existing, err := os.ReadFile(dest); err == nil && bytes.Equal(existing, data) {
		return false, nil
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// writeRouteHTML minifies html and writes index.html along with precompressed
// index.html.gz and index.html.br for that route only when the HTML changed
// (or a precompressed sibling is missing), preserving mtimes on unchanged pages.
func writeRouteHTML(outDir, route string, html []byte) error {
	rel := strings.Trim(route, "/")
	targetDir := outDir
	if rel != "" {
		targetDir = filepath.Join(outDir, filepath.FromSlash(rel))
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	minified := minifyHTML(html)
	indexPath := filepath.Join(targetDir, "index.html")
	changed, err := writeFileIfChanged(indexPath, minified)
	if err != nil {
		return err
	}
	_, gzErr := os.Stat(indexPath + ".gz")
	_, brErr := os.Stat(indexPath + ".br")
	if !changed && gzErr == nil && brErr == nil {
		return nil
	}
	gz, err := compressGzip(minified)
	if err != nil {
		return fmt.Errorf("gzip %s: %w", indexPath, err)
	}
	if err := os.WriteFile(indexPath+".gz", gz, 0o644); err != nil {
		return err
	}
	br, err := compressBrotli(minified)
	if err != nil {
		return fmt.Errorf("brotli %s: %w", indexPath, err)
	}
	return os.WriteFile(indexPath+".br", br, 0o644)
}

type routeWriteJob struct {
	route string
	html  []byte
}

type parallelRouteWriter struct {
	outDir string
	jobs   chan routeWriteJob
	wg     sync.WaitGroup
	errMu  sync.Mutex
	err    error
}

func newParallelRouteWriter(outDir string, workers int) *parallelRouteWriter {
	if workers < 1 {
		workers = 1
	}
	pw := &parallelRouteWriter{
		outDir: outDir,
		jobs:   make(chan routeWriteJob, workers*2),
	}
	for i := 0; i < workers; i++ {
		pw.wg.Add(1)
		go func() {
			defer pw.wg.Done()
			for job := range pw.jobs {
				if err := writeRouteHTML(pw.outDir, job.route, job.html); err != nil {
					pw.errMu.Lock()
					if pw.err == nil {
						pw.err = err
					}
					pw.errMu.Unlock()
				}
			}
		}()
	}
	return pw
}

func (pw *parallelRouteWriter) Submit(route string, html []byte) {
	pw.jobs <- routeWriteJob{route: route, html: html}
}

func (pw *parallelRouteWriter) CloseAndWait() error {
	close(pw.jobs)
	pw.wg.Wait()
	return pw.err
}

func copyDirIfExists(srcDir, dstDir string) error {
	return searchindex.CopyDirIfExists(srcDir, dstDir)
}

// SearchScope is an alias for searchindex.Scope.
type SearchScope = searchindex.Scope

func computeDirtySearchScopes(schemas []*content.Schema, site *content.SiteData, ds DirtySet, outDir string) []SearchScope {
	var scopes []SearchScope
	globalDirty := ds.FullRebuild || ds.Index || ds.AnyEntitiesDirty()

	languages := site.Settings.Languages
	if len(languages) == 0 {
		languages = []string{site.Settings.DefaultLanguage}
	}

	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() || !sc.Search.ScopedIndex {
			continue
		}
		isDirty := ds.FullRebuild || ds.HasDirtyEntities(sc.Name) || ds.Overviews[sc.Name]

		for _, lang := range languages {
			scopeName := fmt.Sprintf("%s-%s", sc.Name, lang)
			scopeOut, ok := searchindex.SafeScopeOutput(outDir, scopeName)
			if !ok {
				continue
			}
			indexJS := filepath.Join(scopeOut, "pagefind.js")
			scopeDirty := isDirty
			if !scopeDirty {
				if _, err := os.Stat(indexJS); os.IsNotExist(err) {
					scopeDirty = true
				}
			}
			if scopeDirty {
				scopes = append(scopes, SearchScope{
					Name:   scopeName,
					Type:   sc.Name,
					Lang:   lang,
					Output: scopeOut,
				})
			}
		}
	}

	for _, lang := range languages {
		scopeName := fmt.Sprintf("global-%s", lang)
		scopeOut, ok := searchindex.SafeScopeOutput(outDir, scopeName)
		if !ok {
			continue
		}
		indexJS := filepath.Join(scopeOut, "pagefind.js")
		scopeDirty := globalDirty
		if !scopeDirty {
			if _, err := os.Stat(indexJS); os.IsNotExist(err) {
				scopeDirty = true
			}
		}
		if scopeDirty {
			scopes = append(scopes, SearchScope{
				Name:   scopeName,
				Type:   "global",
				Lang:   lang,
				Output: scopeOut,
			})
		}
	}

	// Media Library dedicated search scope
	mediaIndexJS := filepath.Join(outDir, "pagefind", "media", "pagefind.js")
	mediaDirty := globalDirty
	if !mediaDirty {
		if _, err := os.Stat(mediaIndexJS); os.IsNotExist(err) {
			mediaDirty = true
		}
	}
	if mediaDirty {
		scopes = append(scopes, SearchScope{
			Name:   "media",
			Type:   "media",
			Lang:   site.Settings.DefaultLanguage,
			Output: filepath.Join(outDir, "pagefind", "media"),
		})
	}

	return scopes
}

func buildPagefindManifest(scopes []SearchScope, site *content.SiteData, searchBySchema map[string]content.SchemaSearchConfig, rend *renderer.Renderer) (searchindex.Manifest, error) {
	return searchindex.BuildManifest(scopes, site, nil, searchBySchema, rend)
}

func runPagefindScopes(scopes []SearchScope, site *content.SiteData, mediaItems []media.MediaItem, searchBySchema map[string]content.SchemaSearchConfig, rend *renderer.Renderer, outDir, mediaDir string) error {
	return searchindex.RunPagefindWithMediaDir(scopes, site, mediaItems, searchBySchema, rend, outDir, mediaDir)
}

// writeMergedThemeCSS reads styles/themes/<theme>.css (falling back to styles/themes/light.css),
// appends styles/custom.css if present and non-empty, hashes the merged CSS, and writes
// dist/static/assets/theme-<theme>-<sha256_8>.css along with .gz and .br precompressed variants.
func writeMergedThemeCSS(stylesDir, theme, staticOut string) (string, error) {
	if strings.TrimSpace(theme) == "" {
		theme = "light"
	}
	themePath := filepath.Join(stylesDir, "themes", theme+".css")
	themeBytes, err := os.ReadFile(themePath)
	if os.IsNotExist(err) && theme != "light" {
		theme = "light"
		themePath = filepath.Join(stylesDir, "themes", "light.css")
		themeBytes, err = os.ReadFile(themePath)
	}
	if err != nil {
		return "", fmt.Errorf("read theme css %s: %w", themePath, err)
	}

	var merged bytes.Buffer
	// Inline `@import "./light.css";` so non-light themes share base rules without an extra RTT in Live.
	if bytes.Contains(themeBytes, []byte(`@import "./light.css";`)) {
		if baseBytes, baseErr := os.ReadFile(filepath.Join(stylesDir, "themes", "light.css")); baseErr == nil {
			merged.Write(baseBytes)
			if !bytes.HasSuffix(baseBytes, []byte("\n")) {
				merged.WriteByte('\n')
			}
			themeBytes = bytes.ReplaceAll(themeBytes, []byte(`@import "./light.css";`), nil)
		}
	}
	merged.Write(themeBytes)

	customPath := filepath.Join(stylesDir, "custom.css")
	if customBytes, readErr := os.ReadFile(customPath); readErr == nil && len(bytes.TrimSpace(customBytes)) > 0 {
		if !bytes.HasSuffix(themeBytes, []byte("\n")) {
			merged.WriteByte('\n')
		}
		merged.WriteString("/* custom.css overrides */\n")
		merged.Write(customBytes)
	}

	mergedBytes := merged.Bytes()
	assetsOut := filepath.Join(staticOut, "assets")
	if err := os.MkdirAll(assetsOut, 0o755); err != nil {
		return "", err
	}

	sum := sha256.Sum256(mergedBytes)
	hash8 := hex.EncodeToString(sum[:])[:8]
	filename := fmt.Sprintf("theme-%s-%s.css", theme, hash8)
	outPath := filepath.Join(assetsOut, filename)

	if err := os.WriteFile(outPath, mergedBytes, 0o644); err != nil {
		return "", err
	}
	if gz, err := compressGzip(mergedBytes); err == nil {
		_ = os.WriteFile(outPath+".gz", gz, 0o644)
	}
	if br, err := compressBrotli(mergedBytes); err == nil {
		_ = os.WriteFile(outPath+".br", br, 0o644)
	}
	return "/static/assets/" + filename, nil
}

// inlineComponentCSSMaxBytes is the maximum raw size of a per-component stylesheet
// that gets inlined into <style data-scoped> during Live prerender (click-lazy styles
// such as site-chatbot and cms-lightbox always remain external hashed files).
const inlineComponentCSSMaxBytes = 4096

// writeComponentCSS discovers component stylesheets in priority order (built-in engine defaults
// in extraDirs < legacy styles/components/*.css < site/components/*/*.css), content-hashes each,
// and writes dist/static/assets/comp-<name>-<sha256_8>.css (+ .gz and .br).
func writeComponentCSS(stylesDir, staticOut string, extraDirs ...string) (map[string]string, error) {
	urls, _, err := writeComponentCSSWithInline(stylesDir, staticOut, 0, extraDirs...)
	return urls, err
}

func writeComponentCSSWithInline(stylesDir, staticOut string, inlineMaxBytes int, extraDirs ...string) (map[string]string, map[string]string, error) {
	scanDirs := make([]string, 0, len(extraDirs)+2)
	scanDirs = append(scanDirs, extraDirs...)
	if strings.TrimSpace(stylesDir) != "" {
		scanDirs = append(scanDirs,
			filepath.Join(stylesDir, "components"),
			filepath.Join(filepath.Dir(stylesDir), "components"),
			filepath.Join(filepath.Dir(stylesDir), "widgets"),
		)
	}
	byName := make(map[string]string)
	for _, dir := range scanDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		if flat, err := filepath.Glob(filepath.Join(dir, "*.css")); err == nil {
			for _, p := range flat {
				name := strings.TrimSuffix(filepath.Base(p), ".css")
				if name != "" {
					byName[name] = p
				}
			}
		}
		if nested, err := filepath.Glob(filepath.Join(dir, "*", "*.css")); err == nil {
			for _, p := range nested {
				name := strings.TrimSuffix(filepath.Base(p), ".css")
				if name != "" {
					byName[name] = p
				}
			}
		}
	}
	if len(byName) == 0 {
		return nil, nil, nil
	}
	assetsOut := filepath.Join(staticOut, "assets")
	if err := os.MkdirAll(assetsOut, 0o755); err != nil {
		return nil, nil, err
	}
	urls := make(map[string]string, len(byName))
	inline := make(map[string]string)
	for name, p := range byName {
		data, readErr := os.ReadFile(p)
		if readErr != nil || len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		keepExternal := name == "site-chatbot" || name == "cms-lightbox"
		if inlineMaxBytes > 0 && !keepExternal && len(data) <= inlineMaxBytes {
			inline[name] = string(bytes.TrimSpace(data))
			continue
		}
		sum := sha256.Sum256(data)
		hash8 := hex.EncodeToString(sum[:])[:8]
		filename := fmt.Sprintf("comp-%s-%s.css", name, hash8)
		outPath := filepath.Join(assetsOut, filename)
		if err := os.WriteFile(outPath, data, 0o644); err != nil {
			return nil, nil, err
		}
		if gz, err := compressGzip(data); err == nil {
			_ = os.WriteFile(outPath+".gz", gz, 0o644)
		}
		if br, err := compressBrotli(data); err == nil {
			_ = os.WriteFile(outPath+".br", br, 0o644)
		}
		urls[name] = "/static/assets/" + filename
	}
	return urls, inline, nil
}

type manifestFileEntry struct {
	File   string   `json:"file"`
	CSS    []string `json:"css"`
	Assets []string `json:"assets"`
}

// collectActiveAssetNames reads frontend/dist/.vite/manifest.json and returns a set of
// currently live filenames under assets/ (including .gz and .br variants).
func collectActiveAssetNames(frontendDir string) (map[string]bool, error) {
	manifestPath := filepath.Join(frontendDir, ".vite", "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	var raw map[string]manifestFileEntry
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	active := make(map[string]bool)
	add := func(rel string) {
		base := path.Base(strings.TrimSpace(rel))
		if base == "" || base == "." || base == "/" {
			return
		}
		active[base] = true
		active[base+".gz"] = true
		active[base+".br"] = true
	}
	for _, e := range raw {
		if e.File != "" {
			add(e.File)
		}
		for _, c := range e.CSS {
			add(c)
		}
		for _, a := range e.Assets {
			add(a)
		}
	}
	return active, nil
}

// pruneStaleHashedAssets removes unreferenced hashed files in staticOut/assets/ and stale
// custom-*.css* files in staticOut/ whose modification time is older than maxAge.
// Currently active manifest files are NEVER deleted regardless of age.
func pruneStaleHashedAssets(frontendDir, staticOut, activeCustomCSSURL string, maxAge time.Duration, now time.Time, extraActiveURLs ...string) (int, error) {
	activeAssets, err := collectActiveAssetNames(frontendDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read vite manifest for pruning: %w", err)
	}

	activeMergedBase := ""
	if activeCustomCSSURL != "" {
		activeMergedBase = path.Base(activeCustomCSSURL)
		activeAssets[activeMergedBase] = true
		activeAssets[activeMergedBase+".gz"] = true
		activeAssets[activeMergedBase+".br"] = true
	}
	for _, u := range extraActiveURLs {
		if u == "" {
			continue
		}
		b := path.Base(u)
		activeAssets[b] = true
		activeAssets[b+".gz"] = true
		activeAssets[b+".br"] = true
	}

	activeAssets["deltas.json"] = true

	cutoff := now.Add(-maxAge)
	removed := 0

	assetsDir := filepath.Join(staticOut, "assets")
	if entries, err := os.ReadDir(assetsDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if activeAssets[name] || dczSidecarRe.MatchString(name) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			if maxAge > 0 && !info.ModTime().Before(cutoff) {
				continue
			}
			if err := os.Remove(filepath.Join(assetsDir, name)); err == nil {
				removed++
			}
		}

		// Pass 2: prune .dcz.<dictHash8> deltas whose source dictionary was pruned/deleted
		// or whose target asset is inactive and expired/removed.
		if entries2, err := os.ReadDir(assetsDir); err == nil {
			for _, entry := range entries2 {
				if entry.IsDir() {
					continue
				}
				name := entry.Name()
				m := dczSidecarRe.FindStringSubmatch(name)
				if len(m) != 5 {
					continue
				}
				targetBase := m[1] + "-" + m[2] + "." + m[3]
				dictBase := m[1] + "-" + m[4] + "." + m[3]
				_, dictErr := os.Stat(filepath.Join(assetsDir, dictBase))
				dictMissing := os.IsNotExist(dictErr)
				_, targetErr := os.Stat(filepath.Join(assetsDir, targetBase))
				targetMissing := os.IsNotExist(targetErr)

				expired := maxAge <= 0
				if !expired {
					if info, infoErr := entry.Info(); infoErr == nil && info.ModTime().Before(cutoff) {
						expired = true
					}
				}
				if dictMissing || (!activeAssets[targetBase] && (targetMissing || expired)) {
					if err := os.Remove(filepath.Join(assetsDir, name)); err == nil {
						removed++
					}
				}
			}
		}
	}

	// Prune legacy custom-<hash>.css* files in staticOut (never removing the active one)
	if matches, err := filepath.Glob(filepath.Join(staticOut, "custom-*.css*")); err == nil {
		for _, full := range matches {
			name := filepath.Base(full)
			if activeMergedBase != "" && (name == activeMergedBase || name == activeMergedBase+".gz" || name == activeMergedBase+".br") {
				continue
			}
			info, err := os.Stat(full)
			if err != nil {
				continue
			}
			if maxAge > 0 && !info.ModTime().Before(cutoff) {
				continue
			}
			if err := os.Remove(full); err == nil {
				removed++
			}
		}
	}

	return removed, nil
}

func runTask(task, contentDir, schemasDir, templatesDir, stylesDir, mediaDir, staticDir, frontendDir, outDir, baseURL string, changed, deleted []string, buildPagefind, buildRAG bool, pruneAssetsDays int, uploadCfg ...MediaUploadConfig) error {
	task = strings.ToLower(strings.TrimSpace(task))
	if task == "" {
		task = "all"
	}
	switch task {
	case "all", "html", "pagefind", "rag":
	default:
		return fmt.Errorf("invalid -task %q (expected all, html, pagefind, or rag)", task)
	}

	schemas, err := content.LoadSchemas(schemasDir)
	if err != nil {
		return fmt.Errorf("load schemas: %w", err)
	}
	searchBySchema := make(map[string]content.SchemaSearchConfig, len(schemas))
	for _, sc := range schemas {
		searchBySchema[sc.Name] = sc.Search
	}

	site, err := content.LoadAllWithSchemas(contentDir, schemas)
	if err != nil {
		return fmt.Errorf("load content: %w", err)
	}
	if trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmedBase != "" {
		site.Settings.SiteURL = trimmedBase
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	// Fast standalone RAG index build (-task=rag)
	if task == "rag" {
		return buildAndSaveRAGIndex(site, contentDir, mediaDir, outDir)
	}

	rend, err := renderer.New(templatesDir)
	if err != nil {
		return fmt.Errorf("init renderer: %w", err)
	}
	rend.SetAIBotEnabled(!strings.EqualFold(strings.TrimSpace(os.Getenv("AI_BOT_ENABLED")), "false"))
	rend.SetClientRouterEnabled(strings.EqualFold(strings.TrimSpace(os.Getenv("CLIENT_ROUTER_ENABLED")), "true"))
	rend.SetSchemas(schemas)
	if err := rend.SetAssetManifest(frontendDir); err != nil {
		return fmt.Errorf("load asset manifest: %w", err)
	}

	// Standalone Pagefind index build (-task=pagefind)
	if task == "pagefind" {
		ds := computeDirtySet(site, changed, deleted, outDir)
		scopes := computeDirtySearchScopes(schemas, site, ds, outDir)
		mediaItems, _ := media.LoadOrScanMedia(mediaDir, contentDir)
		if err := runPagefindScopes(scopes, site, mediaItems, searchBySchema, rend, outDir, mediaDir); err != nil {
			return err
		}
		log.Printf("pagefind task complete: scopes=%d out=%s", len(scopes), filepath.Join(outDir, "pagefind"))
		return nil
	}

	// HTML + Assets task (-task=html or -task=all)
	if task == "html" {
		buildPagefind = false
		buildRAG = false
	}

	staticOut := filepath.Join(outDir, "static")
	mergedCSSURL, err := writeMergedThemeCSS(stylesDir, site.Settings.Theme, staticOut)
	if err != nil {
		return fmt.Errorf("merge theme + custom.css: %w", err)
	}
	rend.SetMergedMainCSSURL(mergedCSSURL)

	builtinCompDir := ""
	if strings.TrimSpace(frontendDir) != "" {
		cand := filepath.Join(filepath.Dir(filepath.Clean(frontendDir)), "src", "components")
		if _, err := os.Stat(cand); err == nil {
			builtinCompDir = cand
		}
	}
	if builtinCompDir == "" {
		for _, fallback := range []string{
			filepath.Join("frontend", "src", "components"),
			"/app/frontend/src/components",
		} {
			if _, err := os.Stat(fallback); err == nil {
				builtinCompDir = fallback
				break
			}
		}
	}
	compCSSURLs, inlineCompCSS, err := writeComponentCSSWithInline(stylesDir, staticOut, inlineComponentCSSMaxBytes, builtinCompDir)
	if err != nil {
		return fmt.Errorf("write component css: %w", err)
	}
	rend.SetComponentStyleDirs(
		builtinCompDir,
		filepath.Join(stylesDir, "components"),
		filepath.Join(filepath.Dir(stylesDir), "components"),
		filepath.Join(filepath.Dir(stylesDir), "widgets"),
	)
	if len(compCSSURLs) > 0 {
		rend.SetComponentCSSURLs(compCSSURLs)
	}
	if len(inlineCompCSS) > 0 {
		rend.SetComponentInlineCSS(inlineCompCSS)
	}

	if err := removeDeletedRoutes(outDir, schemas, deleted); err != nil {
		return err
	}

	ds := computeDirtySet(site, changed, deleted, outDir)
	pw := newParallelRouteWriter(outDir, runtime.NumCPU())
	pagesWritten := 0
	submittedRoutes := make(map[string]bool)

	if ds.FullRebuild || ds.Index {
		html, err := rend.RenderIndex(site, false)
		if err != nil {
			_ = pw.CloseAndWait()
			return err
		}
		pw.Submit("/", html)
		submittedRoutes["/"] = true
		pagesWritten++
		for _, lang := range site.Settings.Languages {
			langRoute := "/" + lang + "/"
			langHTML, err := rend.RenderIndexForLang(site, lang, false)
			if err != nil {
				_ = pw.CloseAndWait()
				return err
			}
			pw.Submit(langRoute, langHTML)
			submittedRoutes[content.NormalizeRoute(langRoute)] = true
			pagesWritten++
		}
	}

	// Render schema-driven localized overview pages when dirty
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() || !sc.Overview.Enabled {
			continue
		}
		if ds.FullRebuild || ds.Index || ds.Overviews[sc.Name] {
			for _, lang := range site.Settings.Languages {
				overviewHTML, err := rend.RenderOverview(site, sc, lang, false)
				if err != nil {
					_ = pw.CloseAndWait()
					return err
				}
				pw.Submit(sc.OverviewRoute(lang), overviewHTML)
				pagesWritten++
			}
		}
	}

	// Render all dirty schema-driven entity pages dynamically
	renderedCount := 0
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		dirtyMap := ds.Entities[sc.Name]
		for _, entity := range site.EntityLists[sc.Name] {
			normRoute := content.NormalizeRoute(entity.Route)
			if submittedRoutes[normRoute] {
				continue
			}
			if ds.FullRebuild || dirtyMap[entity.ID] {
				html, err := rend.RenderEntity(site, entity, sc, false)
				if err != nil {
					_ = pw.CloseAndWait()
					return err
				}
				pw.Submit(entity.Route, html)
				submittedRoutes[normRoute] = true
				renderedCount++
				pagesWritten++
			}
		}
	}

	if err := pw.CloseAndWait(); err != nil {
		return err
	}

	if err := copyDirIfExists(staticDir, staticOut); err != nil {
		return fmt.Errorf("copy static: %w", err)
	}
	formsSrcDir := filepath.Join(filepath.Dir(filepath.Clean(templatesDir)), "forms")
	formsOutDir := filepath.Join(outDir, "forms")
	if _, err := forms.ExportDirToJSON(formsSrcDir, formsOutDir); err != nil {
		return fmt.Errorf("export forms: %w", err)
	}
	copiedMedia, deletedMedia, err := syncMediaToOutDir(mediaDir, staticOut, changed, deleted)
	if err != nil {
		return fmt.Errorf("sync media_lib: %w", err)
	}
	if len(uploadCfg) > 0 && uploadCfg[0].Enabled() {
		uploader, err := uploadCfg[0].BuildStorage()
		if err != nil {
			return fmt.Errorf("init media uploader: %w", err)
		}
		upCount, delCount, err := uploadChangedMedia(context.Background(), uploader, mediaDir, copiedMedia, deletedMedia)
		if err != nil {
			return fmt.Errorf("upload changed media: %w", err)
		}
		if upCount > 0 || delCount > 0 {
			log.Printf("media upload (%s): uploaded=%d deleted=%d", uploader.Mode(), upCount, delCount)
		}
	}
	if favBytes, err := os.ReadFile(filepath.Join(staticDir, "favicon.ico")); err == nil {
		_, _ = writeFileIfChanged(filepath.Join(outDir, "favicon.ico"), favBytes)
	}
	if err := copyDirIfExists(frontendDir, staticOut); err != nil {
		return fmt.Errorf("copy frontend dist: %w", err)
	}

	extraActive := make([]string, 0, len(compCSSURLs))
	for _, u := range compCSSURLs {
		extraActive = append(extraActive, u)
	}
	if pruneAssetsDays >= 0 {
		pruned, err := pruneStaleHashedAssets(frontendDir, staticOut, mergedCSSURL, time.Duration(pruneAssetsDays)*24*time.Hour, time.Now(), extraActive...)
		if err != nil {
			return err
		}
		if pruned > 0 {
			log.Printf("pruned %d stale unreferenced hashed asset file(s) older than %d day(s)", pruned, pruneAssetsDays)
		}
	}

	deltaManifest, deltasGenerated, err := generateAssetDeltas(frontendDir, staticOut, mergedCSSURL, extraActive...)
	if err != nil {
		return fmt.Errorf("generate asset deltas: %w", err)
	}
	if deltasGenerated > 0 || len(deltaManifest.Deltas) > 0 {
		log.Printf("rfc9842 dcz deltas: generated=%d active=%d", deltasGenerated, len(deltaManifest.Deltas))
	}

	if buildPagefind {
		scopes := computeDirtySearchScopes(schemas, site, ds, outDir)
		mediaItems, _ := media.LoadOrScanMedia(mediaDir, contentDir)
		if err := runPagefindScopes(scopes, site, mediaItems, searchBySchema, rend, outDir, mediaDir); err != nil {
			return err
		}
	}

	robotsUpdated, sitemapUpdated, err := writeRobotsAndSitemap(outDir, site, schemas, ds, deleted, baseURL, time.Now().UTC())
	if err != nil {
		return err
	}
	manifestBytes := renderer.BuildWebManifest(site.Settings)
	if _, err := writeFileIfChanged(filepath.Join(outDir, "manifest.webmanifest"), manifestBytes); err != nil {
		return fmt.Errorf("write manifest.webmanifest: %w", err)
	}

	if buildRAG {
		if err := buildAndSaveRAGIndex(site, contentDir, mediaDir, outDir); err != nil {
			return err
		}
	}

	log.Printf("prerender complete: task=%s full=%v pages_written_and_compressed=%d entities_rendered=%d robots_updated=%v sitemap_updated=%v out=%s", task, ds.FullRebuild, pagesWritten, renderedCount, robotsUpdated, sitemapUpdated, outDir)
	return nil
}

func buildAndSaveRAGIndex(site *content.SiteData, contentDir, mediaDir, outDir string) error {
	ragCfg, err := rag.LoadConfig(filepath.Join(contentDir, "rag.yaml"))
	if err != nil {
		return fmt.Errorf("load rag config: %w", err)
	}
	idx := rag.BuildIndexWithMedia(site, ragCfg, mediaDir)

	if embedURL := strings.TrimSpace(os.Getenv("RAG_EMBED_API_URL")); embedURL != "" {
		embedModel := envOrDefault("RAG_EMBED_MODEL", "bge-m3")
		embedAPIKey := strings.TrimSpace(os.Getenv("RAG_EMBED_API_KEY"))
		if embedAPIKey == "" {
			embedAPIKey = strings.TrimSpace(os.Getenv("LLM_API_KEY"))
		}
		timeoutSec := 60
		if rawTimeout := strings.TrimSpace(os.Getenv("RAG_EMBED_TIMEOUT_SEC")); rawTimeout != "" {
			if n, err := strconv.Atoi(rawTimeout); err == nil && n > 0 {
				timeoutSec = n
			}
		}
		cachePath := envOrDefault("RAG_EMBED_CACHE_PATH", filepath.Join(outDir, "rag", "embed-cache.json"))
		client := &rag.EmbedClient{
			APIURL:     embedURL,
			Model:      embedModel,
			APIKey:     embedAPIKey,
			KeepAlive:  strings.TrimSpace(os.Getenv("LLM_KEEP_ALIVE")),
			HTTPClient: &http.Client{Timeout: time.Duration(timeoutSec) * time.Second},
		}
		stats, err := rag.PopulateEmbeddings(context.Background(), idx, client, cachePath)
		if err != nil {
			log.Printf("warning: rag embeddings failed (%v); falling back to BM25-only index", err)
		} else {
			log.Printf("rag embeddings ready: model=%s dims=%d total=%d cached=%d computed=%d", stats.Model, stats.Dims, stats.Total, stats.Cached, stats.Computed)
		}
	}

	ragOut := filepath.Join(outDir, "rag", "index.json")
	if err := rag.SaveIndex(ragOut, idx); err != nil {
		return fmt.Errorf("save rag index: %w", err)
	}
	log.Printf("rag index complete: chunks=%d hybrid=%v embed_model=%s out=%s", idx.TotalDocs, idx.HasEmbeddings(), idx.EmbedModel, ragOut)
	return nil
}

// run preserves the existing signature for unit tests and runs the default "all" task.
func run(contentDir, schemasDir, templatesDir, stylesDir, mediaDir, staticDir, frontendDir, outDir, baseURL string, changed, deleted []string, buildPagefind bool, pruneAssetsDays int, uploadCfg ...MediaUploadConfig) error {
	return runTask("all", contentDir, schemasDir, templatesDir, stylesDir, mediaDir, staticDir, frontendDir, outDir, baseURL, changed, deleted, buildPagefind, false, pruneAssetsDays, uploadCfg...)
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func main() {
	siteDir := flag.String("site", envOrDefault("SITE_DIR", "./site"), "Path to site directory (contains content/, schemas/, templates/, styles/, media_lib/, components/)")
	contentDir := flag.String("content", "", "Path to content directory (defaults to <site>/content)")
	schemasDir := flag.String("schemas", "", "Path to schemas directory (defaults to <site>/schemas)")
	templatesDir := flag.String("templates", "", "Path to templates directory (defaults to <site>/templates)")
	stylesDir := flag.String("styles", "", "Path to styles directory (defaults to <site>/styles)")
	mediaDir := flag.String("media", "", "Path to media library directory (defaults to <site>/media_lib)")
	staticDir := flag.String("static", "", "Path to static assets directory (defaults to <site>/static)")
	frontendDir := flag.String("frontend", "./frontend/dist", "Path to built frontend assets directory")
	outDir := flag.String("out", "./dist", "Output directory for rendered site")
	baseURL := flag.String("base-url", os.Getenv("SITE_URL"), "Public base URL for robots.txt and sitemap.xml (defaults to site_url in content/settings.yaml)")
	changedFlag := flag.String("changed", "", "Comma-separated list of changed file paths")
	deletedFlag := flag.String("deleted", "", "Comma-separated list of deleted file paths")
	taskFlag := flag.String("task", "all", "Prerender sub-task to execute: all, html (fastest HTML+assets only), pagefind (search indexes only), or rag (RAG chatbot index only)")
	pagefindFlag := flag.Bool("pagefind", false, "Rebuild dirty global and scoped Pagefind search indexes (when -task=all)")
	ragFlag := flag.Bool("rag", false, "Build RAG chatbot index dist/rag/index.json (when -task=all)")
	clientRouterFlag := flag.Bool("client-router", strings.EqualFold(strings.TrimSpace(os.Getenv("CLIENT_ROUTER_ENABLED")), "true"), "Enable client-side SPA router (replaces page body on navigation)")
	pruneAssetsDays := flag.Int("prune-assets-days", -1, "If >= 0, delete unreferenced old hashed assets older than N days (keeps all active manifest assets)")
	mediaUploadTarget := flag.String("media-upload", os.Getenv("MEDIA_UPLOAD_TARGET"), "Optional target to upload ONLY changed/deleted media_lib files during prerender: s3 or sftp")
	mediaS3Bucket := flag.String("media-s3-bucket", envOrDefault("MEDIA_S3_BUCKET", os.Getenv("S3_BUCKET")), "S3 bucket for incremental media upload")
	mediaS3Region := flag.String("media-s3-region", envOrDefault("MEDIA_S3_REGION", envOrDefault("AWS_DEFAULT_REGION", "us-east-1")), "S3 region for incremental media upload")
	mediaS3Endpoint := flag.String("media-s3-endpoint", envOrDefault("MEDIA_S3_ENDPOINT", os.Getenv("S3_ENDPOINT_URL")), "Optional S3-compatible endpoint URL")
	mediaS3Prefix := flag.String("media-s3-prefix", envOrDefault("MEDIA_S3_PREFIX", "static/media_lib"), "S3 key prefix for uploaded media (default static/media_lib next to prerendered files)")
	mediaSFTPHost := flag.String("media-sftp-host", envOrDefault("MEDIA_SFTP_HOST", os.Getenv("SFTP_HOST")), "SFTP host for incremental media upload")
	mediaSFTPPort := flag.String("media-sftp-port", envOrDefault("MEDIA_SFTP_PORT", envOrDefault("SFTP_PORT", "22")), "SFTP port for incremental media upload")
	mediaSFTPUser := flag.String("media-sftp-user", envOrDefault("MEDIA_SFTP_USER", os.Getenv("SFTP_USER")), "SFTP username for incremental media upload")
	mediaSFTPKey := flag.String("media-sftp-key", envOrDefault("MEDIA_SFTP_KEY", os.Getenv("SFTP_SSH_KEY")), "Path to SSH private key for SFTP media upload")
	defaultSFTPDir := "/static/media_lib"
	if root := strings.TrimRight(os.Getenv("SFTP_REMOTE_DIR"), "/"); root != "" {
		defaultSFTPDir = root + "/static/media_lib"
	}
	mediaSFTPRemoteDir := flag.String("media-sftp-remote-dir", envOrDefault("MEDIA_SFTP_REMOTE_DIR", defaultSFTPDir), "Remote directory for SFTP media upload (next to prerendered files)")
	mediaSFTPKnownHosts := flag.String("media-sftp-known-hosts", envOrDefault("MEDIA_SFTP_KNOWN_HOSTS", os.Getenv("SFTP_KNOWN_HOSTS")), "Path to OpenSSH known_hosts file for SFTP host key verification")
	mediaSFTPHostKey := flag.String("media-sftp-host-key", envOrDefault("MEDIA_SFTP_HOST_KEY", os.Getenv("SFTP_HOST_KEY")), "Expected SSH host public key for SFTP host key verification")
	mediaSFTPInsecureHostKey := flag.Bool("media-sftp-insecure-ignore-host-key", strings.EqualFold(envOrDefault("MEDIA_SFTP_INSECURE_IGNORE_HOST_KEY", os.Getenv("SFTP_ALLOW_INSECURE_HOST_KEY")), "true"), "Allow unverified SFTP host keys (insecure; dev only)")
	flag.Parse()
	if strings.TrimSpace(*contentDir) == "" {
		*contentDir = filepath.Join(*siteDir, "content")
	}
	if strings.TrimSpace(*schemasDir) == "" {
		*schemasDir = filepath.Join(*siteDir, "schemas")
	}
	if strings.TrimSpace(*templatesDir) == "" {
		*templatesDir = filepath.Join(*siteDir, "templates")
	}
	if strings.TrimSpace(*stylesDir) == "" {
		*stylesDir = filepath.Join(*siteDir, "styles")
	}
	if strings.TrimSpace(*mediaDir) == "" {
		*mediaDir = filepath.Join(*siteDir, "media_lib")
	}
	if strings.TrimSpace(*staticDir) == "" {
		*staticDir = filepath.Join(*siteDir, "static")
	}
	if *clientRouterFlag {
		_ = os.Setenv("CLIENT_ROUTER_ENABLED", "true")
	} else {
		_ = os.Setenv("CLIENT_ROUTER_ENABLED", "false")
	}

	uploadCfg := MediaUploadConfig{
		Target:                    *mediaUploadTarget,
		S3Bucket:                  *mediaS3Bucket,
		S3Region:                  *mediaS3Region,
		S3Endpoint:                *mediaS3Endpoint,
		S3AccessKey:               envOrDefault("MEDIA_S3_ACCESS_KEY", os.Getenv("AWS_ACCESS_KEY_ID")),
		S3SecretKey:               envOrDefault("MEDIA_S3_SECRET_KEY", os.Getenv("AWS_SECRET_ACCESS_KEY")),
		S3Prefix:                  *mediaS3Prefix,
		SFTPHost:                  *mediaSFTPHost,
		SFTPPort:                  *mediaSFTPPort,
		SFTPUser:                  *mediaSFTPUser,
		SFTPPassword:              os.Getenv("MEDIA_SFTP_PASSWORD"),
		SFTPKeyPath:               *mediaSFTPKey,
		SFTPRemoteDir:             *mediaSFTPRemoteDir,
		SFTPKnownHostsPath:        *mediaSFTPKnownHosts,
		SFTPHostKey:               *mediaSFTPHostKey,
		SFTPInsecureIgnoreHostKey: *mediaSFTPInsecureHostKey,
	}

	if err := runTask(*taskFlag, *contentDir, *schemasDir, *templatesDir, *stylesDir, *mediaDir, *staticDir, *frontendDir, *outDir, *baseURL, splitCSV(*changedFlag), splitCSV(*deletedFlag), *pagefindFlag, *ragFlag, *pruneAssetsDays, uploadCfg); err != nil {
		log.Fatalf("prerender failed: %v", err)
	}
}
