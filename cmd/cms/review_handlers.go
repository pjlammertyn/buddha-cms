package main

import (
	"buddha-cms/internal/gitstore"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// isCMSManagedPath reports whether a repository path belongs to CMS-editable
// site content/assets (excluding application Go code, frontend build sources,
// admin templates, CI/CD pipelines, and docs).
func isCMSManagedPath(p string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+p), "/")
	for _, prefix := range []string{"site/", "static/", "content/", "schemas/", "templates/", "styles/", "media_lib/"} {
		if strings.HasPrefix(clean, prefix) {
			return true
		}
	}
	return false
}

func (s *cmsServer) filterDiffForRequest(ctx context.Context, r *http.Request, diff *gitstore.BranchDiff) (*gitstore.BranchDiff, error) {
	if diff == nil || s.auth == nil || !s.auth.Enabled() {
		return diff, nil
	}
	schemas, err := s.loadDraftSchemas(ctx)
	if err != nil {
		return nil, err
	}
	filtered := *diff
	filtered.Files = make([]gitstore.DiffFile, 0, len(diff.Files))
	for _, f := range diff.Files {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean == "" || clean == "." {
			continue
		}
		if isPermissionsFile(clean) {
			canPublish, pubErr := s.checkSectionAccess(ctx, r, "publish")
			canSchemas, schErr := s.checkSectionAccess(ctx, r, "schemas")
			if (pubErr != nil || !canPublish) && (schErr != nil || !canSchemas) {
				continue
			}
			filtered.Files = append(filtered.Files, f)
			continue
		}
		if strings.HasPrefix(clean, "site/content/") || strings.HasPrefix(clean, "content/") {
			if strings.EqualFold(clean, "site/content/media.yaml") || strings.EqualFold(clean, "content/media.yaml") {
				filtered.Files = append(filtered.Files, f)
				continue
			}
			matchedSchema := resolveContentSchemaForPath(schemas, clean)
			if matchedSchema == nil {
				continue
			}
			allowed, err := s.checkSchemaAccess(ctx, r, matchedSchema.Name, false)
			if err != nil || !allowed {
				continue
			}
			filtered.Files = append(filtered.Files, f)
			continue
		}
		filtered.Files = append(filtered.Files, f)
	}
	if len(filtered.Files) == 0 {
		filtered.AheadBy = 0
	}
	return &filtered, nil
}

func (s *cmsServer) handleReviewDiff(w http.ResponseWriter, r *http.Request) {
	filtered, err := s.filteredCMSDiffFiles(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	filtered, err = s.filterDiffForRequest(r.Context(), r, filtered)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, filtered)
}

