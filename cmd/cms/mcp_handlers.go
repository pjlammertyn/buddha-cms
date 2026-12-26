package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"buddha-cms/internal/renderer"
)

// JSON-RPC 2.0 wire types for MCP Streamable HTTP (protocol 2025-03-26).

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *mcpError `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type mcpToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

func mcpTextResult(text string, isError bool) map[string]any {
	res := map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
	}
	if isError {
		res["isError"] = true
	}
	return res
}

func mcpInternalError(r *http.Request, op string, err error) map[string]any {
	if r != nil {
		log.Printf("mcp: internal error (%s %s) %s: %v", r.Method, r.URL.Path, op, err)
	} else {
		log.Printf("mcp: internal error %s: %v", op, err)
	}
	return mcpTextResult(op+" failed", true)
}

func mcpJSONResult(v any) map[string]any {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		log.Printf("mcp: marshal error: %v", err)
		return mcpTextResult("marshal error", true)
	}
	return mcpTextResult(string(b), false)
}

func mcpStringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	s, _ := args[key].(string)
	return strings.TrimSpace(s)
}

// mcpTools returns the Draft-only authoring tool catalog.
// By design, NO publish or Draft->Live merge tool is exposed — merging to Live is human-only via /admin/review/.
func mcpTools() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "list_schemas",
			Description: "List all content type schemas (fields, templates, routes, and allowed Markdown components) configured on Draft.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "list_content",
			Description: "List all content entities of a given schema type (e.g. page, post, item — call list_schemas for active site schemas) on Draft.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"type"},
				"properties": map[string]any{
					"type": map[string]any{"type": "string", "description": "Schema name (e.g. page, post, settings — call list_schemas for active site schemas)"},
				},
			},
		},
		{
			Name:        "get_content",
			Description: "Read a content entity's YAML frontmatter and Markdown body from Draft.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"type", "slug"},
				"properties": map[string]any{
					"type": map[string]any{"type": "string", "description": "Schema name (e.g. page, post, settings — call list_schemas for active site schemas)"},
					"slug": map[string]any{"type": "string", "description": "Entity filename slug without .md (e.g. contact-nl) or 'settings' for singleton"},
				},
			},
		},
		{
			Name:        "save_content",
			Description: "Create or update a content entity on the Draft branch (validated against schema and relational links; never merges to Live).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"type", "slug", "frontmatter"},
				"properties": map[string]any{
					"type":           map[string]any{"type": "string", "description": "Schema name (e.g. page, post, settings — call list_schemas for active site schemas)"},
					"slug":           map[string]any{"type": "string", "description": "Entity slug without .md (e.g. mijn-nieuwe-pagina-nl)"},
					"frontmatter":    map[string]any{"type": "object", "description": "YAML frontmatter key/value map matching the schema"},
					"body":           map[string]any{"type": "string", "description": "Markdown body content"},
					"expected_sha":   map[string]any{"type": "string", "description": "Optional base file SHA from get_content for optimistic concurrency control (fails on concurrent edits)"},
					"commit_message": map[string]any{"type": "string", "description": "Optional Git commit message"},
				},
			},
		},
		{
			Name:        "delete_content",
			Description: "Delete a content entity from the Draft branch (checks referential integrity; never merges to Live).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"type", "slug"},
				"properties": map[string]any{
					"type":           map[string]any{"type": "string", "description": "Schema name"},
					"slug":           map[string]any{"type": "string", "description": "Entity slug without .md"},
					"commit_message": map[string]any{"type": "string", "description": "Optional Git commit message"},
				},
			},
		},
		{
			Name:        "list_templates",
			Description: "List editable public HTML templates under templates/ on Draft.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "get_template",
			Description: "Read a public HTML template file (e.g. templates/footer.html or templates/blocks/hero.html) from Draft.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path"},
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Template path relative to repo root (must start with templates/ and end with .html)"},
				},
			},
		},
		{
			Name:        "save_template",
			Description: "Validate and save a public HTML template on the Draft branch (never merges to Live).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path", "content"},
				"properties": map[string]any{
					"path":           map[string]any{"type": "string", "description": "Template path under templates/ (e.g. templates/footer.html)"},
					"content":        map[string]any{"type": "string", "description": "Full Go html/template source"},
					"commit_message": map[string]any{"type": "string", "description": "Optional Git commit message"},
				},
			},
		},
		{
			Name:        "get_theme_css",
			Description: "Read a theme stylesheet (light or dark) from site/styles/themes/<theme>.css on the Draft branch.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"theme": map[string]any{"type": "string", "description": "Theme name: light (default) or dark"},
				},
			},
		},
		{
			Name:        "save_theme_css",
			Description: "Save a theme stylesheet (light or dark) to site/styles/themes/<theme>.css on the Draft branch (never merges to Live).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"content"},
				"properties": map[string]any{
					"theme":          map[string]any{"type": "string", "description": "Theme name: light (default) or dark"},
					"content":        map[string]any{"type": "string", "description": "Full CSS contents for site/styles/themes/<theme>.css"},
					"commit_message": map[string]any{"type": "string", "description": "Optional Git commit message"},
				},
			},
		},
		{
			Name:        "list_media",
			Description: "Search or list Media Library assets (images and documents) from content/media.yaml on Draft.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Optional search query"},
					"kind":  map[string]any{"type": "string", "description": "Optional filter: image or file"},
					"page":  map[string]any{"type": "integer", "description": "Page number (default 1)"},
					"limit": map[string]any{"type": "integer", "description": "Page size (default 24, max 100)"},
				},
			},
		},
		{
			Name:        "get_draft_diff",
			Description: "Read-only diff of pending Draft changes vs Live. Merging Draft -> Live is human-only via /admin/review/.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

// handleMCP implements the Streamable HTTP MCP JSON-RPC 2.0 endpoint at POST /api/mcp.
// Protected by RequireMCPAuth (OIDC Bearer JWT / RFC 9728) and requireSectionAPI("mcp").
func (s *cmsServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	defer r.Body.Close()

	var req mcpRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, mcpResponse{
			JSONRPC: "2.0",
			Error:   &mcpError{Code: -32700, Message: "invalid JSON-RPC request"},
		})
		return
	}

	// JSON-RPC notifications (no id) such as notifications/initialized return 202 Accepted.
	if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp := mcpResponse{JSONRPC: "2.0", ID: req.ID}

	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "buddha-cms-draft",
				"version": "1.0.0",
			},
			"instructions": "Draft-only CMS authoring server. All writes commit to the Draft branch with your OIDC identity. Merging Draft to Live is human-only via /admin/review/.",
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": mcpTools()}
	case "tools/call":
		var params mcpToolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			resp.Error = &mcpError{Code: -32602, Message: "invalid tools/call params"}
		} else {
			resp.Result = s.executeMCPTool(r, params.Name, params.Arguments)
		}
	default:
		resp.Error = &mcpError{Code: -32601, Message: "method not found: " + req.Method}
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *cmsServer) executeMCPTool(r *http.Request, name string, args map[string]any) map[string]any {
	ctx := r.Context()

	switch name {
	case "list_schemas":
		schemas, err := s.loadDraftSchemas(ctx)
		if err != nil {
			return mcpInternalError(r, "load schemas", err)
		}
		visible := s.filterVisibleSchemas(ctx, r, schemas)
		return mcpJSONResult(visible)

	case "list_content":
		typ := mcpStringArg(args, "type")
		sc, errMsg := s.resolveMCPContentSchema(ctx, r, typ, false)
		if errMsg != "" {
			return mcpTextResult(errMsg, true)
		}
		site, err := s.loadDraftSiteOnly(ctx)
		if err != nil {
			return mcpInternalError(r, "load site", err)
		}
		type itemSummary struct {
			Slug  string `json:"slug"`
			Title string `json:"title"`
			Lang  string `json:"lang"`
			URL   string `json:"url"`
		}
		var list []itemSummary
		for _, e := range site.EntityLists[sc.Name] {
			list = append(list, itemSummary{Slug: e.ID, Title: e.Title, Lang: e.Lang, URL: e.Route})
		}
		return mcpJSONResult(list)

	case "get_content":
		typ := mcpStringArg(args, "type")
		slug := mcpStringArg(args, "slug")
		sc, errMsg := s.resolveMCPContentSchema(ctx, r, typ, false)
		if errMsg != "" {
			return mcpTextResult(errMsg, true)
		}
		repoPath, err := mcpEntityRepoPath(sc, slug)
		if err != nil {
			return mcpTextResult(err.Error(), true)
		}
		fc, err := s.store.GetFile(ctx, s.draftBranch, repoPath)
		if err != nil {
			if errors.Is(err, gitstore.ErrNotFound) {
				return mcpTextResult("content not found", true)
			}
			return mcpInternalError(r, "read content", err)
		}
		sha := strings.TrimSpace(fc.SHA)
		if sha == "" {
			sha = gitstore.ContentSHA(fc.Content)
		}
		if sc.IsSingleton() {
			return mcpJSONResult(map[string]any{"path": repoPath, "content": string(fc.Content), "sha": sha})
		}
		fmBytes, mdBody, err := content.SplitFrontmatter(fc.Content)
		if err != nil {
			return mcpInternalError(r, "parse entity", err)
		}
		var fm map[string]any
		if err := yaml.Unmarshal(fmBytes, &fm); err != nil {
			return mcpInternalError(r, "parse frontmatter", err)
		}
		return mcpJSONResult(map[string]any{
			"path":        repoPath,
			"slug":        slug,
			"frontmatter": fm,
			"body":        mdBody,
			"sha":         sha,
		})

	case "save_content":
		typ := mcpStringArg(args, "type")
		slug := mcpStringArg(args, "slug")
		sc, errMsg := s.resolveMCPContentSchema(ctx, r, typ, true)
		if errMsg != "" {
			return mcpTextResult(errMsg, true)
		}
		repoPath, err := mcpEntityRepoPath(sc, slug)
		if err != nil {
			return mcpTextResult(err.Error(), true)
		}
		fm, _ := args["frontmatter"].(map[string]any)
		if fm == nil {
			return mcpTextResult("frontmatter object is required", true)
		}
		body, _ := args["body"].(string)
		var outBytes []byte
		if sc.IsSingleton() {
			outBytes, err = yaml.Marshal(fm)
		} else {
			outBytes, err = content.SerializeMarkdown(fm, body)
		}
		if err != nil {
			return mcpInternalError(r, "serialize content", err)
		}

		// Validate candidate against schema + relational links before committing to Draft
		if sc.IsSingleton() {
			parsedSettings, err := content.ParseSiteSettings(repoPath, outBytes)
			if err != nil {
				return mcpTextResult("validation failed: "+err.Error(), true)
			}
			site, err := s.loadDraftSiteOnly(ctx)
			if err != nil {
				return mcpInternalError(r, "load Draft snapshot", err)
			}
			if site.Settings.DefaultLanguage != parsedSettings.DefaultLanguage ||
				!slices.Equal(site.Settings.Languages, parsedSettings.Languages) {
				_, rawFiles, err := s.loadDraftSite(ctx)
				if err != nil {
					return mcpInternalError(r, "load Draft snapshot", err)
				}
				schemas, err := s.loadDraftSchemas(ctx)
				if err != nil {
					return mcpInternalError(r, "load Draft schemas", err)
				}
				candidate := make(map[string][]byte, len(rawFiles)+1)
				for k, v := range rawFiles {
					candidate[k] = v
				}
				putSiteFile(candidate, repoPath, outBytes)
				if _, err := content.LoadFromFilesWithSchemas(candidate, schemas); err != nil {
					return mcpTextResult("validation failed: "+err.Error(), true)
				}
			}
		} else {
			site, err := s.loadDraftSiteOnly(ctx)
			if err != nil {
				return mcpInternalError(r, "load Draft snapshot", err)
			}
			if s.draftIndex != nil && isRemoteGitStore(s.store) {
				schemas, err := s.loadDraftSchemas(ctx)
				if err != nil {
					return mcpInternalError(r, "load Draft schemas", err)
				}
				if _, err := s.draftIndex.ValidateEntityUpsert(ctx, repoPath, outBytes, sc, schemas); err != nil {
					return mcpTextResult("validation failed: "+err.Error(), true)
				}
			} else {
				if _, err := site.ValidateEntityUpsert(repoPath, outBytes, sc); err != nil {
					return mcpTextResult("validation failed: "+err.Error(), true)
				}
			}
		}

		msg := mcpStringArg(args, "commit_message")
		if msg == "" {
			msg = fmt.Sprintf("mcp: update %s (%s)", repoPath, s.currentUserEmail(r))
		}
		expectedSHA := mcpStringArg(args, "expected_sha")
		saveCtx := s.commitContext(r)
		if expectedSHA != "" {
			saveCtx = gitstore.WithExpectedSHA(saveCtx, expectedSHA)
		}
		if err := s.store.SaveFile(saveCtx, s.draftBranch, repoPath, outBytes, msg); err != nil {
			if errors.Is(err, gitstore.ErrConflict) {
				return mcpTextResult("conflict: file was modified since expected_sha "+expectedSHA+"; call get_content to reload the latest version before retrying", true)
			}
			return mcpInternalError(r, "commit to Draft", err)
		}
		s.patchDraftCacheFile(repoPath, outBytes)
		s.scheduleSearchRebuild(sc.Name)
		newSHA := s.resolveSavedSHA(ctx, repoPath, outBytes)
		if resKey := resourceKeyForRepoPath([]*content.Schema{sc}, repoPath); resKey != "" {
			s.emitResourceUpdate(r, resKey, newSHA, "mcp", false)
		}
		return mcpJSONResult(map[string]any{
			"ok":     true,
			"branch": s.draftBranch,
			"path":   repoPath,
			"sha":    newSHA,
			"note":   "Committed to Draft. A human reviewer must approve and merge Draft -> Live at /admin/review/.",
		})

	case "delete_content":
		typ := mcpStringArg(args, "type")
		slug := mcpStringArg(args, "slug")
		sc, errMsg := s.resolveMCPContentSchema(ctx, r, typ, true)
		if errMsg != "" {
			return mcpTextResult(errMsg, true)
		}
		if sc.IsSingleton() {
			return mcpTextResult("cannot delete singleton settings file", true)
		}
		repoPath, err := mcpEntityRepoPath(sc, slug)
		if err != nil {
			return mcpTextResult(err.Error(), true)
		}
		cleanSlug := strings.TrimSuffix(strings.TrimSpace(slug), ".md")
		if refs, refErr := s.findMCPEntityReferences(ctx, sc.Name, cleanSlug); refErr != nil {
			return mcpInternalError(r, "referential integrity check", refErr)
		} else if len(refs) > 0 {
			return mcpTextResult(fmt.Sprintf("cannot delete %s/%s: still referenced by %s", sc.Name, cleanSlug, strings.Join(refs, ", ")), true)
		}
		msg := mcpStringArg(args, "commit_message")
		if msg == "" {
			msg = fmt.Sprintf("mcp: delete %s (%s)", repoPath, s.currentUserEmail(r))
		}
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, []gitstore.BatchFile{{Path: repoPath, Delete: true}}, msg); err != nil {
			return mcpInternalError(r, "delete from Draft", err)
		}
		s.deleteDraftCacheFile(repoPath)
		s.scheduleSearchRebuild(sc.Name)
		if resKey := resourceKeyForRepoPath([]*content.Schema{sc}, repoPath); resKey != "" {
			s.emitResourceUpdate(r, resKey, "", "mcp", true)
		}
		return mcpJSONResult(map[string]any{"ok": true, "branch": s.draftBranch, "deleted": repoPath})

	case "list_templates":
		if ok, err := s.checkSectionAccess(ctx, r, "templates"); err != nil || !ok {
			return mcpTextResult("forbidden: insufficient OIDC claims for templates", true)
		}
		var htmlPaths []string
		for _, dir := range []string{"site/templates", "site/components", "site/widgets", "templates"} {
			paths, err := s.store.ListFiles(ctx, s.draftBranch, dir)
			if err != nil && !errors.Is(err, gitstore.ErrNotFound) {
				return mcpInternalError(r, "list templates", err)
			}
			for _, p := range paths {
				isTmplDir := dir == "site/templates" || dir == "templates"
				if strings.HasSuffix(p, ".html") || (isTmplDir && strings.HasSuffix(p, ".css")) {
					htmlPaths = append(htmlPaths, p)
				}
			}
		}
		sort.Strings(htmlPaths)
		return mcpJSONResult(htmlPaths)

	case "get_template":
		if ok, err := s.checkSectionAccess(ctx, r, "templates"); err != nil || !ok {
			return mcpTextResult("forbidden: insufficient OIDC claims for templates", true)
		}
		rel, err := validateMCPTemplatePath(mcpStringArg(args, "path"))
		if err != nil {
			return mcpTextResult(err.Error(), true)
		}
		fc, err := s.store.GetFile(ctx, s.draftBranch, rel)
		if err != nil {
			if errors.Is(err, gitstore.ErrNotFound) {
				return mcpTextResult("template not found", true)
			}
			return mcpInternalError(r, "read template", err)
		}
		return mcpJSONResult(map[string]any{"path": rel, "content": string(fc.Content)})

	case "save_template":
		rel, err := validateMCPTemplatePath(mcpStringArg(args, "path"))
		if err != nil {
			return mcpTextResult(err.Error(), true)
		}
		requiredSection := "templates"
		if strings.HasPrefix(rel, "site/widgets/") {
			requiredSection = "widgets"
		}
		if ok, err := s.checkSectionAccess(ctx, r, requiredSection); err != nil || !ok {
			return mcpTextResult("forbidden: insufficient OIDC claims for "+requiredSection, true)
		}
		src, _ := args["content"].(string)
		if strings.TrimSpace(src) == "" {
			return mcpTextResult("template content cannot be empty", true)
		}
		site, _ := s.loadDraftSiteOnly(ctx)
		if strings.HasSuffix(rel, ".css") {
			if cssOK, errMsg, line := renderer.ValidateCSS(src); !cssOK {
				return mcpTextResult(fmt.Sprintf("invalid CSS (line %d): %s", line, errMsg), true)
			}
		} else {
			templateRel := strings.TrimPrefix(strings.TrimPrefix(rel, "site/templates/"), "templates/")
			valRes := s.getRenderer().ValidateTemplate(s.templatesDir, templateRel, src, site)
			if !valRes.OK {
				return mcpTextResult(fmt.Sprintf("template validation failed (line %d): %s", valRes.Line, valRes.Error), true)
			}
		}
		msg := mcpStringArg(args, "commit_message")
		if msg == "" {
			msg = fmt.Sprintf("mcp: update template %s (%s)", rel, s.currentUserEmail(r))
		}
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, rel, []byte(src), msg); err != nil {
			return mcpInternalError(r, "save template", err)
		}
		s.syncLocalAssetAndReload(ctx, rel, []byte(src))
		return mcpJSONResult(map[string]any{
			"ok":     true,
			"branch": s.draftBranch,
			"path":   rel,
			"note":   "Template validated and committed to Draft. Human review required to merge to Live.",
		})

	case "get_theme_css":
		if ok, err := s.checkSectionAccess(ctx, r, "css"); err != nil || !ok {
			return mcpTextResult("forbidden: insufficient OIDC claims for css", true)
		}
		theme := strings.ToLower(strings.TrimSpace(mcpStringArg(args, "theme")))
		if theme == "" {
			theme = "light"
		}
		cssPath, ok := cleanEditableCSSPath("site/styles/themes/" + theme + ".css")
		if !ok {
			return mcpTextResult("invalid theme name (expected e.g. light or dark)", true)
		}
		fc, err := s.store.GetFile(ctx, s.draftBranch, cssPath)
		if err != nil && errors.Is(err, gitstore.ErrNotFound) {
			cssPath = "styles/themes/" + theme + ".css"
			fc, err = s.store.GetFile(ctx, s.draftBranch, cssPath)
		}
		if err != nil {
			if errors.Is(err, gitstore.ErrNotFound) {
				return mcpTextResult("theme stylesheet not found", true)
			}
			return mcpInternalError(r, "read "+cssPath, err)
		}
		return mcpJSONResult(map[string]any{"path": cssPath, "theme": theme, "content": string(fc.Content)})

	case "save_theme_css":
		if ok, err := s.checkSectionAccess(ctx, r, "css"); err != nil || !ok {
			return mcpTextResult("forbidden: insufficient OIDC claims for css", true)
		}
		theme := strings.ToLower(strings.TrimSpace(mcpStringArg(args, "theme")))
		if theme == "" {
			theme = "light"
		}
		cssPath, ok := cleanEditableCSSPath("site/styles/themes/" + theme + ".css")
		if !ok {
			return mcpTextResult("invalid theme name (expected e.g. light or dark)", true)
		}
		cssContent, _ := args["content"].(string)
		if ok, errMsg, line := renderer.ValidateCSS(cssContent); !ok {
			return mcpTextResult(fmt.Sprintf("invalid CSS (line %d): %s", line, errMsg), true)
		}
		msg := mcpStringArg(args, "commit_message")
		if msg == "" {
			msg = fmt.Sprintf("mcp: update %s (%s)", cssPath, s.currentUserEmail(r))
		}
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, cssPath, []byte(cssContent), msg); err != nil {
			return mcpInternalError(r, "save "+cssPath, err)
		}
		s.syncLocalAssetAndReload(ctx, cssPath, []byte(cssContent))
		return mcpJSONResult(map[string]any{
			"ok":     true,
			"branch": s.draftBranch,
			"path":   cssPath,
			"theme":  theme,
			"note":   "Theme CSS committed to Draft. Human review required to merge to Live.",
		})

	case "list_media":
		if ok, err := s.checkSectionAccess(ctx, r, "media"); err != nil || !ok {
			return mcpTextResult("forbidden: insufficient OIDC claims for media", true)
		}
		items, err := s.loadMediaManifest(ctx)
		if err != nil {
			return mcpInternalError(r, "load media manifest", err)
		}
		q := mcpStringArg(args, "query")
		kind := mcpStringArg(args, "kind")
		page := 1
		limit := 24
		if p, ok := args["page"].(float64); ok && int(p) > 0 {
			page = int(p)
		}
		if l, ok := args["limit"].(float64); ok && int(l) > 0 {
			limit = int(l)
		}
		return mcpJSONResult(media.PaginateMedia(items, q, kind, nil, page, limit))

	case "get_draft_diff":
		diff, err := s.filteredCMSDiffFiles(ctx)
		if err != nil {
			return mcpInternalError(r, "compare branches", err)
		}
		diff, err = s.filterDiffForRequest(ctx, r, diff)
		if err != nil {
			return mcpInternalError(r, "filter draft diff", err)
		}
		return mcpJSONResult(diff)

	default:
		return mcpTextResult("unknown MCP tool: "+name, true)
	}
}

func (s *cmsServer) resolveMCPContentSchema(ctx context.Context, r *http.Request, typ string, requireWrite bool) (*content.Schema, string) {
	if typ == "" {
		return nil, "content type is required"
	}
	schemas, err := s.loadDraftSchemas(ctx)
	if err != nil {
		log.Printf("mcp: load schemas failed: %v", err)
		return nil, "load schemas failed"
	}
	sc := content.FindSchema(schemas, typ)
	if sc == nil {
		return nil, fmt.Sprintf("unknown content type %q", typ)
	}
	if s.auth != nil && s.auth.Enabled() {
		perms, err := s.loadAdminPermissions(ctx)
		if err != nil {
			log.Printf("mcp: load permissions failed: %v", err)
			return nil, "load permissions failed"
		}
		claims := s.userClaims(r)
		if !content.AllowContentTypeAccess(perms, sc, claims, requireWrite) {
			if requireWrite {
				return nil, "forbidden: insufficient write claims for content type " + sc.Name
			}
			return nil, "forbidden: insufficient read claims for content type " + sc.Name
		}
	}
	return sc, ""
}

func (s *cmsServer) findMCPEntityReferences(ctx context.Context, targetType, targetSlug string) ([]string, error) {
	site, err := s.loadDraftSiteOnly(ctx)
	if err != nil {
		return nil, err
	}
	if s.draftIndex != nil && isRemoteGitStore(s.store) {
		return s.draftIndex.FindIncomingReferences(ctx, targetType, targetSlug)
	}
	var refs []string
	for _, sc := range site.Schemas {
		if sc == nil {
			continue
		}
		var relFields []string
		for _, f := range sc.Fields {
			if f.Relation == targetType {
				relFields = append(relFields, f.Name)
			}
		}
		if len(relFields) == 0 {
			continue
		}
		for _, ent := range site.EntityLists[sc.Name] {
			if ent == nil || (ent.Type == targetType && ent.ID == targetSlug) {
				continue
			}
			matched := false
			for _, fname := range relFields {
				if fieldContainsSlug(ent.Fields[fname], targetSlug) {
					matched = true
					break
				}
			}
			if matched {
				refs = append(refs, fmt.Sprintf("%s/%s", sc.Name, ent.ID))
			}
		}
	}
	sort.Strings(refs)
	return refs, nil
}

func fieldContainsSlug(val any, targetSlug string) bool {
	switch v := val.(type) {
	case string:
		return strings.TrimSpace(v) == targetSlug
	case []string:
		for _, item := range v {
			if strings.TrimSpace(item) == targetSlug {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) == targetSlug {
				return true
			}
		}
	}
	return false
}

func mcpEntityRepoPath(sc *content.Schema, slug string) (string, error) {
	if sc.IsSingleton() {
		return strings.TrimLeft(strings.TrimSpace(sc.File), "./"), nil
	}
	cleanSlug := strings.TrimSuffix(strings.TrimSpace(slug), ".md")
	if cleanSlug == "" || strings.Contains(cleanSlug, "/") || strings.Contains(cleanSlug, "\\") || strings.Contains(cleanSlug, "..") {
		return "", fmt.Errorf("invalid slug %q", slug)
	}
	return path.Join(sc.CleanFolder(), cleanSlug+".md"), nil
}

func validateMCPTemplatePath(raw string) (string, error) {
	clean := path.Clean(strings.TrimLeft(strings.ReplaceAll(raw, "\\", "/"), "/"))
	isTemplateDir := strings.HasPrefix(clean, "site/templates/") || strings.HasPrefix(clean, "templates/")
	isCompDir := strings.HasPrefix(clean, "site/components/") || strings.HasPrefix(clean, "site/widgets/")
	validExt := strings.HasSuffix(clean, ".html") || (isTemplateDir && strings.HasSuffix(clean, ".css"))
	if (!isTemplateDir && !isCompDir) || !validExt || strings.Contains(clean, "..") {
		return "", fmt.Errorf("template path must be a .html (or .css under site/templates/) under site/templates/, site/components/, or site/widgets/ (got %q)", raw)
	}
	return clean, nil
}
