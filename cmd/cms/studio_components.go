package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type adminComponentBundle struct {
	Name        string          `json:"name"`
	Scope       string          `json:"scope"` // "site", "widget", or "builtin"
	RootDir     string          `json:"root_dir,omitempty"`
	HasOverride bool            `json:"has_override,omitempty"`
	Files       []adminFileItem `json:"files"`
}

var validComponentDirRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func sanitizeSiteComponentFilePath(raw string) (compName, fileName, repoPath string, ok bool) {
	clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(raw)), "/")
	if clean == "" || strings.Contains(clean, "..") {
		return "", "", "", false
	}
	var rest string
	switch {
	case strings.HasPrefix(clean, "site/components/"):
		rest = strings.TrimPrefix(clean, "site/components/")
	case strings.HasPrefix(clean, "site/widgets/"):
		rest = strings.TrimPrefix(clean, "site/widgets/")
	default:
		return "", "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	if !validComponentDirRegex.MatchString(parts[0]) {
		return "", "", "", false
	}
	ext := strings.ToLower(path.Ext(parts[1]))
	if ext != ".html" && ext != ".css" && ext != ".yaml" && ext != ".yml" && ext != ".ts" {
		return "", "", "", false
	}
	return parts[0], parts[1], clean, true
}

var (
	importMetaRegex  = regexp.MustCompile(`\bimport\s*\.\s*meta\b`)
	tsSpecifierRegex = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(\s*|\bimport\s+)(?:'([^']*)'|"([^"]*)"|` + "`([^`]*)`" + `)`)
)

var nodeBuiltinModules = map[string]bool{
	"assert": true, "async_hooks": true, "buffer": true, "child_process": true,
	"cluster": true, "console": true, "constants": true, "crypto": true,
	"dgram": true, "diagnostics_channel": true, "dns": true, "domain": true,
	"events": true, "fs": true, "http": true, "http2": true, "https": true,
	"inspector": true, "module": true, "net": true, "os": true, "path": true,
	"perf_hooks": true, "process": true, "punycode": true, "querystring": true,
	"readline": true, "repl": true, "stream": true, "string_decoder": true,
	"sys": true, "timers": true, "tls": true, "trace_events": true, "tty": true,
	"url": true, "util": true, "v8": true, "vm": true, "wasi": true,
	"worker_threads": true, "zlib": true,
}

// validateWidgetTypeScript performs pre-save defense-in-depth validation on custom site
// widget/component TypeScript files to reject disallowed import specifiers and import.meta usage.
// Neither pre-save validation nor Vite hooks are a security boundary; the isolated, secret-less
// cmd/widget-builder sidecar (WIDGET_BUILDER_URL) is the authoritative isolation boundary.
func validateWidgetTypeScript(src string) error {
	if importMetaRegex.MatchString(src) {
		return errors.New("import.meta is forbidden in site widgets/components")
	}
	for _, m := range tsSpecifierRegex.FindAllStringSubmatch(src, -1) {
		spec := m[1]
		if spec == "" {
			spec = m[2]
		}
		if spec == "" {
			spec = m[3]
		}
		trimmed := strings.TrimSpace(spec)
		if trimmed == "" {
			continue
		}
		clean := trimmed
		if idx := strings.IndexByte(clean, '#'); idx >= 0 {
			clean = clean[:idx]
		}
		if idx := strings.IndexByte(clean, '?'); idx >= 0 {
			clean = clean[:idx]
		}
		lower := strings.ToLower(clean)
		if strings.ContainsRune(clean, 0) ||
			strings.Contains(clean, "\\") ||
			strings.HasPrefix(lower, "/@fs/") ||
			strings.HasPrefix(lower, "file:") ||
			strings.HasPrefix(lower, "node:") ||
			strings.Contains(lower, "%2f") ||
			strings.Contains(lower, "%5c") ||
			strings.Contains(lower, "%2e%2e") {
			return fmt.Errorf("disallowed import specifier in site widget/component: %q", spec)
		}
		if strings.HasPrefix(clean, "/") {
			return fmt.Errorf("absolute import specifier is forbidden in site widgets/components: %q", spec)
		}
		if strings.HasPrefix(clean, ".") {
			rel := path.Clean(clean)
			if rel == "../.." || strings.HasPrefix(rel, "../../") {
				return fmt.Errorf("relative import escapes site widget/component directory: %q", spec)
			}
			continue
		}
		head := clean
		if idx := strings.IndexByte(head, '/'); idx >= 0 {
			head = head[:idx]
		}
		if nodeBuiltinModules[head] {
			return fmt.Errorf("node built-in import is forbidden in site widgets/components: %q", spec)
		}
	}
	return nil
}

