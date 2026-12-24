package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/gitstore"
)

type failingPRProvider struct {
	gitstore.Provider
	mu            sync.Mutex
	failNextMerge bool
	mergeErr      error
	mergeCalls    int
	lastAuthor    gitstore.CommitAuthor
	lastTitle     string
	lastBody      string
}

func (f *failingPRProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*gitstore.PullRequest, error) {
	f.mu.Lock()
	f.mergeCalls++
	f.lastAuthor = gitstore.AuthorFromContext(ctx, "", "")
	f.lastTitle = title
	f.lastBody = body
	shouldFail := f.failNextMerge
	err := f.mergeErr
	f.mu.Unlock()
	if shouldFail {
		if err == nil {
			err = errors.New("simulated merge conflict")
		}
		return nil, err
	}
	return f.Provider.CreateAndMergePR(ctx, sourceBranch, targetBranch, title, body)
}

func (f *failingPRProvider) stats() (calls int, author gitstore.CommitAuthor, title, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mergeCalls, f.lastAuthor, f.lastTitle, f.lastBody
}

func (f *failingPRProvider) setFail(fail bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNextMerge = fail
	f.mergeErr = err
}

func TestReviewScheduleCRUDAndDiffFiltering(t *testing.T) {
	srv := newTestCMSServer(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }
	h := srv.routes()

	// 1. Initial state is inactive.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/schedule", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET initial schedule failed: %d %s", rec.Code, rec.Body.String())
	}
	var sched PublishSchedule
	if err := json.Unmarshal(rec.Body.Bytes(), &sched); err != nil {
		t.Fatalf("decode initial schedule: %v", err)
	}
	if sched.Active {
		t.Fatalf("expected inactive initial schedule, got %+v", sched)
	}

	future1 := now.Add(2 * time.Hour).Format(time.RFC3339)
	future2 := now.Add(4 * time.Hour).Format(time.RFC3339)
	past := now.Add(-10 * time.Minute).Format(time.RFC3339)

	// 2. Reject scheduling when there are no pending changes.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+future1+`"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no diff, got %d: %s", rec.Code, rec.Body.String())
	}

	// Seed a pending content edit on draft.
	if err := srv.store.SaveFile(t.Context(), "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan Scheduled\n---\n\nBio.\n"), "edit"); err != nil {
		t.Fatalf("seed draft edit: %v", err)
	}

	// 3. Reject invalid and past timestamps.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"invalid_json", `{`},
		{"missing_time", `{}`},
		{"bad_format", `{"publish_at":"not-a-time"}`},
		{"past_time", `{"publish_at":"` + past + `"}`},
		{"title_too_long", `{"publish_at":"` + future1 + `","title":"` + strings.Repeat("a", 201) + `"}`},
		{"body_too_long", `{"publish_at":"` + future1 + `","body":"` + strings.Repeat("b", 4001) + `"}`},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(tc.body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d: %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 4. Create valid schedule.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+future1+`","title":"Release 1","body":"Evening deploy"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST schedule failed: %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sched); err != nil {
		t.Fatalf("decode saved schedule: %v", err)
	}
	if !sched.Active || sched.Status != "scheduled" || sched.PublishAt != future1 || sched.Title != "Release 1" || sched.Body != "Evening deploy" {
		t.Fatalf("unexpected saved schedule: %+v", sched)
	}

	// 5. Hidden from /api/review/diff.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/diff", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET diff failed: %d: %s", rec.Code, rec.Body.String())
	}
	var diff gitstore.BranchDiff
	if err := json.Unmarshal(rec.Body.Bytes(), &diff); err != nil {
		t.Fatalf("decode diff: %v", err)
	}
	for _, f := range diff.Files {
		if isPublishScheduleFile(f.Path) {
			t.Fatalf("publish-schedule.yaml leaked into /api/review/diff: %+v", diff.Files)
		}
	}

	// 6. Protected from /api/review/revert (explicit path & all: true) and /api/admin/history.
	for _, p := range []string{"site/content/publish-schedule.yaml", "content/publish-schedule.yaml"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"paths":["`+p+`"]}`)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("revert %s: expected 403, got %d: %s", p, rec.Code, rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/history?path=site/content/publish-schedule.yaml", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("history publish-schedule.yaml: expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"all":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("revert all failed: %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := srv.store.GetFile(t.Context(), "draft", publishSchedulePrimaryPath); err != nil {
		t.Fatalf("expected publish-schedule.yaml to survive revert all, got err=%v", err)
	}

	// Re-seed edit so reschedule passes pending-diff check.
	_ = srv.store.SaveFile(t.Context(), "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan Rescheduled\n---\n\nBio.\n"), "edit 2")

	// 7. Reschedule updates timestamp & title.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+future2+`","title":"Release 2"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("reschedule failed: %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sched); err != nil {
		t.Fatalf("decode rescheduled: %v", err)
	}
	if !sched.Active || sched.PublishAt != future2 || sched.Title != "Release 2" {
		t.Fatalf("unexpected rescheduled state: %+v", sched)
	}

	// 8. Cancel removes file and resets status.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/review/schedule", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE schedule failed: %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := srv.store.GetFile(t.Context(), "draft", publishSchedulePrimaryPath); !errors.Is(err, gitstore.ErrNotFound) {
		t.Fatalf("expected schedule file deleted after cancel, got err=%v", err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/schedule", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &sched); err != nil {
		t.Fatalf("decode cancelled schedule: %v", err)
	}
	if sched.Active {
		t.Fatalf("expected inactive after cancel, got %+v", sched)
	}
}

