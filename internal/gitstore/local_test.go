package gitstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalFSProviderReadWriteDiffPublish(t *testing.T) {
	root := t.TempDir()
	initialPath := filepath.Join(root, "content", "specialisms", "cardiology-nl.md")
	if err := os.MkdirAll(filepath.Dir(initialPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(initialPath, []byte("---\ntitle: Cardiologie\n---\n\nInit.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := NewLocalFSProvider(root, "live", "content", "schemas", "static", "components")
	if err != nil {
		t.Fatalf("NewLocalFSProvider failed: %v", err)
	}
	ctx := t.Context()

	// 1. SaveFile writes directly to disk under content/
	newDoc := []byte("---\ntitle: Dr. Jan\n---\n\nBio.\n")
	if err := store.SaveFile(ctx, "draft", "content/doctors/dr-jan-nl.md", newDoc, "cms: save"); err != nil {
		t.Fatalf("SaveFile failed: %v", err)
	}
	onDisk, err := os.ReadFile(filepath.Join(root, "content", "doctors", "dr-jan-nl.md"))
	if err != nil {
		t.Fatalf("expected file on disk: %v", err)
	}
	if string(onDisk) != string(newDoc) {
		t.Fatalf("unexpected disk content: %q", string(onDisk))
	}

	// 2. External disk edits are immediately visible via GetFile and ListFiles
	updated := []byte("---\ntitle: Cardiologie Updated\n---\n\nEdited on disk.\n")
	if err := os.WriteFile(initialPath, updated, 0o644); err != nil {
		t.Fatal(err)
	}
	fc, err := store.GetFile(ctx, "draft", "content/specialisms/cardiology-nl.md")
	if err != nil || string(fc.Content) != string(updated) {
		t.Fatalf("expected updated content from disk, got err=%v content=%q", err, string(fc.Content))
	}

	listed, err := store.ListFiles(ctx, "draft", "content/doctors")
	if err != nil || len(listed) != 1 || listed[0] != "content/doctors/dr-jan-nl.md" {
		t.Fatalf("unexpected ListFiles result: %v (err=%v)", listed, err)
	}

	// 3. CompareBranches shows added and modified files relative to Live snapshot
	diff, err := store.CompareBranches(ctx, "live", "draft")
	if err != nil {
		t.Fatalf("CompareBranches failed: %v", err)
	}
	if len(diff.Files) != 2 {
		t.Fatalf("expected 2 diff entries, got %+v", diff.Files)
	}

	// 4. CreateAndMergePR refreshes Live snapshot so diff becomes empty
	pr, err := store.CreateAndMergePR(ctx, "draft", "live", "Publish", "")
	if err != nil || !pr.Merged {
		t.Fatalf("CreateAndMergePR failed: pr=%+v err=%v", pr, err)
	}
	diff, err = store.CompareBranches(ctx, "live", "draft")
	if err != nil || len(diff.Files) != 0 {
		t.Fatalf("expected empty diff after publish, got %+v (err=%v)", diff, err)
	}

	// 5. CommitBatch deletes files on disk
	if err := store.CommitBatch(ctx, "draft", []BatchFile{{Path: "content/doctors/dr-jan-nl.md", Delete: true}}, "delete"); err != nil {
		t.Fatalf("CommitBatch delete failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "content", "doctors", "dr-jan-nl.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected file to be deleted on disk, err=%v", err)
	}
	if _, err := store.GetFile(ctx, "draft", "content/doctors/dr-jan-nl.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestLocalFSProviderRejectsPathTraversal(t *testing.T) {
	store, err := NewLocalFSProvider(t.TempDir(), "live", "content")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveFile(t.Context(), "draft", "../escape.md", []byte("nope"), "bad"); err == nil {
		t.Fatal("expected error for path traversal")
	}
}
