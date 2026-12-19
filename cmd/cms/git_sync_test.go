package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"buddha-cms/internal/gitstore"
)

func TestHydrateAssetDirsFromGit(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	if err := mem.SaveFile(ctx, "draft", "site/templates/layout.html", []byte("<html>v1</html>"), "seed"); err != nil {
		t.Fatalf("seed layout: %v", err)
	}
	if err := mem.SaveFile(ctx, "draft", "site/styles/themes/light.css", []byte("body { color: #111; }"), "seed"); err != nil {
		t.Fatalf("seed css: %v", err)
	}
	if err := mem.SaveFile(ctx, "draft", "site/static/favicon.ico", []byte("ico"), "seed"); err != nil {
		t.Fatalf("seed favicon: %v", err)
	}

	root := t.TempDir()

	// 1. Initial hydration writes all 3 files
	changed, err := hydrateAssetDirsFromGit(ctx, mem, "draft", root, gitHydratedAssetDirs)
	if err != nil {
		t.Fatalf("initial hydrate failed: %v", err)
	}
	if changed != 3 {
		t.Fatalf("expected 3 changed files on initial hydrate, got %d", changed)
	}

	// 2. Second hydration with no Git changes reports 0 changes
	changed, err = hydrateAssetDirsFromGit(ctx, mem, "draft", root, gitHydratedAssetDirs)
	if err != nil {
		t.Fatalf("noop hydrate failed: %v", err)
	}
	if changed != 0 {
		t.Fatalf("expected 0 changed files on noop hydrate, got %d", changed)
	}

	// 3. Updating a template in Git updates only that file on disk
	if err := mem.SaveFile(ctx, "draft", "site/templates/layout.html", []byte("<html>v2</html>"), "update"); err != nil {
		t.Fatalf("update layout: %v", err)
	}
	changed, err = hydrateAssetDirsFromGit(ctx, mem, "draft", root, gitHydratedAssetDirs)
	if err != nil {
		t.Fatalf("incremental hydrate failed: %v", err)
	}
	if changed != 1 {
		t.Fatalf("expected 1 changed file, got %d", changed)
	}
	got, err := os.ReadFile(filepath.Join(root, "site", "templates", "layout.html"))
	if err != nil || string(got) != "<html>v2</html>" {
		t.Fatalf("expected updated layout.html, got %q (err=%v)", string(got), err)
	}

	// 4. Deleting a file in Git removes the stale local file
	stalePath := filepath.Join(root, "site", "templates", "deleted.html")
	if err := os.WriteFile(stalePath, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale: %v", err)
	}
	changed, err = hydrateAssetDirsFromGit(ctx, mem, "draft", root, gitHydratedAssetDirs)
	if err != nil {
		t.Fatalf("cleanup hydrate failed: %v", err)
	}
	if changed != 1 {
		t.Fatalf("expected 1 deleted stale file, got %d", changed)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale file to be removed, stat err=%v", err)
	}
}