func TestPublishSchedulerExecutesWhenDue(t *testing.T) {
	srv := newTestCMSServer(t)
	spy := &failingPRProvider{Provider: srv.store}
	srv.store = spy

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn

	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }

	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte("publish:\n  allow:\n    roles: [cms.admin]\n"), "seed perms")
	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan Live Soon\n---\n\nUpdated.\n"), "edit")

	dueAt := now.Add(30 * time.Minute).Format(time.RFC3339)
	req := httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+dueAt+`","title":"Scheduled Release","body":"Go live notes"}`))
	req.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(req, auth.UserSession{
		Sub:    "u1",
		Name:   "Alice Editor",
		Email:  "alice@example.com",
		Claims: map[string]any{"roles": []string{"cms.admin"}},
	})
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST schedule failed: %d: %s", rec.Code, rec.Body.String())
	}

	// Before due time -> does not publish.
	now = now.Add(15 * time.Minute)
	if pr, ran, err := srv.checkAndExecuteScheduledPublish(ctx); err != nil || ran || pr != nil {
		t.Fatalf("expected no execution before due time, got pr=%v ran=%v err=%v", pr, ran, err)
	}

	// At/after due time -> merges and cleans up schedule file on both draft and live.
	now = now.Add(20 * time.Minute)
	pr, ran, err := srv.checkAndExecuteScheduledPublish(ctx)
	if err != nil || !ran || pr == nil {
		t.Fatalf("expected scheduled publish to execute, got pr=%v ran=%v err=%v", pr, ran, err)
	}

	calls, author, title, body := spy.stats()
	if calls != 1 {
		t.Fatalf("expected 1 CreateAndMergePR call, got %d", calls)
	}
	if author.Email != "alice@example.com" || author.Name != "Alice Editor" {
		t.Fatalf("expected author attribution from scheduler, got %+v", author)
	}
	if title != "Scheduled Release" || !strings.Contains(body, "Go live notes") || !strings.Contains(body, "alice@example.com") {
		t.Fatalf("unexpected PR title/body: title=%q body=%q", title, body)
	}

	liveFC, err := srv.store.GetFile(ctx, "live", "content/doctors/dr-jan.md")
	if err != nil || !strings.Contains(string(liveFC.Content), "Dr. Jan Live Soon") {
		t.Fatalf("expected merged content on live, got err=%v content=%q", err, string(liveFC.Content))
	}
	for _, br := range []string{"draft", "live"} {
		if _, err := srv.store.GetFile(ctx, br, publishSchedulePrimaryPath); !errors.Is(err, gitstore.ErrNotFound) {
			t.Fatalf("expected %s to have no publish-schedule.yaml, got err=%v", br, err)
		}
	}
}

func TestPublishSchedulerClearsWhenNoPendingChanges(t *testing.T) {
	srv := newTestCMSServer(t)
	spy := &failingPRProvider{Provider: srv.store}
	srv.store = spy

	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }
	ctx := t.Context()

	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Temp Change\n---\n"), "edit")
	dueAt := now.Add(10 * time.Minute).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+dueAt+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST schedule failed: %d: %s", rec.Code, rec.Body.String())
	}

	// Revert content before due time.
	rec = httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"all":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("revert all failed: %d: %s", rec.Code, rec.Body.String())
	}

	now = now.Add(15 * time.Minute)
	if pr, ran, err := srv.checkAndExecuteScheduledPublish(ctx); err != nil || ran || pr != nil {
		t.Fatalf("expected clear without merge, got pr=%v ran=%v err=%v", pr, ran, err)
	}
	if calls, _, _, _ := spy.stats(); calls != 0 {
		t.Fatalf("expected 0 merge calls, got %d", calls)
	}
	if _, err := srv.store.GetFile(ctx, "draft", publishSchedulePrimaryPath); !errors.Is(err, gitstore.ErrNotFound) {
		t.Fatalf("expected schedule file cleared, got err=%v", err)
	}
}

