package searchindex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"buddha-cms/internal/content"
	"buddha-cms/internal/media"
	"buddha-cms/internal/rag"
	"buddha-cms/internal/renderer"
)

// Scope describes a global, content-type-specific, or media Pagefind index target.
type Scope struct {
	Name   string
	Type   string
	Lang   string
	Output string
}

// CustomRecord matches Pagefind's Node.js addCustomRecord() payload.
type CustomRecord struct {
	URL      string              `json:"url"`
	Content  string              `json:"content"`
	Language string              `json:"language"`
	Meta     map[string]string   `json:"meta,omitempty"`
	Filters  map[string][]string `json:"filters,omitempty"`
}

// ScopeManifest is a single scope entry in the stdin JSON passed to build-pagefind.mjs.
type ScopeManifest struct {
	Name    string         `json:"name"`
	Lang    string         `json:"lang"`
	Output  string         `json:"output"`
	Records []CustomRecord `json:"records"`
}

// Manifest is the top-level JSON payload piped to frontend/scripts/build-pagefind.mjs.
type Manifest struct {
	Scopes []ScopeManifest `json:"scopes"`
}

var (
	htmlTagPattern           = regexp.MustCompile(`<[^>]+>`)
	validPagefindScopeNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
)

// SafeScopeOutput validates scopeName and resolves its output directory strictly inside <outDir>/pagefind/.
func SafeScopeOutput(outDir, scopeName string) (string, bool) {
	if !validPagefindScopeNameRe.MatchString(scopeName) {
		return "", false
	}
	base := filepath.Join(outDir, "pagefind")
	target := filepath.Join(base, scopeName)
	rel, err := filepath.Rel(base, target)
	if err != nil || rel != scopeName || strings.Contains(rel, "..") {
		return "", false
	}
	return target, true
}

func htmlToPlainText(rawHTML string) string {
	withoutTags := htmlTagPattern.ReplaceAllString(rawHTML, " ")
	unescaped := html.UnescapeString(withoutTags)
	return strings.Join(strings.Fields(unescaped), " ")
}

func joinNonEmpty(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return strings.Join(out, " ")
}

func markdownToPlainText(rend *renderer.Renderer, site *content.SiteData, lang, src string) (string, error) {
	if strings.TrimSpace(src) == "" {
		return "", nil
	}
	if rend == nil {
		return strings.Join(strings.Fields(src), " "), nil
	}
	rendered, err := rend.RenderMarkdownForSite(site, lang, src)
	if err != nil {
		return "", err
	}
	return htmlToPlainText(string(rendered)), nil
}

// EntityRecord builds a Pagefind custom record dynamically for any schema-driven entity.
func EntityRecord(rend *renderer.Renderer, site *content.SiteData, sc *content.Schema, e *content.Entity) (CustomRecord, error) {
	bodyText, err := markdownToPlainText(rend, site, e.Lang, e.Markdown)
	if err != nil {
		return CustomRecord{}, fmt.Errorf("render %s %s markdown for search: %w", e.Type, e.ID, err)
	}

	typeLabel := e.Type
	if sc != nil {
		if l := strings.TrimSpace(sc.LabelForLang(e.Lang)); l != "" {
			typeLabel = l
		}
	}
	meta := map[string]string{
		"title":      e.Title,
		"type":       e.Type,
		"type_label": typeLabel,
	}
	filters := map[string][]string{
		"type": {typeLabel},
	}
	contentParts := []string{e.Title}

	if sc != nil {
		for _, f := range sc.Fields {
			switch f.Type {
			case "select", "radio":
				if f.Name == "lang" {
					continue
				}
				rawVal := e.Field(f.Name)
				if rawVal == "" {
					continue
				}
				label := rawVal
				if rend != nil {
					label = rend.OptionLabel(sc.Name, f.Name, rawVal, e.Lang)
				} else {
					label = sc.OptionLabel(f.Name, rawVal, e.Lang)
				}
				meta[f.Name] = label
				filters[f.Name] = []string{label}
				contentParts = append(contentParts, label)
			case "text":
				if f.Name == "title" || f.Name == "url" {
					continue
				}
				val := e.Field(f.Name)
				if val == "" {
					continue
				}
				meta[f.Name] = val
				contentParts = append(contentParts, val)
			case "image":
				if _, hasImg := meta["image"]; !hasImg {
					if img := e.Image(f.Name); img != nil && img.DefaultSrc() != "" {
						meta["image"] = img.DefaultSrc()
					}
				}
			case "multiselect":
				if f.Relation != "" {
					rels := e.Related(f.Name)
					titles := make([]string, 0, len(rels))
					for _, rel := range rels {
						if strings.TrimSpace(rel.Title) != "" {
							titles = append(titles, rel.Title)
						}
					}
					if len(titles) > 0 {
						filters[f.Name] = titles
						contentParts = append(contentParts, strings.Join(titles, " "))
					}
				}
			}
		}
	}
	contentParts = append(contentParts, bodyText)

	return CustomRecord{
		URL:      e.Route,
		Language: e.Lang,
		Content:  joinNonEmpty(contentParts...),
		Meta:     meta,
		Filters:  filters,
	}, nil
}

