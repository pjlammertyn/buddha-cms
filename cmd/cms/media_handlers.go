package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (s *cmsServer) loadMediaManifest(ctx context.Context) ([]media.MediaItem, error) {
	if !s.devReload {
		s.mediaMu.RLock()
		if s.mediaLoaded {
			cp := make([]media.MediaItem, len(s.mediaItems))
			copy(cp, s.mediaItems)
			s.mediaMu.RUnlock()
			return cp, nil
		}
		s.mediaMu.RUnlock()
	}

	var items []media.MediaItem
	fc, err := s.store.GetFile(ctx, s.draftBranch, "site/content/media.yaml")
	if err != nil && errors.Is(err, gitstore.ErrNotFound) {
		fc, err = s.store.GetFile(ctx, s.draftBranch, "content/media.yaml")
	}
	if err == nil {
		items, err = media.ParseMediaManifest(fc.Content)
		if err != nil {
			return nil, err
		}
	} else if errors.Is(err, gitstore.ErrNotFound) {
		// One-time seed fallback from disk if site/content/media.yaml is not yet in Git
		siteRoot := siteRootFromTemplatesDir(s.templatesDir)
		items, _ = media.LoadOrScanMedia(filepath.Join(siteRoot, "media_lib"), filepath.Join(siteRoot, "content"))
	} else {
		return nil, err
	}

	s.mediaMu.Lock()
	s.mediaItems = items
	s.mediaLoaded = true
	cp := make([]media.MediaItem, len(items))
	copy(cp, items)
	s.mediaMu.Unlock()
	return cp, nil
}

func (s *cmsServer) updateMediaCache(items []media.MediaItem) {
	s.mediaMu.Lock()
	s.mediaItems = items
	s.mediaLoaded = true
	s.mediaMu.Unlock()
}

func (s *cmsServer) invalidateMediaCache() {
	s.mediaMu.Lock()
	s.mediaItems = nil
	s.mediaLoaded = false
	s.mediaMu.Unlock()
}

func (s *cmsServer) handleMediaList(w http.ResponseWriter, r *http.Request) {
	items, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 24
	}

	var allowedBases map[string]bool
	if rawBases := strings.TrimSpace(q.Get("bases")); rawBases != "" {
		allowedBases = make(map[string]bool)
		for _, b := range strings.Split(rawBases, ",") {
			if clean := strings.TrimRight(strings.TrimSpace(b), "/"); clean != "" {
				allowedBases[clean] = true
			}
		}
	}

	paged := media.PaginateMedia(items, q.Get("q"), q.Get("kind"), allowedBases, page, limit)
	writeJSON(w, http.StatusOK, paged)
}

type mediaUsage struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // "content" | "template" | "style"
	Label   string `json:"label"`
	EditURL string `json:"edit_url,omitempty"`
}

