package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"buddha-cms/internal/content"
)

func TestEntitySearchScopes(t *testing.T) {
	doctorSchema := &content.Schema{Name: "doctor", Folder: "content/doctors", Search: content.SchemaSearchConfig{ScopedIndex: true}}
	specSchema := &content.Schema{Name: "specialism", Folder: "content/specialisms", Search: content.SchemaSearchConfig{ScopedIndex: true}}
	pageSchema := &content.Schema{Name: "page", Folder: "content/pages", Search: content.SchemaSearchConfig{ScopedIndex: false}}
	settingsSchema := &content.Schema{Name: "settings", Folder: "content", Singleton: true}

	tests := []struct {
		sc   *content.Schema
		slug string
		lang string
		want []string
	}{
		{doctorSchema, "dr-jan-peeters-nl", "nl", []string{"doctor-nl", "global-nl"}},
		{doctorSchema, "dr-jan-peeters-fr", "", []string{"doctor-fr", "global-fr"}},
		{specSchema, "cardiology-en", "en", []string{"specialism-en", "global-en"}},
		{specSchema, "cardiology", "", []string{"specialism-*", "global-*"}},
		{pageSchema, "bereikbaarheid-nl", "nl", []string{"global-nl"}},
		{settingsSchema, "site", "", []string{"global-*"}},
	}

	for _, tc := range tests {
		got := entitySearchScopes(tc.sc, tc.slug, tc.lang)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("entitySearchScopes(%q, %q, %q) = %v, want %v", tc.sc.Name, tc.slug, tc.lang, got, tc.want)
		}
	}
}

func TestSearchRebuilderDebouncesAndCoalesces(t *testing.T) {
	var mu sync.Mutex
	var calls [][]string
	done := make(chan struct{}, 1)

	rb := newSearchRebuilder(t.TempDir(), 40*time.Millisecond, func(_ context.Context, keys []string) error {
		mu.Lock()
		calls = append(calls, keys)
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	})
	defer rb.Stop()

	// Fire multiple rapid edits within the debounce window
	rb.Schedule("doctor-nl", "global-nl")
	rb.Schedule("media")
	rb.Schedule("doctor-nl")

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for debounced search rebuild")
	}

	// Ensure no duplicate extra invocation fires
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("expected 1 coalesced rebuild call, got %d: %v", len(calls), calls)
	}
	want := []string{"doctor-nl", "global-nl", "media"}
	if !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("coalesced scopes = %v, want %v", calls[0], want)
	}
}

func TestHandleAdminSearchRebuildEndpoint(t *testing.T) {
	var gotKeys []string
	srv := &cmsServer{
		pagefindOutDir: t.TempDir(),
	}
	srv.searchSync = newSearchRebuilder(srv.pagefindOutDir, 50*time.Millisecond, func(_ context.Context, keys []string) error {
		gotKeys = keys
		return nil
	})
	defer srv.searchSync.Stop()

	req := httptest.NewRequest(http.MethodPost, "/api/admin/search/rebuild?scopes=media,doctor-nl", nil)
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	want := []string{"doctor-nl", "media"}
	if !reflect.DeepEqual(gotKeys, want) {
		t.Fatalf("rebuild keys = %v, want %v", gotKeys, want)
	}
}
