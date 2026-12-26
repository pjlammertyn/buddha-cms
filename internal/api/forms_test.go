package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
	"golang.org/x/time/rate"
)

func boolPtr(b bool) *bool { return &b }

func newTestFormsEnv(t *testing.T, allowedIPs, secret string) (*http.ServeMux, *SubmissionStore) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "forms.db")
	store, err := OpenSubmissionStore(dbPath)
	if err != nil {
		t.Fatalf("OpenSubmissionStore failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mux := http.NewServeMux()
	RegisterRoutesWithConfig(mux, Config{
		HMACSecret: "test-hmac-secret",
		StaticForms: map[string]*forms.Form{
			"afspraak": {
				ID:             "afspraak",
				Title:          "Afspraak aanvragen",
				SuccessMessage: "Aanvraag geregistreerd.",
				RequireCaptcha: boolPtr(true),
				Fields: []forms.Field{
					{Name: "name", Label: "Naam", Type: "text", Required: true},
					{Name: "email", Label: "E-mail", Type: "email", Required: true},
					{Name: "dept", Label: "Dienst", Type: "select", Required: true, Options: []forms.Option{{Value: "cardio", Label: "Cardiologie"}}},
				},
			},
			"quick-poll": {
				ID:             "quick-poll",
				Title:          "Snelle peiling",
				RequireCaptcha: boolPtr(false),
				Fields: []forms.Field{
					{Name: "score", Label: "Score", Type: "number", Required: true},
				},
			},
		},
		FormStore:             store,
		FormResultsAllowedIPs: ParseAllowedIPs(allowedIPs),
		FormResultsSecret:     secret,
	})
	return mux, store
}

func TestPublicFormFetchAndSubmitSQLite(t *testing.T) {
	mux, store := newTestFormsEnv(t, "127.0.0.1/32", "top-secret-token")

	// 1. GET /api/forms/{id}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/forms/afspraak", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for existing form, got %d: %s", rec.Code, rec.Body.String())
	}

	recMissing := httptest.NewRecorder()
	mux.ServeHTTP(recMissing, httptest.NewRequest(http.MethodGet, "/api/forms/does-not-exist", nil))
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown form, got %d", recMissing.Code)
	}

	// 2. Honeypot triggers silent 200 without DB insert
	hpBody, _ := json.Marshal(FormSubmissionRequest{
		Fields:  map[string]any{"name": "Bot"},
		Website: "https://spam.example",
	})
	hpReq := httptest.NewRequest(http.MethodPost, "/api/forms/afspraak", bytes.NewReader(hpBody))
	hpReq.Header.Set("Content-Type", "application/json")
	hpRec := httptest.NewRecorder()
	mux.ServeHTTP(hpRec, hpReq)
	if hpRec.Code != http.StatusOK {
		t.Fatalf("expected silent 200 for honeypot, got %d", hpRec.Code)
	}
	items, total, err := store.List(context.Background(), "", "", 10, 0)
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("expected 0 stored items after honeypot, got total=%d err=%v", total, err)
	}

	// 3. Missing ALTCHA fails 403
	noCapBody, _ := json.Marshal(FormSubmissionRequest{
		Fields: map[string]any{"name": "Jan", "email": "jan@example.be", "dept": "cardio"},
	})
	noCapReq := httptest.NewRequest(http.MethodPost, "/api/forms/afspraak", bytes.NewReader(noCapBody))
	noCapReq.Header.Set("Content-Type", "application/json")
	noCapRec := httptest.NewRecorder()
	mux.ServeHTTP(noCapRec, noCapReq)
	if noCapRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without altcha, got %d", noCapRec.Code)
	}

	// 4. Solve ALTCHA & submit invalid field -> 400
	encodedAltcha := fetchAndSolveChallenge(t, mux, "198.51.100.10:12345")

	badFieldBody, _ := json.Marshal(FormSubmissionRequest{
		Fields: map[string]any{"name": "Jan", "email": "invalid", "dept": "cardio"},
		Altcha: encodedAltcha,
	})
	badReq := httptest.NewRequest(http.MethodPost, "/api/forms/afspraak", bytes.NewReader(badFieldBody))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.RemoteAddr = "198.51.100.10:12345"
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid email, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 5. Replaying same ALTCHA payload fails 403
	replayRec := httptest.NewRecorder()
	replayReq := httptest.NewRequest(http.MethodPost, "/api/forms/afspraak", bytes.NewReader(badFieldBody))
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.RemoteAddr = "198.51.100.10:12345"
	mux.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on altcha replay, got %d", replayRec.Code)
	}

	// 5b. Formatting-mutated ALTCHA payload (whitespace + extra JSON key + embedded base64 newline) must also fail 403.
	decodedAltcha, err := base64.StdEncoding.DecodeString(encodedAltcha)
	if err != nil {
		t.Fatalf("decode altcha: %v", err)
	}
	mutatedJSON := " { \"ignored\": 1, " + strings.TrimPrefix(string(decodedAltcha), "{") + " \n"
	mutatedB64 := base64.StdEncoding.EncodeToString([]byte(mutatedJSON))
	mutatedB64 = mutatedB64[:12] + "\n" + mutatedB64[12:]
	mutatedBody, _ := json.Marshal(FormSubmissionRequest{
		Fields: map[string]any{"name": "Jan", "email": "jan@example.be", "dept": "cardio"},
		Altcha: mutatedB64,
	})
	mutatedRec := httptest.NewRecorder()
	mutatedReq := httptest.NewRequest(http.MethodPost, "/api/forms/afspraak", bytes.NewReader(mutatedBody))
	mutatedReq.Header.Set("Content-Type", "application/json")
	mutatedReq.RemoteAddr = "198.51.100.12:12345"
	mux.ServeHTTP(mutatedRec, mutatedReq)
	if mutatedRec.Code != http.StatusForbidden || !strings.Contains(mutatedRec.Body.String(), "Captcha already used") {
		t.Fatalf("expected 403 Captcha already used on mutated replay, got %d: %s", mutatedRec.Code, mutatedRec.Body.String())
	}

	// 6. Fresh ALTCHA + valid submission persists in SQLite
	encoded2 := fetchAndSolveChallenge(t, mux, "198.51.100.11:12345")

	okBody, _ := json.Marshal(FormSubmissionRequest{
		Fields:     map[string]any{"name": "Jan Peeters", "email": "jan@example.be", "dept": "cardio", "extra": "ignored"},
		Altcha:     encoded2,
		SourcePage: "/afspraak/",
		Lang:       "nl",
	})
	okReq := httptest.NewRequest(http.MethodPost, "/api/forms/afspraak", bytes.NewReader(okBody))
	okReq.Header.Set("Content-Type", "application/json")
	okReq.RemoteAddr = "198.51.100.11:12345"
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid submission, got %d: %s", okRec.Code, okRec.Body.String())
	}
	var resp JSONResponse
	_ = json.Unmarshal(okRec.Body.Bytes(), &resp)
	if !resp.OK || resp.ReferenceID == "" {
		t.Fatalf("expected ok=true and reference_id, got %+v", resp)
	}

	items, total, err = store.List(context.Background(), "afspraak", "Peeters", 10, 0)
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("expected 1 stored row, got total=%d len=%d err=%v", total, len(items), err)
	}
	if _, hasExtra := items[0].Data["extra"]; hasExtra {
		t.Fatal("expected unknown field 'extra' not to be stored")
	}

	// 7. Captcha-optional form succeeds without ALTCHA
	pollBody, _ := json.Marshal(FormSubmissionRequest{
		Fields: map[string]any{"score": "5"},
	})
	pollReq := httptest.NewRequest(http.MethodPost, "/api/forms/quick-poll", bytes.NewReader(pollBody))
	pollReq.Header.Set("Content-Type", "application/json")
	pollRec := httptest.NewRecorder()
	mux.ServeHTTP(pollRec, pollReq)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for no-captcha form, got %d: %s", pollRec.Code, pollRec.Body.String())
	}
}

