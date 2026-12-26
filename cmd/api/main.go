package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"buddha-cms/internal/api"
	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
	"golang.org/x/time/rate"
)

const minAPISecretLen = 32

func validateAPISecrets(hmacSecret, resultsSecret string) error {
	if hmacSecret == "" {
		return fmt.Errorf("ALTCHA_HMAC_SECRET must be set")
	}
	if len(hmacSecret) < minAPISecretLen {
		return fmt.Errorf("ALTCHA_HMAC_SECRET must be at least %d characters", minAPISecretLen)
	}
	if resultsSecret != "" && len(resultsSecret) < minAPISecretLen {
		return fmt.Errorf("FORM_RESULTS_SECRET must be at least %d characters when set", minAPISecretLen)
	}
	return nil
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func formsSyncIntervalFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("FORMS_SYNC_INTERVAL_SEC"))
	if raw == "" {
		return 30 * time.Second
	}
	sec, err := strconv.Atoi(raw)
	if err != nil || sec <= 0 {
		return 30 * time.Second
	}
	return time.Duration(sec) * time.Second
}

func buildFormsStorageFromEnv() (forms.Storage, string, error) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("FORMS_STORAGE")))
	gitProviderName := strings.ToLower(strings.TrimSpace(os.Getenv("GIT_PROVIDER")))
	gitToken := strings.TrimSpace(os.Getenv("GIT_TOKEN"))

	if mode == "" {
		switch gitProviderName {
		case "github", "gitlab", "forgejo", "gitea":
			if gitToken != "" {
				mode = "git"
			} else {
				mode = "local"
			}
		default:
			mode = "local"
		}
	}

	switch mode {
	case "local":
		dir := envOrDefault("FORMS_DIR", "./site/forms")
		st, err := forms.NewStorage(forms.StorageConfig{
			Mode:     "local",
			LocalDir: dir,
		})
		return st, "dir=" + dir, err

	case "git":
		owner := strings.TrimSpace(os.Getenv("GIT_OWNER"))
		repo := strings.TrimSpace(os.Getenv("GIT_REPO"))
		if gitProviderName == "" || gitToken == "" || owner == "" || repo == "" {
			return nil, "", fmt.Errorf("forms storage git: GIT_PROVIDER, GIT_TOKEN, GIT_OWNER, and GIT_REPO are required")
		}
		provider, err := gitstore.NewProvider(gitstore.Config{
			Provider: gitProviderName,
			BaseURL:  strings.TrimSpace(os.Getenv("GIT_BASE_URL")),
			Token:    gitToken,
			Owner:    owner,
			Repo:     repo,
		})
		if err != nil {
			return nil, "", err
		}
		provider = gitstore.NewSitePrefixProvider(provider, strings.TrimSpace(os.Getenv("GIT_SITE_PREFIX")))
		branch := envOrDefault("GIT_DRAFT_BRANCH", "draft")
		st, err := forms.NewStorage(forms.StorageConfig{
			Mode:        "git",
			GitProvider: provider,
			GitBranch:   branch,
			GitDir:      "site/forms",
		})
		return st, fmt.Sprintf("provider=%s repo=%s/%s branch=%s", gitProviderName, owner, repo, branch), err

	case "s3":
		bucket := envOrDefault("FORMS_S3_BUCKET", os.Getenv("S3_BUCKET"))
		region := envOrDefault("FORMS_S3_REGION", envOrDefault("AWS_DEFAULT_REGION", "us-east-1"))
		endpoint := envOrDefault("FORMS_S3_ENDPOINT", os.Getenv("S3_ENDPOINT_URL"))
		prefix := envOrDefault("FORMS_S3_PREFIX", "forms")
		st, err := forms.NewStorage(forms.StorageConfig{
			Mode:        "s3",
			S3Bucket:    bucket,
			S3Region:    region,
			S3Endpoint:  endpoint,
			S3AccessKey: envOrDefault("FORMS_S3_ACCESS_KEY", os.Getenv("AWS_ACCESS_KEY_ID")),
			S3SecretKey: envOrDefault("FORMS_S3_SECRET_KEY", os.Getenv("AWS_SECRET_ACCESS_KEY")),
			S3Prefix:    prefix,
		})
		return st, fmt.Sprintf("bucket=%s prefix=%s", bucket, prefix), err

	case "sftp":
		host := envOrDefault("FORMS_SFTP_HOST", os.Getenv("SFTP_HOST"))
		port := envOrDefault("FORMS_SFTP_PORT", envOrDefault("SFTP_PORT", "22"))
		remoteDir := envOrDefault("FORMS_SFTP_REMOTE_DIR", envOrDefault("SFTP_REMOTE_FORMS_DIR", "/forms"))
		st, err := forms.NewStorage(forms.StorageConfig{
			Mode:                      "sftp",
			SFTPHost:                  host,
			SFTPPort:                  port,
			SFTPUser:                  envOrDefault("FORMS_SFTP_USER", os.Getenv("SFTP_USER")),
			SFTPPassword:              envOrDefault("FORMS_SFTP_PASSWORD", os.Getenv("SFTP_PASSWORD")),
			SFTPKeyPath:               envOrDefault("FORMS_SFTP_KEY", os.Getenv("SFTP_SSH_KEY")),
			SFTPRemoteDir:             remoteDir,
			SFTPKnownHostsPath:        envOrDefault("FORMS_SFTP_KNOWN_HOSTS", os.Getenv("SFTP_KNOWN_HOSTS")),
			SFTPHostKey:               envOrDefault("FORMS_SFTP_HOST_KEY", os.Getenv("SFTP_HOST_KEY")),
			SFTPInsecureIgnoreHostKey: strings.EqualFold(envOrDefault("FORMS_SFTP_INSECURE_IGNORE_HOST_KEY", os.Getenv("SFTP_ALLOW_INSECURE_HOST_KEY")), "true"),
		})
		return st, fmt.Sprintf("host=%s:%s dir=%s", host, port, remoteDir), err

	default:
		return nil, "", fmt.Errorf("unsupported FORMS_STORAGE %q (expected local, git, s3, or sftp)", mode)
	}
}

