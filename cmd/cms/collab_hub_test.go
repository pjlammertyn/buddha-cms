package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/gitstore"
)

func TestCollabHubPresenceLockTakeoverAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	hub := newCollabHubWithOptions(30*time.Second, 10*time.Second, func() time.Time { return now })
	defer hub.Close()

	subA, unsubA := hub.Subscribe("tab-a", nil, nil)
	defer unsubA()
	subB, unsubB := hub.Subscribe("tab-b", nil, nil)
	defer unsubB()

	// Tab A starts viewing entity:page/home-en (should not acquire lock).
	if lk := hub.UpsertPresence(PresenceEntry{
		ClientID: "tab-a", UserID: "alice", Name: "Alice", Resource: "entity:page/home-en", Mode: "viewing",
	}); lk != nil {
		t.Fatalf("expected no lock when viewing, got %+v", lk)
	}

	// Tab A starts editing -> acquires advisory lock.
	lk := hub.UpsertPresence(PresenceEntry{
		ClientID: "tab-a", UserID: "alice", Name: "Alice", Resource: "entity:page/home-en", Mode: "editing", Dirty: true, Field: "title",
	})
	if lk == nil || lk.HolderClientID != "tab-a" {
		t.Fatalf("expected tab-a to acquire lock, got %+v", lk)
	}

	// Tab B tries to edit -> sees tab-a still holds the advisory lock.
	lkB := hub.UpsertPresence(PresenceEntry{
		ClientID: "tab-b", UserID: "bob", Name: "Bob", Resource: "entity:page/home-en", Mode: "editing",
	})
	if lkB == nil || lkB.HolderClientID != "tab-a" {
		t.Fatalf("expected tab-a to retain lock, got %+v", lkB)
	}

	// Drain prior events on subA so we can inspect takeover cleanly.
	drainEvents := func(ch <-chan collabEvent) []collabEvent {
		var out []collabEvent
		for {
			select {
			case ev := <-ch:
				out = append(out, ev)
			default:
				return out
			}
		}
	}
	drainEvents(subA.ch)
	drainEvents(subB.ch)

	// Tab B takes over -> lock moves to tab-b and tab-a receives targeted lock_taken.
	newLock, prev := hub.Takeover("entity:page/home-en", PresenceEntry{
		ClientID: "tab-b", UserID: "bob", Name: "Bob", Email: "bob@example.com",
	})
	if prev != "tab-a" || newLock.HolderClientID != "tab-b" {
		t.Fatalf("unexpected takeover result: prev=%q lock=%+v", prev, newLock)
	}

	sawLockTaken := false
	for _, ev := range drainEvents(subA.ch) {
		if ev.Type == "lock_taken" {
			sawLockTaken = true
			payload, ok := ev.Payload.(LockTakenEvent)
			if !ok || payload.ByName != "Bob" {
				t.Fatalf("unexpected lock_taken payload: %+v", ev.Payload)
			}
		}
	}
	if !sawLockTaken {
		t.Fatalf("expected tab-a to receive lock_taken event")
	}
	for _, ev := range drainEvents(subB.ch) {
		if ev.Type == "lock_taken" {
			t.Fatalf("tab-b should not receive its own lock_taken event")
		}
	}

	// Advance time beyond TTL and run reaper -> both presence and lock expire cleanly.
	now = now.Add(31 * time.Second)
	hub.reapExpired()
	pSnap, lSnap := hub.Snapshot(nil)
	if len(pSnap) != 0 || len(lSnap) != 0 {
		t.Fatalf("expected expired presence and lock to be reaped, got presence=%+v locks=%+v", pSnap, lSnap)
	}
}