func TestFormResultsFailClosedIPAllowlistAndSecret(t *testing.T) {
	// 1. Fail-closed when secret is empty
	muxNoSecret, _ := newTestFormsEnv(t, "127.0.0.1/32", "")
	r1 := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	r1.RemoteAddr = "127.0.0.1:1234"
	rec1 := httptest.NewRecorder()
	muxNoSecret.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when secret is empty, got %d", rec1.Code)
	}

	// 2. Fail-closed when allowedIPs is empty
	muxNoIPs, _ := newTestFormsEnv(t, "", "my-secret")
	r2 := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	r2.RemoteAddr = "127.0.0.1:1234"
	r2.Header.Set("X-Form-Results-Secret", "my-secret")
	rec2 := httptest.NewRecorder()
	muxNoIPs.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when allowed IPs is empty, got %d", rec2.Code)
	}

	// 3. Configured allowlist + secret enforcement
	mux, store := newTestFormsEnv(t, "203.0.113.10, 10.20.0.0/16", "my-secret")
	_, err := store.Insert(context.Background(), Submission{
		ReferenceID: "FRM-20261217-AAA111",
		FormID:      "afspraak",
		FormTitle:   "Afspraak",
		Data:        map[string]any{"name": "Ada Lovelace"},
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Denied public IP
	deniedReq := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	deniedReq.RemoteAddr = "198.51.100.77:5555"
	deniedReq.Header.Set("X-Form-Results-Secret", "my-secret")
	deniedRec := httptest.NewRecorder()
	mux.ServeHTTP(deniedRec, deniedReq)
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed IP, got %d", deniedRec.Code)
	}

	// Spoofed X-Forwarded-For from untrusted peer must NOT bypass IP allowlist
	spoofReq := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	spoofReq.RemoteAddr = "198.51.100.77:5555"
	spoofReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	spoofReq.Header.Set("X-Form-Results-Secret", "my-secret")
	spoofRec := httptest.NewRecorder()
	mux.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed XFF from untrusted peer, got %d", spoofRec.Code)
	}

	// Spoofed CF-Connecting-IP from a trusted proxy must NOT bypass IP allowlist by default (TrustCFConnectingIP=false).
	spoofCFReq := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	spoofCFReq.RemoteAddr = "127.0.0.1:8080"
	spoofCFReq.Header.Set("X-Forwarded-For", "198.51.100.77")
	spoofCFReq.Header.Set("CF-Connecting-IP", "203.0.113.10")
	spoofCFReq.Header.Set("X-Form-Results-Secret", "my-secret")
	spoofCFRec := httptest.NewRecorder()
	mux.ServeHTTP(spoofCFRec, spoofCFReq)
	if spoofCFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed CF-Connecting-IP with TrustCFConnectingIP=false, got %d", spoofCFRec.Code)
	}

	// When TrustCFConnectingIP=true, CF-Connecting-IP is honored from a trusted proxy only.
	muxCF := http.NewServeMux()
	RegisterRoutesWithConfig(muxCF, Config{
		HMACSecret:            "test-hmac-secret",
		FormStore:             store,
		FormResultsAllowedIPs: ParseAllowedIPs("203.0.113.10"),
		FormResultsSecret:     "my-secret",
		TrustCFConnectingIP:   true,
	})
	cfAllowedReq := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	cfAllowedReq.RemoteAddr = "127.0.0.1:8080"
	cfAllowedReq.Header.Set("X-Forwarded-For", "198.51.100.77")
	cfAllowedReq.Header.Set("CF-Connecting-IP", "203.0.113.10")
	cfAllowedReq.Header.Set("X-Form-Results-Secret", "my-secret")
	cfAllowedRec := httptest.NewRecorder()
	muxCF.ServeHTTP(cfAllowedRec, cfAllowedReq)
	if cfAllowedRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for CF-Connecting-IP from trusted proxy with TrustCFConnectingIP=true, got %d: %s", cfAllowedRec.Code, cfAllowedRec.Body.String())
	}
	cfUntrustedReq := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	cfUntrustedReq.RemoteAddr = "198.51.100.77:5555"
	cfUntrustedReq.Header.Set("CF-Connecting-IP", "203.0.113.10")
	cfUntrustedReq.Header.Set("X-Form-Results-Secret", "my-secret")
	cfUntrustedRec := httptest.NewRecorder()
	muxCF.ServeHTTP(cfUntrustedRec, cfUntrustedReq)
	if cfUntrustedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for CF-Connecting-IP from untrusted peer with TrustCFConnectingIP=true, got %d", cfUntrustedRec.Code)
	}

	// Allowed IP (via trusted proxy) + wrong secret -> 401
	wrongSecretReq := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
	wrongSecretReq.RemoteAddr = "127.0.0.1:8080" // trusted proxy
	wrongSecretReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	wrongSecretReq.Header.Set("Authorization", "Bearer wrong")
	wrongSecretRec := httptest.NewRecorder()
	mux.ServeHTTP(wrongSecretRec, wrongSecretReq)
	if wrongSecretRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong secret, got %d", wrongSecretRec.Code)
	}

	// Allowed IP + valid Bearer secret -> 200 with Cache-Control: no-store
	okReq := httptest.NewRequest(http.MethodGet, "/api/form-results?form_id=afspraak&q=Ada", nil)
	okReq.RemoteAddr = "127.0.0.1:8080"
	okReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	okReq.Header.Set("Authorization", "Bearer my-secret")
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowed IP + valid secret, got %d: %s", okRec.Code, okRec.Body.String())
	}
	if cc := okRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}
	var listResp struct {
		OK    bool         `json:"ok"`
		Total int64        `json:"total"`
		Items []Submission `json:"items"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if !listResp.OK || listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].ReferenceID != "FRM-20261217-AAA111" {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// GET /api/form-results/forms
	formsReq := httptest.NewRequest(http.MethodGet, "/api/form-results/forms", nil)
	formsReq.RemoteAddr = "10.20.1.5:4321"
	formsReq.Header.Set("X-Form-Results-Secret", "my-secret")
	formsRec := httptest.NewRecorder()
	mux.ServeHTTP(formsRec, formsReq)
	if formsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/form-results/forms, got %d", formsRec.Code)
	}

	// GET /api/form-results/1 and DELETE /api/form-results/1
	getReq := httptest.NewRequest(http.MethodGet, "/api/form-results/1", nil)
	getReq.RemoteAddr = "10.20.1.5:4321"
	getReq.Header.Set("X-Form-Results-Secret", "my-secret")
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /api/form-results/1, got %d", getRec.Code)
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/form-results/1", nil)
	delReq.RemoteAddr = "10.20.1.5:4321"
	delReq.Header.Set("X-Form-Results-Secret", "my-secret")
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for DELETE /api/form-results/1, got %d", delRec.Code)
	}

	// Wrong secret attempts from an allowlisted IP must be rate-limited (429 after burst).
	rlMux := http.NewServeMux()
	RegisterRoutesWithConfig(rlMux, Config{
		HMACSecret:            "test-hmac-secret",
		FormStore:             store,
		FormResultsAllowedIPs: ParseAllowedIPs("203.0.113.10"),
		FormResultsSecret:     "my-secret",
		FormResultsLimiter:    NewIPRateLimiter(rate.Every(time.Minute), 2),
	})
	for i := 0; i < 3; i++ {
		r := httptest.NewRequest(http.MethodGet, "/api/form-results", nil)
		r.RemoteAddr = "203.0.113.10:5555"
		r.Header.Set("X-Form-Results-Secret", "wrong-secret")
		rec := httptest.NewRecorder()
		rlMux.ServeHTTP(rec, r)
		if i < 2 && rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401 for wrong secret, got %d", i+1, rec.Code)
		}
		if i == 2 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d: expected 429 after repeated wrong secrets, got %d", i+1, rec.Code)
		}
	}
}

func TestRequestLoggingMiddlewareLogsRequestsAndErrors(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	mux := http.NewServeMux()
	RegisterRoutesWithConfig(mux, Config{
		HMACSecret:            "test-hmac-secret",
		FormResultsAllowedIPs: ParseAllowedIPs("127.0.0.1/32"),
		FormResultsSecret:     "super-secret-value",
	})
	handler := RequestLoggingMiddleware(DefaultTrustedProxies(), mux)

	healthReq := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:50000"
	healthRec := httptest.NewRecorder()
	handler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/health, got %d", healthRec.Code)
	}

	deniedReq := httptest.NewRequest(http.MethodGet, "/api/form-results/forms", nil)
	deniedReq.RemoteAddr = "127.0.0.1:12345"
	deniedReq.Header.Set("X-Forwarded-For", "198.51.100.42")
	deniedReq.Header.Set("Authorization", "Bearer super-secret-value")
	deniedRec := httptest.NewRecorder()
	handler.ServeHTTP(deniedRec, deniedReq)
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /api/form-results/forms, got %d", deniedRec.Code)
	}

	logged := buf.String()
	for _, want := range []string{
		`method=GET`,
		`path="/api/health"`,
		`status=200`,
		`path="/api/form-results/forms"`,
		`status=403`,
		`client_ip="198.51.100.42"`,
		`remote="127.0.0.1:12345"`,
		`xff="198.51.100.42"`,
		`error="Client IP is not allowed."`,
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected log to contain %s, got:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, "super-secret-value") {
		t.Fatalf("expected secret not to appear in logs, got:\n%s", logged)
	}
}

func TestFormRegistryLoadsFromDirAndLogsIDs(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	formsDir := t.TempDir()
	contactYAML := []byte("id: contact\ntitle: Contact\nfields:\n  - name: email\n    label: Email\n    type: email\n    required: true\n")
	contactPath := filepath.Join(formsDir, "contact.yaml")
	if err := os.WriteFile(contactPath, contactYAML, 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate reproducible container image layers whose files have Unix epoch-0 timestamps.
	epochZero := time.Unix(0, 0).UTC()
	_ = os.Chtimes(contactPath, epochZero, epochZero)
	_ = os.Chtimes(formsDir, epochZero, epochZero)

	reg := NewFormRegistry(formsDir, nil)
	if f, ok := reg.Get("contact"); !ok || f == nil || f.ID != "contact" {
		t.Fatalf("expected contact form to be loaded from %s (even at epoch 0), got ok=%v f=%+v", formsDir, ok, f)
	}

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	missingReg := NewFormRegistry(missingDir, nil)
	if _, ok := missingReg.Get("contact"); ok {
		t.Fatal("expected missing forms dir not to return contact")
	}

	logged := buf.String()
	if !strings.Contains(logged, `api: loaded 1 form(s)`) || !strings.Contains(logged, `[contact]`) {
		t.Fatalf("expected loaded form ID log, got:\n%s", logged)
	}
	if !strings.Contains(logged, `not found or unreadable; 0 forms loaded`) {
		t.Fatalf("expected missing forms dir warning log, got:\n%s", logged)
	}
}

func TestFormRegistryWithGitStorageAndRefresh(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	gitForms, err := forms.NewStorage(forms.StorageConfig{
		Mode:        "git",
		GitProvider: mem,
		GitBranch:   "draft",
		GitDir:      "site/forms",
	})
	if err != nil {
		t.Fatalf("NewStorage(git): %v", err)
	}

	ctx := context.Background()
	if err := gitForms.Save(ctx, &forms.Form{
		ID:             "contact",
		Title:          "Contact Draft",
		RequireCaptcha: boolPtr(false),
		Fields:         []forms.Field{{Name: "email", Label: "E-mail", Type: "email", Required: true}},
	}); err != nil {
		t.Fatalf("Save(contact): %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "forms.db")
	subStore, err := OpenSubmissionStore(dbPath)
	if err != nil {
		t.Fatalf("OpenSubmissionStore: %v", err)
	}
	defer func() { _ = subStore.Close() }()

	mux := http.NewServeMux()
	RegisterRoutesWithConfig(mux, Config{
		HMACSecret:    "test-hmac",
		FormStorage:   gitForms,
		FormsCacheTTL: 20 * time.Millisecond,
		FormStore:     subStore,
	})

	// 1. GET /api/forms/contact served directly from Git
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/forms/contact", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Contact Draft") {
		t.Fatalf("expected 200 Contact Draft, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Add a second form in Git and verify TTL refresh picks it up
	if err := gitForms.Save(ctx, &forms.Form{
		ID:             "feedback",
		Title:          "Feedback Draft",
		RequireCaptcha: boolPtr(false),
		Fields:         []forms.Field{{Name: "msg", Label: "Bericht", Type: "textarea", Required: true}},
	}); err != nil {
		t.Fatalf("Save(feedback): %v", err)
	}

	time.Sleep(30 * time.Millisecond)

	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/forms/feedback", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "Feedback Draft") {
		t.Fatalf("expected 200 Feedback Draft after TTL refresh, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestPersistentReplayStoreSurvivesRestart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "forms-replay.db")
	store1, err := OpenSubmissionStore(dbPath)
	if err != nil {
		t.Fatalf("OpenSubmissionStore 1: %v", err)
	}
	mux := http.NewServeMux()
	RegisterRoutesWithConfig(mux, Config{
		HMACSecret: "test-hmac-secret",
		FormStore:  store1,
	})
	solved := fetchAndSolveChallenge(t, mux, "198.51.100.20:1234")

	rs1 := NewPersistentReplayStore(store1)
	verified, replayed, err := VerifyAndClaimAltcha(rs1, solved, "test-hmac-secret", 5*time.Minute)
	if err != nil || !verified || replayed {
		t.Fatalf("expected initial persistent claim to succeed, got verified=%v replayed=%v err=%v", verified, replayed, err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	// Reopen SQLite file to simulate cmd/api restart
	store2, err := OpenSubmissionStore(dbPath)
	if err != nil {
		t.Fatalf("OpenSubmissionStore 2: %v", err)
	}
	defer func() { _ = store2.Close() }()

	rs2 := NewPersistentReplayStore(store2)
	verified2, replayed2, err2 := VerifyAndClaimAltcha(rs2, solved, "test-hmac-secret", 5*time.Minute)
	if err2 != nil || !verified2 || !replayed2 {
		t.Fatalf("expected replay after restart to be rejected, got verified=%v replayed=%v err=%v", verified2, replayed2, err2)
	}

	// Whitespace-mutated payload must also be rejected after restart
	raw, err := base64.StdEncoding.DecodeString(solved)
	if err != nil {
		t.Fatal(err)
	}
	mutated := base64.StdEncoding.EncodeToString([]byte(" " + string(raw) + "\n"))
	verified3, replayed3, err3 := VerifyAndClaimAltcha(rs2, mutated, "test-hmac-secret", 5*time.Minute)
	if err3 != nil || !verified3 || !replayed3 {
		t.Fatalf("expected mutated replay after restart to be rejected, got verified=%v replayed=%v err=%v", verified3, replayed3, err3)
	}
}
