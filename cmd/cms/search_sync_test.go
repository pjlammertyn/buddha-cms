package main

import (
	"context"
	"errors"
	"net"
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

func TestSearchRebuilderShutdownDrainsInFlightAndFlushesPending(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var calls [][]string

	rb := newSearchRebuilder(t.TempDir(), 30*time.Millisecond, func(_ context.Context, keys []string) error {
		mu.Lock()
		calls = append(calls, keys)
		isFirst := len(calls) == 1
		mu.Unlock()
		if isFirst {
			close(firstStarted)
			<-releaseFirst
		}
		return nil
	})

	rb.Schedule("doctor-nl")
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first flush to start")
	}

	// Schedule another scope while the first flush is still in flight.
	rb.Schedule("media")

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownDone <- rb.Shutdown(ctx)
	}()

	// Shutdown must wait for the in-flight flush before returning.
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned early before in-flight flush completed: %v", err)
	case <-time.After(80 * time.Millisecond):
	}

	close(releaseFirst)

	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Shutdown")
	}

	// Scheduling after Shutdown must be ignored.
	rb.Schedule("after-shutdown")
	time.Sleep(60 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected 2 calls (in-flight + pending flush), got %d: %v", len(calls), calls)
	}
	if !reflect.DeepEqual(calls[0], []string{"doctor-nl"}) || !reflect.DeepEqual(calls[1], []string{"media"}) {
		t.Fatalf("unexpected rebuild sequence: %v", calls)
	}
}

func TestCMSGracefulShutdownDrainsHTTPViteAndGitSync(t *testing.T) {
	reqStarted := make(chan struct{})
	reqRelease := make(chan struct{})
	viteStarted := make(chan struct{})
	viteRelease := make(chan struct{})

	srv := &cmsServer{
		viteBuildFn: func(_ context.Context) error {
			close(viteStarted)
			<-viteRelease
			return nil
		},
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	httpSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(reqStarted)
			<-reqRelease
			w.WriteHeader(http.StatusOK)
		}),
	}
	go func() {
		_ = httpSrv.Serve(ln)
	}()

	respCh := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/save")
		if err != nil {
			respCh <- -1
			return
		}
		_ = resp.Body.Close()
		respCh <- resp.StatusCode
	}()

	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP request to start")
	}

	if !srv.triggerFrontendRebuild() {
		t.Fatal("expected triggerFrontendRebuild to start")
	}
	select {
	case <-viteStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Vite rebuild to start")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownDone <- srv.Shutdown(ctx, httpSrv)
	}()

	// Shutdown must wait while HTTP save and Vite rebuild are active.
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned early while HTTP and Vite were active: %v", err)
	case <-time.After(60 * time.Millisecond):
	}

	close(reqRelease)
	select {
	case code := <-respCh:
		if code != http.StatusOK {
			t.Fatalf("expected in-flight HTTP request to finish with 200, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP response")
	}

	// Shutdown must still wait for the in-flight Vite rebuild.
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned early while Vite rebuild was active: %v", err)
	case <-time.After(60 * time.Millisecond):
	}

	close(viteRelease)
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Shutdown")
	}

	if srv.triggerFrontendRebuild() {
		t.Fatal("expected triggerFrontendRebuild to return false after Shutdown")
	}
}

func TestCMSGracefulShutdownRespectsContextTimeout(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	srv := &cmsServer{}
	if !srv.startBackgroundTask(func() {
		close(started)
		<-release
	}) {
		t.Fatal("expected startBackgroundTask to succeed")
	}
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := srv.Shutdown(ctx, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}
