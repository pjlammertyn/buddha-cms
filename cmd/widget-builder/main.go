package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type builderServer struct {
	frontendDir string
	siteDir     string
	token       string
	timeout     time.Duration

	buildMu sync.Mutex
	buildFn func(ctx context.Context) error
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envDurationSecOrDefault(key string, defSec int) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return time.Duration(defSec) * time.Second
}

func defaultExistingDir(preferred, fallback string) string {
	if _, err := os.Stat(preferred); err == nil {
		return preferred
	}
	if _, err := os.Stat(fallback); err == nil {
		return fallback
	}
	return preferred
}

// sanitizedBuilderEnv constructs an allowlisted environment for child Node/Vite
// processes so even WIDGET_BUILDER_TOKEN is never inherited by the build step.
func sanitizedBuilderEnv(siteDir string) []string {
	pathVal := strings.TrimSpace(os.Getenv("PATH"))
	if pathVal == "" {
		pathVal = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	tmpDir := strings.TrimSpace(os.TempDir())
	if tmpDir == "" {
		tmpDir = "/tmp"
	}
	env := []string{
		"PATH=" + pathVal,
		"HOME=/tmp",
		"TMPDIR=" + tmpDir,
		"NODE_ENV=production",
		"NPM_CONFIG_CACHE=/tmp/.npm",
		"NPM_CONFIG_UPDATE_NOTIFIER=false",
	}
	if trimmedSite := strings.TrimSpace(siteDir); trimmedSite != "" {
		absSite := trimmedSite
		if resolved, err := filepath.Abs(trimmedSite); err == nil {
			absSite = resolved
		} else {
			absSite = filepath.Clean(trimmedSite)
		}
		env = append(env, "SITE_DIR="+absSite)
	}
	return env
}

func (s *builderServer) runViteBuild(ctx context.Context) error {
	frontendRoot := filepath.Clean(s.frontendDir)
	viteBin := filepath.Join(frontendRoot, "node_modules", "vite", "bin", "vite.js")
	if _, err := os.Stat(viteBin); err != nil {
		return fmt.Errorf("vite binary not found at %s: %w", viteBin, err)
	}
	// #nosec G204 -- fixed Vite build invocation inside isolated widget-builder sidecar
	cmd := exec.CommandContext(ctx, "node", viteBin, "build")
	cmd.Dir = frontendRoot
	cmd.Env = sanitizedBuilderEnv(s.siteDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *builderServer) authorize(r *http.Request) bool {
	expected := strings.TrimSpace(s.token)
	if expected == "" {
		return true
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) <= 7 || !strings.EqualFold(authz[:7], "Bearer ") {
		return false
	}
	provided := strings.TrimSpace(authz[7:])
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (s *builderServer) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"service": "widget-builder",
		})
	})

	mux.HandleFunc("POST /build", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorize(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":    false,
				"error": "unauthorized",
			})
			return
		}
		timeout := s.timeout
		if timeout <= 0 {
			timeout = 120 * time.Second
		}

		s.buildMu.Lock()
		defer s.buildMu.Unlock()

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

		fn := s.buildFn
		if fn == nil {
			fn = s.runViteBuild
		}

		start := time.Now()
		if err := fn(ctx); err != nil {
			log.Printf("widget-builder: build failed after %s: %v", time.Since(start).Round(time.Millisecond), err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok":    false,
				"error": "build failed",
			})
			return
		}
		elapsed := time.Since(start)
		log.Printf("widget-builder: build completed in %s", elapsed.Round(time.Millisecond))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"duration_ms": elapsed.Milliseconds(),
		})
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func listenAddress(addr string) (net.Listener, func(), error) {
	trimmed := strings.TrimSpace(addr)
	if strings.HasPrefix(trimmed, "unix://") {
		sockPath := strings.TrimPrefix(trimmed, "unix://")
		if strings.TrimSpace(sockPath) == "" {
			return nil, nil, errors.New("empty unix socket path")
		}
		if err := os.MkdirAll(filepath.Dir(sockPath), 0o750); err != nil {
			return nil, nil, fmt.Errorf("create socket directory: %w", err)
		}
		if fi, err := os.Lstat(sockPath); err == nil {
			if fi.Mode()&os.ModeSocket == 0 {
				return nil, nil, fmt.Errorf("refusing to remove non-socket path %s", sockPath)
			}
			if rmErr := os.Remove(sockPath); rmErr != nil {
				return nil, nil, fmt.Errorf("remove stale socket %s: %w", sockPath, rmErr)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("stat socket path %s: %w", sockPath, err)
		}
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return nil, nil, fmt.Errorf("listen unix %s: %w", sockPath, err)
		}
		// #nosec G302 -- group-writable IPC Unix socket shared with cmd/cms sidecar
		if err := os.Chmod(sockPath, 0o660); err != nil {
			_ = ln.Close()
			_ = os.Remove(sockPath)
			return nil, nil, fmt.Errorf("chmod socket %s: %w", sockPath, err)
		}
		cleanup := func() {
			_ = ln.Close()
			_ = os.Remove(sockPath)
		}
		return ln, cleanup, nil
	}

	ln, err := net.Listen("tcp", trimmed)
	if err != nil {
		return nil, nil, err
	}
	return ln, func() { _ = ln.Close() }, nil
}

func main() {
	listenAddr := flag.String("listen", envOrDefault("WIDGET_BUILDER_LISTEN", "127.0.0.1:8083"), "Listen address (host:port or unix:///path/to/builder.sock)")
	frontendDir := flag.String("frontend-dir", envOrDefault("FRONTEND_DIR", defaultExistingDir("/app/frontend", "./frontend")), "Path to frontend toolchain directory containing vite.config.ts and node_modules")
	siteDir := flag.String("site-dir", envOrDefault("SITE_DIR", defaultExistingDir("/app/site", "./site")), "Path to site directory containing read-only components/ and widgets/")
	timeout := flag.Duration("timeout", envDurationSecOrDefault("WIDGET_BUILDER_TIMEOUT_SEC", 120), "Maximum duration for a single Vite build")
	token := flag.String("token", os.Getenv("WIDGET_BUILDER_TOKEN"), "Optional shared Bearer token required on POST /build")
	flag.Parse()

	ln, cleanup, err := listenAddress(*listenAddr)
	if err != nil {
		log.Fatalf("widget-builder: listen failed: %v", err)
	}
	defer cleanup()

	srv := &builderServer{
		frontendDir: *frontendDir,
		siteDir:     *siteDir,
		token:       strings.TrimSpace(*token),
		timeout:     *timeout,
	}
	httpSrv := &http.Server{
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      *timeout + 15*time.Second,
		IdleTimeout:       60 * time.Second,
	}

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	errCh := make(chan error, 1)
	go func() {
		log.Printf("widget-builder listening on %s (frontend=%s site=%s timeout=%s auth=%v)", *listenAddr, *frontendDir, *siteDir, *timeout, srv.token != "")
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		log.Fatalf("widget-builder: server error: %v", err)
	case <-sigCtx.Done():
		stopSignals()
		log.Printf("widget-builder shutting down gracefully...")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(ctx); err != nil {
			log.Printf("widget-builder shutdown error: %v", err)
		}
	}
}