// HomeRecord builds a Pagefind custom record for legacy home rich_text blocks in a language
// when no dedicated home page entity exists at that route.
func HomeRecord(rend *renderer.Renderer, site *content.SiteData, lang string) (*CustomRecord, error) {
	route := "/"
	if lang != site.Settings.DefaultLanguage {
		route = "/" + lang + "/"
	}
	if site != nil && site.Routes[route] != nil {
		return nil, nil
	}
	var parts []string
	for _, blk := range site.Settings.HomeBlocks {
		if blk.Type != "rich_text" {
			continue
		}
		if strings.TrimSpace(blk.Heading) != "" {
			parts = append(parts, blk.Heading)
		}
		bodyText, err := markdownToPlainText(rend, site, lang, blk.Body)
		if err != nil {
			return nil, fmt.Errorf("render home rich_text block for search: %w", err)
		}
		if bodyText != "" {
			parts = append(parts, bodyText)
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	return &CustomRecord{
		URL:      route,
		Language: lang,
		Content:  joinNonEmpty(parts...),
		Meta: map[string]string{
			"title": site.Settings.SiteTitle,
			"type":  "page",
		},
		Filters: map[string][]string{
			"type": {"Page"},
		},
	}, nil
}

// MediaRecord builds a Pagefind custom record for a single media library item.
func MediaRecord(m media.MediaItem) CustomRecord {
	title := m.Alt
	if title == "" {
		title = m.Filename
	}
	if title == "" {
		title = m.Slug
	}
	widthsStr := make([]string, len(m.Widths))
	for i, w := range m.Widths {
		widthsStr[i] = fmt.Sprintf("%dw", w)
	}
	kind := m.EffectiveKind()
	recURL := m.Base
	if m.URL != "" {
		recURL = m.URL
	}
	return CustomRecord{
		URL:      recURL,
		Language: "nl",
		Content:  strings.TrimSpace(fmt.Sprintf("%s %s %s %s %s", m.Slug, m.Alt, m.Filename, m.MimeType, strings.Join(widthsStr, " "))),
		Meta: map[string]string{
			"title":     title,
			"alt":       m.Alt,
			"slug":      m.Slug,
			"base":      m.Base,
			"url":       m.URL,
			"filename":  m.Filename,
			"mime_type": m.MimeType,
			"kind":      kind,
			"widths":    strings.Join(widthsStr, ","),
			"type":      "media",
		},
		Filters: map[string][]string{
			"type": {"media"},
			"kind": {kind},
		},
	}
}

// ScopesForKeys resolves dirty scope keys (e.g. "doctor-nl", "global-nl", "media",
// "<type>-*", "global-*", or "*" for all scopes) dynamically from schemas.
func ScopesForKeys(keys []string, schemas []*content.Schema, site *content.SiteData, outDir string) []Scope {
	languages := site.Settings.Languages
	if len(languages) == 0 {
		languages = []string{site.Settings.DefaultLanguage}
	}

	wantAll := false
	wantSet := make(map[string]bool, len(keys))
	for _, k := range keys {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		if clean == "*" {
			wantAll = true
			break
		}
		wantSet[clean] = true
	}

	seen := make(map[string]bool)
	var scopes []Scope
	addScope := func(sc Scope) {
		if seen[sc.Name] {
			return
		}
		seen[sc.Name] = true
		scopes = append(scopes, sc)
	}

	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() || !sc.Search.ScopedIndex {
			continue
		}
		for _, lang := range languages {
			name := fmt.Sprintf("%s-%s", sc.Name, lang)
			if wantAll || wantSet[name] || wantSet[sc.Name+"-*"] {
				if outPath, ok := SafeScopeOutput(outDir, name); ok {
					addScope(Scope{
						Name:   name,
						Type:   sc.Name,
						Lang:   lang,
						Output: outPath,
					})
				}
			}
		}
	}

	for _, lang := range languages {
		name := fmt.Sprintf("global-%s", lang)
		if wantAll || wantSet[name] || wantSet["global-*"] {
			if outPath, ok := SafeScopeOutput(outDir, name); ok {
				addScope(Scope{
					Name:   name,
					Type:   "global",
					Lang:   lang,
					Output: outPath,
				})
			}
		}
	}

	if wantAll || wantSet["media"] {
		addScope(Scope{
			Name:   "media",
			Type:   "media",
			Lang:   site.Settings.DefaultLanguage,
			Output: filepath.Join(outDir, "pagefind", "media"),
		})
	}

	sort.Slice(scopes, func(i, j int) bool {
		return scopes[i].Name < scopes[j].Name
	})
	return scopes
}

// DocumentRecord builds a Pagefind custom record for a referenced media_lib document.
func DocumentRecord(doc rag.ExtractedDocument, lang string) CustomRecord {
	summary := doc.Text
	if len(summary) > 220 {
		summary = strings.TrimSpace(summary[:220]) + "…"
	}
	return CustomRecord{
		URL:      doc.PublicURL,
		Language: lang,
		Content:  strings.TrimSpace(doc.Title + " " + doc.Text),
		Meta: map[string]string{
			"title":   doc.Title,
			"summary": summary,
			"type":    "document",
		},
		Filters: map[string][]string{
			"type": {"document"},
		},
	}
}

// BuildManifest builds the Pagefind JSON manifest dynamically for any schema-driven content types.
func BuildManifest(
	scopes []Scope,
	site *content.SiteData,
	mediaItems []media.MediaItem,
	searchBySchema map[string]content.SchemaSearchConfig,
	rend *renderer.Renderer,
) (Manifest, error) {
	return BuildManifestWithMediaDir(scopes, site, mediaItems, searchBySchema, rend, "")
}

// BuildManifestWithMediaDir builds the Pagefind JSON manifest dynamically and, when mediaDir
// is non-empty, extracts and indexes supported media_lib documents referenced by published pages
// into the public "global" search scopes.
func BuildManifestWithMediaDir(
	scopes []Scope,
	site *content.SiteData,
	mediaItems []media.MediaItem,
	searchBySchema map[string]content.SchemaSearchConfig,
	rend *renderer.Renderer,
	mediaDir string,
) (Manifest, error) {
	manifest := Manifest{
		Scopes: make([]ScopeManifest, 0, len(scopes)),
	}

	var extractedDocs []rag.ExtractedDocument
	if strings.TrimSpace(mediaDir) != "" {
		hasGlobal := false
		for _, sc := range scopes {
			if sc.Type == "global" {
				hasGlobal = true
				break
			}
		}
		if hasGlobal {
			var elapsed time.Duration
			extractedDocs, elapsed = rag.ExtractReferencedMediaDocs(site, mediaDir)
			if len(extractedDocs) > 0 {
				log.Printf("pagefind: extracted %d referenced media document(s) in %s", len(extractedDocs), elapsed.Round(time.Millisecond))
			}
		}
	}

	for _, sc := range scopes {
		var records []CustomRecord

		switch sc.Type {
		case "global":
			homeRec, err := HomeRecord(rend, site, sc.Lang)
			if err != nil {
				return manifest, err
			}
			if homeRec != nil {
				records = append(records, *homeRec)
			}
			for _, schema := range site.Schemas {
				if schema == nil || schema.IsSingleton() {
					continue
				}
				if searchBySchema[schema.Name].ExcludeFromGlobal || schema.Search.ExcludeFromGlobal {
					continue
				}
				for _, e := range site.EntityLists[schema.Name] {
					if e.Lang != sc.Lang {
						continue
					}
					rec, err := EntityRecord(rend, site, schema, e)
					if err != nil {
						return manifest, err
					}
					records = append(records, rec)
				}
			}
			for _, doc := range extractedDocs {
				if doc.Lang == "" || doc.Lang == sc.Lang {
					records = append(records, DocumentRecord(doc, sc.Lang))
				}
			}
		case "media":
			items := mediaItems
			if items == nil {
				items, _ = media.LoadOrScanMedia("./site/media_lib", "./site/content")
			}
			for _, m := range items {
				records = append(records, MediaRecord(m))
			}
		default:
			schema := site.SchemasByName[sc.Type]
			for _, e := range site.EntityLists[sc.Type] {
				if e.Lang != sc.Lang {
					continue
				}
				rec, err := EntityRecord(rend, site, schema, e)
				if err != nil {
					return manifest, err
				}
				records = append(records, rec)
			}
		}

		if len(records) == 0 {
			continue
		}

		manifest.Scopes = append(manifest.Scopes, ScopeManifest{
			Name:    sc.Name,
			Lang:    sc.Lang,
			Output:  sc.Output,
			Records: records,
		})
	}

	return manifest, nil
}

// RunPagefind invokes frontend/scripts/build-pagefind.mjs with the generated custom-record
// manifest and updates convenience aliases (/pagefind/<lang>/ and /pagefind/ for default lang).
func RunPagefind(
	scopes []Scope,
	site *content.SiteData,
	mediaItems []media.MediaItem,
	searchBySchema map[string]content.SchemaSearchConfig,
	rend *renderer.Renderer,
	outDir string,
) error {
	return RunPagefindWithMediaDir(scopes, site, mediaItems, searchBySchema, rend, outDir, "")
}

func resolvePagefindScriptPath() string {
	candidates := []string{
		filepath.Join("frontend", "scripts", "build-pagefind.mjs"),
	}
	if envDir := strings.TrimSpace(os.Getenv("FRONTEND_DIR")); envDir != "" {
		cleanEnv := filepath.Clean(envDir)
		candidates = append(candidates,
			filepath.Join(cleanEnv, "scripts", "build-pagefind.mjs"),
			filepath.Join(filepath.Dir(cleanEnv), "scripts", "build-pagefind.mjs"),
		)
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "frontend", "scripts", "build-pagefind.mjs"))
	}
	candidates = append(candidates, "/app/frontend/scripts/build-pagefind.mjs")
	for _, cand := range candidates {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return filepath.Join("frontend", "scripts", "build-pagefind.mjs")
}

