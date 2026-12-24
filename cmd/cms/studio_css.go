package main

import (
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

var editableCSSFiles = []struct {
	Path  string
	Label string
}{
	{Path: "site/styles/themes/light.css", Label: "Light Theme CSS (shared layout + light palette)"},
	{Path: "site/styles/themes/dark.css", Label: "Dark Theme CSS (applied via browser/OS prefers-color-scheme: dark)"},
}

func cleanEditableCSSPath(p string) (string, bool) {
	raw := strings.TrimSpace(p)
	if raw == "" || strings.Contains(raw, "\\") {
		return "", false
	}
	clean := strings.TrimPrefix(path.Clean("/"+raw), "/")
	if strings.Contains(clean, "..") {
		return "", false
	}
	for _, dirPrefix := range []string{"site/styles/themes/", "styles/themes/"} {
		if strings.HasPrefix(clean, dirPrefix) && strings.HasSuffix(strings.ToLower(clean), ".css") {
			rest := strings.TrimPrefix(clean, dirPrefix)
			if rest != "" && rest != "." && !strings.Contains(rest, "/") {
				return clean, true
			}
		}
	}
	for _, dirPrefix := range []string{"site/components/", "site/widgets/"} {
		if strings.HasPrefix(clean, dirPrefix) && strings.HasSuffix(strings.ToLower(clean), ".css") {
			rest := strings.TrimPrefix(clean, dirPrefix)
			parts := strings.Split(rest, "/")
			if len(parts) == 2 && parts[0] != "" && parts[0] != "." && parts[1] != "" && parts[1] != "." {
				return clean, true
			}
		}
	}
	return "", false
}

func isEditableCSSPath(p string) bool {
	_, ok := cleanEditableCSSPath(p)
	return ok
}

func (s *cmsServer) handleAdminListCSS(w http.ResponseWriter, r *http.Request) {
	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	items := make([]adminFileItem, 0, 8)
	seenBase := make(map[string]bool)

	// 1. Primary editable theme stylesheets (light.css, dark.css)
	for _, f := range editableCSSFiles {
		base := path.Base(f.Path)
		seenBase[strings.ToLower(base)] = true
		var contentStr string
		var shaStr string
		if fc, err := s.store.GetFile(r.Context(), s.draftBranch, f.Path); err == nil {
			contentStr = string(fc.Content)
			shaStr = resolveFileSHA(fc, nil)
		} else if fc, err := s.store.GetFile(r.Context(), s.draftBranch, "styles/themes/"+base); err == nil {
			contentStr = string(fc.Content)
			shaStr = resolveFileSHA(fc, nil)
		} else if data, err := os.ReadFile(filepath.Join(siteRoot, "styles", "themes", base)); err == nil {
			contentStr = string(data)
			shaStr = gitstore.ContentSHA(data)
		}
		items = append(items, adminFileItem{
			Name:     "themes/" + base,
			Path:     f.Path,
			Label:    f.Label,
			Content:  contentStr,
			SHA:      shaStr,
			ReadOnly: false,
		})
	}

	// 2. Any additional site theme stylesheets under styles/themes/ (also editable)
	extraThemes := make(map[string]adminFileItem)
	for _, dir := range []string{"site/styles/themes", "styles/themes"} {
		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, dir); err == nil {
			for _, p := range paths {
				if !strings.HasSuffix(strings.ToLower(p), ".css") {
					continue
				}
				base := strings.ToLower(path.Base(p))
				if seenBase[base] {
					continue
				}
				if fc, err := s.store.GetFile(r.Context(), s.draftBranch, p); err == nil {
					extraThemes[p] = adminFileItem{
						Name:     "themes/" + path.Base(p),
						Path:     p,
						Label:    "Theme stylesheet",
						Content:  string(fc.Content),
						SHA:      resolveFileSHA(fc, nil),
						ReadOnly: false,
					}
					seenBase[base] = true
				}
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(siteRoot, "styles", "themes")); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".css") {
				continue
			}
			base := strings.ToLower(e.Name())
			if seenBase[base] {
				continue
			}
			p := "site/styles/themes/" + e.Name()
			if data, err := os.ReadFile(filepath.Join(siteRoot, "styles", "themes", e.Name())); err == nil {
				extraThemes[p] = adminFileItem{
					Name:     "themes/" + path.Base(p),
					Path:     p,
					Label:    "Theme stylesheet",
					Content:  string(data),
					SHA:      gitstore.ContentSHA(data),
					ReadOnly: false,
				}
				seenBase[base] = true
			}
		}
	}
	extraPaths := make([]string, 0, len(extraThemes))
	for p := range extraThemes {
		extraPaths = append(extraPaths, p)
	}
	sort.Strings(extraPaths)
	for _, p := range extraPaths {
		items = append(items, extraThemes[p])
	}

	writeJSON(w, http.StatusOK, map[string]any{"files": items})
}

func (s *cmsServer) handleAdminSaveCSS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var payload struct {
		Path        string `json:"path"`
		Content     string `json:"content"`
		ExpectedSHA string `json:"expected_sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	cleanPath, ok := cleanEditableCSSPath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "unsupported CSS path",
		})
		return
	}
	if ok, errMsg, line := renderer.ValidateCSS(payload.Content); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": errMsg,
			"line":  line,
		})
		return
	}

	expectedSHA := strings.TrimSpace(payload.ExpectedSHA)
	if expectedSHA == "" {
		expectedSHA = parseIfMatchSHA(r.Header.Get("If-Match"))
	}
	saveCtx := s.commitContext(r)
	if expectedSHA != "" {
		saveCtx = gitstore.WithExpectedSHA(saveCtx, expectedSHA)
	}
	msg := fmt.Sprintf("styles: update %s", cleanPath)
	if err := s.store.SaveFile(saveCtx, s.draftBranch, cleanPath, []byte(payload.Content), msg); err != nil {
		if errors.Is(err, gitstore.ErrConflict) {
			s.writeConflictJSON(w, r, cleanPath, expectedSHA)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.syncLocalAssetAndReload(r.Context(), cleanPath, []byte(payload.Content))
	newSHA := s.resolveSavedSHA(r.Context(), cleanPath, []byte(payload.Content))
	w.Header().Set("ETag", `"`+newSHA+`"`)
	s.emitResourceUpdate(r, "studio:css/"+cleanPath, newSHA, "ui", false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": cleanPath, "sha": newSHA})
}