func (s *cmsServer) findMediaUsages(ctx context.Context, base, mediaURL string) ([]mediaUsage, error) {
	needles := make([]string, 0, 3)
	addNeedle := func(v string) {
		clean := strings.TrimRight(strings.TrimSpace(v), "/")
		if clean == "" {
			return
		}
		for _, existing := range needles {
			if existing == clean {
				return
			}
		}
		needles = append(needles, clean)
	}
	addNeedle(base)
	addNeedle(mediaURL)
	if folderSlug := path.Base(strings.TrimRight(base, "/")); folderSlug != "" && folderSlug != "." && folderSlug != "/" {
		addNeedle(folderSlug)
	}
	if len(needles) == 0 {
		return nil, nil
	}

	needleBytes := make([][]byte, len(needles))
	for i, n := range needles {
		needleBytes[i] = []byte(n)
	}
	containsAny := func(raw []byte) bool {
		for _, n := range needleBytes {
			if bytes.Contains(raw, n) {
				return true
			}
		}
		return false
	}

	schemas, _ := s.loadDraftSchemas(ctx)
	byFolder := make(map[string]*content.Schema, len(schemas))
	for _, sc := range schemas {
		if sc != nil && !sc.IsSingleton() {
			byFolder[sc.CleanFolder()] = sc
		}
	}

	seenPaths := make(map[string]bool)
	var usages []mediaUsage
	addUsage := func(u mediaUsage) {
		if seenPaths[u.Path] {
			return
		}
		seenPaths[u.Path] = true
		usages = append(usages, u)
	}

	checkContentFile := func(p string, raw []byte) {
		if p == "site/content/media.yaml" || p == "content/media.yaml" {
			return
		}
		if !containsAny(raw) {
			return
		}
		label := p
		editURL := ""
		if sc, ok := byFolder[path.Dir(p)]; ok && strings.HasSuffix(p, ".md") {
			slug := strings.TrimSuffix(path.Base(p), ".md")
			label = fmt.Sprintf("%s: %s", sc.LabelForLang(""), slug)
			editURL = fmt.Sprintf("/admin/entities/%s/edit/%s", sc.Name, slug)
		} else if p == "site/content/settings.yaml" || p == "content/settings.yaml" {
			label = fmt.Sprintf("Site Settings (%s)", p)
			editURL = "/admin/settings/"
		}
		addUsage(mediaUsage{Path: p, Kind: "content", Label: label, EditURL: editURL})
	}

	// 1. Scan all site/content/ (and legacy content/) files in Draft (excluding media.yaml itself).
	// For remote Git stores (GitLab/GitHub/Forgejo), scan the in-memory Draft cache instead of
	// making hundreds of sequential HTTP GetFile requests on every click.
	if isRemoteGitStore(s.store) {
		if !s.isDraftCacheLoaded() {
			_, _ = s.loadDraftSiteOnly(ctx)
		}
		if s.draftIndex != nil {
			if refs, idxErr := s.draftIndex.FindMediaUsages(ctx, needles); idxErr == nil {
				for _, ref := range refs {
					p := ref.SourcePath
					if p == "site/content/media.yaml" || p == "content/media.yaml" {
						continue
					}
					label := p
					editURL := ""
					if sc, ok := byFolder[path.Dir(p)]; ok && strings.HasSuffix(p, ".md") {
						slug := strings.TrimSuffix(path.Base(p), ".md")
						label = fmt.Sprintf("%s: %s", sc.LabelForLang(""), slug)
						editURL = fmt.Sprintf("/admin/entities/%s/edit/%s", sc.Name, slug)
					} else if p == "site/content/settings.yaml" || p == "content/settings.yaml" {
						label = fmt.Sprintf("Site Settings (%s)", p)
						editURL = "/admin/settings/"
					}
					addUsage(mediaUsage{Path: p, Kind: "content", Label: label, EditURL: editURL})
				}
			}
		} else {
			s.draftCacheMu.RLock()
			for p, raw := range s.draftCacheFiles {
				if strings.HasPrefix(p, "site/content/") || strings.HasPrefix(p, "content/") {
					checkContentFile(p, raw)
				}
			}
			s.draftCacheMu.RUnlock()
		}
	} else {
		for _, contentRoot := range []string{"site/content", "content"} {
			if contentPaths, err := s.store.ListFiles(ctx, s.draftBranch, contentRoot); err == nil {
				for _, p := range contentPaths {
					if p == "site/content/media.yaml" || p == "content/media.yaml" {
						continue
					}
					fc, err := s.store.GetFile(ctx, s.draftBranch, p)
					if err != nil {
						continue
					}
					checkContentFile(p, fc.Content)
				}
			}
		}
	}

	// 2. Scan all site/templates/, site/components/, and site/styles/ files.
	// Remote Git stores already hydrate these directories to local disk at startup and on sync,
	// so scanning local disk avoids sequential remote HTTP calls per file.
	if !isRemoteGitStore(s.store) {
		for _, tmplRoot := range []string{"site/templates", "site/components", "site/widgets", "templates"} {
			if tmplPaths, err := s.store.ListFiles(ctx, s.draftBranch, tmplRoot); err == nil {
				for _, p := range tmplPaths {
					if !strings.HasSuffix(p, ".html") && !strings.HasSuffix(p, ".css") {
						continue
					}
					fc, err := s.store.GetFile(ctx, s.draftBranch, p)
					if err != nil || !containsAny(fc.Content) {
						continue
					}
					kind := "template"
					editURL := "/admin/templates/"
					if strings.HasPrefix(p, "site/components/") || strings.HasPrefix(p, "site/widgets/") {
						editURL = "/admin/components/"
						if strings.HasSuffix(p, ".css") {
							kind = "style"
						}
					}
					addUsage(mediaUsage{Path: p, Kind: kind, Label: p, EditURL: editURL})
				}
			}
		}
		for _, styleRoot := range []string{"site/styles", "styles"} {
			if stylePaths, err := s.store.ListFiles(ctx, s.draftBranch, styleRoot); err == nil {
				for _, p := range stylePaths {
					if !strings.HasSuffix(p, ".css") {
						continue
					}
					fc, err := s.store.GetFile(ctx, s.draftBranch, p)
					if err != nil || !containsAny(fc.Content) {
						continue
					}
					addUsage(mediaUsage{Path: p, Kind: "style", Label: p, EditURL: "/admin/css/"})
				}
			}
		}
	}

	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	siteRoot := siteRootFromTemplatesDir(tmplDir)
	_ = filepath.WalkDir(tmplDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(d.Name(), ".html") && !strings.HasSuffix(d.Name(), ".css")) {
			return nil
		}
		rel, err := filepath.Rel(tmplDir, full)
		if err != nil {
			return nil
		}
		repoPath := "site/templates/" + filepath.ToSlash(rel)
		if seenPaths[repoPath] {
			return nil
		}
		if raw, err := os.ReadFile(full); err == nil && containsAny(raw) {
			kind := "template"
			if strings.HasSuffix(repoPath, ".css") {
				kind = "style"
			}
			addUsage(mediaUsage{Path: repoPath, Kind: kind, Label: repoPath, EditURL: "/admin/templates/"})
		}
		return nil
	})

	for _, sub := range []string{"components", "widgets"} {
		bundleDir := filepath.Join(siteRoot, sub)
		repoPrefix := "site/" + sub + "/"
		_ = filepath.WalkDir(bundleDir, func(full string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || (!strings.HasSuffix(d.Name(), ".html") && !strings.HasSuffix(d.Name(), ".css")) {
				return nil
			}
			rel, err := filepath.Rel(bundleDir, full)
			if err != nil {
				return nil
			}
			repoPath := repoPrefix + filepath.ToSlash(rel)
			if seenPaths[repoPath] {
				return nil
			}
			if raw, err := os.ReadFile(full); err == nil && containsAny(raw) {
				kind := "template"
				if strings.HasSuffix(repoPath, ".css") {
					kind = "style"
				}
				addUsage(mediaUsage{Path: repoPath, Kind: kind, Label: repoPath, EditURL: "/admin/components/"})
			}
			return nil
		})
	}

	stylesDir := filepath.Join(siteRoot, "styles")
	_ = filepath.WalkDir(stylesDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".css") {
			return nil
		}
		rel, err := filepath.Rel(stylesDir, full)
		if err != nil {
			return nil
		}
		repoPath := "site/styles/" + filepath.ToSlash(rel)
		if seenPaths[repoPath] {
			return nil
		}
		if raw, err := os.ReadFile(full); err == nil && containsAny(raw) {
			addUsage(mediaUsage{Path: repoPath, Kind: "style", Label: repoPath, EditURL: "/admin/css/"})
		}
		return nil
	})

	sort.Slice(usages, func(i, j int) bool {
		return usages[i].Path < usages[j].Path
	})

	return usages, nil
}

