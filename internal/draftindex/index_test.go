package draftindex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"buddha-cms/internal/content"
)

func testSchemas() []*content.Schema {
	return []*content.Schema{
		{
			Name:   "page",
			Label:  "Page",
			Folder: "site/content/pages",
			Sort:   content.SchemaSortConfig{Field: "title", Order: "asc"},
			Fields: []content.SchemaField{
				{Name: "title", Type: "text"},
			},
		},
		{
			Name:   "specialism",
			Label:  "Specialism",
			Folder: "site/content/specialisms",
			Sort:   content.SchemaSortConfig{Field: "title", Order: "asc"},
			Fields: []content.SchemaField{
				{Name: "title", Type: "text"},
			},
		},
		{
			Name:   "doctor",
			Label:  "Doctor",
			Folder: "site/content/doctors",
			Sort:   content.SchemaSortConfig{Field: "order", Order: "desc"},
			Fields: []content.SchemaField{
				{Name: "title", Type: "text"},
				{Name: "order", Type: "text"},
				{Name: "photo", Type: "image"},
				{Name: "specialisms", Type: "multiselect", Relation: "specialisms"},
				{Name: "colleagues", Type: "multiselect", Relation: "doctor"},
			},
		},
	}
}

func TestDraftIndexRebuildValidateUpsertDelete(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "draft-index.db")
	idx, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer idx.Close()

	var journalMode string
	if err := idx.db.QueryRowContext(ctx, `PRAGMA journal_mode;`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	schemas := testSchemas()
	files := map[string][]byte{
		"site/content/settings.yaml":            []byte("site_title: Clinic\ndefault_language: nl\nlanguages: [nl, fr, en]\n"),
		"site/content/pages/home-nl.md":         []byte("---\nlang: nl\ntitle: Home\nurl: /\n---\nRegular page body.\n"),
		"site/content/pages/search-nl.md":       []byte("---\nlang: nl\ntitle: Search\nurl: /zoeken/\n---\n:::component:search_page\nscope: global\n:::\n"),
		"site/content/specialisms/cardio.md":    []byte("---\nlang: nl\ntitle: Cardio Base\nurl: /specialismen/cardio-base/\n---\nBase\n"),
		"site/content/specialisms/cardio-fr.md": []byte("---\nlang: fr\ntitle: Cardiologie FR\nurl: /fr/specialites/cardio/\n---\nFR\n"),
		"site/content/doctors/dr-jan-nl.md":     []byte("---\nlang: nl\ntitle: Dr. Jan\norder: \"10\"\nurl: /dokters/jan/\nspecialisms: [cardio]\n---\nJan bio.\n"),
		"site/content/doctors/dr-jan-fr.md":     []byte("---\nlang: fr\ntitle: Dr. Jan FR\norder: \"10\"\nurl: /fr/medecins/jan/\nspecialisms: [cardio]\n---\nJan FR bio.\n"),
	}
	schemaFiles := map[string][]byte{
		"site/schemas/page.yaml":       []byte("name: page\nlabel: Page\nfolder: site/content/pages\nfields:\n  - name: title\n    type: text\n"),
		"site/schemas/specialism.yaml": []byte("name: specialism\nlabel: Specialism\nfolder: site/content/specialisms\nfields:\n  - name: title\n    type: text\n"),
		"site/schemas/doctor.yaml":     []byte("name: doctor\nlabel: Doctor\nfolder: site/content/doctors\nsort:\n  field: order\n  order: desc\nfields:\n  - name: title\n    type: text\n  - name: order\n    type: text\n  - name: photo\n    type: image\n  - name: specialisms\n    type: multiselect\n    relation: specialisms\n  - name: colleagues\n    type: multiselect\n    relation: doctor\n"),
	}

	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}
	if err := idx.Rebuild(ctx, site, files, schemaFiles, "sha-init"); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if got := idx.GetLastSyncedSHA(ctx); got != "sha-init" {
		t.Fatalf("expected last_synced_sha 'sha-init', got %q", got)
	}
	if !idx.HasData(ctx) {
		t.Fatalf("expected HasData() == true")
	}

	// Metadata load strips non-component Markdown but retains :::component: pages.
	metaSite, _, _, err := idx.LoadSiteDataMetadata(ctx)
	if err != nil {
		t.Fatalf("LoadSiteDataMetadata: %v", err)
	}
	if got := metaSite.Entities["page"]["home-nl"].Markdown; got != "" {
		t.Fatalf("expected non-component page markdown stripped, got %q", got)
	}
	if got := metaSite.Entities["page"]["search-nl"].Markdown; !strings.Contains(got, ":::component:search_page") {
		t.Fatalf("expected component page markdown retained, got %q", got)
	}
	if got, ok, err := idx.GetMarkdownBody(ctx, "doctor", "dr-jan-nl"); err != nil || !ok || !strings.Contains(got, "Jan bio.") {
		t.Fatalf("expected lazy body for dr-jan-nl, got %q ok=%v err=%v", got, ok, err)
	}

	// Duplicate route fails; same-entity update via alias path succeeds.
	if _, err := idx.ValidateEntityUpsert(ctx, "site/content/doctors/dr-dup-nl.md", []byte("---\nlang: nl\ntitle: Dup\nurl: /dokters/jan/\n---\n"), schemas[2], schemas); err == nil || !strings.Contains(err.Error(), "duplicate route") {
		t.Fatalf("expected duplicate route error, got %v", err)
	}
	if _, err := idx.ValidateEntityUpsert(ctx, "content/doctors/dr-jan-nl.md", []byte("---\nlang: nl\ntitle: Dr. Jan v2\norder: \"10\"\nurl: /dokters/jan/\nspecialisms: [cardio]\n---\nUpdated\n"), schemas[2], schemas); err != nil {
		t.Fatalf("expected same-entity alias upsert to succeed, got %v", err)
	}

	// Broken relation fails; self-referencing new entity succeeds.
	if _, err := idx.ValidateEntityUpsert(ctx, "site/content/doctors/dr-bad-nl.md", []byte("---\nlang: nl\ntitle: Bad\nurl: /dokters/bad/\nspecialisms: [missing]\n---\n"), schemas[2], schemas); err == nil || !strings.Contains(err.Error(), "broken relation") {
		t.Fatalf("expected broken relation error, got %v", err)
	}
	selfRaw := []byte("---\nlang: nl\ntitle: Dr. Self\norder: \"5\"\nurl: /dokters/self/\nspecialisms: [cardio]\ncolleagues: [dr-self]\n---\nSelf bio.\n")
	selfEnt, err := idx.ValidateEntityUpsert(ctx, "site/content/doctors/dr-self-nl.md", selfRaw, schemas[2], schemas)
	if err != nil {
		t.Fatalf("expected self-reference validate to succeed, got %v", err)
	}
	if err := idx.UpsertEntity(ctx, selfEnt, selfRaw, schemas[2], schemas); err != nil {
		t.Fatalf("UpsertEntity self: %v", err)
	}

	// Shadow localized specialism "cardio" -> "cardio-nl" and verify NL doctors re-point.
	cardioNLRaw := []byte("---\nlang: nl\ntitle: Cardiologie NL\nurl: /specialismen/cardio/\n---\nNL\n")
	cardioNLEnt, err := idx.ValidateEntityUpsert(ctx, "site/content/specialisms/cardio-nl.md", cardioNLRaw, schemas[1], schemas)
	if err != nil {
		t.Fatalf("Validate cardio-nl: %v", err)
	}
	if err := idx.UpsertEntity(ctx, cardioNLEnt, cardioNLRaw, schemas[1], schemas); err != nil {
		t.Fatalf("UpsertEntity cardio-nl: %v", err)
	}
	refsNL, err := idx.FindIncomingReferences(ctx, "specialism", "cardio-nl")
	if err != nil {
		t.Fatalf("FindIncomingReferences cardio-nl: %v", err)
	}
	if !reflect.DeepEqual(refsNL, []string{"doctor/dr-jan-nl", "doctor/dr-self-nl"}) {
		t.Fatalf("expected NL doctors pointing to cardio-nl, got %v", refsNL)
	}

	// Deleting cardio-nl reverts NL doctors to cardio fallback.
	deleted, err := idx.DeleteEntity(ctx, "site/content/specialisms/cardio-nl.md", schemas)
	if err != nil || !deleted {
		t.Fatalf("DeleteEntity cardio-nl: deleted=%v err=%v", deleted, err)
	}
	refsBase, err := idx.FindIncomingReferences(ctx, "specialism", "cardio")
	if err != nil {
		t.Fatalf("FindIncomingReferences cardio: %v", err)
	}
	if !reflect.DeepEqual(refsBase, []string{"doctor/dr-jan-fr", "doctor/dr-jan-nl", "doctor/dr-self-nl"}) {
		t.Fatalf("expected all 3 doctors reverted to cardio, got %v", refsBase)
	}

	// Deleting base cardio with no fallback fails with broken relation.
	if _, err := idx.DeleteEntity(ctx, "site/content/specialisms/cardio.md", schemas); err == nil || !strings.Contains(err.Error(), "broken relation") {
		t.Fatalf("expected broken relation error deleting referenced cardio, got %v", err)
	}
}