// sanitizedViteBuildEnv constructs an allowlisted environment for child Node/Vite processes
// so secrets such as GIT_TOKEN, OIDC_SESSION_SECRET, and API keys are never inherited.
func sanitizedViteBuildEnv(siteDir string) []string {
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

// runFrontendViteBuild runs Vite build synchronously if Vite is installed locally.
// Used at startup when remote Git hydration populates site/components/*/*.ts or site/widgets/*/*.ts.
func runFrontendViteBuild(frontendDistDir, siteDir string) (bool, error) {
	if strings.TrimSpace(frontendDistDir) == "" {
		return false, nil
	}
	frontendRoot := filepath.Dir(filepath.Clean(frontendDistDir))
	viteBin := filepath.Join(frontendRoot, "node_modules", "vite", "bin", "vite.js")
	if _, err := os.Stat(viteBin); err != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// #nosec G204 -- fixed Vite build invocation with validated internal viteBin path
	cmd := exec.CommandContext(ctx, "node", viteBin, "build")
	cmd.Dir = frontendRoot
	cmd.Env = sanitizedViteBuildEnv(siteDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return true, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// parseWidgetBuilderEndpoint builds an HTTP client and /build endpoint URL for either
// a Unix domain socket ("unix:///run/cms-builder/builder.sock") or HTTP(S) base URL.
func parseWidgetBuilderEndpoint(rawURL string) (*http.Client, string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, "", errors.New("widget builder URL is empty")
	}
	if strings.HasPrefix(trimmed, "unix://") {
		sockPath := strings.TrimPrefix(trimmed, "unix://")
		if strings.TrimSpace(sockPath) == "" {
			return nil, "", errors.New("widget builder unix socket path is empty")
		}
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sockPath)
				},
			},
		}
		return client, "http://widget-builder/build", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, "", fmt.Errorf("invalid widget builder URL %q: %w", trimmed, err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, "", fmt.Errorf("widget builder URL must use unix://, http://, or https://: %q", trimmed)
	}
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, strings.TrimRight(trimmed, "/") + "/build", nil
}

// callRemoteWidgetBuild asks the isolated, secret-less widget-builder sidecar to run Vite build.
func callRemoteWidgetBuild(ctx context.Context, builderURL, token string) error {
	client, endpoint, err := parseWidgetBuilderEndpoint(builderURL)
	if err != nil {
		return err
	}
	if tr, ok := client.Transport.(*http.Transport); ok && tr != nil {
		defer tr.CloseIdleConnections()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if t := strings.TrimSpace(token); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("widget builder request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK || !out.OK {
		msg := strings.TrimSpace(out.Error)
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		if msg == "" {
			msg = resp.Status
		}
		return fmt.Errorf("widget builder returned %d: %s", resp.StatusCode, msg)
	}
	return nil
}

func isTransientBuilderConnError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no such file or directory") || strings.Contains(low, "connection refused")
}