func (s *cmsServer) handleReviewPublish(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()

	var req struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if strings.TrimSpace(req.Title) == "" {
		req.Title = fmt.Sprintf("CMS Publish: %s -> %s", s.draftBranch, s.liveBranch)
	}

	if email := s.currentUserEmail(r); email != "" {
		attribution := fmt.Sprintf("Published by %s", email)
		if strings.TrimSpace(req.Body) == "" {
			req.Body = attribution
		} else {
			req.Body = strings.TrimSpace(req.Body) + "\n\n" + attribution
		}
	}

	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	sched, schedPath, schedRaw, schedErr := s.loadPublishSchedule(r.Context())
	shouldClearSchedule := schedErr == nil && schedPath != "" && sched != nil && (sched.Active || strings.TrimSpace(sched.Status) != "")
	if shouldClearSchedule {
		if delErr := s.deletePublishScheduleFile(s.commitContext(r), schedPath, "cms: clear scheduled publish before manual publish"); delErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": delErr.Error()})
			return
		}
	}

	pr, err := s.store.CreateAndMergePR(s.commitContext(r), s.draftBranch, s.liveBranch, req.Title, req.Body)
	if err != nil {
		if shouldClearSchedule {
			_ = s.store.SaveFile(s.commitContext(r), s.draftBranch, schedPath, schedRaw, "cms: restore scheduled publish after failed manual publish")
			s.invalidatePublishScheduleCache()
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func isPermissionsFile(cleanPath string) bool {
	low := strings.ToLower(strings.TrimSpace(cleanPath))
	return low == "site/content/permissions.yaml" || low == "content/permissions.yaml"
}

func (s *cmsServer) handleReviewRevert(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	defer r.Body.Close()

	var req struct {
		Paths []string `json:"paths"`
		All   bool     `json:"all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	if !req.All && len(req.Paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "paths or all=true is required"})
		return
	}

	diff, err := s.store.CompareBranches(r.Context(), s.liveBranch, s.draftBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	pendingSet := make(map[string]bool, len(diff.Files))
	pendingOrder := make([]string, 0, len(diff.Files))
	for _, f := range diff.Files {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean == "" || clean == "." || !isCMSManagedPath(clean) || isPermissionsFile(clean) || isPublishScheduleFile(clean) {
			continue
		}
		if !pendingSet[clean] {
			pendingSet[clean] = true
			pendingOrder = append(pendingOrder, clean)
		}
	}

	var targetPaths []string
	if req.All {
		targetPaths = pendingOrder
		if len(targetPaths) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":       true,
				"reverted": []string{},
				"count":    0,
			})
			return
		}
	} else {
		seen := make(map[string]bool, len(req.Paths))
		targetPaths = make([]string, 0, len(req.Paths))
		for _, raw := range req.Paths {
			if strings.Contains(raw, "\\") || strings.Contains(raw, "..") {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file path"})
				return
			}
			clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(raw)), "/")
			if clean == "" || clean == "." || !isCMSManagedPath(clean) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or unmanaged file path"})
				return
			}
			if isPermissionsFile(clean) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "permissions.yaml cannot be reverted via review API"})
				return
			}
			if isPublishScheduleFile(clean) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "publish-schedule.yaml cannot be reverted via review API"})
				return
			}
			if !pendingSet[clean] {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "path is not in pending Draft changes"})
				return
			}
			if !seen[clean] {
				seen[clean] = true
				targetPaths = append(targetPaths, clean)
			}
		}
	}

	batch := make([]gitstore.BatchFile, 0, len(targetPaths))
	for _, cleanPath := range targetPaths {
		liveFC, err := s.store.GetFile(r.Context(), s.liveBranch, cleanPath)
		if errors.Is(err, gitstore.ErrNotFound) {
			batch = append(batch, gitstore.BatchFile{Path: cleanPath, Delete: true})
			continue
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		batch = append(batch, gitstore.BatchFile{Path: cleanPath, Content: liveFC.Content})
	}

	// Validate reverted widget/component TypeScript files just like normal saves and history restores.
	for _, bf := range batch {
		if bf.Delete {
			continue
		}
		low := strings.ToLower(bf.Path)
		if (strings.HasPrefix(bf.Path, "site/components/") || strings.HasPrefix(bf.Path, "site/widgets/")) && strings.HasSuffix(low, ".ts") {
			if err := validateWidgetTypeScript(string(bf.Content)); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "cannot revert to disallowed widget TypeScript: " + err.Error()})
				return
			}
		}
	}

	msg := fmt.Sprintf("revert: %d file(s) to %s", len(targetPaths), s.liveBranch)
	if len(targetPaths) == 1 {
		msg = fmt.Sprintf("revert: %s to %s", targetPaths[0], s.liveBranch)
	}
	if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	s.applyRevertedBatchEffects(r.Context(), batch)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"reverted": targetPaths,
		"count":    len(targetPaths),
	})
}

func (s *cmsServer) applyRevertedBatchEffects(ctx context.Context, batch []gitstore.BatchFile) {
	var needsSearchRebuild, needsRendererReload, needsFrontendRebuild, needsSchemaReload bool

	for _, bf := range batch {
		isAsset := isHydratedAssetPath(bf.Path)
		dir := path.Dir(bf.Path)
		isSchema := (dir == "site/schemas" || dir == "schemas") && (strings.HasSuffix(bf.Path, ".yaml") || strings.HasSuffix(bf.Path, ".yml"))
		isMediaManifest := strings.EqualFold(bf.Path, "site/content/media.yaml") || strings.EqualFold(bf.Path, "content/media.yaml")
		isContent := strings.HasPrefix(bf.Path, "site/content/") || strings.HasPrefix(bf.Path, "content/")
		isComponentTS := (strings.HasPrefix(bf.Path, "site/components/") || strings.HasPrefix(bf.Path, "site/widgets/")) && strings.HasSuffix(strings.ToLower(bf.Path), ".ts")

		if bf.Delete {
			if isAsset {
				if isRemoteGitStore(s.store) {
					_ = os.Remove(filepath.Join(s.assetRootDir(), filepath.FromSlash(bf.Path)))
				}
				needsRendererReload = true
				if isComponentTS {
					needsFrontendRebuild = true
				}
			}
			if isMediaManifest {
				s.invalidateMediaCache()
				needsSearchRebuild = true
			} else if isSchema {
				s.deleteDraftCacheFile(bf.Path)
				needsSchemaReload = true
				needsSearchRebuild = true
			} else if isContent {
				s.deleteDraftCacheFile(bf.Path)
				needsSearchRebuild = true
			}
			continue
		}

		if isAsset {
			s.syncLocalAssetAndReload(ctx, bf.Path, bf.Content)
			if isComponentTS {
				needsFrontendRebuild = true
			}
		}
		if isMediaManifest {
			s.invalidateMediaCache()
			needsSearchRebuild = true
		} else if isSchema {
			s.patchDraftCacheFile(bf.Path, bf.Content)
			needsSchemaReload = true
			needsSearchRebuild = true
		} else if isContent {
			s.patchDraftCacheFile(bf.Path, bf.Content)
			needsSearchRebuild = true
		}
	}

	if needsSchemaReload {
		if schemas, err := s.loadDraftSchemas(ctx); err == nil {
			s.getRenderer().SetSchemas(schemas)
		}
	}
	if needsRendererReload {
		_ = s.reloadRenderer(ctx)
	}
	if needsFrontendRebuild {
		s.triggerFrontendRebuild()
	}
	if needsSearchRebuild {
		s.scheduleSearchRebuild("*")
	}
	if s.collab != nil {
		schemas, _ := s.loadDraftSchemas(ctx)
		for _, bf := range batch {
			if resKey := resourceKeyForRepoPath(schemas, bf.Path); resKey != "" {
				sha := ""
				if !bf.Delete {
					sha = s.resolveSavedSHA(ctx, bf.Path, bf.Content)
				}
				s.emitResourceUpdate(nil, resKey, sha, "revert", bf.Delete)
			}
		}
	}
}
