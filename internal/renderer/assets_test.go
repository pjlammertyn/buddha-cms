package renderer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestAssetManifestAndIslandPreloads(t *testing.T) {
	tmpDir := t.TempDir()
	viteDir := filepath.Join(tmpDir, ".vite")
	if err := os.MkdirAll(viteDir, 0o755); err != nil {
		t.Fatal(err)
	}

	manifestJSON := `{
  "_preload-helper-11111111.js": {
    "file": "assets/preload-helper-11111111.js",
    "name": "preload-helper"
  },
  "_cms-markdown-renderer-22222222.js": {
    "file": "assets/cms-markdown-renderer-22222222.js",
    "name": "cms-markdown-renderer",
    "isDynamicEntry": true,
    "imports": ["_preload-helper-11111111.js"]
  },
  "src/components/cms-search-results.ts": {
    "file": "assets/cms-search-results-33333333.js",
    "name": "cms-search-results",
    "isDynamicEntry": true,
    "imports": ["_preload-helper-11111111.js", "src/main.ts"]
  },
  "src/main.ts": {
    "file": "assets/main-44444444.js",
    "name": "main",
    "isEntry": true,
    "imports": ["_preload-helper-11111111.js"],
    "css": ["assets/main-55555555.css"]
  },
  "src/admin.ts": {
    "file": "assets/admin-66666666.js",
    "name": "admin",
    "isEntry": true,
    "imports": ["_preload-helper-11111111.js"],
    "css": ["assets/admin-77777777.css"]
  },
  "src/styles/search.css": {
    "file": "assets/search-88888888.css",
    "name": "search",
    "isEntry": true
  }
}`
	if err := os.WriteFile(filepath.Join(viteDir, "manifest.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	if err := r.SetAssetManifest(tmpDir); err != nil {
		t.Fatalf("SetAssetManifest failed: %v", err)
	}

	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"site/content/settings.yaml": []byte("site_title: Test Hospital\nlanguages: [nl]\ndefault_language: nl\n"),
		"site/content/pages/zoeken-nl.md": []byte(
			"---\nlang: nl\nurl: /zoeken/\ntitle: Zoeken\n---\n\n:::component:search_page\nscope: global\n:::\n",
		),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	// Search page should emit hashed main CSS/JS, page scoped CSS, search-page + cms-pagination component CSS, and preload cms-search-results + shared chunk
	searchOut, err := r.RenderEntity(site, site.Entities["page"]["zoeken-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity(zoeken-nl) failed: %v", err)
	}
	searchHTML := string(searchOut)
	for _, expected := range []string{
		`/styles/themes/light.css`,
		`<link rel="stylesheet" href="/styles/themes/dark.css" media="(prefers-color-scheme: dark)">`,
		`/styles/components/cms-pagination.css`,
		`/styles/components/search-page.css`,
		`<style data-scoped>`,
		`<script type="module" src="/static/assets/main-44444444.js"></script>`,
		`<link rel="modulepreload" href="/static/assets/main-44444444.js">`,
		`<link rel="modulepreload" href="/static/assets/preload-helper-11111111.js">`,
		`<link rel="modulepreload" href="/static/assets/cms-search-results-33333333.js">`,
	} {
		if !strings.Contains(searchHTML, expected) {
			t.Fatalf("expected %q in searchHTML, got:\n%s", expected, searchHTML)
		}
	}
	if strings.Contains(searchHTML, "cms-markdown-renderer-22222222.js") {
		t.Fatal("did not expect cms-markdown-renderer preload on search page")
	}

	// Admin page should emit hashed admin CSS/JS and preload shared chunk
	adminOut, err := r.RenderAdminDashboard(site, nil, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminDashboard failed: %v", err)
	}
	adminHTML := string(adminOut)
	for _, expected := range []string{
		`/styles/themes/light.css`,
		`/static/assets/admin-77777777.css`,
		`<script type="module" src="/static/assets/admin-66666666.js"></script>`,
		`<link rel="modulepreload" href="/static/assets/admin-66666666.js">`,
		`<link rel="modulepreload" href="/static/assets/preload-helper-11111111.js">`,
	} {
		if !strings.Contains(adminHTML, expected) {
			t.Fatalf("expected %q in adminHTML, got:\n%s", expected, adminHTML)
		}
	}
}

func TestAssetManifestImportMapScoping(t *testing.T) {
	tmpDir := t.TempDir()
	viteDir := filepath.Join(tmpDir, ".vite")
	if err := os.MkdirAll(viteDir, 0o755); err != nil {
		t.Fatal(err)
	}

	manifestJSON := `{
  "_lit-runtime-aaaaaaaa.js": {
    "file": "assets/lit-runtime-aaaaaaaa.js",
    "name": "lit-runtime"
  },
  "src/components/cms-search/cms-search.ts": {
    "file": "assets/cms-search-bbbbbbbb.js",
    "name": "cms-search",
    "isDynamicEntry": true,
    "imports": ["_lit-runtime-aaaaaaaa.js"]
  },
  "src/main.ts": {
    "file": "assets/main-cccccccc.js",
    "name": "main",
    "isEntry": true,
    "dynamicImports": ["src/components/cms-search/cms-search.ts"]
  },
  "node_modules/@jsquash/webp/codec/enc/webp_enc.js": {
    "file": "assets/webp_enc-dddddddd.js",
    "name": "webp_enc",
    "isDynamicEntry": true
  },
  "src/admin.ts": {
    "file": "assets/admin-eeeeeeee.js",
    "name": "admin",
    "isEntry": true,
    "imports": ["_lit-runtime-aaaaaaaa.js"],
    "dynamicImports": ["node_modules/@jsquash/webp/codec/enc/webp_enc.js"]
  }
}`
	importMapJSON := `{
  "imports": {
    "@app/admin": "/static/assets/admin-eeeeeeee.js",
    "@app/cms-search": "/static/assets/cms-search-bbbbbbbb.js",
    "@app/lit-runtime": "/static/assets/lit-runtime-aaaaaaaa.js",
    "@app/main": "/static/assets/main-cccccccc.js",
    "@app/webp_enc": "/static/assets/webp_enc-dddddddd.js"
  }
}`
	if err := os.WriteFile(filepath.Join(viteDir, "manifest.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(viteDir, "importmap.json"), []byte(importMapJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	if err := r.SetAssetManifest(tmpDir); err != nil {
		t.Fatalf("SetAssetManifest failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"site/content/settings.yaml":    []byte("site_title: Test Hospital\nlanguages: [nl]\ndefault_language: nl\n"),
		"site/content/pages/home-nl.md": []byte("---\nlang: nl\nurl: /home/\ntitle: Home\n---\n\nStatic content.\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	pubOut, err := r.RenderEntity(site, site.Entities["page"]["home-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity(home-nl) failed: %v", err)
	}
	pubHTML := string(pubOut)
	imIdx := strings.Index(pubHTML, `<script type="importmap">`)
	modIdx := strings.Index(pubHTML, `<script type="module"`)
	if imIdx < 0 || modIdx < 0 || imIdx > modIdx {
		t.Fatalf("expected <script type=\"importmap\"> before <script type=\"module\">, imIdx=%d modIdx=%d\n%s", imIdx, modIdx, pubHTML)
	}
	if !strings.Contains(pubHTML, `"@app/lit-runtime":"/static/assets/lit-runtime-aaaaaaaa.js"`) {
		t.Fatalf("expected public importmap to include @app/lit-runtime, got:\n%s", pubHTML)
	}
	if strings.Contains(pubHTML, `"@app/admin"`) || strings.Contains(pubHTML, `"@app/webp_enc"`) {
		t.Fatalf("expected public importmap to exclude admin-only chunks, got:\n%s", pubHTML)
	}

	adminOut, err := r.RenderAdminDashboard(site, nil, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminDashboard failed: %v", err)
	}
	adminHTML := string(adminOut)
	adminIMIdx := strings.Index(adminHTML, `<script type="importmap">`)
	adminPreIdx := strings.Index(adminHTML, `<link rel="modulepreload"`)
	if adminIMIdx < 0 || adminPreIdx < 0 || adminIMIdx > adminPreIdx {
		t.Fatalf("expected admin <script type=\"importmap\"> before modulepreload, adminIMIdx=%d adminPreIdx=%d", adminIMIdx, adminPreIdx)
	}
	if !strings.Contains(adminHTML, `"@app/webp_enc":"/static/assets/webp_enc-dddddddd.js"`) {
		t.Fatalf("expected admin importmap to include @app/webp_enc, got:\n%s", adminHTML)
	}
	if strings.Contains(adminHTML, `"@app/cms-search"`) {
		t.Fatalf("expected admin importmap to exclude public-only chunks, got:\n%s", adminHTML)
	}
}