// callRemoteWidgetBuildWithRetry waits briefly for a sidecar socket/port to come online at startup.
func callRemoteWidgetBuildWithRetry(ctx context.Context, builderURL, token string, maxWait time.Duration) error {
	start := time.Now()
	for {
		err := callRemoteWidgetBuild(ctx, builderURL, token)
		if err == nil {
			return nil
		}
		if !isTransientBuilderConnError(err) || time.Since(start) >= maxWait || ctx.Err() != nil {
			return err
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

// triggerFrontendRebuild runs Vite build in the background when site/components/*.ts changes.
// When widgetBuilderURL is configured, builds are delegated to the isolated secret-less sidecar
// and local node/vite is never executed.
func (s *cmsServer) triggerFrontendRebuild() bool {
	if s.widgetBuildDisabled {
		return false
	}
	if s.viteBuildFn != nil {
		return s.startBackgroundTask(func() {
			s.viteBuildMu.Lock()
			defer s.viteBuildMu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := s.viteBuildFn(ctx); err != nil {
				log.Printf("studio: vite rebuild failed: %v", err)
			}
		})
	}
	if builderURL := strings.TrimSpace(s.widgetBuilderURL); builderURL != "" {
		token := strings.TrimSpace(s.widgetBuilderToken)
		return s.startBackgroundTask(func() {
			s.viteBuildMu.Lock()
			defer s.viteBuildMu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := callRemoteWidgetBuild(ctx, builderURL, token); err != nil {
				log.Printf("studio: remote widget rebuild failed: %v", err)
				return
			}
			if err := s.reloadRenderer(context.Background()); err != nil {
				log.Printf("studio: reload renderer after remote widget rebuild failed: %v", err)
			} else {
				log.Printf("studio: remote widget rebuild complete and asset manifest reloaded")
			}
		})
	}
	if s.auth != nil && s.auth.Enabled() {
		log.Printf("studio: refusing in-process Vite widget rebuild while OIDC is enabled without WIDGET_BUILDER_URL; configure the isolated widget-builder sidecar or set WIDGET_BUILD_ENABLED=false")
		return false
	}
	if strings.TrimSpace(s.frontendDir) == "" {
		return false
	}
	frontendRoot := filepath.Dir(filepath.Clean(s.frontendDir))
	viteBin := filepath.Join(frontendRoot, "node_modules", "vite", "bin", "vite.js")
	if _, err := os.Stat(viteBin); err != nil {
		return false
	}
	siteDir := siteRootFromTemplatesDir(s.templatesDir)
	return s.startBackgroundTask(func() {
		s.viteBuildMu.Lock()
		defer s.viteBuildMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		// #nosec G204 -- fixed Vite build invocation with validated internal viteBin path
		cmd := exec.CommandContext(ctx, "node", viteBin, "build")
		cmd.Dir = frontendRoot
		cmd.Env = sanitizedViteBuildEnv(siteDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Printf("studio: vite rebuild failed: %v\n%s", err, strings.TrimSpace(string(out)))
			return
		}
		if err := s.reloadRenderer(context.Background()); err != nil {
			log.Printf("studio: reload renderer after vite rebuild failed: %v", err)
		} else {
			log.Printf("studio: vite rebuild complete and asset manifest reloaded")
		}
	})
}

func (s *cmsServer) handleAdminListComponents(w http.ResponseWriter, r *http.Request) {
	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	repoRoot := repoRootFromTemplatesDir(s.templatesDir)

	scanBundleDir := func(repoDir, localDir, scope string) (map[string]map[string]adminFileItem, []adminComponentBundle) {
		byComp := make(map[string]map[string]adminFileItem)
		addFile := func(comp, fileName, repoPath, contentStr, shaStr string) {
			ext := strings.ToLower(path.Ext(fileName))
			if ext != ".html" && ext != ".css" && ext != ".yaml" && ext != ".yml" && ext != ".ts" {
				return
			}
			if byComp[comp] == nil {
				byComp[comp] = make(map[string]adminFileItem)
			}
			byComp[comp][fileName] = adminFileItem{
				Name:     fileName,
				Path:     repoPath,
				Content:  contentStr,
				SHA:      shaStr,
				ReadOnly: false,
			}
		}

		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, repoDir); err == nil {
			for _, p := range paths {
				rest := strings.TrimPrefix(p, repoDir+"/")
				parts := strings.Split(rest, "/")
				if len(parts) != 2 {
					continue
				}
				fc, err := s.store.GetFile(r.Context(), s.draftBranch, p)
				if err != nil {
					continue
				}
				addFile(parts[0], parts[1], p, string(fc.Content), resolveFileSHA(fc, nil))
			}
		}

		if entries, err := os.ReadDir(localDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				comp := e.Name()
				subEntries, err := os.ReadDir(filepath.Join(localDir, comp))
				if err != nil {
					continue
				}
				for _, se := range subEntries {
					if se.IsDir() {
						continue
					}
					if byComp[comp] != nil {
						if _, exists := byComp[comp][se.Name()]; exists {
							continue
						}
					}
					data, err := os.ReadFile(filepath.Join(localDir, comp, se.Name()))
					if err != nil {
						continue
					}
					addFile(comp, se.Name(), fmt.Sprintf("%s/%s/%s", repoDir, comp, se.Name()), string(data), gitstore.ContentSHA(data))
				}
			}
		}

		names := make([]string, 0, len(byComp))
		for k := range byComp {
			names = append(names, k)
		}
		sort.Strings(names)

		bundles := make([]adminComponentBundle, 0, len(names))
		for _, name := range names {
			files := make([]adminFileItem, 0, len(byComp[name]))
			for _, f := range byComp[name] {
				files = append(files, f)
			}
			sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
			bundles = append(bundles, adminComponentBundle{
				Name:    name,
				Scope:   scope,
				RootDir: repoDir,
				Files:   files,
			})
		}
		return byComp, bundles
	}

	siteMap, siteBundles := scanBundleDir("site/components", filepath.Join(siteRoot, "components"), "site")
	widgetMap, widgetBundles := scanBundleDir("site/widgets", filepath.Join(siteRoot, "widgets"), "widget")

	// Built-in engine widgets (frontend/src/components/<name>/*) — read-only reference
	builtinDir := filepath.Join(resolveFrontendDir(repoRoot), "src", "components")
	builtinBundles := make([]adminComponentBundle, 0)
	if entries, err := os.ReadDir(builtinDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			comp := e.Name()
			subEntries, err := os.ReadDir(filepath.Join(builtinDir, comp))
			if err != nil {
				continue
			}
			var files []adminFileItem
			for _, se := range subEntries {
				if se.IsDir() {
					continue
				}
				ext := strings.ToLower(path.Ext(se.Name()))
				if ext != ".html" && ext != ".css" && ext != ".yaml" && ext != ".yml" && ext != ".ts" {
					continue
				}
				data, err := os.ReadFile(filepath.Join(builtinDir, comp, se.Name()))
				if err != nil {
					continue
				}
				files = append(files, adminFileItem{
					Name:     se.Name(),
					Path:     fmt.Sprintf("frontend/src/components/%s/%s", comp, se.Name()),
					Content:  string(data),
					ReadOnly: true,
				})
			}
			if len(files) == 0 {
				continue
			}
			sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
			hasOverride := false
			if siteMap[comp] != nil {
				_, hasOverride = siteMap[comp][comp+".css"]
			}
			if !hasOverride && widgetMap[comp] != nil {
				_, hasOverride = widgetMap[comp][comp+".css"]
			}
			builtinBundles = append(builtinBundles, adminComponentBundle{
				Name:        comp,
				Scope:       "builtin",
				HasOverride: hasOverride,
				Files:       files,
			})
		}
	}
	sort.Slice(builtinBundles, func(i, j int) bool { return builtinBundles[i].Name < builtinBundles[j].Name })

	writeJSON(w, http.StatusOK, map[string]any{
		"site":    siteBundles,
		"widgets": widgetBundles,
		"builtin": builtinBundles,
	})
}

