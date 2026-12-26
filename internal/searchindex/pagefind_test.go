package searchindex

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"buddha-cms/internal/content"
	"buddha-cms/internal/media"
)

func TestScopesForKeys(t *testing.T) {
	site := &content.SiteData{
		Settings: content.SiteSettings{
			DefaultLanguage: "nl",
			Languages:       []string{"nl", "fr", "en"},
		},
	}
	schemas := []*content.Schema{
		{Name: "doctor", Search: content.SchemaSearchConfig{ScopedIndex: true}},
		{Name: "specialism", Search: content.SchemaSearchConfig{ScopedIndex: false}},
	}

	gotNames := func(scopes []Scope) []string {
		out := make([]string, len(scopes))
		for i, sc := range scopes {
			out[i] = sc.Name
		}
		return out
	}

	// Single doctor edit in nl -> only doctor-nl and global-nl
	docNL := ScopesForKeys([]string{"doctor-nl", "global-nl"}, schemas, site, "dist")
	wantDocNL := []string{"doctor-nl", "global-nl"}
	if !reflect.DeepEqual(gotNames(docNL), wantDocNL) {
		t.Fatalf("doctor-nl scopes = %v, want %v", gotNames(docNL), wantDocNL)
	}

	// Specialism has ScopedIndex=false -> only global-fr is emitted
	spFR := ScopesForKeys([]string{"specialism-fr", "global-fr"}, schemas, site, "dist")
	wantSpFR := []string{"global-fr"}
	if !reflect.DeepEqual(gotNames(spFR), wantSpFR) {
		t.Fatalf("specialism-fr scopes = %v, want %v", gotNames(spFR), wantSpFR)
	}

	// Media upload -> only media
	med := ScopesForKeys([]string{"media"}, schemas, site, "dist")
	wantMed := []string{"media"}
	if !reflect.DeepEqual(gotNames(med), wantMed) {
		t.Fatalf("media scopes = %v, want %v", gotNames(med), wantMed)
	}

	// Wildcard * -> all enabled scoped + all global + media
	all := ScopesForKeys([]string{"*"}, schemas, site, "dist")
	wantAll := []string{"doctor-en", "doctor-fr", "doctor-nl", "global-en", "global-fr", "global-nl", "media"}
	if !reflect.DeepEqual(gotNames(all), wantAll) {
		t.Fatalf("wildcard scopes = %v, want %v", gotNames(all), wantAll)
	}
}

func TestBuildManifestMediaScopeUsesProvidedItems(t *testing.T) {
	site := &content.SiteData{
		Settings: content.SiteSettings{
			DefaultLanguage: "nl",
			Languages:       []string{"nl"},
		},
	}
	items := []media.MediaItem{
		{
			Slug:     "brochure-hart",
			Alt:      "Hart brochure",
			Filename: "brochure-hart.pdf",
			MimeType: "application/pdf",
			Kind:     "document",
			Base:     "/static/uploads/brochure-hart-12345678",
			URL:      "/static/uploads/brochure-hart-12345678/brochure-hart.pdf",
		},
	}
	scopes := []Scope{
		{Name: "media", Type: "media", Lang: "nl", Output: filepath.Join("dist", "pagefind", "media")},
	}

	manifest, err := BuildManifest(scopes, site, items, nil, nil)
	if err != nil {
		t.Fatalf("BuildManifest failed: %v", err)
	}
	if len(manifest.Scopes) != 1 || len(manifest.Scopes[0].Records) != 1 {
		t.Fatalf("expected 1 media record, got %+v", manifest)
	}
	rec := manifest.Scopes[0].Records[0]
	if rec.URL != "/static/uploads/brochure-hart-12345678/brochure-hart.pdf" || rec.Meta["kind"] != "file" {
		t.Fatalf("unexpected media record: %+v", rec)
	}
}