func (s *cmsServer) filterMediaUsagesForRequest(ctx context.Context, r *http.Request, usages []mediaUsage) ([]mediaUsage, error) {
	if s.auth == nil || !s.auth.Enabled() || len(usages) == 0 {
		if usages == nil {
			return []mediaUsage{}, nil
		}
		return usages, nil
	}
	schemas, err := s.loadDraftSchemas(ctx)
	if err != nil {
		return nil, err
	}
	filtered := make([]mediaUsage, 0, len(usages))
	for _, u := range usages {
		if u.Kind == "content" {
			sc := resolveContentSchemaForPath(schemas, u.Path)
			if sc == nil {
				continue
			}
			allowed, err := s.checkSchemaAccess(ctx, r, sc.Name, false)
			if err != nil || !allowed {
				continue
			}
		}
		filtered = append(filtered, u)
	}
	return filtered, nil
}

func (s *cmsServer) handleMediaReferences(w http.ResponseWriter, r *http.Request) {
	targetBase := strings.TrimSpace(r.URL.Query().Get("base"))
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}
	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	normTarget := strings.TrimRight(targetBase, "/")
	var matched *media.MediaItem
	for i := range existing {
		if strings.TrimRight(existing[i].Base, "/") == normTarget || (existing[i].URL != "" && strings.TrimRight(existing[i].URL, "/") == normTarget) {
			matched = &existing[i]
			break
		}
	}
	if matched == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}
	usages, err := s.findMediaUsages(r.Context(), matched.Base, matched.URL)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	usages, err = s.filterMediaUsagesForRequest(r.Context(), r, usages)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"base":   matched.Base,
		"usages": usages,
	})
}