// RunPagefindWithMediaDir invokes Pagefind and also indexes referenced media_lib documents
// from mediaDir into the public global search scopes.
func RunPagefindWithMediaDir(
	scopes []Scope,
	site *content.SiteData,
	mediaItems []media.MediaItem,
	searchBySchema map[string]content.SchemaSearchConfig,
	rend *renderer.Renderer,
	outDir string,
	mediaDir string,
) error {
	scriptPath := resolvePagefindScriptPath()
	return RunPagefindWithScriptAndMediaDir(scopes, site, mediaItems, searchBySchema, rend, outDir, scriptPath, mediaDir)
}

// RunPagefindWithScript runs the Pagefind Node.js builder at scriptPath for the given scopes.
func RunPagefindWithScript(
	scopes []Scope,
	site *content.SiteData,
	mediaItems []media.MediaItem,
	searchBySchema map[string]content.SchemaSearchConfig,
	rend *renderer.Renderer,
	outDir string,
	scriptPath string,
) error {
	return RunPagefindWithScriptAndMediaDir(scopes, site, mediaItems, searchBySchema, rend, outDir, scriptPath, "")
}

const pagefindCommandTimeout = 2 * time.Minute

func sanitizedPagefindEnv() []string {
	pathVal := strings.TrimSpace(os.Getenv("PATH"))
	if pathVal == "" {
		pathVal = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	tmpDir := strings.TrimSpace(os.TempDir())
	if tmpDir == "" {
		tmpDir = "/tmp"
	}
	return []string{
		"PATH=" + pathVal,
		"HOME=/tmp",
		"TMPDIR=" + tmpDir,
		"NODE_ENV=production",
	}
}

// RunPagefindWithScriptAndMediaDir runs the Pagefind Node.js builder at scriptPath with
// optional referenced media_lib document extraction from mediaDir.
func RunPagefindWithScriptAndMediaDir(
	scopes []Scope,
	site *content.SiteData,
	mediaItems []media.MediaItem,
	searchBySchema map[string]content.SchemaSearchConfig,
	rend *renderer.Renderer,
	outDir string,
	scriptPath string,
	mediaDir string,
) error {
	if len(scopes) == 0 {
		return nil
	}

	manifest, err := BuildManifestWithMediaDir(scopes, site, mediaItems, searchBySchema, rend, mediaDir)
	if err != nil {
		return err
	}
	if len(manifest.Scopes) == 0 {
		return nil
	}

	payload, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("marshal pagefind manifest: %w", err)
	}

	log.Printf("rebuilding %d pagefind index scope(s) via Node API (%s)", len(manifest.Scopes), scriptPath)
	ctx, cancel := context.WithTimeout(context.Background(), pagefindCommandTimeout)
	defer cancel()
	// #nosec G204 -- fixed internal Pagefind runner script
	cmd := exec.CommandContext(ctx, "node", scriptPath)
	cmd.Env = sanitizedPagefindEnv()
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pagefind node indexer: %w", err)
	}

	// Provide convenience aliases for global indexes (/pagefind/<lang>/ and /pagefind/ for default lang)
	for _, sc := range scopes {
		if sc.Type != "global" {
			continue
		}
		if _, err := os.Stat(sc.Output); err != nil {
			continue
		}
		langAlias, ok := SafeScopeOutput(outDir, sc.Lang)
		if ok && langAlias != sc.Output {
			if err := CopyDirIfExists(sc.Output, langAlias); err != nil {
				return fmt.Errorf("copy pagefind lang alias %s: %w", langAlias, err)
			}
		}
		if sc.Lang == site.Settings.DefaultLanguage {
			if err := CopyDirIfExists(sc.Output, filepath.Join(outDir, "pagefind")); err != nil {
				return fmt.Errorf("copy pagefind default alias: %w", err)
			}
		}
	}

	return nil
}

// CopyDirIfExists recursively copies srcDir to dstDir if srcDir exists and is a directory.
func CopyDirIfExists(srcDir, dstDir string) error {
	info, err := os.Stat(srcDir)
	if os.IsNotExist(err) || (err == nil && !info.IsDir()) {
		return nil
	}
	if err != nil {
		return err
	}
	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
