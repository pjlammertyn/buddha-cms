package draftindex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	_ "modernc.org/sqlite"

	"buddha-cms/internal/content"
)

// AdminListRow represents a single deduplicated row returned by QueryAdminEntityList.
type AdminListRow struct {
	Entity       *content.Entity
	Translations map[string]string
}

// MediaUsageRef identifies a content file in SQLite referencing a media asset needle.
type MediaUsageRef struct {
	SourcePath string
	EntityType string
	EntitySlug string
}

// Index is a local disposable SQLite (WAL + FTS5) metadata, relation, and body store
// for the Draft branch. Git remains the canonical source of truth.
type Index struct {
	db *sql.DB
	mu sync.Mutex
}

const schemaDDL = `
CREATE TABLE IF NOT EXISTS index_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS schema_files (
	path TEXT PRIMARY KEY,
	content BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS entities (
	type TEXT NOT NULL,
	slug TEXT NOT NULL,
	base_id TEXT NOT NULL,
	lang TEXT NOT NULL,
	title TEXT NOT NULL,
	route TEXT NOT NULL UNIQUE,
	sort_key TEXT NOT NULL,
	fields_json TEXT NOT NULL,
	images_json TEXT NOT NULL,
	relation_ids_json TEXT NOT NULL,
	source_path TEXT NOT NULL,
	content_sha TEXT NOT NULL DEFAULT '',
	has_components INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (type, slug)
);
CREATE INDEX IF NOT EXISTS idx_entities_type_sort ON entities (type, sort_key, title, slug);
CREATE INDEX IF NOT EXISTS idx_entities_type_base ON entities (type, base_id, lang);
CREATE INDEX IF NOT EXISTS idx_entities_source_path ON entities (source_path);

CREATE TABLE IF NOT EXISTS entity_bodies (
	type TEXT NOT NULL,
	slug TEXT NOT NULL,
	markdown TEXT NOT NULL,
	raw_content BLOB NOT NULL,
	PRIMARY KEY (type, slug),
	FOREIGN KEY (type, slug) REFERENCES entities(type, slug) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS relations (
	from_type TEXT NOT NULL,
	from_slug TEXT NOT NULL,
	field TEXT NOT NULL,
	to_type TEXT NOT NULL,
	to_slug TEXT NOT NULL,
	ref_id TEXT NOT NULL,
	ordinal INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY (from_type, from_slug) REFERENCES entities(type, slug) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_relations_to ON relations (to_type, to_slug);
CREATE INDEX IF NOT EXISTS idx_relations_from ON relations (from_type, from_slug, field, ordinal);

CREATE VIRTUAL TABLE IF NOT EXISTS entities_fts USING fts5(
	type UNINDEXED,
	slug,
	base_id,
	title,
	route,
	tokenize='unicode61 remove_diacritics 2'
);

CREATE TABLE IF NOT EXISTS media_refs (
	source_path TEXT NOT NULL,
	entity_type TEXT NOT NULL DEFAULT '',
	entity_slug TEXT NOT NULL DEFAULT '',
	needle TEXT NOT NULL,
	PRIMARY KEY (source_path, needle)
);
CREATE INDEX IF NOT EXISTS idx_media_refs_needle ON media_refs (needle);
`

// Open opens or creates a SQLite Draft index database at dbPath in WAL mode with FTS5.
func Open(dbPath string) (*Index, error) {
	p := strings.TrimSpace(dbPath)
	if p == "" {
		return nil, errors.New("draftindex: dbPath is required")
	}
	isMemory := p == ":memory:" || strings.HasPrefix(p, "file::memory:")
	if !isMemory {
		dir := filepath.Dir(p)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("draftindex: create sqlite directory: %w", err)
			}
		}
		if info, err := os.Lstat(p); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("draftindex: refusing to open symlink %s", p)
		}
	}

	db, err := sql.Open("sqlite", p)
	if err != nil {
		return nil, fmt.Errorf("draftindex: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, stmt := range pragmas {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("draftindex: sqlite pragma %q: %w", stmt, err)
		}
	}

	if _, err := db.Exec(schemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("draftindex: init sqlite schema: %w", err)
	}

	if !isMemory {
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = db.Close()
			return nil, fmt.Errorf("draftindex: chmod sqlite db: %w", err)
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.Chmod(p+suffix, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
				_ = db.Close()
				return nil, fmt.Errorf("draftindex: chmod sqlite sidecar %s: %w", suffix, err)
			}
		}
	}

	return &Index{db: db}, nil
}

// Close closes the underlying SQLite connection.
func (idx *Index) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return idx.db.Close()
}

func cleanFileKey(repoPath string) string {
	clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(repoPath), "\\", "/")), "/")
	if clean == "." {
		return ""
	}
	return clean
}

func fileKeyAlias(clean string) string {
	if clean == "" {
		return ""
	}
	if strings.HasPrefix(clean, "site/") {
		return strings.TrimPrefix(clean, "site/")
	}
	return "site/" + clean
}

func lookupFileBytes(files map[string][]byte, repoPath string) ([]byte, bool) {
	if files == nil {
		return nil, false
	}
	clean := cleanFileKey(repoPath)
	if raw, ok := files[clean]; ok {
		return raw, true
	}
	if raw, ok := files[repoPath]; ok {
		return raw, true
	}
	if alias := fileKeyAlias(clean); alias != "" {
		if raw, ok := files[alias]; ok {
			return raw, true
		}
	}
	return nil, false
}

func sortKeyForEntity(ent *content.Entity, sc *content.Schema) string {
	if ent == nil {
		return ""
	}
	if sc != nil {
		sf := strings.TrimSpace(sc.Sort.Field)
		if sf != "" && sf != "title" {
			return ent.Field(sf)
		}
	}
	return ent.Title
}

func contentSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func hasComponentBlocks(entityType, markdown string) int {
	if entityType == "page" && strings.Contains(markdown, ":::component:") {
		return 1
	}
	return 0
}

