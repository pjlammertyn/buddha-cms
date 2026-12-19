package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIncrementalMediaSyncAndS3Upload(t *testing.T) {
	mediaDir := t.TempDir()
	staticOut := t.TempDir()

	// Seed unchanged and changed media files in repo media_lib/
	unchangedSrc := filepath.Join(mediaDir, "unchanged-11111111", "768w.webp")
	changedSrc := filepath.Join(mediaDir, "changed-22222222", "768w.webp")
	if err := os.MkdirAll(filepath.Dir(unchangedSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(changedSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unchangedSrc, []byte("old-webp"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(changedSrc, []byte("new-webp"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pre-populate staticOut/media_lib with unchanged file (simulating warm CI cache)
	unchangedDst := filepath.Join(staticOut, "media_lib", "unchanged-11111111", "768w.webp")
	if err := os.MkdirAll(filepath.Dir(unchangedDst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unchangedDst, []byte("old-webp"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Incremental sync with ONLY changed-22222222 and deleted removed-33333333
	copied, deleted, err := syncMediaToOutDir(
		mediaDir,
		staticOut,
		[]string{"content/pages/contact-nl.md", "media_lib/changed-22222222/768w.webp"},
		[]string{"media_lib/removed-33333333/768w.webp"},
	)
	if err != nil {
		t.Fatalf("syncMediaToOutDir failed: %v", err)
	}
	if len(copied) != 1 || copied[0] != "changed-22222222/768w.webp" {
		t.Fatalf("expected only changed media copied, got %+v", copied)
	}
	if len(deleted) != 1 || deleted[0] != "removed-33333333/768w.webp" {
		t.Fatalf("expected only removed media deleted, got %+v", deleted)
	}
	if _, err := os.Stat(filepath.Join(staticOut, "media_lib", "changed-22222222", "768w.webp")); err != nil {
		t.Fatalf("expected changed media copied to staticOut: %v", err)
	}

	// 2. Upload ONLY changed & deleted media to mock S3 bucket
	var putPaths, delPaths []string
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("Content-Type") != "image/webp" {
				t.Errorf("expected image/webp, got %q", r.Header.Get("Content-Type"))
			}
			putPaths = append(putPaths, r.URL.Path)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delPaths = append(delPaths, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer s3Srv.Close()

	cfg := MediaUploadConfig{
		Target:      "s3",
		S3Bucket:    "site-bucket",
		S3Region:    "eu-west-1",
		S3Endpoint:  s3Srv.URL,
		S3AccessKey: "AKIAEXAMPLE",
		S3SecretKey: "SECRETEXAMPLE",
		S3Prefix:    "static/media_lib",
	}
	uploader, err := cfg.BuildStorage()
	if err != nil {
		t.Fatalf("BuildStorage failed: %v", err)
	}

	up, rem, err := uploadChangedMedia(context.Background(), uploader, mediaDir, copied, deleted)
	if err != nil {
		t.Fatalf("uploadChangedMedia failed: %v", err)
	}
	if up != 1 || rem != 1 {
		t.Fatalf("expected uploaded=1 deleted=1, got uploaded=%d deleted=%d", up, rem)
	}
	if len(putPaths) != 1 || putPaths[0] != "/site-bucket/static/media_lib/changed-22222222/768w.webp" {
		t.Fatalf("unexpected S3 PUT paths: %+v", putPaths)
	}
	if len(delPaths) != 1 || delPaths[0] != "/site-bucket/static/media_lib/removed-33333333/768w.webp" {
		t.Fatalf("unexpected S3 DELETE paths: %+v", delPaths)
	}

	// 3. Markdown-only change should copy & upload 0 media files
	copied2, deleted2, err := syncMediaToOutDir(mediaDir, staticOut, []string{"content/pages/contact-nl.md"}, nil)
	if err != nil {
		t.Fatalf("markdown-only sync failed: %v", err)
	}
	if len(copied2) != 0 || len(deleted2) != 0 {
		t.Fatalf("expected 0 media changes for markdown-only edit, got copied=%+v deleted=%+v", copied2, deleted2)
	}
}