func normalizeComponentKebabName(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-")
	if s == "" || !validComponentDirRegex.MatchString(s) {
		return "", false
	}
	return s, true
}

func componentDefaultLabel(kebab string) string {
	parts := strings.Split(kebab, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func componentClassName(tagName string) string {
	parts := strings.Split(tagName, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "") + "Element"
}

func (s *cmsServer) requireComponentSection(w http.ResponseWriter, r *http.Request, section string) bool {
	allowed, err := s.checkSectionAccess(r.Context(), r, section)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return false
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient OIDC claims for " + section})
		return false
	}
	return true
}

func (s *cmsServer) handleAdminCreateComponent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var payload struct {
		Name        string `json:"name"`
		Label       string `json:"label"`
		Description string `json:"description"`
		IncludeCSS  bool   `json:"include_css"`
		IncludeTS   bool   `json:"include_ts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	requiredSection := "templates"
	if payload.IncludeTS {
		requiredSection = "widgets"
	}
	if !s.requireComponentSection(w, r, requiredSection) {
		return
	}
	kebab, ok := normalizeComponentKebabName(payload.Name)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "invalid component name: use lowercase letters, numbers, and hyphens",
		})
		return
	}

	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	for _, checkDir := range []string{"site/components", "site/widgets"} {
		prefix := checkDir + "/" + kebab
		if existing, err := s.store.ListFiles(r.Context(), s.draftBranch, prefix); err == nil && len(existing) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("component %q already exists", kebab),
			})
			return
		}
		localCheckDir := filepath.Join(siteRoot, strings.TrimPrefix(checkDir, "site/"), kebab)
		if entries, err := os.ReadDir(localCheckDir); err == nil && len(entries) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("component %q already exists", kebab),
			})
			return
		}
	}

	rootDir := "site/components"
	scope := "site"
	localSubDir := "components"
	if payload.IncludeTS {
		rootDir = "site/widgets"
		scope = "widget"
		localSubDir = "widgets"
	}
	prefix := rootDir + "/" + kebab
	localCompDir := filepath.Join(siteRoot, localSubDir, kebab)

	yamlName := strings.ReplaceAll(kebab, "-", "_")
	label := strings.TrimSpace(strings.ReplaceAll(payload.Label, "\n", " "))
	if label == "" {
		label = componentDefaultLabel(kebab)
	}
	desc := strings.TrimSpace(strings.ReplaceAll(payload.Description, "\n", " "))
	if desc == "" {
		desc = fmt.Sprintf("Custom %s component", label)
	}
	tagName := kebab
	if !strings.Contains(tagName, "-") {
		tagName = "site-" + tagName
	}

	yamlContent := fmt.Sprintf("name: %s\nlabels:\n  nl: %s\n  fr: %s\n  en: %s\ndescription: %s\nfields:\n  - name: title\n    labels:\n      nl: \"Titel\"\n      fr: \"Titre\"\n      en: \"Title\"\n    type: text\n    required: true\n    placeholders:\n      nl: \"Voer titel in...\"\n      fr: \"Entrez le titre...\"\n      en: \"Enter title...\"\n  - name: body\n    labels:\n      nl: \"Inhoud\"\n      fr: \"Contenu\"\n      en: \"Body\"\n    type: text\n",
		yamlName, strconv.Quote(label), strconv.Quote(label), strconv.Quote(label), strconv.Quote(desc))

	batch := []gitstore.BatchFile{
		{Path: fmt.Sprintf("%s/%s.yaml", prefix, kebab), Content: []byte(yamlContent)},
	}
	if !payload.IncludeTS {
		htmlContent := fmt.Sprintf("<div class=\"cms-component cms-component-%s\">\n  <div class=\"%s-card\">\n    {{ with .title }}<h3>{{ . }}</h3>{{ end }}\n    {{ with .body }}<p>{{ . }}</p>{{ end }}\n  </div>\n</div>\n", kebab, kebab)
		batch = append(batch, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%s.html", prefix, kebab),
			Content: []byte(htmlContent),
		})
	}
	if payload.IncludeCSS {
		cssContent := fmt.Sprintf(".cms-component-%s {\n  margin: 1.5rem 0;\n  padding: 1.25rem;\n  border: 1px solid var(--border, #e2e8f0);\n  border-radius: var(--radius, 0.5rem);\n  background: var(--surface, #ffffff);\n}\n", kebab)
		batch = append(batch, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%s.css", prefix, kebab),
			Content: []byte(cssContent),
		})
	}
	if payload.IncludeTS {
		tsContent := fmt.Sprintf("import { LitElement, html } from 'lit';\nimport { customElement, property } from 'lit/decorators.js';\n\n@customElement('%s')\nexport class %s extends LitElement {\n  @property({ type: String }) title = '';\n  @property({ type: String }) body = '';\n\n  override createRenderRoot() {\n    return this;\n  }\n\n  override render() {\n    return html`\n      <div class=\"%s-inner\">\n        ${this.title ? html`<h3>${this.title}</h3>` : null}\n        ${this.body ? html`<p>${this.body}</p>` : null}\n      </div>\n    `;\n  }\n}\n",
			tagName, componentClassName(tagName), kebab)
		batch = append(batch, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%s.ts", prefix, kebab),
			Content: []byte(tsContent),
		})
	}

	msg := fmt.Sprintf("components: create %s", prefix)
	if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	createdFiles := make([]string, 0, len(batch))
	if err := os.MkdirAll(localCompDir, 0o755); err == nil {
		for _, bf := range batch {
			createdFiles = append(createdFiles, bf.Path)
			_ = os.WriteFile(filepath.Join(localCompDir, filepath.Base(bf.Path)), bf.Content, 0o644)
		}
	} else {
		for _, bf := range batch {
			createdFiles = append(createdFiles, bf.Path)
		}
	}

	if err := s.reloadRenderer(r.Context()); err != nil {
		log.Printf("components: reload renderer after create %s failed: %v", kebab, err)
	}
	viteTriggered := false
	if payload.IncludeTS {
		viteTriggered = s.triggerFrontendRebuild()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"name":         kebab,
		"scope":        scope,
		"root_dir":     rootDir,
		"files":        createdFiles,
		"vite_rebuild": viteTriggered,
	})
}