var (
	mediaURLTokenRegex = regexp.MustCompile(`(?:https?://[^\s"'<>()]+|/[A-Za-z0-9._~/%-]+)`)
	mediaExtMap        = map[string]bool{
		".webp": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
		".svg": true, ".pdf": true, ".mp4": true, ".webm": true, ".mp3": true,
		".docx": true, ".xlsx": true, ".zip": true,
	}
)

func extractMediaNeedles(raw []byte, images map[string]*content.ImageAsset) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(v string) {
		clean := strings.TrimRight(strings.TrimSpace(v), "/")
		if clean == "" || clean == "." {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}

	for _, img := range images {
		if img == nil || img.Base == "" {
			continue
		}
		add(img.Base)
		add(path.Base(strings.TrimRight(img.Base, "/")))
	}

	matches := mediaURLTokenRegex.FindAll(raw, -1)
	for _, m := range matches {
		token := strings.TrimRight(string(m), ".,;:!?)")
		if token == "" {
			continue
		}
		lower := strings.ToLower(token)
		if idx := strings.Index(lower, "media_lib/"); idx >= 0 {
			add(token)
			after := token[idx+len("media_lib/"):]
			if seg, _, _ := strings.Cut(after, "/"); seg != "" {
				add(seg)
			}
			ext := strings.ToLower(path.Ext(token))
			if ext != "" {
				if dir := path.Dir(token); dir != "" && dir != "." && dir != "/" {
					add(dir)
					add(path.Base(dir))
				}
			}
			add(path.Base(strings.TrimRight(token, "/")))
			continue
		}
		ext := strings.ToLower(path.Ext(token))
		if mediaExtMap[ext] {
			add(token)
			if dir := path.Dir(token); dir != "" && dir != "." && dir != "/" {
				add(dir)
			}
			add(path.Base(token))
		}
	}
	return out
}

func buildFTS5Query(raw string) string {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		t := strings.TrimSpace(tok)
		if t == "" {
			continue
		}
		parts = append(parts, `"`+t+`"*`)
	}
	return strings.Join(parts, " ")
}

func escapeLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.ToLower(strings.TrimSpace(q))) + "%"
}