func (s *cmsServer) handleMediaUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var payload struct {
		Base        string  `json:"base"`
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Alt         *string `json:"alt"`
		Credit      *string `json:"credit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
		return
	}
	targetBase := strings.TrimRight(strings.TrimSpace(payload.Base), "/")
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	updated := make([]media.MediaItem, len(existing))
	copy(updated, existing)
	foundIdx := -1
	for i := range updated {
		if strings.TrimRight(updated[i].Base, "/") == targetBase || (updated[i].URL != "" && strings.TrimRight(updated[i].URL, "/") == targetBase) {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}

	if payload.Title != nil {
		updated[foundIdx].Title = strings.TrimSpace(*payload.Title)
	}
	if payload.Description != nil {
		updated[foundIdx].Description = strings.TrimSpace(*payload.Description)
	}
	if payload.Alt != nil {
		updated[foundIdx].Alt = strings.TrimSpace(*payload.Alt)
	}
	if payload.Credit != nil {
		updated[foundIdx].Credit = strings.TrimSpace(*payload.Credit)
	}

	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	commitMsg := fmt.Sprintf("media: update metadata for %s", updated[foundIdx].Base)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"item": updated[foundIdx],
	})
}

func (s *cmsServer) handleMediaDelete(w http.ResponseWriter, r *http.Request) {
	targetBase := strings.TrimSpace(r.URL.Query().Get("base"))
	if targetBase == "" && r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var payload struct {
			Base string `json:"base"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		targetBase = strings.TrimSpace(payload.Base)
	}
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	updated, removed := media.RemoveMediaItem(existing, targetBase)
	if removed == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}

	// Refuse deletion if the media item is referenced anywhere in content/, templates/, or styles/
	usages, err := s.findMediaUsages(r.Context(), removed.Base, removed.URL)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	if len(usages) > 0 {
		visibleUsages, filterErr := s.filterMediaUsagesForRequest(r.Context(), r, usages)
		if filterErr != nil {
			writeInternalJSONError(w, r, "request failed", filterErr)
			return
		}
		resp := map[string]any{
			"ok":     false,
			"in_use": true,
			"error":  "media is currently in use",
			"usages": visibleUsages,
		}
		if hidden := len(usages) - len(visibleUsages); hidden > 0 {
			resp["hidden_usages"] = hidden
		}
		writeJSON(w, http.StatusConflict, resp)
		return
	}

	folderSlug := path.Base(strings.TrimRight(removed.Base, "/"))
	if folderSlug == "" || folderSlug == "." || folderSlug == ".." {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid media folder"})
		return
	}
	var filenames []string
	if removed.Filename != "" {
		filenames = append(filenames, removed.Filename)
	}
	for _, width := range removed.Widths {
		filenames = append(filenames, fmt.Sprintf("%dw.webp", width))
	}

	storageMode := "local"
	if s.mediaStore != nil {
		storageMode = s.mediaStore.Mode()
		if err := s.mediaStore.DeleteMedia(r.Context(), folderSlug, filenames); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	}

	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	commitMsg := fmt.Sprintf("media: delete %s (%s)", removed.Base, storageMode)
	if storageMode == "local" || storageMode == "git" {
		batch := make([]gitstore.BatchFile, 0, len(filenames)+1)
		for _, mediaPrefix := range []string{"site/media_lib", "media_lib"} {
			if existingFiles, err := s.store.ListFiles(r.Context(), s.draftBranch, path.Join(mediaPrefix, folderSlug)); err == nil {
				for _, fp := range existingFiles {
					batch = append(batch, gitstore.BatchFile{Path: fp, Delete: true})
				}
			}
		}
		batch = append(batch, gitstore.BatchFile{Path: "site/content/media.yaml", Content: manifestBytes})
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, commitMsg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	} else {
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	}

	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": removed.Base,
	})
}