func TestPublishSchedulerRecordsFailureWithoutRetryLoop(t *testing.T) {
	srv := newTestCMSServer(t)
	spy := &failingPRProvider{Provider: srv.store}
	spy.setFail(true, errors.New("branch protection blocked merge"))
	srv.store = spy

	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }
	ctx := t.Context()

	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Failing Merge\n---\n"), "edit")
	dueAt := now.Add(5 * time.Minute).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+dueAt+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST schedule failed: %d: %s", rec.Code, rec.Body.String())
	}

	now = now.Add(10 * time.Minute)
	if _, ran, err := srv.checkAndExecuteScheduledPublish(ctx); err == nil || ran {
		t.Fatalf("expected merge error, got ran=%v err=%v", ran, err)
	}

	sched, _, _, err := srv.loadPublishSchedule(ctx)
	if err != nil {
		t.Fatalf("loadPublishSchedule: %v", err)
	}
	if sched.Active || sched.Status != "failed" || !strings.Contains(sched.LastError, "branch protection blocked merge") {
		t.Fatalf("unexpected failed schedule state: %+v", sched)
	}

	// Second tick must NOT retry automatically.
	if _, ran, err := srv.checkAndExecuteScheduledPublish(ctx); err != nil || ran {
		t.Fatalf("expected no retry on subsequent tick, got ran=%v err=%v", ran, err)
	}
	if calls, _, _, _ := spy.stats(); calls != 1 {
		t.Fatalf("expected exactly 1 merge attempt, got %d", calls)
	}

	// Rescheduling clears the error state.
	newDue := now.Add(1 * time.Hour).Format(time.RFC3339)
	rec = httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+newDue+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("reschedule failed: %d: %s", rec.Code, rec.Body.String())
	}
	var updated PublishSchedule
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated: %v", err)
	}
	if !updated.Active || updated.Status != "scheduled" || updated.LastError != "" {
		t.Fatalf("expected error cleared on reschedule, got %+v", updated)
	}
}

func TestManualPublishClearsActiveScheduleAndRestoresOnError(t *testing.T) {
	srv := newTestCMSServer(t)
	spy := &failingPRProvider{Provider: srv.store}
	srv.store = spy

	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }
	ctx := t.Context()

	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Manual Publish Test\n---\n"), "edit")
	dueAt := now.Add(2 * time.Hour).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+dueAt+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST schedule failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 1. Failing manual publish restores active schedule.
	spy.setFail(true, errors.New("manual merge failed"))
	rec = httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/publish", strings.NewReader(`{}`)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed manual publish, got %d: %s", rec.Code, rec.Body.String())
	}
	sched, _, _, err := srv.loadPublishSchedule(ctx)
	if err != nil || !sched.Active || sched.PublishAt != dueAt {
		t.Fatalf("expected schedule restored after failed manual publish, got sched=%+v err=%v", sched, err)
	}

	// 2. Successful manual publish deletes schedule file from both draft and live.
	spy.setFail(false, nil)
	rec = httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/publish", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on manual publish, got %d: %s", rec.Code, rec.Body.String())
	}
	for _, br := range []string{"draft", "live"} {
		if _, err := srv.store.GetFile(ctx, br, publishSchedulePrimaryPath); !errors.Is(err, gitstore.ErrNotFound) {
			t.Fatalf("expected %s to have no publish-schedule.yaml after manual publish, got err=%v", br, err)
		}
	}
}

