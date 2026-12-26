package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"buddha-cms/internal/gitstore"
)

const (
	defaultGitCommitBatchWindow   = 5 * time.Second
	defaultGitCommitBatchMaxDelay = 30 * time.Second
	defaultGitCommitBatchMaxFiles = 25
	defaultGitCommitBatchMaxBytes = 4 << 20 // 4 MiB
)

func parseEnvDurationSeconds(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	low := strings.ToLower(raw)
	if low == "0" || low == "off" || low == "false" || low == "none" {
		return 0
	}
	if sec, err := strconv.Atoi(raw); err == nil {
		if sec <= 0 {
			return 0
		}
		return time.Duration(sec) * time.Second
	}
	if secF, err := strconv.ParseFloat(raw, 64); err == nil {
		if secF <= 0 {
			return 0
		}
		return time.Duration(secF * float64(time.Second))
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d <= 0 {
			return 0
		}
		return d
	}
	return def
}

func parseEnvPositiveInt(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func gitCommitBatchWindowFromEnv() time.Duration {
	return parseEnvDurationSeconds("GIT_COMMIT_BATCH_WINDOW_SEC", defaultGitCommitBatchWindow)
}

func gitCommitBatchMaxDelayFromEnv() time.Duration {
	return parseEnvDurationSeconds("GIT_COMMIT_BATCH_MAX_DELAY_SEC", defaultGitCommitBatchMaxDelay)
}

func gitCommitBatchMaxFilesFromEnv() int {
	return parseEnvPositiveInt("GIT_COMMIT_BATCH_MAX_FILES", defaultGitCommitBatchMaxFiles)
}

func gitCommitBatchMaxBytesFromEnv() int {
	return parseEnvPositiveInt("GIT_COMMIT_BATCH_MAX_BYTES", defaultGitCommitBatchMaxBytes)
}

func (s *cmsServer) handleAdminCommitsStatus(w http.ResponseWriter, _ *http.Request) {
	if batcher := gitstore.FindBatchingProvider(s.store); batcher != nil {
		writeJSON(w, http.StatusOK, batcher.Status())
		return
	}
	writeJSON(w, http.StatusOK, gitstore.BatchStatus{
		Enabled:      false,
		PendingPaths: []string{},
	})
}

func (s *cmsServer) handleAdminCommitsFlush(w http.ResponseWriter, r *http.Request) {
	batcher := gitstore.FindBatchingProvider(s.store)
	if batcher == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true,
			"status": gitstore.BatchStatus{
				Enabled:      false,
				PendingPaths: []string{},
			},
		})
		return
	}
	if err := batcher.Flush(r.Context()); err != nil {
		log.Printf("cms: internal error (%s %s) flush commits: %v", r.Method, r.URL.Path, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":     false,
			"error":  "internal server error",
			"status": batcher.Status(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": batcher.Status(),
	})
}