func (s *cmsServer) handleMediaUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20) // 32 MiB max batch upload
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload exceeds limit or invalid multipart form"})
		return
	}

	slug := r.FormValue("slug")
	alt := r.FormValue("alt")

	// 1. Check if client provided pre-converted WebP variants from client-side WebAssembly
	variants, hashSeed, varErr := parseMultipartVariants(r)
	if varErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": varErr.Error()})
		return
	}

	if len(variants) > 0 {
		if slug == "" {
			slug = "image"
		}
		item, batchFiles, err := media.PrepareMediaBatch(slug, alt, hashSeed, variants)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		folderSlug := path.Base(item.Base)
		storageMode := "local"
		if s.mediaStore != nil {
			storageMode = s.mediaStore.Mode()
		}

		// Store binaries in configured storage backend (local disk, S3, or SFTP)
		if s.mediaStore != nil {
			publicBase, err := s.mediaStore.StoreVariants(r.Context(), folderSlug, variants)
			if err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
			item.Base = publicBase
		}

		// Update content/media.yaml metadata manifest on Draft branch
		existing, err := s.loadMediaManifest(r.Context())
		if err != nil {
			existing = nil
		}
		updated := media.UpsertMediaItem(existing, *item)
		manifestBytes, err := media.MarshalMediaManifest(updated)
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}

		commitMsg := fmt.Sprintf("media: upload responsive WebP variants %s (%s)", item.Base, storageMode)
		if storageMode == "local" || storageMode == "git" {
			// Local / Git mode: commit variants + content/media.yaml together to Draft
			batchFiles = append(batchFiles, gitstore.BatchFile{
				Path:    "site/content/media.yaml",
				Content: manifestBytes,
			})
			if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batchFiles, commitMsg); err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
		} else {
			// S3 / SFTP mode: binaries live off-Git; commit only lightweight content/media.yaml
			if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
		}

		s.updateMediaCache(updated)
		s.scheduleSearchRebuild("media")

		writeJSON(w, http.StatusOK, map[string]any{
			"base":       item.Base,
			"widths":     item.Widths,
			"alt":        item.Alt,
			"slug":       item.Slug,
			"created_at": item.CreatedAt,
			"storage":    storageMode,
		})
		return
	}

	// 2. Document / non-image file upload (PDF, DOCX, XLSX, CSV, ZIP, SVG, etc.) or raw image fallback
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file or variant files in upload"})
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read uploaded file"})
		return
	}

	if slug == "" {
		slug = strings.TrimSuffix(header.Filename, filepath.Ext(header.Filename))
	}

	// Non-image documents/media files (PDF, DOCX, XLSX, etc.)
	if ok, defaultMIME := media.IsAllowedDocumentFilename(header.Filename); ok {
		item, batchFiles, err := media.PrepareFileBatch(slug, alt, header.Filename, defaultMIME, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		folderSlug := path.Base(item.Base)
		storageMode := "local"
		if s.mediaStore != nil {
			storageMode = s.mediaStore.Mode()
			publicURL, err := s.mediaStore.StoreFile(r.Context(), folderSlug, item.Filename, item.MimeType, raw)
			if err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
			item.URL = publicURL
			item.Base = strings.TrimSuffix(publicURL, "/"+item.Filename)
		}

		existing, err := s.loadMediaManifest(r.Context())
		if err != nil {
			existing = nil
		}
		updated := media.UpsertMediaItem(existing, *item)
		manifestBytes, err := media.MarshalMediaManifest(updated)
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}

		commitMsg := fmt.Sprintf("media: upload file %s (%s)", item.Filename, storageMode)
		if storageMode == "local" || storageMode == "git" {
			batchFiles = append(batchFiles, gitstore.BatchFile{
				Path:    "site/content/media.yaml",
				Content: manifestBytes,
			})
			if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batchFiles, commitMsg); err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
		} else {
			if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
		}

		s.updateMediaCache(updated)
		s.scheduleSearchRebuild("media")

		writeJSON(w, http.StatusOK, map[string]any{
			"base":       item.Base,
			"url":        item.URL,
			"kind":       item.Kind,
			"filename":   item.Filename,
			"mime_type":  item.MimeType,
			"size":       item.Size,
			"alt":        item.Alt,
			"slug":       item.Slug,
			"created_at": item.CreatedAt,
			"storage":    storageMode,
		})
		return
	}

	res, err := media.ProcessImage(raw, slug, alt)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	folderSlug := path.Base(res.Asset.Base)
	storageMode := "local"
	if s.mediaStore != nil {
		storageMode = s.mediaStore.Mode()
		var procVariants []media.VariantFile
		for _, bf := range res.Files {
			name := path.Base(bf.Path)
			if strings.HasSuffix(name, "w.webp") {
				if wVal, convErr := strconv.Atoi(strings.TrimSuffix(name, "w.webp")); convErr == nil && wVal > 0 {
					procVariants = append(procVariants, media.VariantFile{Width: wVal, Content: bf.Content})
				}
			}
		}
		publicBase, storeErr := s.mediaStore.StoreVariants(r.Context(), folderSlug, procVariants)
		if storeErr != nil {
			writeInternalJSONError(w, r, "request failed", storeErr)
			return
		}
		res.Asset.Base = publicBase
	}

	mediaItem := media.MediaItem{
		Base:      res.Asset.Base,
		Widths:    res.Asset.Widths,
		Alt:       res.Asset.Alt,
		Slug:      media.Slugify(slug),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		existing = nil
	}
	updated := media.UpsertMediaItem(existing, mediaItem)
	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	commitMsg := fmt.Sprintf("media: upload responsive WebP %s (%s)", res.Asset.Base, storageMode)
	if storageMode == "local" || storageMode == "git" {
		batch := append(res.Files, gitstore.BatchFile{
			Path:    "site/content/media.yaml",
			Content: manifestBytes,
		})
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, commitMsg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	} else {
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	}

	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")

	writeJSON(w, http.StatusOK, res.Asset)
}