func TestBuildManifestWithMediaDirIndexesReferencedDocsInGlobalOnly(t *testing.T) {
	mediaDir := t.TempDir()
	writeFile := func(rel, body string) {
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	writeFile("nl-only-1111aaaa/folder-nl.txt", "Bezoekuren afdeling cardiologie")
	writeFile("shared-2222bbbb/tarieven.csv", "Item,Prijs\nParking,2 euro\n")
	writeFile("orphan-3333cccc/unused.txt", "Niet gelinkt document geheim")

	pageSchema := &content.Schema{Name: "pages", Label: "Pages"}
	site := &content.SiteData{
		Settings: content.SiteSettings{
			DefaultLanguage: "nl",
			Languages:       []string{"nl", "fr"},
		},
		Schemas: []*content.Schema{pageSchema},
		EntityLists: map[string][]*content.Entity{
			"pages": {
				{
					Type:     "pages",
					ID:       "info-nl",
					Lang:     "nl",
					Route:    "/nl/info/",
					Title:    "Info NL",
					Markdown: "[NL](/static/media_lib/nl-only-1111aaaa/folder-nl.txt) [Shared](/static/media_lib/shared-2222bbbb/tarieven.csv)",
				},
				{
					Type:     "pages",
					ID:       "info-fr",
					Lang:     "fr",
					Route:    "/fr/info/",
					Title:    "Info FR",
					Markdown: "[Shared](/static/media_lib/shared-2222bbbb/tarieven.csv)",
				},
			},
		},
	}

	items := []media.MediaItem{
		{
			Slug:     "folder-nl",
			Alt:      "Folder NL",
			Filename: "folder-nl.txt",
			MimeType: "text/plain",
			Kind:     "file",
			Base:     "/static/media_lib/nl-only-1111aaaa",
			URL:      "/static/media_lib/nl-only-1111aaaa/folder-nl.txt",
		},
	}

	scopes := []Scope{
		{Name: "global-nl", Type: "global", Lang: "nl", Output: filepath.Join("dist", "pagefind", "global-nl")},
		{Name: "global-fr", Type: "global", Lang: "fr", Output: filepath.Join("dist", "pagefind", "global-fr")},
		{Name: "media", Type: "media", Lang: "nl", Output: filepath.Join("dist", "pagefind", "media")},
	}

	manifest, err := BuildManifestWithMediaDir(scopes, site, items, nil, nil, mediaDir)
	if err != nil {
		t.Fatalf("BuildManifestWithMediaDir failed: %v", err)
	}

	byScope := make(map[string][]CustomRecord, len(manifest.Scopes))
	for _, sc := range manifest.Scopes {
		byScope[sc.Name] = sc.Records
	}

	findByURL := func(recs []CustomRecord, url string) *CustomRecord {
		for i := range recs {
			if recs[i].URL == url {
				return &recs[i]
			}
		}
		return nil
	}

	// global-nl must contain both nl-only and shared docs, and NOT orphan
	nlDoc := findByURL(byScope["global-nl"], "/static/media_lib/nl-only-1111aaaa/folder-nl.txt")
	if nlDoc == nil || !strings.Contains(nlDoc.Content, "cardiologie") || nlDoc.Meta["type"] != "document" {
		t.Fatalf("expected nl-only document in global-nl, got %+v", nlDoc)
	}
	sharedNL := findByURL(byScope["global-nl"], "/static/media_lib/shared-2222bbbb/tarieven.csv")
	if sharedNL == nil || !strings.Contains(sharedNL.Content, "Parking") {
		t.Fatalf("expected shared document in global-nl, got %+v", sharedNL)
	}
	if orphan := findByURL(byScope["global-nl"], "/static/media_lib/orphan-3333cccc/unused.txt"); orphan != nil {
		t.Fatalf("orphan document must not be indexed in global-nl: %+v", orphan)
	}

	// global-fr must contain shared doc, and NOT nl-only doc
	if sharedFR := findByURL(byScope["global-fr"], "/static/media_lib/shared-2222bbbb/tarieven.csv"); sharedFR == nil {
		t.Fatalf("expected shared document in global-fr")
	}
	if nlInFR := findByURL(byScope["global-fr"], "/static/media_lib/nl-only-1111aaaa/folder-nl.txt"); nlInFR != nil {
		t.Fatalf("nl-only document should not appear in global-fr: %+v", nlInFR)
	}

	// media scope must NOT contain extracted document body text (public global search only)
	mediaRec := findByURL(byScope["media"], "/static/media_lib/nl-only-1111aaaa/folder-nl.txt")
	if mediaRec == nil {
		t.Fatalf("expected media record in media scope")
	}
	if strings.Contains(mediaRec.Content, "cardiologie") {
		t.Fatalf("media scope should remain metadata-only, got content: %q", mediaRec.Content)
	}
}

func TestSanitizedPagefindEnvExcludesSecrets(t *testing.T) {
	t.Setenv("GIT_TOKEN", "secret-git-token")
	t.Setenv("OIDC_SESSION_SECRET", "secret-oidc-session-key")

	env := sanitizedPagefindEnv()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "GIT_TOKEN") || strings.Contains(joined, "OIDC_SESSION_SECRET") {
		t.Fatalf("expected secrets excluded from Pagefind env, got: %q", joined)
	}
	for _, required := range []string{"PATH=", "HOME=/tmp", "TMPDIR=", "NODE_ENV=production"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("expected %q in sanitized Pagefind env, got: %q", required, joined)
		}
	}
}
