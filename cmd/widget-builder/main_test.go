package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWidgetBuilderHealthAndBuildEndpoints(t *testing.T) {
	called := 0
	var buildErr error
	srv := &builderServer{
		timeout: 5 * time.Second,
		buildFn: func(ctx context.Context) error {
			called++
			return buildErr
		},
	}
	h := srv.routes()

	// Healthcheck headers & payload
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /health, got %d", healthRec.Code)
	}
	if healthRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff header, got %q", healthRec.Header().Get("X-Content-Type-Options"))
	}
	if healthRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected no-store header, got %q", healthRec.Header().Get("Cache-Control"))
	}
	var healthOut struct {
		OK      bool   `json:"ok"`
		Service string `json:"service"`
	}
	if err := json.Unmarshal(healthRec.Body.Bytes(), &healthOut); err != nil || !healthOut.OK || healthOut.Service != "widget-builder" {
		t.Fatalf("unexpected health payload: %s err=%v", healthRec.Body.String(), err)
	}

	// Successful build
	buildRec := httptest.NewRecorder()
	h.ServeHTTP(buildRec, httptest.NewRequest(http.MethodPost, "/build", nil))
	if buildRec.Code != http.StatusOK || called != 1 {
		t.Fatalf("expected 200 and 1 build call, got code=%d called=%d body=%s", buildRec.Code, called, buildRec.Body.String())
	}

	// Failing build returns sanitized 500 without leaking raw internal error text
	buildErr = errors.New("vite failed")
	failRec := httptest.NewRecorder()
	h.ServeHTTP(failRec, httptest.NewRequest(http.MethodPost, "/build", nil))
	if failRec.Code != http.StatusInternalServerError || !strings.Contains(failRec.Body.String(), "build failed") || strings.Contains(failRec.Body.String(), "vite failed") {
		t.Fatalf("expected sanitized 500 with 'build failed', got %d: %s", failRec.Code, failRec.Body.String())
	}
}

func TestWidgetBuilderBearerTokenAuth(t *testing.T) {
	srv := &builderServer{
		token:   "secret-builder-token",
		timeout: 5 * time.Second,
		buildFn: func(ctx context.Context) error { return nil },
	}
	h := srv.routes()

	for _, hdr := range []string{"", "Bearer", "Bearer wrong", "Basic secret-builder-token"} {
		req := httptest.NewRequest(http.MethodPost, "/build", nil)
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for Authorization=%q, got %d", hdr, rec.Code)
		}
	}

	okReq := httptest.NewRequest(http.MethodPost, "/build", nil)
	okReq.Header.Set("Authorization", "Bearer secret-builder-token")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid Bearer token, got %d: %s", okRec.Code, okRec.Body.String())
	}
}

func TestListenAddressUnixSocketAndRefusesRegularFile(t *testing.T) {
	dir, err := os.MkdirTemp("", "wb-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	// Refuse to remove a non-socket regular file.
	regularFile := filepath.Join(dir, "not-a-sock")
	if err := os.WriteFile(regularFile, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listenAddress("unix://" + regularFile); err == nil {
		t.Fatal("expected listenAddress to refuse overwriting a regular file")
	}
	if _, err := os.Stat(regularFile); err != nil {
		t.Fatalf("expected regular file preserved, got %v", err)
	}

	// Real HTTP over Unix domain socket + cleanup removal.
	sockPath := filepath.Join(dir, "b.sock")
	ln, cleanup, err := listenAddress("unix://" + sockPath)
	if err != nil {
		t.Fatalf("listenAddress unix failed: %v", err)
	}
	srv := &builderServer{
		timeout: 5 * time.Second,
		buildFn: func(ctx context.Context) error { return nil },
	}
	httpSrv := &http.Server{Handler: srv.routes()}
	go func() { _ = httpSrv.Serve(ln) }()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}

	resp, err := client.Get("http://widget-builder/health")
	if err != nil {
		cleanup()
		t.Fatalf("GET /health over unix socket failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cleanup()
		t.Fatalf("expected 200 on unix /health, got %d", resp.StatusCode)
	}

	buildResp, err := client.Post("http://widget-builder/build", "application/json", nil)
	if err != nil {
		cleanup()
		t.Fatalf("POST /build over unix socket failed: %v", err)
	}
	_ = buildResp.Body.Close()
	if buildResp.StatusCode != http.StatusOK {
		cleanup()
		t.Fatalf("expected 200 on unix /build, got %d", buildResp.StatusCode)
	}

	_ = httpSrv.Close()
	cleanup()
	if _, err := os.Stat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected unix socket removed by cleanup, got err=%v", err)
	}
}

func TestSanitizedBuilderEnvStripsSecrets(t *testing.T) {
	t.Setenv("GIT_TOKEN", "canary-git")
	t.Setenv("OIDC_SESSION_SECRET", "canary-oidc")
	t.Setenv("WIDGET_BUILDER_TOKEN", "canary-builder")

	envList := sanitizedBuilderEnv("./site")
	envMap := make(map[string]string, len(envList))
	for _, entry := range envList {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			envMap[k] = v
		}
	}
	for _, secret := range []string{"GIT_TOKEN", "OIDC_SESSION_SECRET", "WIDGET_BUILDER_TOKEN"} {
		if _, exists := envMap[secret]; exists {
			t.Fatalf("expected %s stripped from sanitizedBuilderEnv", secret)
		}
	}
	for _, required := range []string{"PATH", "HOME", "TMPDIR", "NODE_ENV", "SITE_DIR"} {
		if strings.TrimSpace(envMap[required]) == "" {
			t.Fatalf("expected %s present in sanitizedBuilderEnv", required)
		}
	}
	if envMap["NODE_ENV"] != "production" {
		t.Fatalf("expected NODE_ENV=production, got %q", envMap["NODE_ENV"])
	}
}