const maxMediaUploadVariants = 12

func parseMultipartVariants(r *http.Request) ([]media.VariantFile, []byte, error) {
	if r.MultipartForm == nil {
		return nil, nil, nil
	}
	var variants []media.VariantFile
	var hashSeed []byte
	for key, headers := range r.MultipartForm.File {
		for _, hdr := range headers {
			name := hdr.Filename
			width := 0
			if idx := strings.Index(name, "w.webp"); idx > 0 {
				width, _ = strconv.Atoi(name[:idx])
			} else if idx := strings.Index(key, "variant_"); idx >= 0 {
				wStr := strings.TrimSuffix(strings.TrimPrefix(key, "variant_"), "w")
				width, _ = strconv.Atoi(wStr)
			}
			if width <= 0 {
				continue
			}
			if len(variants) >= maxMediaUploadVariants {
				return nil, nil, fmt.Errorf("too many image variants (max %d)", maxMediaUploadVariants)
			}

			f, err := hdr.Open()
			if err != nil {
				continue
			}
			data, err := io.ReadAll(io.LimitReader(f, 16<<20))
			_ = f.Close()
			if err != nil || len(data) == 0 {
				continue
			}

			if len(hashSeed) == 0 {
				hashSeed = data
			}
			variants = append(variants, media.VariantFile{
				Width:   width,
				Content: data,
			})
		}
	}
	return variants, hashSeed, nil
}

func (s *cmsServer) commitMediaBatch(r *http.Request, updated []media.MediaItem, batchFiles []gitstore.BatchFile, storageMode, commitMsg string) error {
	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		return err
	}
	if storageMode == "local" || storageMode == "git" {
		files := make([]gitstore.BatchFile, 0, len(batchFiles)+1)
		files = append(files, batchFiles...)
		files = append(files, gitstore.BatchFile{
			Path:    "site/content/media.yaml",
			Content: manifestBytes,
		})
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, files, commitMsg); err != nil {
			return err
		}
	} else {
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
			return err
		}
	}
	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")
	return nil
}