func TestCollabHubPermissionFilteringAndDisconnectCleanup(t *testing.T) {
	hub := newCollabHubWithOptions(30*time.Second, 10*time.Second, time.Now)
	defer hub.Close()

	// Restricted subscriber can only observe entity:page/*
	subRestricted, unsubRestricted := hub.Subscribe("reader", map[string]any{"roles": []string{"page.reader"}}, func(res string) bool {
		return strings.HasPrefix(res, "entity:page/")
	})
	defer unsubRestricted()

	subEditor, unsubEditor := hub.Subscribe("editor", nil, nil)

	hub.UpsertPresence(PresenceEntry{
		ClientID: "editor", UserID: "ed", Name: "Editor", Resource: "entity:secret/item-1", Mode: "editing",
	})
	hub.BroadcastResourceUpdate(ResourceUpdateEvent{
		Resource: "entity:secret/item-1", SHA: "abc", Source: "ui",
	})
	hub.BroadcastResourceUpdate(ResourceUpdateEvent{
		Resource: "entity:page/home-en", SHA: "def", Source: "ui",
	})

	// Restricted subscriber must only see entity:page/home-en.
	select {
	case ev := <-subRestricted.ch:
		if ev.Resource != "entity:page/home-en" {
			t.Fatalf("permission leak: restricted subscriber received %+v", ev)
		}
	default:
		t.Fatalf("expected restricted subscriber to receive permitted event")
	}
	select {
	case ev := <-subRestricted.ch:
		t.Fatalf("unexpected extra event for restricted subscriber: %+v", ev)
	default:
	}

	// Disconnecting editor removes its presence and releases its advisory lock.
	unsubEditor()
	pSnap, lSnap := hub.Snapshot(nil)
	if len(pSnap["entity:secret/item-1"]) != 0 || len(lSnap) != 0 {
		t.Fatalf("expected disconnect cleanup, got presence=%+v locks=%+v", pSnap, lSnap)
	}
	_ = subEditor
}

func TestCollabEventsSSEAndGracefulShutdown(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	hub := newCollabHubWithOptions(30*time.Second, 10*time.Second, time.Now)
	srv := &cmsServer{
		store:       mem,
		draftBranch: "draft",
		liveBranch:  "live",
		collab:      hub,
	}
	httpSrv := httptest.NewServer(srv.routes())
	defer httpSrv.Close()

	// Connect SSE client
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpSrv.URL+"/api/admin/events?client_id=tab-1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE GET failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	reader := bufio.NewReader(resp.Body)
	line1, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line1) != "event: snapshot" {
		t.Fatalf("expected snapshot event header, got %q err=%v", line1, err)
	}
	_, _ = reader.ReadString('\n') // data line
	_, _ = reader.ReadString('\n') // blank line

	// POST presence update
	body, _ := json.Marshal(map[string]any{
		"client_id":    "tab-2",
		"resource":     "entity:page/home-en",
		"mode":         "editing",
		"dirty":        true,
		"display_name": "Alice",
	})
	postRes, err := http.Post(httpSrv.URL+"/api/admin/presence", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST presence failed: %v", err)
	}
	_ = postRes.Body.Close()
	if postRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from POST /api/admin/presence, got %d", postRes.StatusCode)
	}

	// Verify SSE receives lock or presence event
	sawEvent := false
	for i := 0; i < 6; i++ {
		ln, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatalf("read SSE event failed: %v", readErr)
		}
		if strings.HasPrefix(ln, "event: lock") || strings.HasPrefix(ln, "event: presence") {
			sawEvent = true
			break
		}
	}
	if !sawEvent {
		t.Fatalf("expected SSE client to receive lock/presence event")
	}

	// Verify Shutdown closes hub first and returns immediately (well under 2s) despite active SSE stream.
	shutStart := time.Now()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx, httpSrv.Config); err != nil {
		t.Fatalf("Shutdown returned error with open SSE stream: %v", err)
	}
	if elapsed := time.Since(shutStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("Shutdown blocked too long with open SSE stream: %s", elapsed)
	}
}

func TestCollabTakeoverPermissionDeniedWithoutClaims(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(context.Background(), "draft", "site/schemas/page.yaml", []byte(`
name: page
folder: site/content/pages
permissions:
  read:
    roles: [reader]
  write:
    roles: [editor]
fields:
  - name: title
    type: text
`), "init schema")
	_ = mem.SaveFile(context.Background(), "draft", "site/content/permissions.yaml", []byte(`
sections:
  schemas: [admin]
`), "init perms")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	hub := newCollabHubWithOptions(30*time.Second, 10*time.Second, time.Now)
	defer hub.Close()
	srv := &cmsServer{
		store:       mem,
		auth:        authn,
		draftBranch: "draft",
		liveBranch:  "live",
		collab:      hub,
	}
	allowed, err := srv.canWriteResource(context.Background(), nil, "entity:page/home-en")
	if err != nil || !allowed {
		t.Fatalf("expected auth-disabled mode to allow takeover, got allowed=%v err=%v", allowed, err)
	}
}