func TestReviewScheduleOIDCRBACFailClosed(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }
	future := now.Add(1 * time.Hour).Format(time.RFC3339)

	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: RBAC Edit\n---\n"), "edit")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = authn
	h := srv.routes()

	adminSess := auth.UserSession{Sub: "a1", Email: "admin@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}}
	editorSess := auth.UserSession{Sub: "e1", Email: "editor@example.com", Claims: map[string]any{"roles": []string{"cms.editor"}}}

	do := func(sess auth.UserSession, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Missing permissions.yaml -> POST/DELETE fail closed with 403, GET allowed for signed-in user.
	if rec := do(adminSess, http.MethodGet, "/api/review/schedule", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET schedule should be allowed for signed-in user, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(adminSess, http.MethodPost, "/api/review/schedule", `{"publish_at":"`+future+`"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("POST schedule missing perms: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(adminSess, http.MethodDelete, "/api/review/schedule", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE schedule missing perms: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte("publish:\n  allow:\n    roles: [cms.admin]\n"), "seed perms")

	// Non-publish role -> 403.
	if rec := do(editorSess, http.MethodPost, "/api/review/schedule", `{"publish_at":"`+future+`"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("POST schedule editor: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(editorSess, http.MethodDelete, "/api/review/schedule", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE schedule editor: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Publish role -> 200.
	if rec := do(adminSess, http.MethodPost, "/api/review/schedule", `{"publish_at":"`+future+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("POST schedule admin: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(adminSess, http.MethodDelete, "/api/review/schedule", ""); rec.Code != http.StatusOK {
		t.Fatalf("DELETE schedule admin: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPublishSchedulerLoopGracefulShutdown(t *testing.T) {
	srv := newTestCMSServer(t)
	var mu sync.Mutex
	cur := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Loop Published\n---\n"), "edit")
	dueAt := cur.Add(1 * time.Second).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+dueAt+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST schedule failed: %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	cur = cur.Add(2 * time.Second)
	mu.Unlock()

	srv.startPublishSchedulerLoop(ctx, 15*time.Millisecond)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fc, err := srv.store.GetFile(ctx, "live", "content/doctors/dr-jan.md")
		if err == nil && strings.Contains(string(fc.Content), "Loop Published") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	fc, err := srv.store.GetFile(ctx, "live", "content/doctors/dr-jan.md")
	if err != nil || !strings.Contains(string(fc.Content), "Loop Published") {
		t.Fatalf("expected scheduler loop to publish due content to live, got err=%v", err)
	}

	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx, nil); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}

func TestPublishScheduleAbsentAndEmptyRobustness(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	srv.clockNow = func() time.Time { return now }
	h := srv.routes()

	assertInactive := func(label string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/schedule", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: GET schedule expected 200, got %d: %s", label, rec.Code, rec.Body.String())
		}
		var sched PublishSchedule
		if err := json.Unmarshal(rec.Body.Bytes(), &sched); err != nil {
			t.Fatalf("%s: decode schedule: %v", label, err)
		}
		if sched.Active {
			t.Fatalf("%s: expected inactive schedule, got %+v", label, sched)
		}
		if pr, ran, err := srv.checkAndExecuteScheduledPublish(ctx); err != nil || ran || pr != nil {
			t.Fatalf("%s: expected no-op scheduler tick, got pr=%v ran=%v err=%v", label, pr, ran, err)
		}
	}

	// 1. Absent file.
	assertInactive("absent")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/review/schedule", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("absent DELETE expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Empty (0-byte) file.
	if err := srv.store.SaveFile(ctx, "draft", publishSchedulePrimaryPath, []byte(""), "seed empty schedule"); err != nil {
		t.Fatalf("seed empty: %v", err)
	}
	assertInactive("empty")

	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Overwrite Empty\n---\n"), "edit")
	future := now.Add(1 * time.Hour).Format(time.RFC3339)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/schedule", strings.NewReader(`{"publish_at":"`+future+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST over empty file expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Comments-only and inactive example file survive manual publish and stay hidden from diff.
	if err := srv.store.SaveFile(ctx, "draft", publishSchedulePrimaryPath, []byte("# comment only\n"), "comments only"); err != nil {
		t.Fatalf("seed comments-only: %v", err)
	}
	assertInactive("comments-only")

	exampleYAML := []byte("# Example schedule\nactive: false\n")
	if err := srv.store.SaveFile(ctx, "draft", publishSchedulePrimaryPath, exampleYAML, "seed inactive example"); err != nil {
		t.Fatalf("seed inactive example: %v", err)
	}
	assertInactive("inactive-example")

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/diff", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET diff expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var diff gitstore.BranchDiff
	if err := json.Unmarshal(rec.Body.Bytes(), &diff); err != nil {
		t.Fatalf("decode diff: %v", err)
	}
	for _, f := range diff.Files {
		if isPublishScheduleFile(f.Path) {
			t.Fatalf("expected inactive example schedule hidden from diff, got %+v", diff.Files)
		}
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/review/publish", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("manual publish with inactive example expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	fc, err := srv.store.GetFile(ctx, "draft", publishSchedulePrimaryPath)
	if err != nil || string(fc.Content) != string(exampleYAML) {
		t.Fatalf("expected inactive example file preserved after manual publish, got err=%v content=%q", err, string(fc.Content))
	}
}