func (s *cmsServer) handleMediaReplace(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20) // 32 MiB max replace upload
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload exceeds limit or invalid multipart form"})
		return
	}

	targetBase := strings.TrimRight(strings.TrimSpace(r.FormValue("base")), "/")
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	var existingItem *media.MediaItem
	for i := range existing {
		if strings.TrimRight(existing[i].Base, "/") == targetBase || (existing[i].URL != "" && strings.TrimRight(existing[i].URL, "/") == targetBase) {
			existingItem = &existing[i]
			break
		}
	}
	if existingItem == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}

	folderSlug := path.Base(strings.TrimRight(existingItem.Base, "/"))
	if folderSlug == "" || folderSlug == "." || folderSlug == ".." {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid media folder"})
		return
	}
	variants, _, varErr := parseMultipartVariants(r)
	if varErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": varErr.Error()})
		return
	}
	storageMode := "local"
	if s.mediaStore != nil {
		storageMode = s.mediaStore.Mode()
	}

	if existingItem.EffectiveKind() == "image" {
		var updatedItem *media.MediaItem
		var batchFiles []gitstore.BatchFile

		if len(variants) > 0 {
			updatedItem, batchFiles, err = media.PrepareReplaceMediaBatch(*existingItem, variants)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		} else {
			file, header, fErr := r.FormFile("file")
			if fErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing image file or variant files"})
				return
			}
			defer file.Close()
			if ok, _ := media.IsAllowedDocumentFilename(header.Filename); ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "existing asset is an image; upload a raster image (JPEG, PNG, WebP, GIF) to overwrite it"})
				return
			}
			raw, rErr := io.ReadAll(io.LimitReader(file, 32<<20))
			if rErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read uploaded file"})
				return
			}
			updatedItem, variants, batchFiles, err = media.ProcessImageInFolder(raw, *existingItem)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}

		if s.mediaStore != nil {
			publicBase, storeErr := s.mediaStore.StoreVariants(r.Context(), folderSlug, variants)
			if storeErr != nil {
				writeInternalJSONError(w, r, "request failed", storeErr)
				return
			}
			updatedItem.Base = publicBase
		}

		newWidths := make(map[int]bool, len(updatedItem.Widths))
		for _, wVal := range updatedItem.Widths {
			newWidths[wVal] = true
		}
		var obsoleteFilenames []string
		for _, oldW := range existingItem.Widths {
			if !newWidths[oldW] {
				obsoleteFilenames = append(obsoleteFilenames, fmt.Sprintf("%dw.webp", oldW))
			}
		}

		if storageMode == "local" || storageMode == "git" {
			keepPaths := make(map[string]bool, len(batchFiles))
			for _, bf := range batchFiles {
				keepPaths[bf.Path] = true
			}
			for _, mediaPrefix := range []string{"site/media_lib", "media_lib"} {
				if oldFiles, listErr := s.store.ListFiles(r.Context(), s.draftBranch, path.Join(mediaPrefix, folderSlug)); listErr == nil {
					for _, fp := range oldFiles {
						if !keepPaths[fp] {
							batchFiles = append(batchFiles, gitstore.BatchFile{Path: fp, Delete: true})
						}
					}
				}
			}
			if ls, ok := s.mediaStore.(*media.LocalStorage); ok {
				for _, fn := range obsoleteFilenames {
					_ = os.Remove(filepath.Join(ls.MediaDir, folderSlug, fn))
				}
			}
		} else if s.mediaStore != nil && len(obsoleteFilenames) > 0 {
			if delErr := s.mediaStore.DeleteMedia(r.Context(), folderSlug, obsoleteFilenames); delErr != nil {
				writeInternalJSONError(w, r, "request failed", delErr)
				return
			}
		}

		updated := media.UpsertMediaItem(existing, *updatedItem)
		commitMsg := fmt.Sprintf("media: replace image %s (%s)", updatedItem.Base, storageMode)
		if err := s.commitMediaBatch(r, updated, batchFiles, storageMode, commitMsg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"item":    updatedItem,
			"storage": storageMode,
		})
		return
	}

	// Overwrite existing document / non-image file in place
	if len(variants) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "existing asset is a document; upload a matching document file to overwrite it"})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file in replace upload"})
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read uploaded file"})
		return
	}

	updatedItem, batchFiles, err := media.PrepareReplaceFileBatch(*existingItem, header.Filename, raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if s.mediaStore != nil {
		publicURL, storeErr := s.mediaStore.StoreFile(r.Context(), folderSlug, updatedItem.Filename, updatedItem.MimeType, raw)
		if storeErr != nil {
			writeInternalJSONError(w, r, "request failed", storeErr)
			return
		}
		updatedItem.URL = publicURL
		updatedItem.Base = strings.TrimSuffix(publicURL, "/"+updatedItem.Filename)
	}

	updated := media.UpsertMediaItem(existing, *updatedItem)
	commitMsg := fmt.Sprintf("media: replace file %s (%s)", updatedItem.Filename, storageMode)
	if err := s.commitMediaBatch(r, updated, batchFiles, storageMode, commitMsg); err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"item":    updatedItem,
		"storage": storageMode,
	})
}