// GetLastSyncedSHA returns the persisted HEAD SHA stored in index_meta, or "".
func (idx *Index) GetLastSyncedSHA(ctx context.Context) string {
	if idx == nil || idx.db == nil {
		return ""
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	var val string
	if err := idx.db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'last_synced_sha'`).Scan(&val); err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}

// SetLastSyncedSHA persists sha in index_meta.
func (idx *Index) SetLastSyncedSHA(ctx context.Context, sha string) error {
	if idx == nil || idx.db == nil || strings.TrimSpace(sha) == "" {
		return nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	_, err := idx.db.ExecContext(ctx,
		`INSERT INTO index_meta (key, value) VALUES ('last_synced_sha', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		strings.TrimSpace(sha),
	)
	return err
}

// ClearLastSyncedSHA removes the stored last_synced_sha so the next warm start forces a fresh sync.
func (idx *Index) ClearLastSyncedSHA(ctx context.Context) error {
	if idx == nil || idx.db == nil {
		return nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	_, err := idx.db.ExecContext(ctx, `DELETE FROM index_meta WHERE key = 'last_synced_sha'`)
	return err
}

// HasData reports whether the SQLite index has been populated by a completed Rebuild.
func (idx *Index) HasData(ctx context.Context) bool {
	if idx == nil || idx.db == nil {
		return false
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	var val string
	if err := idx.db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'populated'`).Scan(&val); err != nil || val != "1" {
		return false
	}
	var count int
	if err := idx.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM schema_files) + (SELECT COUNT(*) FROM entities)`).Scan(&count); err != nil {
		return false
	}
	return count > 0
}

func (idx *Index) loadSettingsLocked(ctx context.Context) content.SiteSettings {
	var raw string
	if err := idx.db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'settings_json'`).Scan(&raw); err == nil && raw != "" {
		var s content.SiteSettings
		if jsonErr := json.Unmarshal([]byte(raw), &s); jsonErr == nil {
			return s
		}
	}
	return content.DefaultSettings()
}

func parseSchemasFromMap(schemaFiles map[string][]byte) ([]*content.Schema, error) {
	paths := make([]string, 0, len(schemaFiles))
	for p := range schemaFiles {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	schemas := make([]*content.Schema, 0, len(paths))
	for _, p := range paths {
		sc, err := content.ParseSchema(schemaFiles[p])
		if err != nil {
			return nil, err
		}
		schemas = append(schemas, sc)
	}
	return content.EnsureBuiltInSchemas(schemas), nil
}

func resolveSchemaAndSlug(rawPath string, schemas []*content.Schema) (*content.Schema, string, string) {
	cleanPath := cleanFileKey(rawPath)
	dir := path.Dir(cleanPath)
	aliasDir := path.Dir(fileKeyAlias(cleanPath))
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		folder := sc.CleanFolder()
		if folder == dir || folder == aliasDir {
			slug := strings.TrimSuffix(path.Base(cleanPath), path.Ext(cleanPath))
			return sc, slug, cleanPath
		}
	}
	return nil, "", cleanPath
}

// Rebuild atomically replaces all tables in SQLite from the provided SiteData, raw files, and schemas.
func (idx *Index) Rebuild(ctx context.Context, site *content.SiteData, files map[string][]byte, schemaFiles map[string][]byte, headSHA string) error {
	if idx == nil || idx.db == nil {
		return errors.New("draftindex: index is closed")
	}
	if site == nil {
		return errors.New("draftindex: site data is nil")
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("draftindex: begin rebuild tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	clearStmts := []string{
		`DELETE FROM relations`,
		`DELETE FROM entity_bodies`,
		`DELETE FROM entities`,
		`DELETE FROM entities_fts`,
		`DELETE FROM media_refs`,
		`DELETE FROM schema_files`,
	}
	for _, stmt := range clearStmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("draftindex: clear table: %w", err)
		}
	}

	schemaStmt, err := tx.PrepareContext(ctx, `INSERT INTO schema_files (path, content) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	for p, raw := range schemaFiles {
		if _, err := schemaStmt.ExecContext(ctx, cleanFileKey(p), raw); err != nil {
			_ = schemaStmt.Close()
			return fmt.Errorf("draftindex: insert schema %s: %w", p, err)
		}
	}
	_ = schemaStmt.Close()

	settingsJSON, err := json.Marshal(site.Settings)
	if err != nil {
		return fmt.Errorf("draftindex: marshal settings: %w", err)
	}
	upsertMeta := func(k, v string) error {
		_, mErr := tx.ExecContext(ctx,
			`INSERT INTO index_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			k, v,
		)
		return mErr
	}
	if err := upsertMeta("settings_json", string(settingsJSON)); err != nil {
		return err
	}

	mediaStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO media_refs (source_path, entity_type, entity_slug, needle) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer mediaStmt.Close()

	settingsKey := "site/content/settings.yaml"
	rawSettings, hasSettings := files[settingsKey]
	if !hasSettings {
		settingsKey = "content/settings.yaml"
		rawSettings, hasSettings = files[settingsKey]
	}
	if hasSettings {
		if err := upsertMeta("settings_path", settingsKey); err != nil {
			return err
		}
		if err := upsertMeta("settings_raw", string(rawSettings)); err != nil {
			return err
		}
		for _, n := range extractMediaNeedles(rawSettings, nil) {
			if _, err := mediaStmt.ExecContext(ctx, settingsKey, "", "", n); err != nil {
				return err
			}
		}
	} else {
		_, _ = tx.ExecContext(ctx, `DELETE FROM index_meta WHERE key IN ('settings_path', 'settings_raw')`)
	}

	entStmt, err := tx.PrepareContext(ctx, `
INSERT INTO entities (type, slug, base_id, lang, title, route, sort_key, fields_json, images_json, relation_ids_json, source_path, content_sha, has_components)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer entStmt.Close()

	bodyStmt, err := tx.PrepareContext(ctx, `INSERT INTO entity_bodies (type, slug, markdown, raw_content) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer bodyStmt.Close()

	ftsStmt, err := tx.PrepareContext(ctx, `INSERT INTO entities_fts (type, slug, base_id, title, route) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer ftsStmt.Close()

	relStmt, err := tx.PrepareContext(ctx, `INSERT INTO relations (from_type, from_slug, field, to_type, to_slug, ref_id, ordinal) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer relStmt.Close()

	for _, sc := range site.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		for _, ent := range site.EntityLists[sc.Name] {
			if ent == nil {
				continue
			}
			fieldsJSON, err := json.Marshal(ent.Fields)
			if err != nil {
				return fmt.Errorf("draftindex: marshal fields for %s/%s: %w", ent.Type, ent.ID, err)
			}
			imagesJSON, err := json.Marshal(ent.Images)
			if err != nil {
				return fmt.Errorf("draftindex: marshal images for %s/%s: %w", ent.Type, ent.ID, err)
			}
			relIDsJSON, err := json.Marshal(ent.RelationIDs)
			if err != nil {
				return fmt.Errorf("draftindex: marshal relation_ids for %s/%s: %w", ent.Type, ent.ID, err)
			}
			raw, _ := lookupFileBytes(files, ent.SourcePath)
			sha := contentSHA256Hex(raw)
			sortKey := sortKeyForEntity(ent, sc)
			hasComp := hasComponentBlocks(ent.Type, ent.Markdown)

			if _, err := entStmt.ExecContext(ctx,
				ent.Type, ent.ID, ent.BaseID, ent.Lang, ent.Title, ent.Route,
				sortKey, string(fieldsJSON), string(imagesJSON), string(relIDsJSON),
				cleanFileKey(ent.SourcePath), sha, hasComp,
			); err != nil {
				return fmt.Errorf("draftindex: insert entity %s/%s: %w", ent.Type, ent.ID, err)
			}
			if _, err := bodyStmt.ExecContext(ctx, ent.Type, ent.ID, ent.Markdown, raw); err != nil {
				return fmt.Errorf("draftindex: insert body %s/%s: %w", ent.Type, ent.ID, err)
			}
			if _, err := ftsStmt.ExecContext(ctx, ent.Type, ent.ID, ent.BaseID, ent.Title, ent.Route); err != nil {
				return fmt.Errorf("draftindex: insert fts %s/%s: %w", ent.Type, ent.ID, err)
			}
			for _, f := range sc.Fields {
				if f.Relation == "" {
					continue
				}
				refIDs := ent.RelationIDs[f.Name]
				resolved := ent.Relations[f.Name]
				for i, target := range resolved {
					if target == nil {
						continue
					}
					refID := target.BaseID
					if i < len(refIDs) {
						refID = refIDs[i]
					}
					if _, err := relStmt.ExecContext(ctx, ent.Type, ent.ID, f.Name, target.Type, target.ID, refID, i); err != nil {
						return fmt.Errorf("draftindex: insert relation %s/%s -> %s/%s: %w", ent.Type, ent.ID, target.Type, target.ID, err)
					}
				}
			}
			for _, n := range extractMediaNeedles(raw, ent.Images) {
				if _, err := mediaStmt.ExecContext(ctx, cleanFileKey(ent.SourcePath), ent.Type, ent.ID, n); err != nil {
					return fmt.Errorf("draftindex: insert media ref for %s/%s: %w", ent.Type, ent.ID, err)
				}
			}
		}
	}

	if err := upsertMeta("populated", "1"); err != nil {
		return err
	}
	if strings.TrimSpace(headSHA) != "" {
		if err := upsertMeta("last_synced_sha", strings.TrimSpace(headSHA)); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("draftindex: commit rebuild tx: %w", err)
	}
	return nil
}

// LoadSiteDataMetadata reconstructs a lightweight in-memory SiteData (metadata, routes,
// translations, relations, backlinks) without loading non-component Markdown bodies into RAM.
func (idx *Index) LoadSiteDataMetadata(ctx context.Context) (*content.SiteData, []*content.Schema, map[string][]byte, error) {
	if idx == nil || idx.db == nil {
		return nil, nil, nil, errors.New("draftindex: index is closed")
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	schemaFiles := make(map[string][]byte)
	sRows, err := idx.db.QueryContext(ctx, `SELECT path, content FROM schema_files`)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("draftindex: query schema_files: %w", err)
	}
	for sRows.Next() {
		var p string
		var b []byte
		if err := sRows.Scan(&p, &b); err != nil {
			_ = sRows.Close()
			return nil, nil, nil, err
		}
		schemaFiles[p] = b
	}
	if err := sRows.Close(); err != nil {
		return nil, nil, nil, err
	}

	schemas, err := parseSchemasFromMap(schemaFiles)
	if err != nil {
		return nil, nil, nil, err
	}
	settings := idx.loadSettingsLocked(ctx)

	data := &content.SiteData{
		Settings:        settings,
		Schemas:         schemas,
		SchemasByName:   make(map[string]*content.Schema, len(schemas)),
		SchemasByFolder: make(map[string]*content.Schema, len(schemas)),
		Entities:        make(map[string]map[string]*content.Entity, len(schemas)),
		EntityLists:     make(map[string][]*content.Entity, len(schemas)),
		Routes:          make(map[string]*content.Entity),
	}
	for _, sc := range schemas {
		if sc == nil || sc.Name == "" {
			continue
		}
		data.SchemasByName[sc.Name] = sc
		if !sc.IsSingleton() {
			folder := sc.CleanFolder()
			if folder != "" {
				data.SchemasByFolder[folder] = sc
				if strings.HasPrefix(folder, "site/") {
					data.SchemasByFolder[strings.TrimPrefix(folder, "site/")] = sc
				} else {
					data.SchemasByFolder["site/"+folder] = sc
				}
			}
			data.Entities[sc.Name] = make(map[string]*content.Entity)
		}
	}

	// Only join entity_bodies.markdown where has_components = 1 (for buildPageSearchTabs).
	eRows, err := idx.db.QueryContext(ctx, `
SELECT e.type, e.slug, e.base_id, e.lang, e.title, e.route,
       e.fields_json, e.images_json, e.relation_ids_json, e.source_path,
       CASE WHEN e.has_components = 1 THEN COALESCE(b.markdown, '') ELSE '' END
FROM entities e
LEFT JOIN entity_bodies b ON b.type = e.type AND b.slug = e.slug AND e.has_components = 1
ORDER BY e.type, e.slug`)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("draftindex: query entities metadata: %w", err)
	}
	for eRows.Next() {
		var (
			typ, slug, baseID, lang, title, route string
			fieldsJSON, imagesJSON, relIDsJSON    string
			sourcePath, markdown                  string
		)
		if err := eRows.Scan(&typ, &slug, &baseID, &lang, &title, &route,
			&fieldsJSON, &imagesJSON, &relIDsJSON, &sourcePath, &markdown); err != nil {
			_ = eRows.Close()
			return nil, nil, nil, err
		}
		if data.Entities[typ] == nil {
			continue
		}
		ent := &content.Entity{
			Type:        typ,
			ID:          slug,
			BaseID:      baseID,
			Lang:        lang,
			SourcePath:  sourcePath,
			Route:       route,
			Title:       title,
			Fields:      make(map[string]any),
			Images:      make(map[string]*content.ImageAsset),
			RelationIDs: make(map[string][]string),
			Relations:   make(map[string][]*content.Entity),
			Backlinks:   make(map[string][]*content.Entity),
			Markdown:    markdown,
		}
		if fieldsJSON != "" {
			_ = json.Unmarshal([]byte(fieldsJSON), &ent.Fields)
		}
		if imagesJSON != "" {
			_ = json.Unmarshal([]byte(imagesJSON), &ent.Images)
		}
		if relIDsJSON != "" {
			_ = json.Unmarshal([]byte(relIDsJSON), &ent.RelationIDs)
		}
		data.Entities[typ][slug] = ent
		data.EntityLists[typ] = append(data.EntityLists[typ], ent)
	}
	if err := eRows.Close(); err != nil {
		return nil, nil, nil, err
	}

	// Sort each EntityList according to its schema's sort configuration.
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		list := data.EntityLists[sc.Name]
		sortField := strings.TrimSpace(sc.Sort.Field)
		desc := strings.EqualFold(strings.TrimSpace(sc.Sort.Order), "desc")
		sort.SliceStable(list, func(i, j int) bool {
			if sortField != "" && sortField != "title" {
				vi := list[i].Field(sortField)
				vj := list[j].Field(sortField)
				if vi != vj {
					if desc {
						return vi > vj
					}
					return vi < vj
				}
			}
			if list[i].Title != list[j].Title {
				if desc && sortField == "title" {
					return list[i].Title > list[j].Title
				}
				return list[i].Title < list[j].Title
			}
			return list[i].ID < list[j].ID
		})
	}

	if err := data.LinkEntities(); err != nil {
		return nil, nil, nil, err
	}
	return data, schemas, schemaFiles, nil
}

// GetMarkdownBody fetches the raw Markdown body for a single entity from SQLite.
func (idx *Index) GetMarkdownBody(ctx context.Context, entityType, slug string) (string, bool, error) {
	if idx == nil || idx.db == nil {
		return "", false, nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	var md string
	err := idx.db.QueryRowContext(ctx, `SELECT markdown FROM entity_bodies WHERE type = ? AND slug = ?`, entityType, slug).Scan(&md)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return md, true, nil
}

// GetMarkdownBodies fetches Markdown bodies in batches for the requested (type, slug) pairs.
func (idx *Index) GetMarkdownBodies(ctx context.Context, keys [][2]string) (map[[2]string]string, error) {
	out := make(map[[2]string]string, len(keys))
	if idx == nil || idx.db == nil || len(keys) == 0 {
		return out, nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	const chunkSize = 400
	for start := 0; start < len(keys); start += chunkSize {
		end := start + chunkSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[start:end]
		var b strings.Builder
		b.WriteString(`SELECT type, slug, markdown FROM entity_bodies WHERE `)
		args := make([]any, 0, len(chunk)*2)
		for i, k := range chunk {
			if i > 0 {
				b.WriteString(` OR `)
			}
			b.WriteString(`(type = ? AND slug = ?)`)
			args = append(args, k[0], k[1])
		}
		rows, err := idx.db.QueryContext(ctx, b.String(), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var typ, slug, md string
			if err := rows.Scan(&typ, &slug, &md); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[[2]string{typ, slug}] = md
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// LoadAllRawFiles reconstructs all stored content files (entities + settings.yaml) on demand.
func (idx *Index) LoadAllRawFiles(ctx context.Context) (map[string][]byte, error) {
	if idx == nil || idx.db == nil {
		return nil, errors.New("draftindex: index is closed")
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	files := make(map[string][]byte)
	var settingsPath, settingsRaw string
	if err := idx.db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'settings_path'`).Scan(&settingsPath); err == nil && settingsPath != "" {
		if err := idx.db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'settings_raw'`).Scan(&settingsRaw); err == nil {
			files[settingsPath] = []byte(settingsRaw)
		}
	}

	rows, err := idx.db.QueryContext(ctx, `
SELECT e.source_path, b.raw_content
FROM entities e
JOIN entity_bodies b ON b.type = e.type AND b.slug = e.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		var raw []byte
		if err := rows.Scan(&p, &raw); err != nil {
			return nil, err
		}
		files[p] = raw
	}
	return files, rows.Err()
}

// ValidateEntityUpsert performs O(log N) route-uniqueness and forward-relation checks in SQLite.
func (idx *Index) ValidateEntityUpsert(ctx context.Context, rawPath string, raw []byte, sc *content.Schema, schemas []*content.Schema) (*content.Entity, error) {
	if idx == nil || idx.db == nil {
		return nil, errors.New("draftindex: index is closed")
	}
	if sc == nil || sc.IsSingleton() {
		return nil, errors.New("draftindex: invalid schema for entity upsert")
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	settings := idx.loadSettingsLocked(ctx)
	ent, err := content.ParseEntityFile(rawPath, raw, sc, settings)
	if err != nil {
		return nil, err
	}

	var existingType, existingSourcePath string
	err = idx.db.QueryRowContext(ctx,
		`SELECT type, source_path FROM entities WHERE route = ? AND NOT (type = ? AND slug = ?) LIMIT 1`,
		ent.Route, ent.Type, ent.ID,
	).Scan(&existingType, &existingSourcePath)
	if err == nil {
		return nil, fmt.Errorf("content: duplicate route %q between %s (%s) and %s", ent.Route, existingType, existingSourcePath, ent.SourcePath)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("draftindex: check route uniqueness: %w", err)
	}

	for _, f := range sc.Fields {
		if f.Relation == "" {
			continue
		}
		refIDs := ent.RelationIDs[f.Name]
		if len(refIDs) == 0 {
			continue
		}
		targetSchema := content.FindSchema(schemas, f.Relation)
		if targetSchema == nil {
			continue
		}
		for _, refID := range refIDs {
			if targetSchema.Name == ent.Type && (refID+"-"+ent.Lang == ent.ID || refID == ent.ID) {
				continue
			}
			var found string
			qErr := idx.db.QueryRowContext(ctx,
				`SELECT slug FROM entities WHERE type = ? AND slug IN (?, ?) LIMIT 1`,
				targetSchema.Name, refID+"-"+ent.Lang, refID,
			).Scan(&found)
			if qErr != nil {
				if errors.Is(qErr, sql.ErrNoRows) {
					return nil, fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", ent.SourcePath, sc.Name, ent.ID, targetSchema.Name, refID)
				}
				return nil, fmt.Errorf("draftindex: check relation %s -> %s/%s: %w", ent.ID, targetSchema.Name, refID, qErr)
			}
		}
	}
	return ent, nil
}

// UpsertEntity incrementally inserts or replaces one entity, its body, FTS5 row,
// outgoing relations (plus localized fallback re-pointing on new shadow entities), and media refs.
func (idx *Index) UpsertEntity(ctx context.Context, ent *content.Entity, raw []byte, sc *content.Schema, schemas []*content.Schema) error {
	if idx == nil || idx.db == nil {
		return errors.New("draftindex: index is closed")
	}
	if ent == nil || sc == nil || sc.IsSingleton() {
		return errors.New("draftindex: invalid entity or schema")
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var oldSourcePath string
	isNew := false
	err = tx.QueryRowContext(ctx, `SELECT source_path FROM entities WHERE type = ? AND slug = ?`, sc.Name, ent.ID).Scan(&oldSourcePath)
	if errors.Is(err, sql.ErrNoRows) {
		isNew = true
	} else if err != nil {
		return err
	}

	fieldsJSON, err := json.Marshal(ent.Fields)
	if err != nil {
		return err
	}
	imagesJSON, err := json.Marshal(ent.Images)
	if err != nil {
		return err
	}
	relIDsJSON, err := json.Marshal(ent.RelationIDs)
	if err != nil {
		return err
	}
	cleanSource := cleanFileKey(ent.SourcePath)
	sha := contentSHA256Hex(raw)
	sortKey := sortKeyForEntity(ent, sc)
	hasComp := hasComponentBlocks(sc.Name, ent.Markdown)

	if _, err := tx.ExecContext(ctx, `
INSERT INTO entities (type, slug, base_id, lang, title, route, sort_key, fields_json, images_json, relation_ids_json, source_path, content_sha, has_components)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(type, slug) DO UPDATE SET
	base_id = excluded.base_id,
	lang = excluded.lang,
	title = excluded.title,
	route = excluded.route,
	sort_key = excluded.sort_key,
	fields_json = excluded.fields_json,
	images_json = excluded.images_json,
	relation_ids_json = excluded.relation_ids_json,
	source_path = excluded.source_path,
	content_sha = excluded.content_sha,
	has_components = excluded.has_components`,
		sc.Name, ent.ID, ent.BaseID, ent.Lang, ent.Title, ent.Route,
		sortKey, string(fieldsJSON), string(imagesJSON), string(relIDsJSON),
		cleanSource, sha, hasComp,
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO entity_bodies (type, slug, markdown, raw_content)
VALUES (?, ?, ?, ?)
ON CONFLICT(type, slug) DO UPDATE SET
	markdown = excluded.markdown,
	raw_content = excluded.raw_content`,
		sc.Name, ent.ID, ent.Markdown, raw,
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM entities_fts WHERE type = ? AND slug = ?`, sc.Name, ent.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO entities_fts (type, slug, base_id, title, route) VALUES (?, ?, ?, ?, ?)`,
		sc.Name, ent.ID, ent.BaseID, ent.Title, ent.Route,
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM relations WHERE from_type = ? AND from_slug = ?`, sc.Name, ent.ID); err != nil {
		return err
	}
	relStmt, err := tx.PrepareContext(ctx, `INSERT INTO relations (from_type, from_slug, field, to_type, to_slug, ref_id, ordinal) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	for _, f := range sc.Fields {
		if f.Relation == "" {
			continue
		}
		refIDs := ent.RelationIDs[f.Name]
		if len(refIDs) == 0 {
			continue
		}
		targetSchema := content.FindSchema(schemas, f.Relation)
		if targetSchema == nil {
			continue
		}
		for i, refID := range refIDs {
			localizedSlug := refID + "-" + ent.Lang
			var targetSlug string
			if targetSchema.Name == sc.Name && localizedSlug == ent.ID {
				targetSlug = ent.ID
			} else if targetSchema.Name == sc.Name && refID == ent.ID {
				targetSlug = ent.ID
			} else {
				qErr := tx.QueryRowContext(ctx, `SELECT slug FROM entities WHERE type = ? AND slug = ?`, targetSchema.Name, localizedSlug).Scan(&targetSlug)
				if errors.Is(qErr, sql.ErrNoRows) {
					qErr = tx.QueryRowContext(ctx, `SELECT slug FROM entities WHERE type = ? AND slug = ?`, targetSchema.Name, refID).Scan(&targetSlug)
				}
				if qErr != nil {
					_ = relStmt.Close()
					if errors.Is(qErr, sql.ErrNoRows) {
						return fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", ent.SourcePath, sc.Name, ent.ID, targetSchema.Name, refID)
					}
					return qErr
				}
			}
			if _, err := relStmt.ExecContext(ctx, sc.Name, ent.ID, f.Name, targetSchema.Name, targetSlug, refID, i); err != nil {
				_ = relStmt.Close()
				return err
			}
		}
	}
	_ = relStmt.Close()

	// If inserting a new localized entity shadowing a base fallback ("foo" -> "foo-nl"),
	// re-point matching same-language references from fallback to ent.ID.
	if isNew && ent.BaseID != "" && ent.BaseID != ent.ID {
		if _, err := tx.ExecContext(ctx, `
UPDATE relations
SET to_slug = ?
WHERE to_type = ?
  AND to_slug = ?
  AND ref_id = ?
  AND EXISTS (
      SELECT 1 FROM entities e
      WHERE e.type = relations.from_type
        AND e.slug = relations.from_slug
        AND e.lang = ?
  )`,
			ent.ID, sc.Name, ent.BaseID, ent.BaseID, ent.Lang,
		); err != nil {
			return err
		}
	}

	if oldSourcePath != "" && oldSourcePath != cleanSource {
		_, _ = tx.ExecContext(ctx, `DELETE FROM media_refs WHERE source_path = ?`, oldSourcePath)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_refs WHERE source_path IN (?, ?)`, cleanSource, fileKeyAlias(cleanSource)); err != nil {
		return err
	}
	needles := extractMediaNeedles(raw, ent.Images)
	if len(needles) > 0 {
		mStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO media_refs (source_path, entity_type, entity_slug, needle) VALUES (?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		for _, n := range needles {
			if _, err := mStmt.ExecContext(ctx, cleanSource, sc.Name, ent.ID, n); err != nil {
				_ = mStmt.Close()
				return err
			}
		}
		_ = mStmt.Close()
	}

	return tx.Commit()
}

// DeleteEntity removes an entity from SQLite (reverting same-language fallback relations if possible)
// and returns a broken-relation error if another entity still requires it.
func (idx *Index) DeleteEntity(ctx context.Context, rawPath string, schemas []*content.Schema) (bool, error) {
	if idx == nil || idx.db == nil {
		return false, errors.New("draftindex: index is closed")
	}
	sc, slug, cleanPath := resolveSchemaAndSlug(rawPath, schemas)
	if sc == nil {
		return false, nil
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var baseID, oldLang, sourcePath string
	err = tx.QueryRowContext(ctx, `SELECT base_id, lang, source_path FROM entities WHERE type = ? AND slug = ?`, sc.Name, slug).Scan(&baseID, &oldLang, &sourcePath)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	hasFallback := false
	if baseID != "" && baseID != slug {
		var fb string
		if fbErr := tx.QueryRowContext(ctx, `SELECT slug FROM entities WHERE type = ? AND slug = ?`, sc.Name, baseID).Scan(&fb); fbErr == nil {
			hasFallback = true
		}
	}

	rows, err := tx.QueryContext(ctx, `
SELECT r.from_type, r.from_slug, r.ref_id, e.lang, e.source_path
FROM relations r
JOIN entities e ON e.type = r.from_type AND e.slug = r.from_slug
WHERE r.to_type = ? AND r.to_slug = ? AND NOT (r.from_type = ? AND r.from_slug = ?)`,
		sc.Name, slug, sc.Name, slug,
	)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var fromType, fromSlug, refID, fromLang, fromSourcePath string
		if err := rows.Scan(&fromType, &fromSlug, &refID, &fromLang, &fromSourcePath); err != nil {
			_ = rows.Close()
			return false, err
		}
		canFallback := hasFallback && refID == baseID && fromLang == oldLang
		if !canFallback {
			_ = rows.Close()
			return false, fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", fromSourcePath, fromType, fromSlug, sc.Name, refID)
		}
	}
	if err := rows.Close(); err != nil {
		return false, err
	}

	if hasFallback {
		if _, err := tx.ExecContext(ctx, `
UPDATE relations
SET to_slug = ?
WHERE to_type = ? AND to_slug = ? AND NOT (from_type = ? AND from_slug = ?)`,
			baseID, sc.Name, slug, sc.Name, slug,
		); err != nil {
			return false, err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM entities WHERE type = ? AND slug = ?`, sc.Name, slug); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM entities_fts WHERE type = ? AND slug = ?`, sc.Name, slug); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_refs WHERE source_path IN (?, ?, ?)`, sourcePath, cleanPath, fileKeyAlias(cleanPath)); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// UpsertSettings updates persisted settings metadata and settings.yaml media references.
func (idx *Index) UpsertSettings(ctx context.Context, settingsPath string, raw []byte, settings content.SiteSettings) error {
	if idx == nil || idx.db == nil {
		return errors.New("draftindex: index is closed")
	}
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	clean := cleanFileKey(settingsPath)

	idx.mu.Lock()
	defer idx.mu.Unlock()

	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	upsertMeta := func(k, v string) error {
		_, mErr := tx.ExecContext(ctx,
			`INSERT INTO index_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			k, v,
		)
		return mErr
	}
	if err := upsertMeta("settings_json", string(settingsJSON)); err != nil {
		return err
	}
	if err := upsertMeta("settings_path", clean); err != nil {
		return err
	}
	if err := upsertMeta("settings_raw", string(raw)); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM media_refs WHERE source_path IN ('site/content/settings.yaml', 'content/settings.yaml')`); err != nil {
		return err
	}
	needles := extractMediaNeedles(raw, nil)
	if len(needles) > 0 {
		mStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO media_refs (source_path, entity_type, entity_slug, needle) VALUES (?, '', '', ?)`)
		if err != nil {
			return err
		}
		for _, n := range needles {
			if _, err := mStmt.ExecContext(ctx, clean, n); err != nil {
				_ = mStmt.Close()
				return err
			}
		}
		_ = mStmt.Close()
	}

	return tx.Commit()
}

// FindIncomingReferences returns sorted "<type>/<slug>" entries referencing (targetType, targetSlug)
// either by resolved target slug or by raw relation reference ID.
func (idx *Index) FindIncomingReferences(ctx context.Context, targetType, targetSlug string) ([]string, error) {
	if idx == nil || idx.db == nil {
		return nil, nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	rows, err := idx.db.QueryContext(ctx, `
SELECT DISTINCT from_type, from_slug
FROM relations
WHERE to_type = ? AND (to_slug = ? OR ref_id = ?)
  AND NOT (from_type = ? AND from_slug = ?)
ORDER BY from_type, from_slug`,
		targetType, targetSlug, targetSlug, targetType, targetSlug,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var refs []string
	for rows.Next() {
		var ft, fs string
		if err := rows.Scan(&ft, &fs); err != nil {
			return nil, err
		}
		refs = append(refs, ft+"/"+fs)
	}
	return refs, rows.Err()
}

// FindMediaUsages returns distinct content files referencing any of needles via the indexed media_refs table.
func (idx *Index) FindMediaUsages(ctx context.Context, needles []string) ([]MediaUsageRef, error) {
	if idx == nil || idx.db == nil || len(needles) == 0 {
		return nil, nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	var ph strings.Builder
	args := make([]any, len(needles))
	for i, n := range needles {
		if i > 0 {
			ph.WriteString(", ")
		}
		ph.WriteByte('?')
		args[i] = n
	}

	rows, err := idx.db.QueryContext(ctx,
		`SELECT DISTINCT source_path, entity_type, entity_slug FROM media_refs WHERE needle IN (`+ph.String()+`) ORDER BY source_path`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MediaUsageRef
	for rows.Next() {
		var ref MediaUsageRef
		if err := rows.Scan(&ref.SourcePath, &ref.EntityType, &ref.EntitySlug); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// QueryAdminEntityList performs server-side deduplication (preferring defaultLang),
// FTS5 search (with LIKE substring fallback), sorting, and LIMIT/OFFSET pagination in SQLite.
func (idx *Index) QueryAdminEntityList(ctx context.Context, sc *content.Schema, defaultLang, query string, page, pageSize int) ([]AdminListRow, int, error) {
	if idx == nil || idx.db == nil {
		return nil, 0, errors.New("draftindex: index is closed")
	}
	if sc == nil {
		return nil, 0, errors.New("draftindex: schema is nil")
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if page < 1 {
		page = 1
	}

	sortField := strings.TrimSpace(sc.Sort.Field)
	desc := strings.EqualFold(strings.TrimSpace(sc.Sort.Order), "desc")
	orderExpr := "title ASC, slug ASC"
	if sortField != "" && sortField != "title" {
		if desc {
			orderExpr = "sort_key DESC, title ASC, slug ASC"
		} else {
			orderExpr = "sort_key ASC, title ASC, slug ASC"
		}
	} else if sortField == "title" && desc {
		orderExpr = "title DESC, slug ASC"
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	runQuery := func(useFTS, useLike bool) ([]AdminListRow, int, error) {
		var filterSQL string
		var filterArgs []any
		switch {
		case useFTS:
			ftsQ := buildFTS5Query(query)
			filterSQL = `
  AND (CASE WHEN e.base_id != '' THEN e.base_id ELSE e.slug END) IN (
      SELECT CASE WHEN m.base_id != '' THEN m.base_id ELSE m.slug END
      FROM entities_fts f
      JOIN entities m ON m.type = f.type AND m.slug = f.slug
      WHERE f.type = ? AND entities_fts MATCH ?
  )`
			filterArgs = append(filterArgs, sc.Name, ftsQ)
		case useLike:
			likePat := escapeLikePattern(query)
			filterSQL = `
  AND (CASE WHEN e.base_id != '' THEN e.base_id ELSE e.slug END) IN (
      SELECT CASE WHEN m.base_id != '' THEN m.base_id ELSE m.slug END
      FROM entities m
      WHERE m.type = ? AND (
          LOWER(m.title) LIKE ? ESCAPE '\' OR
          LOWER(m.base_id) LIKE ? ESCAPE '\' OR
          LOWER(m.slug) LIKE ? ESCAPE '\'
      )
  )`
			filterArgs = append(filterArgs, sc.Name, likePat, likePat, likePat)
		}

		cte := `
WITH deduped AS (
	SELECT e.type, e.slug, e.base_id, e.lang, e.title, e.route, e.sort_key,
	       e.fields_json, e.images_json, e.source_path,
	       ROW_NUMBER() OVER (
	           PARTITION BY CASE WHEN e.base_id != '' THEN e.base_id ELSE e.slug END
	           ORDER BY CASE WHEN e.lang = ? THEN 0 ELSE 1 END, ` + orderExpr + `
	       ) AS rn
	FROM entities e
	WHERE e.type = ?` + filterSQL + `
) `
		baseArgs := append([]any{defaultLang, sc.Name}, filterArgs...)

		var total int
		if err := idx.db.QueryRowContext(ctx, cte+`SELECT COUNT(*) FROM deduped WHERE rn = 1`, baseArgs...).Scan(&total); err != nil {
			return nil, 0, err
		}
		if total == 0 {
			return nil, 0, nil
		}

		totalPages := (total + pageSize - 1) / pageSize
		curPage := page
		if curPage > totalPages {
			curPage = totalPages
		}
		offset := (curPage - 1) * pageSize

		pageArgs := append(append([]any{}, baseArgs...), pageSize, offset)
		rows, err := idx.db.QueryContext(ctx,
			cte+`SELECT type, slug, base_id, lang, title, route, fields_json, images_json, source_path
FROM deduped
WHERE rn = 1
ORDER BY `+orderExpr+`
LIMIT ? OFFSET ?`,
			pageArgs...,
		)
		if err != nil {
			return nil, 0, err
		}

		out := make([]AdminListRow, 0, pageSize)
		baseIDs := make([]string, 0, pageSize)
		seenBase := make(map[string]struct{}, pageSize)
		for rows.Next() {
			var typ, slug, baseID, lang, title, route, fieldsJSON, imagesJSON, sourcePath string
			if err := rows.Scan(&typ, &slug, &baseID, &lang, &title, &route, &fieldsJSON, &imagesJSON, &sourcePath); err != nil {
				_ = rows.Close()
				return nil, 0, err
			}
			ent := &content.Entity{
				Type:       typ,
				ID:         slug,
				BaseID:     baseID,
				Lang:       lang,
				Title:      title,
				Route:      route,
				SourcePath: sourcePath,
				Fields:     make(map[string]any),
				Images:     make(map[string]*content.ImageAsset),
			}
			if fieldsJSON != "" {
				_ = json.Unmarshal([]byte(fieldsJSON), &ent.Fields)
			}
			if imagesJSON != "" {
				_ = json.Unmarshal([]byte(imagesJSON), &ent.Images)
			}
			out = append(out, AdminListRow{Entity: ent})
			if baseID != "" {
				if _, ok := seenBase[baseID]; !ok {
					seenBase[baseID] = struct{}{}
					baseIDs = append(baseIDs, baseID)
				}
			}
		}
		if err := rows.Close(); err != nil {
			return nil, 0, err
		}

		// Batch-load translation maps only for the returned page slice.
		if len(baseIDs) > 0 {
			var ph strings.Builder
			tArgs := make([]any, 0, len(baseIDs)+1)
			tArgs = append(tArgs, sc.Name)
			for i, bid := range baseIDs {
				if i > 0 {
					ph.WriteString(", ")
				}
				ph.WriteByte('?')
				tArgs = append(tArgs, bid)
			}
			tRows, err := idx.db.QueryContext(ctx,
				`SELECT base_id, lang, route FROM entities WHERE type = ? AND base_id IN (`+ph.String()+`)`,
				tArgs...,
			)
			if err == nil {
				transMap := make(map[string]map[string]string, len(baseIDs))
				for tRows.Next() {
					var bid, lang, route string
					if err := tRows.Scan(&bid, &lang, &route); err == nil {
						if transMap[bid] == nil {
							transMap[bid] = make(map[string]string)
						}
						transMap[bid][lang] = route
					}
				}
				_ = tRows.Close()
				for i := range out {
					bid := out[i].Entity.BaseID
					out[i].Translations = transMap[bid]
					out[i].Entity.Translations = transMap[bid]
				}
			}
		}
		return out, total, nil
	}

	q := strings.TrimSpace(query)
	if q == "" {
		return runQuery(false, false)
	}
	if ftsQ := buildFTS5Query(q); ftsQ != "" {
		rows, total, err := runQuery(true, false)
		if err != nil {
			return nil, 0, err
		}
		if total > 0 {
			return rows, total, nil
		}
	}
	// Fallback to LIKE for infix substring matches (e.g. "ophie" -> "Sophie")
	// or punctuation-only queries.
	return runQuery(false, true)
}
