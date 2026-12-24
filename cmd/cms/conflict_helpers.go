package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"context"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func resolveFileSHA(fc *gitstore.FileContent, fallback []byte) string {
	if fc != nil {
		if sha := strings.TrimSpace(fc.SHA); sha != "" {
			return sha
		}
		if len(fc.Content) > 0 {
			return gitstore.ContentSHA(fc.Content)
		}
	}
	if len(fallback) > 0 {
		return gitstore.ContentSHA(fallback)
	}
	return ""
}

func (s *cmsServer) writeConflictJSON(w http.ResponseWriter, r *http.Request, filePath, expectedSHA string) {
	resp := map[string]any{
		"ok":           false,
		"conflict":     true,
		"error":        "This item was modified by another editor since you opened it. Reload the latest version or choose to overwrite.",
		"expected_sha": expectedSHA,
	}
	if latestFC, latestErr := s.store.GetFile(r.Context(), s.draftBranch, filePath); latestErr == nil && latestFC != nil {
		curSHA := resolveFileSHA(latestFC, nil)
		if curSHA != "" {
			resp["current_sha"] = curSHA
			w.Header().Set("ETag", `"`+curSHA+`"`)
		}
	} else if filePath != "" {
		// Fallback for local asset files that exist on disk but aren't in gitstore yet.
		localPath := filepath.Join(s.assetRootDir(), filepath.FromSlash(filePath))
		if data, readErr := os.ReadFile(localPath); readErr == nil {
			curSHA := gitstore.ContentSHA(data)
			resp["current_sha"] = curSHA
			w.Header().Set("ETag", `"`+curSHA+`"`)
		}
	}
	if commits, histErr := s.store.ListFileHistory(r.Context(), s.draftBranch, filePath, 1); histErr == nil && len(commits) > 0 {
		resp["last_author"] = commits[0].Author
		resp["last_date"] = commits[0].Date
		resp["last_message"] = commits[0].Message
	}
	writeJSON(w, http.StatusConflict, resp)
}

func (s *cmsServer) checkFileExpectedSHA(ctx context.Context, filePath, expectedSHA string) (conflict bool, err error) {
	want := strings.TrimSpace(expectedSHA)
	if want == "" {
		return false, nil
	}
	fc, getErr := s.store.GetFile(ctx, s.draftBranch, filePath)
	if getErr != nil {
		if errors.Is(getErr, gitstore.ErrNotFound) {
			// Check local disk fallback for assets that haven't been committed to gitstore yet.
			localPath := filepath.Join(s.assetRootDir(), filepath.FromSlash(filePath))
			if data, readErr := os.ReadFile(localPath); readErr == nil {
				return gitstore.ContentSHA(data) != want, nil
			}
			// File was deleted or never existed, yet caller expected a specific SHA -> conflict.
			return true, nil
		}
		return false, getErr
	}
	curSHA := resolveFileSHA(fc, nil)
	return curSHA != want, nil
}

// resourceKeyForRepoPath maps a repository file path to the canonical collaboration resource key.
func resourceKeyForRepoPath(schemas []*content.Schema, repoPath string) string {
	clean := cleanSiteFileKey(repoPath)
	if clean == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(clean, "site/schemas/") || strings.HasPrefix(clean, "schemas/"):
		base := path.Base(clean)
		if !strings.HasSuffix(base, ".yaml") && !strings.HasSuffix(base, ".yml") {
			return ""
		}
		name := strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml")
		if name == "" || strings.EqualFold(name, "settings") {
			return ""
		}
		return "studio:schema/" + name

	case strings.HasPrefix(clean, "site/templates/") || strings.HasPrefix(clean, "templates/"):
		canon := clean
		if strings.HasPrefix(canon, "templates/") {
			canon = "site/" + canon
		}
		if strings.HasSuffix(strings.ToLower(canon), ".css") {
			canon = strings.TrimSuffix(canon, ".css") + ".html"
		}
		return "studio:template/" + canon

	case strings.HasPrefix(clean, "site/components/") || strings.HasPrefix(clean, "site/widgets/"):
		return "studio:component/" + clean

	case strings.HasPrefix(clean, "site/styles/themes/") || strings.HasPrefix(clean, "styles/themes/"):
		canon := clean
		if strings.HasPrefix(canon, "styles/themes/") {
			canon = "site/" + canon
		}
		return "studio:css/" + canon

	case strings.HasPrefix(clean, "site/forms/") || strings.HasPrefix(clean, "forms/"):
		base := path.Base(clean)
		id := strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml")
		if id == "" {
			return ""
		}
		return "form:" + id

	case strings.HasPrefix(clean, "site/content/") || strings.HasPrefix(clean, "content/"):
		noPrefix := strings.TrimPrefix(strings.TrimPrefix(clean, "site/"), "content/")
		if noPrefix == "settings.yaml" || noPrefix == "settings.yml" {
			return "entity:settings/site"
		}
		dir := path.Dir(noPrefix)
		base := path.Base(noPrefix)
		if !strings.HasSuffix(base, ".md") {
			return ""
		}
		slug := strings.TrimSuffix(base, ".md")
		for _, sc := range schemas {
			if sc == nil || sc.IsSingleton() {
				continue
			}
			folder := strings.TrimPrefix(strings.TrimPrefix(sc.CleanFolder(), "site/"), "content/")
			if folder == dir {
				return "entity:" + sc.Name + "/" + slug
			}
		}
		return ""
	default:
		return ""
	}
}