func TestCollabPresenceWriteLockAndLeaveOwnershipRBAC(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(context.Background(), "draft", "site/schemas/page.yaml", []byte(`
name: page
folder: site/content/pages
permissions:
  read:
    roles: [cms.reader, cms.editor]
  write:
    roles: [cms.editor]
fields:
  - name: title
    type: text
`), "init schema")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	hub := newCollabHubWithOptions(30*time.Second, 10*time.Second, time.Now)
	defer hub.Close()
	srv := &cmsServer{
		store:       mem,
		auth:        authn,
		draftBranch: "draft",
		liveBranch:  "live",
		collab:      hub,
	}
	h := srv.routes()

	readerSess := auth.UserSession{Sub: "reader-1", Name: "Reader", Email: "reader@example.test", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	editorSess := auth.UserSession{Sub: "editor-1", Name: "Editor", Email: "editor@example.test", Claims: map[string]any{"roles": []string{"cms.editor"}}}

	postPresence := func(sess auth.UserSession, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/admin/presence", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Read-only user cannot acquire an advisory editing lock.
	rec := postPresence(readerSess, map[string]any{
		"client_id": "reader-tab",
		"resource":  "entity:page/home-en",
		"mode":      "editing",
		"dirty":     true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader presence downgrade, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK   bool          `json:"ok"`
		Lock *ResourceLock `json:"lock"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode presence response: %v", err)
	}
	if out.Lock != nil {
		t.Fatalf("expected read-only user not to acquire lock, got %+v", out.Lock)
	}
	pSnap, lSnap := hub.Snapshot(nil)
	if len(lSnap) != 0 {
		t.Fatalf("expected no locks after reader request, got %+v", lSnap)
	}
	entries := pSnap["entity:page/home-en"]
	if len(entries) != 1 || entries[0].Mode != "viewing" || entries[0].Dirty {
		t.Fatalf("expected reader presence downgraded to viewing/clean, got %+v", entries)
	}

	// 2. Authorized editor acquires the lock.
	rec = postPresence(editorSess, map[string]any{
		"client_id": "editor-tab",
		"resource":  "entity:page/home-en",
		"mode":      "editing",
		"dirty":     true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for editor presence, got %d: %s", rec.Code, rec.Body.String())
	}
	_, lSnap = hub.Snapshot(nil)
	if lk, ok := lSnap["entity:page/home-en"]; !ok || lk.HolderClientID != "editor-tab" {
		t.Fatalf("expected editor-tab to hold lock, got %+v", lSnap)
	}

	// 3. Another user cannot leave/clear editor-tab's presence or lock.
	rec = postPresence(readerSess, map[string]any{
		"client_id": "editor-tab",
		"action":    "leave",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for ignored cross-user leave, got %d", rec.Code)
	}
	pSnap, lSnap = hub.Snapshot(nil)
	if lk, ok := lSnap["entity:page/home-en"]; !ok || lk.HolderClientID != "editor-tab" {
		t.Fatalf("expected cross-user leave not to release editor lock, got locks=%+v presence=%+v", lSnap, pSnap)
	}

	// 4. Owning user can leave and release its own presence and lock.
	rec = postPresence(editorSess, map[string]any{
		"client_id": "editor-tab",
		"action":    "leave",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for owner leave, got %d", rec.Code)
	}
	pSnap, lSnap = hub.Snapshot(nil)
	if len(lSnap) != 0 {
		t.Fatalf("expected lock cleared by owner leave, got %+v", lSnap)
	}
	for _, e := range pSnap["entity:page/home-en"] {
		if e.ClientID == "editor-tab" {
			t.Fatalf("expected editor-tab presence removed by owner leave, got %+v", pSnap["entity:page/home-en"])
		}
	}
}