func main() {
	hmacSecret := strings.TrimSpace(os.Getenv("ALTCHA_HMAC_SECRET"))
	resultsSecret := strings.TrimSpace(os.Getenv("FORM_RESULTS_SECRET"))
	if err := validateAPISecrets(hmacSecret, resultsSecret); err != nil {
		log.Fatal(err)
	}
	allowedOrigin := os.Getenv("CORS_ALLOWED_ORIGIN")

	dbPath := strings.TrimSpace(os.Getenv("FORM_DB_PATH"))
	if dbPath == "" {
		dbPath = "./site/data/forms.db"
	}
	formStore, err := api.OpenSubmissionStore(dbPath)
	if err != nil {
		log.Fatalf("init sqlite form store: %v", err)
	}
	defer func() { _ = formStore.Close() }()

	allowedIPs := api.ParseAllowedIPs(os.Getenv("FORM_RESULTS_ALLOWED_IPS"))
	trustedProxies := api.ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	rawTrustCF := strings.TrimSpace(os.Getenv("TRUST_CF_CONNECTING_IP"))
	trustCF := strings.EqualFold(rawTrustCF, "true") || rawTrustCF == "1"

	formsStorage, formsTarget, err := buildFormsStorageFromEnv()
	if err != nil {
		log.Fatalf("init forms storage: %v", err)
	}
	formsCacheTTL := formsSyncIntervalFromEnv()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8081"
	}
	addr := os.Getenv("HOST") + ":" + port

	mux := http.NewServeMux()
	api.RegisterRoutesWithConfig(mux, api.Config{
		HMACSecret:            hmacSecret,
		Limiter:               api.NewRateLimiter(10, time.Minute),
		ContactLimiter:        api.NewIPRateLimiter(rate.Every(20*time.Second), 3),
		ChallengeLimiter:      api.NewIPRateLimiter(rate.Every(5*time.Second), 10),
		ReplayStore:           api.NewPersistentReplayStore(formStore),
		TrustedProxies:        trustedProxies,
		TrustCFConnectingIP:   trustCF,
		FormStorage:           formsStorage,
		FormsCacheTTL:         formsCacheTTL,
		FormStore:             formStore,
		FormResultsAllowedIPs: allowedIPs,
		FormResultsSecret:     resultsSecret,
		FormResultsLimiter:    api.NewIPRateLimiter(rate.Every(500*time.Millisecond), 30),
	})

	srv := &http.Server{
		Addr: addr,
		Handler: api.RequestLoggingMiddlewareWithOptions(
			trustedProxies,
			trustCF,
			api.SecurityHeadersMiddleware(api.CORSMiddleware(allowedOrigin, mux)),
		),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("cmd/api listening on %s (db=%s, forms_storage=%s [%s], form_results_enabled=%v, allowed_ips=%d, trust_cf=%v)", addr, dbPath, formsStorage.Mode(), formsTarget, resultsSecret != "" && len(allowedIPs) > 0, len(allowedIPs), trustCF)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
