package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
)

func TestAdminFormsCRUDAndLiveResultsProxy(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}

	// Mock Live /api server asserting secret headers
	var gotAuth, gotSecret, gotLastPath, gotDeletedPath string
	liveMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotSecret = r.Header.Get("X-Form-Results-Secret")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/form-results/forms":
			_, _ = w.Write([]byte(`{"ok":true,"forms":[{"form_id":"contact","form_title":"Contact","count":2,"latest_created_at":"2026-12-17T10:00:00Z"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/form-results":
			gotLastPath = r.URL.RequestURI()
			_, _ = w.Write([]byte(`{"ok":true,"total":1,"limit":50,"offset":0,"items":[{"id":7,"reference_id":"FRM-20261217-ABC123","form_id":"contact","form_title":"Contact","data":{"name":"=CMD|'/C calc'!A0","email":"jan@example.be"},"source_page":"/contact/","lang":"nl","created_at":"2026-12-17T10:00:00Z"}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/form-results/7":
			gotDeletedPath = r.URL.Path
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"ok":false,"error":"not found"}`))
		}
	}))
	defer liveMock.Close()

	srv := &cmsServer{
		store:         mem,
		draftBranch:   "draft",
		liveBranch:    "live",
		liveAPIURL:    liveMock.URL,
		liveAPISecret: "live-shared-secret",
	}
	h := srv.routes()

	// 1. Save a generic form definition to Draft
	formPayload, _ := json.Marshal(forms.Form{
		ID:          "stage-aanvraag",
		Title:       "Stage aanvragen",
		SubmitLabel: "Verstuur aanvraag",
		Fields: []forms.Field{
			{Name: "full_name", Label: "Naam", Type: "text", Required: true},
			{Name: "email", Label: "E-mail", Type: "email", Required: true},
		},
	})
	saveReq := httptest.NewRequest(http.MethodPost, "/api/admin/forms/stage-aanvraag", bytes.NewReader(formPayload))
	saveRec := httptest.NewRecorder()
	h.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving form, got %d: %s", saveRec.Code, saveRec.Body.String())
	}

	// 2. List & Get form from Draft
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/admin/forms", nil))
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "stage-aanvraag") || !strings.Contains(listRec.Body.String(), `"live_configured":true`) {
		t.Fatalf("unexpected list forms response: %d %s", listRec.Code, listRec.Body.String())
	}

	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/admin/forms/stage-aanvraag", nil))
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "Verstuur aanvraag") {
		t.Fatalf("unexpected get form response: %d %s", getRec.Code, getRec.Body.String())
	}

	// 3. Delete form from Draft
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/admin/forms/stage-aanvraag", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting form, got %d: %s", delRec.Code, delRec.Body.String())
	}

	// 4. Proxy Live form results forms + list + delete
	resFormsRec := httptest.NewRecorder()
	h.ServeHTTP(resFormsRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results/forms", nil))
	if resFormsRec.Code != http.StatusOK || !strings.Contains(resFormsRec.Body.String(), "contact") {
		t.Fatalf("expected 200 for Live forms list, got %d: %s", resFormsRec.Code, resFormsRec.Body.String())
	}
	if gotAuth != "Bearer live-shared-secret" || gotSecret != "live-shared-secret" {
		t.Fatalf("expected server-side auth headers, got auth=%q secret=%q", gotAuth, gotSecret)
	}

	resListRec := httptest.NewRecorder()
	h.ServeHTTP(resListRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results?form_id=contact&q=jan", nil))
	if resListRec.Code != http.StatusOK || gotLastPath != "/api/form-results?form_id=contact&q=jan" {
		t.Fatalf("unexpected Live results proxy: code=%d path=%q body=%s", resListRec.Code, gotLastPath, resListRec.Body.String())
	}

	// 5. CSV export escapes formula-injection payloads
	expRec := httptest.NewRecorder()
	h.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results/export?form_id=contact", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for CSV export, got %d: %s", expRec.Code, expRec.Body.String())
	}
	if !strings.Contains(expRec.Body.String(), "'=CMD|'/C calc'!A0") {
		t.Fatalf("expected CSV formula escaping, got:\n%s", expRec.Body.String())
	}

	// 6. Delete submission proxies cleanly
	resDelRec := httptest.NewRecorder()
	h.ServeHTTP(resDelRec, httptest.NewRequest(http.MethodDelete, "/api/admin/form-results/7", nil))
	if resDelRec.Code != http.StatusOK || gotDeletedPath != "/api/form-results/7" {
		t.Fatalf("expected DELETE proxy to /api/form-results/7, got code=%d path=%q", resDelRec.Code, gotDeletedPath)
	}

	// 7. Unconfigured LIVE_API_URL returns clean 503
	srv.liveAPIURL = ""
	unconfRec := httptest.NewRecorder()
	h.ServeHTTP(unconfRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results", nil))
	if unconfRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when LIVE_API_URL unset, got %d: %s", unconfRec.Code, unconfRec.Body.String())
	}
}

func TestAdminFormResultsDraftSourceAndIsolation(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}

	var liveHits int
	liveMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		liveHits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer liveMock.Close()

	var draftAuth, draftSecret, draftLastPath, draftDeletedPath string
	draftMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		draftAuth = r.Header.Get("Authorization")
		draftSecret = r.Header.Get("X-Form-Results-Secret")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/form-results/forms":
			_, _ = w.Write([]byte(`{"ok":true,"forms":[{"form_id":"contact","form_title":"Contact Draft","count":1,"latest_created_at":"2026-12-17T12:00:00Z"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/form-results":
			draftLastPath = r.URL.RequestURI()
			_, _ = w.Write([]byte(`{"ok":true,"total":1,"limit":50,"offset":0,"items":[{"id":9,"reference_id":"FRM-20261217-DRF009","form_id":"contact","form_title":"Contact Draft","data":{"name":"Test Draft"},"source_page":"/contact/","lang":"nl","created_at":"2026-12-17T12:00:00Z"}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/form-results/9":
			draftDeletedPath = r.URL.Path
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"ok":false,"error":"not found"}`))
		}
	}))
	defer draftMock.Close()

	srv := &cmsServer{
		store:          mem,
		draftBranch:    "draft",
		liveBranch:     "live",
		liveAPIURL:     liveMock.URL,
		liveAPISecret:  "live-secret",
		siteAPIURL:     draftMock.URL,
		draftAPISecret: "draft-secret",
	}
	h := srv.routes()

	// 1. /api/admin/forms reports both live_configured/draft_configured and hostnames
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/admin/forms", nil))
	if listRec.Code != http.StatusOK ||
		!strings.Contains(listRec.Body.String(), `"live_configured":true`) ||
		!strings.Contains(listRec.Body.String(), `"draft_configured":true`) ||
		!strings.Contains(listRec.Body.String(), `"live_api_host":"`) ||
		!strings.Contains(listRec.Body.String(), `"draft_api_host":"`) {
		t.Fatalf("unexpected /api/admin/forms status metadata: %d %s", listRec.Code, listRec.Body.String())
	}

	// 2. source=draft routes forms, list, export, delete to draftMock with draft-secret only
	formsRec := httptest.NewRecorder()
	h.ServeHTTP(formsRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results/forms?source=draft", nil))
	if formsRec.Code != http.StatusOK || !strings.Contains(formsRec.Body.String(), "Contact Draft") {
		t.Fatalf("expected 200 from Draft forms list, got %d: %s", formsRec.Code, formsRec.Body.String())
	}
	if draftAuth != "Bearer draft-secret" || draftSecret != "draft-secret" {
		t.Fatalf("expected draft-secret headers, got auth=%q secret=%q", draftAuth, draftSecret)
	}

	listResRec := httptest.NewRecorder()
	h.ServeHTTP(listResRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results?source=draft&form_id=contact", nil))
	if listResRec.Code != http.StatusOK || draftLastPath != "/api/form-results?form_id=contact" || !strings.Contains(listResRec.Body.String(), "FRM-20261217-DRF009") {
		t.Fatalf("unexpected Draft results response: code=%d path=%q body=%s", listResRec.Code, draftLastPath, listResRec.Body.String())
	}

	expRec := httptest.NewRecorder()
	h.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results/export?source=draft&form_id=contact", nil))
	if expRec.Code != http.StatusOK || !strings.Contains(expRec.Header().Get("Content-Disposition"), "form-results-draft-contact.csv") {
		t.Fatalf("unexpected Draft CSV export: code=%d cd=%q", expRec.Code, expRec.Header().Get("Content-Disposition"))
	}

	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/admin/form-results/9?source=draft", nil))
	if delRec.Code != http.StatusOK || draftDeletedPath != "/api/form-results/9" {
		t.Fatalf("unexpected Draft delete response: code=%d path=%q", delRec.Code, draftDeletedPath)
	}

	if liveHits != 0 {
		t.Fatalf("expected source=draft never to contact Live mock, got %d hits", liveHits)
	}

	// 3. Isolation & 503 when Draft secret or URL is missing (never falls back to liveAPISecret)
	t.Setenv("FORM_RESULTS_SECRET", "")
	srv.draftAPISecret = ""
	noSecRec := httptest.NewRecorder()
	h.ServeHTTP(noSecRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results?source=draft", nil))
	if noSecRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Draft secret unset (must not use liveAPISecret), got %d: %s", noSecRec.Code, noSecRec.Body.String())
	}

	srv.siteAPIURL = ""
	srv.draftAPISecret = "draft-secret"
	noURLRec := httptest.NewRecorder()
	h.ServeHTTP(noURLRec, httptest.NewRequest(http.MethodGet, "/api/admin/form-results?source=draft", nil))
	if noURLRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Draft URL unset, got %d: %s", noURLRec.Code, noURLRec.Body.String())
	}
}