func TestDraftIndexQueryAdminEntityListPaginationAndFTS5(t *testing.T) {
	ctx := context.Background()
	idx, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer idx.Close()

	schemas := testSchemas()
	files := map[string][]byte{
		"site/content/settings.yaml": []byte("site_title: Clinic\ndefault_language: nl\nlanguages: [nl, fr]\n"),
	}
	for i := 1; i <= 25; i++ {
		name := fmt.Sprintf("Doc %02d", i)
		if i == 7 {
			name = "Dr. Sophie Peeters"
		}
		files[fmt.Sprintf("site/content/doctors/doc-%02d-nl.md", i)] = []byte(fmt.Sprintf("---\nlang: nl\ntitle: %s\norder: \"%02d\"\nurl: /dokters/doc-%02d/\n---\nNL %d\n", name, i, i, i))
		files[fmt.Sprintf("site/content/doctors/doc-%02d-fr.md", i)] = []byte(fmt.Sprintf("---\nlang: fr\ntitle: %s FR\norder: \"%02d\"\nurl: /fr/medecins/doc-%02d/\n---\nFR %d\n", name, i, i, i))
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}
	if err := idx.Rebuild(ctx, site, files, nil, "sha-1"); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	// Page 1, size 5, order desc -> doc-25..doc-21, preferring nl.
	rows, total, err := idx.QueryAdminEntityList(ctx, schemas[2], "nl", "", 1, 5)
	if err != nil {
		t.Fatalf("QueryAdminEntityList page 1: %v", err)
	}
	if total != 25 || len(rows) != 5 {
		t.Fatalf("expected total=25 len=5, got total=%d len=%d", total, len(rows))
	}
	if rows[0].Entity.ID != "doc-25-nl" || rows[4].Entity.ID != "doc-21-nl" {
		t.Fatalf("unexpected desc sort order: first=%s last=%s", rows[0].Entity.ID, rows[4].Entity.ID)
	}
	if rows[0].Translations["nl"] != "/dokters/doc-25/" || rows[0].Translations["fr"] != "/fr/medecins/doc-25/" {
		t.Fatalf("expected translation map populated, got %+v", rows[0].Translations)
	}

	// FTS5 search.
	rows, total, err = idx.QueryAdminEntityList(ctx, schemas[2], "nl", "sophie", 1, 10)
	if err != nil || total != 1 || rows[0].Entity.ID != "doc-07-nl" {
		t.Fatalf("expected FTS5 match doc-07-nl, got total=%d rows=%+v err=%v", total, rows, err)
	}

	// Substring fallback ("ophie").
	rows, total, err = idx.QueryAdminEntityList(ctx, schemas[2], "nl", "ophie", 1, 10)
	if err != nil || total != 1 || rows[0].Entity.ID != "doc-07-nl" {
		t.Fatalf("expected LIKE fallback match doc-07-nl, got total=%d rows=%+v err=%v", total, rows, err)
	}

	// Hostile FTS5 syntax must not error.
	if _, _, err := idx.QueryAdminEntityList(ctx, schemas[2], "nl", `"foo" OR (bar)*: NEAR/3`, 1, 10); err != nil {
		t.Fatalf("expected sanitized query not to error, got %v", err)
	}
}

