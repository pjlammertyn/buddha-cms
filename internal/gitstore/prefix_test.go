package gitstore

import (
	"context"
	"testing"
)

func TestSitePrefixProviderRootLayout(t *testing.T) {
	ctx := context.Background()
	mem, err := NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	p := NewSitePrefixProvider(mem, "")

	// Save via canonical "site/..." path -> stored at repo root "content/..."
	if err := p.SaveFile(ctx, "draft", "site/content/pages/home-en.md", []byte("hello"), "seed"); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	if _, err := mem.GetFile(ctx, "draft", "content/pages/home-en.md"); err != nil {
		t.Fatalf("expected root-level file in underlying store: %v", err)
	}

	// Read via either "site/content/..." or "content/..." -> returns canonical "site/content/..."
	for _, query := range []string{"site/content/pages/home-en.md", "content/pages/home-en.md"} {
		fc, err := p.GetFile(ctx, "draft", query)
		if err != nil {
			t.Fatalf("GetFile(%q): %v", query, err)
		}
		if fc.Path != "site/content/pages/home-en.md" || string(fc.Content) != "hello" {
			t.Fatalf("GetFile(%q) got path=%q content=%q", query, fc.Path, string(fc.Content))
		}
	}

	// ListFiles maps both ways
	files, err := p.ListFiles(ctx, "draft", "site/content")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(files) != 1 || files[0] != "site/content/pages/home-en.md" {
		t.Fatalf("unexpected ListFiles result: %v", files)
	}

	// CompareBranches returns canonical "site/..." paths
	diff, err := p.CompareBranches(ctx, "live", "draft")
	if err != nil {
		t.Fatalf("CompareBranches: %v", err)
	}
	if len(diff.Files) != 1 || diff.Files[0].Path != "site/content/pages/home-en.md" {
		t.Fatalf("unexpected diff files: %+v", diff.Files)
	}

	// Empty path in ListFileHistory stays empty (used by latestBranchSHA)
	if _, err := p.ListFileHistory(ctx, "draft", "", 1); err != nil {
		t.Fatalf("ListFileHistory empty path: %v", err)
	}
}

func TestSitePrefixProviderLegacySitePrefix(t *testing.T) {
	ctx := context.Background()
	mem, err := NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	p := NewSitePrefixProvider(mem, "site")

	if err := p.SaveFile(ctx, "draft", "content/forms/contact.yaml", []byte("id: contact\n"), "seed"); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	if _, err := mem.GetFile(ctx, "draft", "site/content/forms/contact.yaml"); err != nil {
		t.Fatalf("expected site-prefixed file in underlying store: %v", err)
	}
	fc, err := p.GetFile(ctx, "draft", "site/content/forms/contact.yaml")
	if err != nil || fc.Path != "site/content/forms/contact.yaml" {
		t.Fatalf("GetFile got %+v, err=%v", fc, err)
	}
}
