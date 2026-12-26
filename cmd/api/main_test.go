package main

import (
	"strings"
	"testing"
)

func TestBuildFormsStorageFromEnv(t *testing.T) {
	clearEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{
			"FORMS_STORAGE", "FORMS_DIR",
			"GIT_PROVIDER", "GIT_BASE_URL", "GIT_TOKEN", "GIT_OWNER", "GIT_REPO", "GIT_DRAFT_BRANCH",
			"FORMS_S3_BUCKET", "FORMS_S3_REGION", "FORMS_S3_ENDPOINT", "FORMS_S3_ACCESS_KEY", "FORMS_S3_SECRET_KEY", "FORMS_S3_PREFIX",
			"S3_BUCKET", "AWS_DEFAULT_REGION", "S3_ENDPOINT_URL", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
			"FORMS_SFTP_HOST", "FORMS_SFTP_PORT", "FORMS_SFTP_USER", "FORMS_SFTP_PASSWORD", "FORMS_SFTP_KEY",
			"FORMS_SFTP_REMOTE_DIR", "FORMS_SFTP_KNOWN_HOSTS", "FORMS_SFTP_HOST_KEY", "FORMS_SFTP_INSECURE_IGNORE_HOST_KEY",
			"SFTP_HOST", "SFTP_PORT", "SFTP_USER", "SFTP_PASSWORD", "SFTP_SSH_KEY",
			"SFTP_REMOTE_FORMS_DIR", "SFTP_KNOWN_HOSTS", "SFTP_HOST_KEY", "SFTP_ALLOW_INSECURE_HOST_KEY",
		} {
			t.Setenv(k, "")
		}
	}

	t.Run("default local", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("FORMS_DIR", "/custom/forms")
		st, target, err := buildFormsStorageFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Mode() != "local" || !strings.Contains(target, "/custom/forms") {
			t.Fatalf("expected local /custom/forms, got mode=%q target=%q", st.Mode(), target)
		}
	})

	t.Run("draft auto git when GIT_PROVIDER and GIT_TOKEN set", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("GIT_PROVIDER", "gitlab")
		t.Setenv("GIT_BASE_URL", "https://gitlab.example.com")
		t.Setenv("GIT_TOKEN", "glpat-test")
		t.Setenv("GIT_OWNER", "org")
		t.Setenv("GIT_REPO", "site")
		t.Setenv("GIT_DRAFT_BRANCH", "draft")
		st, target, err := buildFormsStorageFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Mode() != "git" || !strings.Contains(target, "provider=gitlab") {
			t.Fatalf("expected git mode, got mode=%q target=%q", st.Mode(), target)
		}
	})

	t.Run("fallback to local when GIT_PROVIDER set without GIT_TOKEN and FORMS_STORAGE empty", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("GIT_PROVIDER", "gitlab")
		t.Setenv("GIT_OWNER", "org")
		t.Setenv("GIT_REPO", "site")
		st, _, err := buildFormsStorageFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Mode() != "local" {
			t.Fatalf("expected local fallback, got %q", st.Mode())
		}
	})

	t.Run("explicit git without token fails", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("FORMS_STORAGE", "git")
		t.Setenv("GIT_PROVIDER", "gitlab")
		if _, _, err := buildFormsStorageFromEnv(); err == nil {
			t.Fatal("expected error when FORMS_STORAGE=git without GIT_TOKEN")
		}
	})

	t.Run("explicit s3", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("FORMS_STORAGE", "s3")
		t.Setenv("FORMS_S3_BUCKET", "my-bucket")
		t.Setenv("FORMS_S3_ACCESS_KEY", "ak")
		t.Setenv("FORMS_S3_SECRET_KEY", "sk")
		st, _, err := buildFormsStorageFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Mode() != "s3" {
			t.Fatalf("expected s3 mode, got %q", st.Mode())
		}
	})

	t.Run("explicit sftp requires host key verification", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("FORMS_STORAGE", "sftp")
		t.Setenv("FORMS_SFTP_HOST", "sftp.example.com")
		t.Setenv("FORMS_SFTP_USER", "deploy")
		t.Setenv("FORMS_SFTP_PASSWORD", "pw")
		if _, _, err := buildFormsStorageFromEnv(); err == nil || !strings.Contains(err.Error(), "host key verification") {
			t.Fatalf("expected host key verification error, got %v", err)
		}
	})
}

func TestValidateAPISecrets(t *testing.T) {
	valid32 := strings.Repeat("a", minAPISecretLen)
	short31 := strings.Repeat("a", minAPISecretLen-1)

	if err := validateAPISecrets("", ""); err == nil {
		t.Fatal("expected empty ALTCHA_HMAC_SECRET to be rejected")
	}
	if err := validateAPISecrets(short31, ""); err == nil {
		t.Fatal("expected short ALTCHA_HMAC_SECRET to be rejected")
	}
	if err := validateAPISecrets(valid32, short31); err == nil {
		t.Fatal("expected short FORM_RESULTS_SECRET to be rejected")
	}
	if err := validateAPISecrets(valid32, ""); err != nil {
		t.Fatalf("expected valid ALTCHA_HMAC_SECRET with empty FORM_RESULTS_SECRET to pass, got %v", err)
	}
	if err := validateAPISecrets(valid32, valid32); err != nil {
		t.Fatalf("expected both valid 32-char secrets to pass, got %v", err)
	}
}