func TestDraftIndexFindIncomingReferencesAndMediaUsages(t *testing.T) {
	ctx := context.Background()
	idx, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer idx.Close()

	schemas := testSchemas()
	files := map[string][]byte{
		"site/content/settings.yaml": []byte("site_title: Clinic\nseo_og_image: /static/media_lib/og-banner-11223344/800w.webp\ndefault_language: nl\nlanguages: [nl]\n"),
		"site/content/doctors/dr-jan-nl.md": []byte(`---
lang: nl
title: Dr. Jan
url: /dokters/jan/
photo:
  base: /static/media_lib/dr-jan-aabbccdd
  widths: [400, 800]
  alt: Dr. Jan
---

Download [brochure](/static/media_lib/clinic-guide-55667788/clinic-guide.pdf).
`),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}
	if err := idx.Rebuild(ctx, site, files, nil, "sha-1"); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	check := func(needle, wantPath string) {
		t.Helper()
		refs, err := idx.FindMediaUsages(ctx, []string{needle})
		if err != nil {
			t.Fatalf("FindMediaUsages(%q): %v", needle, err)
		}
		if len(refs) != 1 || refs[0].SourcePath != wantPath {
			t.Fatalf("FindMediaUsages(%q): got %+v, want %s", needle, refs, wantPath)
		}
	}
	check("dr-jan-aabbccdd", "site/content/doctors/dr-jan-nl.md")
	check("/static/media_lib/clinic-guide-55667788", "site/content/doctors/dr-jan-nl.md")
	check("og-banner-11223344", "site/content/settings.yaml")

	// Updating entity clears old media ref.
	updatedRaw := []byte("---\nlang: nl\ntitle: Dr. Jan\nurl: /dokters/jan/\n---\nNo media.\n")
	ent, err := idx.ValidateEntityUpsert(ctx, "site/content/doctors/dr-jan-nl.md", updatedRaw, schemas[2], schemas)
	if err != nil {
		t.Fatalf("ValidateEntityUpsert: %v", err)
	}
	if err := idx.UpsertEntity(ctx, ent, updatedRaw, schemas[2], schemas); err != nil {
		t.Fatalf("UpsertEntity: %v", err)
	}
	if refs, err := idx.FindMediaUsages(ctx, []string{"dr-jan-aabbccdd"}); err != nil || len(refs) != 0 {
		t.Fatalf("expected old media ref cleared, got %+v (err=%v)", refs, err)
	}
}

