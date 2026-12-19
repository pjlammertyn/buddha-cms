package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/content"
	"buddha-cms/internal/renderer"
)

func TestWriteRobotsAndIncrementalSitemap(t *testing.T) {
	files := map[string][]byte{
		"content/specialisms/cardiology-nl.md": []byte("---\nlang: nl\nurl: /specialismen/cardiologie\ntitle: Cardiologie\n---\n\nHart.\n"),
		"content/specialisms/pediatrics-nl.md": []byte("---\nlang: nl\nurl: /specialismen/pediatrie\ntitle: Pediatrie\n---\n\nKinderen.\n"),
		"content/doctors/dr-jan-nl.md":         []byte("---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\nspecialisms: [cardiology-nl]\n---\n\nBio NL.\n"),
		"content/doctors/dr-jan-fr.md":         []byte("---\nlang: fr\nurl: /fr/medecins/dr-jan\ntitle: Dr. Jan\nspecialisms: [cardiology-nl]\n---\n\nBio FR.\n"),
	}
	site, err := content.LoadFromFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	schemas := []*content.Schema{
		{Name: "doctor", Search: content.SchemaSearchConfig{ScopedIndex: true}},
		{Name: "specialism", Search: content.SchemaSearchConfig{ScopedIndex: true}},
	}

	outDir := t.TempDir()
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 2, 15, 30, 0, 0, time.UTC)

	// 1. Initial full build writes robots.txt, sitemap.xml, and .gz/.br variants
	dsFull := DirtySet{FullRebuild: true, Index: true}
	robotsW, sitemapW, err := writeRobotsAndSitemap(outDir, site, schemas, dsFull, nil, "https://clinic.example", t1)
	if err != nil {
		t.Fatalf("initial writeRobotsAndSitemap failed: %v", err)
	}
	if !robotsW || !sitemapW {
		t.Fatalf("expected both robots.txt and sitemap.xml to be written on initial build, got robots=%v sitemap=%v", robotsW, sitemapW)
	}

	robotsRaw, err := os.ReadFile(filepath.Join(outDir, "robots.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(robotsRaw), "Sitemap: https://clinic.example/sitemap.xml") {
		t.Fatalf("expected Sitemap directive in robots.txt, got:\n%s", string(robotsRaw))
	}
	for _, ext := range []string{".gz", ".br"} {
		if _, err := os.Stat(filepath.Join(outDir, "robots.txt"+ext)); err != nil {
			t.Fatalf("expected robots.txt%s to exist", ext)
		}
		if _, err := os.Stat(filepath.Join(outDir, "sitemap.xml"+ext)); err != nil {
			t.Fatalf("expected sitemap.xml%s to exist", ext)
		}
	}

	sitemapRaw1, err := os.ReadFile(filepath.Join(outDir, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sitemapRaw1), `hreflang="fr"`) || !strings.Contains(string(sitemapRaw1), "https://clinic.example/dokters/dr-jan/") {
		t.Fatalf("expected hreflang alternates and doctor URL in sitemap.xml, got:\n%s", string(sitemapRaw1))
	}

	// 2. Clean run (no dirty routes) skips rewriting both files
	dsClean := newDirtySet()
	robotsW, sitemapW, err = writeRobotsAndSitemap(outDir, site, schemas, dsClean, nil, "https://clinic.example", t2)
	if err != nil {
		t.Fatalf("clean writeRobotsAndSitemap failed: %v", err)
	}
	if robotsW || sitemapW {
		t.Fatalf("expected neither robots.txt nor sitemap.xml to be rewritten when clean, got robots=%v sitemap=%v", robotsW, sitemapW)
	}

	// 3. Incremental edit of dr-jan-nl updates dr-jan-nl lastmod to t2 while preserving pediatrics-nl lastmod at t1
	dsInc := newDirtySet()
	dsInc.MarkEntity("doctor", "dr-jan-nl")
	_, sitemapW, err = writeRobotsAndSitemap(outDir, site, schemas, dsInc, nil, "https://clinic.example", t2)
	if err != nil {
		t.Fatalf("incremental writeRobotsAndSitemap failed: %v", err)
	}
	if !sitemapW {
		t.Fatalf("expected sitemap.xml to be rewritten on incremental doctor change")
	}

	sitemapRaw2, err := os.ReadFile(filepath.Join(outDir, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	mods := renderer.ParseSitemapLastMods(sitemapRaw2)
	if got := mods["https://clinic.example/dokters/dr-jan/"]; got != t2.Format(time.RFC3339) {
		t.Fatalf("dirty doctor lastmod = %q, want %q", got, t2.Format(time.RFC3339))
	}
	if got := mods["https://clinic.example/specialismen/pediatrie/"]; got != t1.Format(time.RFC3339) {
		t.Fatalf("unchanged specialism lastmod = %q, want preserved %q", got, t1.Format(time.RFC3339))
	}
}