func (s *cmsServer) handleAdminSaveComponentFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var payload struct {
		Path        string `json:"path"`
		Content     string `json:"content"`
		ExpectedSHA string `json:"expected_sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	_, fileName, repoPath, ok := sanitizeSiteComponentFilePath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "invalid component path: only .html, .css, .yaml, and .ts files under site/components/<name>/ or site/widgets/<name>/ may be edited",
		})
		return
	}

	ext := strings.ToLower(path.Ext(fileName))
	requiredSection := "templates"
	if strings.HasPrefix(repoPath, "site/widgets/") || ext == ".ts" {
		requiredSection = "widgets"
	}
	if !s.requireComponentSection(w, r, requiredSection) {
		return
	}
	switch ext {
	case ".html":
		tmplDir := s.templatesDir
		if tmplDir == "" {
			tmplDir = "./site/templates"
		}
		site, _ := s.loadDraftSiteOnly(r.Context())
		valRes := s.getRenderer().ValidateTemplate(tmplDir, strings.TrimPrefix(repoPath, "site/"), payload.Content, site)
		if !valRes.OK {
			writeJSON(w, http.StatusBadRequest, valRes)
			return
		}
	case ".css":
		if cssOK, errMsg, line := renderer.ValidateCSS(payload.Content); !cssOK {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": errMsg, "line": line})
			return
		}
	case ".yaml", ".yml":
		if _, err := content.ParseComponent([]byte(payload.Content)); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": err.Error(),
				"line":  extractYAMLErrorLine(err),
			})
			return
		}
	case ".ts":
		if err := validateWidgetTypeScript(payload.Content); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": err.Error(),
			})
			return
		}
	}

	expectedSHA := strings.TrimSpace(payload.ExpectedSHA)
	if expectedSHA == "" {
		expectedSHA = parseIfMatchSHA(r.Header.Get("If-Match"))
	}
	saveCtx := s.commitContext(r)
	if expectedSHA != "" {
		saveCtx = gitstore.WithExpectedSHA(saveCtx, expectedSHA)
	}
	msg := fmt.Sprintf("components: update %s", repoPath)
	if err := s.store.SaveFile(saveCtx, s.draftBranch, repoPath, []byte(payload.Content), msg); err != nil {
		if errors.Is(err, gitstore.ErrConflict) {
			s.writeConflictJSON(w, r, repoPath, expectedSHA)
			return
		}
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	s.syncLocalAssetAndReload(r.Context(), repoPath, []byte(payload.Content))
	viteTriggered := false
	if ext == ".ts" {
		viteTriggered = s.triggerFrontendRebuild()
	}
	newSHA := s.resolveSavedSHA(r.Context(), repoPath, []byte(payload.Content))
	w.Header().Set("ETag", `"`+newSHA+`"`)
	s.emitResourceUpdate(r, "studio:component/"+repoPath, newSHA, "ui", false)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"path":         repoPath,
		"sha":          newSHA,
		"vite_rebuild": viteTriggered,
	})
}

func (s *cmsServer) handleAdminDeleteComponent(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if !validComponentDirRegex.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid component name"})
		return
	}

	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	targetDirs := []string{"site/components", "site/widgets"}
	switch scope {
	case "widget":
		if !s.requireComponentSection(w, r, "widgets") {
			return
		}
		targetDirs = []string{"site/widgets"}
	case "site":
		if !s.requireComponentSection(w, r, "templates") {
			return
		}
		targetDirs = []string{"site/components"}
	}

	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	var batch []gitstore.BatchFile
	var deletedPaths []string
	var localDirs []string
	hasTS := false
	hasWidgetFiles := false
	hasSiteComponentFiles := false

	for _, dir := range targetDirs {
		prefix := dir + "/" + name
		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, prefix); err == nil {
			for _, p := range paths {
				if !strings.HasPrefix(p, prefix+"/") {
					continue
				}
				batch = append(batch, gitstore.BatchFile{Path: p, Delete: true})
				deletedPaths = append(deletedPaths, p)
				if dir == "site/widgets" {
					hasWidgetFiles = true
				} else {
					hasSiteComponentFiles = true
				}
				if strings.HasSuffix(strings.ToLower(p), ".ts") {
					hasTS = true
				}
			}
		}
		localCompDir := filepath.Join(siteRoot, strings.TrimPrefix(dir, "site/"), name)
		if info, err := os.Stat(localCompDir); err == nil && info.IsDir() {
			localDirs = append(localDirs, localCompDir)
			if dir == "site/widgets" {
				hasWidgetFiles = true
			} else {
				hasSiteComponentFiles = true
			}
			if entries, err := os.ReadDir(localCompDir); err == nil {
				for _, e := range entries {
					if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".ts") {
						hasTS = true
					}
				}
			}
		}
	}

	if len(batch) == 0 && len(localDirs) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "component not found"})
		return
	}

	if hasWidgetFiles || hasTS {
		if !s.requireComponentSection(w, r, "widgets") {
			return
		}
	}
	if hasSiteComponentFiles {
		if !s.requireComponentSection(w, r, "templates") {
			return
		}
	}

	if len(batch) > 0 {
		msg := fmt.Sprintf("components: delete %s", name)
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	}
	for _, localCompDir := range localDirs {
		_ = os.RemoveAll(localCompDir)
	}
	if err := s.reloadRenderer(r.Context()); err != nil {
		log.Printf("components: reload renderer after delete %s failed: %v", name, err)
	}
	viteTriggered := false
	if hasTS {
		viteTriggered = s.triggerFrontendRebuild()
	}

	sort.Strings(deletedPaths)
	for _, dp := range deletedPaths {
		s.emitResourceUpdate(r, "studio:component/"+dp, "", "ui", true)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"deleted":      name,
		"files":        deletedPaths,
		"vite_rebuild": viteTriggered,
	})
}