func TestDraftIndexConcurrentReadWriteRace(t *testing.T) {
	ctx := context.Background()
	idx, err := Open(filepath.Join(t.TempDir(), "race.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer idx.Close()

	schemas := testSchemas()
	files := map[string][]byte{
		"site/content/pages/home-nl.md": []byte("---\nlang: nl\ntitle: Home\nurl: /\n---\nHome body.\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}
	if err := idx.Rebuild(ctx, site, files, nil, "sha-1"); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			raw := []byte(fmt.Sprintf("---\nlang: nl\ntitle: Temp %d\nurl: /temp/\n---\nBody %d\n", i, i))
			ent, err := idx.ValidateEntityUpsert(ctx, "site/content/pages/temp-nl.md", raw, schemas[0], schemas)
			if err != nil {
				t.Errorf("ValidateEntityUpsert: %v", err)
				return
			}
			if err := idx.UpsertEntity(ctx, ent, raw, schemas[0], schemas); err != nil {
				t.Errorf("UpsertEntity: %v", err)
				return
			}
			if i%2 == 1 {
				_, _ = idx.DeleteEntity(ctx, "site/content/pages/temp-nl.md", schemas)
			}
		}
	}()

	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				_, _, _ = idx.QueryAdminEntityList(ctx, schemas[0], "nl", "home", 1, 10)
				_, _, _ = idx.GetMarkdownBody(ctx, "page", "home-nl")
				_, _ = idx.FindMediaUsages(ctx, []string{"unused-asset"})
			}
		}()
	}
	wg.Wait()
}

func BenchmarkDraftIndexSQLite(b *testing.B) {
	ctx := context.Background()
	idx, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer idx.Close()

	schemas := testSchemas()
	files := make(map[string][]byte, 5001)
	files["site/content/settings.yaml"] = []byte("site_title: Bench\ndefault_language: nl\nlanguages: [nl]\n")
	for i := 0; i < 4000; i++ {
		files[fmt.Sprintf("site/content/pages/page-%04d-nl.md", i)] = []byte(fmt.Sprintf("---\nlang: nl\ntitle: Page %04d\nurl: /p-%04d/\n---\nBody text for page %d.\n", i, i, i))
	}
	for i := 0; i < 1000; i++ {
		files[fmt.Sprintf("site/content/doctors/doc-%04d-nl.md", i)] = []byte(fmt.Sprintf("---\nlang: nl\ntitle: Doctor %04d\norder: \"%04d\"\nurl: /d-%04d/\n---\nBio text for doctor %d with /static/media_lib/doc-%04d-12345678/400w.webp\n", i, i, i, i, i))
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		b.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}
	if err := idx.Rebuild(ctx, site, files, nil, "sha-bench"); err != nil {
		b.Fatalf("Rebuild: %v", err)
	}

	rawUpdate := []byte("---\nlang: nl\ntitle: Doctor 0100 Updated\norder: \"0100\"\nurl: /d-0100/\n---\nUpdated bio.\n")

	b.Run("ValidateEntityUpsert", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := idx.ValidateEntityUpsert(ctx, "site/content/doctors/doc-0100-nl.md", rawUpdate, schemas[2], schemas); err != nil {
				b.Fatalf("ValidateEntityUpsert: %v", err)
			}
		}
	})
	b.Run("QueryAdminEntityListPage1", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, _, err := idx.QueryAdminEntityList(ctx, schemas[0], "nl", "", 1, 20); err != nil {
				b.Fatalf("QueryAdminEntityList: %v", err)
			}
		}
	})
	b.Run("QueryAdminEntityListFTS5", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, _, err := idx.QueryAdminEntityList(ctx, schemas[2], "nl", "doctor 0500", 1, 20); err != nil {
				b.Fatalf("QueryAdminEntityList FTS5: %v", err)
			}
		}
	})
	b.Run("FindMediaUsages", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := idx.FindMediaUsages(ctx, []string{"doc-0750-12345678"}); err != nil {
				b.Fatalf("FindMediaUsages: %v", err)
			}
		}
	})
	b.Run("GetMarkdownBody", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, _, err := idx.GetMarkdownBody(ctx, "page", "page-2500-nl"); err != nil {
				b.Fatalf("GetMarkdownBody: %v", err)
			}
		}
	})
}

func TestDraftIndexPermissionsAndSymlinkRejection(t *testing.T) {
	base := t.TempDir()
	dbDir := filepath.Join(base, "private-cache")
	dbPath := filepath.Join(dbDir, "draft-index.db")

	idx, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer idx.Close()

	dirInfo, err := os.Stat(dbDir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected dir mode 0700, got %04o", perm)
	}
	fileInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected db file mode 0600, got %04o", perm)
	}

	target := filepath.Join(base, "target.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	linkPath := filepath.Join(base, "link.db")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Open(linkPath); err == nil {
		t.Fatal("expected Open to reject symlink DB path")
	}
}
