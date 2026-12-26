package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func siteFormRepoPath(id string) string {
	return "site/forms/" + id + ".yaml"
}

func (s *cmsServer) activeFormsStorage() forms.Storage {
	if s.formsStore != nil {
		return s.formsStore
	}
	return &forms.GitStorage{
		Provider: s.store,
		Branch:   s.draftBranch,
		Dir:      "site/forms",
	}
}

func (s *cmsServer) syncRendererForms(ctx context.Context, target *renderer.Renderer) {
	if target == nil {
		return
	}
	st := s.activeFormsStorage()
	if st == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	loadCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	loaded, err := st.LoadAll(loadCtx)
	if err != nil {
		log.Printf("forms: load forms (%s) for renderer failed: %v", st.Mode(), err)
		return
	}
	target.SetForms(loaded)
}

func (s *cmsServer) handleAdminFormsPage(w http.ResponseWriter, r *http.Request) {
	site, err := s.loadDraftSiteOnly(r.Context())
	if err != nil {
		writeInternalHTTPError(w, r, "request failed", err)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalHTTPError(w, r, "request failed", err)
		return
	}
	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminForms(site, visible, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		writeInternalHTTPError(w, r, "request failed", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminListForms(w http.ResponseWriter, r *http.Request) {
	st := s.activeFormsStorage()
	loaded, err := st.LoadAll(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	formList := make([]*forms.Form, 0, len(loaded))
	shas := make(map[string]string, len(loaded))
	for _, f := range loaded {
		if f != nil {
			formList = append(formList, f)
			shas[f.ID] = forms.FormContentSHA(f)
		}
	}
	sort.Slice(formList, func(i, j int) bool {
		if formList[i].Title != formList[j].Title {
			return formList[i].Title < formList[j].Title
		}
		return formList[i].ID < formList[j].ID
	})

	liveHost := ""
	if parsed, err := url.Parse(strings.TrimSpace(s.liveAPIURL)); err == nil && parsed.Host != "" {
		liveHost = parsed.Host
	}
	draftURL := strings.TrimSpace(s.siteAPIURL)
	draftHost := ""
	if parsed, err := url.Parse(draftURL); err == nil && parsed.Host != "" {
		draftHost = parsed.Host
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"forms":            formList,
		"shas":             shas,
		"forms_storage":    st.Mode(),
		"live_configured":  strings.TrimSpace(s.liveAPIURL) != "" && strings.TrimSpace(s.liveAPISecret) != "",
		"draft_configured": draftURL != "" && s.effectiveDraftResultsSecret() != "",
		"live_api_host":    liveHost,
		"draft_api_host":   draftHost,
	})
}

func (s *cmsServer) handleAdminGetForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	if !forms.ValidFormID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ongeldige formulier-ID."})
		return
	}
	f, err := s.activeFormsStorage().Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, forms.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Formulier niet gevonden."})
			return
		}
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	sha := forms.FormContentSHA(f)
	if sha != "" {
		w.Header().Set("ETag", `"`+sha+`"`)
	}
	writeJSON(w, http.StatusOK, map[string]any{"form": f, "sha": sha})
}

func (s *cmsServer) handleAdminSaveForm(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !forms.ValidFormID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ongeldige formulier-ID (enkel kleine letters, cijfers en streepjes)."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	defer r.Body.Close()

	var payload struct {
		forms.Form
		ExpectedSHA string `json:"expected_sha,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ongeldige JSON-gegevens."})
		return
	}
	f := payload.Form
	f.ID = id
	if err := forms.ValidateForm(&f); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	expectedSHA := strings.TrimSpace(payload.ExpectedSHA)
	if expectedSHA == "" {
		expectedSHA = parseIfMatchSHA(r.Header.Get("If-Match"))
	}
	st := s.activeFormsStorage()
	saveCtx := s.commitContext(r)
	if expectedSHA != "" {
		existing, getErr := st.Get(r.Context(), id)
		if getErr != nil {
			if errors.Is(getErr, forms.ErrNotFound) {
				writeJSON(w, http.StatusConflict, map[string]any{
					"ok":           false,
					"conflict":     true,
					"error":        "This form was modified or deleted by another editor since you opened it.",
					"expected_sha": expectedSHA,
				})
				return
			}
			writeInternalJSONError(w, r, "request failed", getErr)
			return
		}
		curSHA := forms.FormContentSHA(existing)
		if curSHA != expectedSHA {
			w.Header().Set("ETag", `"`+curSHA+`"`)
			resp := map[string]any{
				"ok":           false,
				"conflict":     true,
				"error":        "This form was modified by another editor since you opened it. Reload the latest version or choose to overwrite.",
				"expected_sha": expectedSHA,
				"current_sha":  curSHA,
			}
			if _, isGit := st.(*forms.GitStorage); isGit {
				if commits, histErr := s.store.ListFileHistory(r.Context(), s.draftBranch, siteFormRepoPath(id), 1); histErr == nil && len(commits) > 0 {
					resp["last_author"] = commits[0].Author
					resp["last_date"] = commits[0].Date
					resp["last_message"] = commits[0].Message
				}
			}
			writeJSON(w, http.StatusConflict, resp)
			return
		}
		if _, isGit := st.(*forms.GitStorage); isGit {
			saveCtx = gitstore.WithExpectedSHA(saveCtx, expectedSHA)
		}
	}

	if err := st.Save(saveCtx, &f); err != nil {
		if errors.Is(err, forms.ErrConflict) || errors.Is(err, gitstore.ErrConflict) {
			s.writeConflictJSON(w, r, siteFormRepoPath(id), expectedSHA)
			return
		}
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	s.syncRendererForms(r.Context(), s.getRenderer())
	newSHA := forms.FormContentSHA(&f)
	if newSHA != "" {
		w.Header().Set("ETag", `"`+newSHA+`"`)
	}
	s.emitResourceUpdate(r, "form:"+id, newSHA, "ui", false)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"form": f,
		"path": siteFormRepoPath(id),
		"sha":  newSHA,
	})
}

func (s *cmsServer) handleAdminDeleteForm(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !forms.ValidFormID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ongeldige formulier-ID."})
		return
	}
	if err := s.activeFormsStorage().Delete(s.commitContext(r), id); err != nil {
		if errors.Is(err, forms.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Formulier niet gevonden."})
			return
		}
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	s.syncRendererForms(r.Context(), s.getRenderer())
	s.emitResourceUpdate(r, "form:"+id, "", "ui", true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *cmsServer) effectiveDraftResultsSecret() string {
	if sec := strings.TrimSpace(s.draftAPISecret); sec != "" {
		return sec
	}
	return strings.TrimSpace(os.Getenv("FORM_RESULTS_SECRET"))
}

var (
	errResultsBackendNotConfigured = errors.New("results backend not configured")
	errResultsBackendInvalidURL    = errors.New("results backend invalid url")
)

func (s *cmsServer) resolveResultsBackend(source string) (baseURL, secret string, err error) {
	src := strings.ToLower(strings.TrimSpace(source))
	var rawURL string
	if src == "draft" {
		rawURL = strings.TrimSpace(s.siteAPIURL)
		secret = s.effectiveDraftResultsSecret()
		if rawURL == "" {
			return "", "", fmt.Errorf("%w: SITE_API_URL is niet geconfigureerd op Draft.", errResultsBackendNotConfigured)
		}
		if secret == "" {
			return "", "", fmt.Errorf("%w: DRAFT_API_SECRET (of FORM_RESULTS_SECRET) is niet geconfigureerd op Draft.", errResultsBackendNotConfigured)
		}
	} else {
		rawURL = strings.TrimSpace(s.liveAPIURL)
		secret = strings.TrimSpace(s.liveAPISecret)
		if rawURL == "" {
			return "", "", fmt.Errorf("%w: LIVE_API_URL is niet geconfigureerd op Draft.", errResultsBackendNotConfigured)
		}
		if secret == "" {
			return "", "", fmt.Errorf("%w: LIVE_API_SECRET is niet geconfigureerd op Draft.", errResultsBackendNotConfigured)
		}
	}

	parsed, parseErr := url.Parse(rawURL)
	if parseErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", "", fmt.Errorf("%w: Ongeldige API URL in configuratie (verwacht http:// of https://).", errResultsBackendInvalidURL)
	}
	return strings.TrimRight(rawURL, "/"), secret, nil
}

func resultsBackendErrorResponse(envLabel string, err error) (int, string) {
	switch {
	case errors.Is(err, errResultsBackendNotConfigured):
		return http.StatusServiceUnavailable, envLabel + " API is niet geconfigureerd op Draft."
	case errors.Is(err, errResultsBackendInvalidURL):
		return http.StatusBadGateway, "Ongeldige " + envLabel + " API URL in configuratie (verwacht http:// of https://)."
	default:
		return http.StatusBadGateway, "Kon geen verbinding maken met de " + envLabel + " API."
	}
}

func (s *cmsServer) doResultsBackendRequest(r *http.Request, method, upstreamPathAndQuery, source string) (*http.Response, error) {
	baseURL, secret, err := s.resolveResultsBackend(source)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(r.Context(), method, baseURL+upstreamPathAndQuery, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-Form-Results-Secret", secret)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client.Do(req)
}

func (s *cmsServer) proxyResultsRequest(w http.ResponseWriter, r *http.Request, method, upstreamPathAndQuery string) {
	w.Header().Set("Cache-Control", "no-store")
	source := r.URL.Query().Get("source")
	envLabel := "Live"
	if strings.EqualFold(strings.TrimSpace(source), "draft") {
		envLabel = "Draft"
	}
	resp, err := s.doResultsBackendRequest(r, method, upstreamPathAndQuery, source)
	if err != nil {
		log.Printf("cms: form-results proxy source=%s method=%s path=%q failed: %v", envLabel, method, upstreamPathAndQuery, err)
		status, msg := resultsBackendErrorResponse(envLabel, err)
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		log.Printf("cms: form-results proxy source=%s method=%s path=%q read failed: %v", envLabel, method, upstreamPathAndQuery, err)
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Kon antwoord van " + envLabel + " API niet lezen."})
		return
	}
	if resp.StatusCode >= http.StatusBadRequest {
		log.Printf("cms: form-results proxy source=%s method=%s path=%q upstream_status=%d error=%q", envLabel, method, upstreamPathAndQuery, resp.StatusCode, extractCMSLoggedError(body))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func (s *cmsServer) handleAdminFormResultsForms(w http.ResponseWriter, r *http.Request) {
	s.proxyResultsRequest(w, r, http.MethodGet, "/api/form-results/forms")
}

func (s *cmsServer) handleAdminFormResultsList(w http.ResponseWriter, r *http.Request) {
	q := url.Values{}
	if v := strings.TrimSpace(r.URL.Query().Get("form_id")); v != "" {
		q.Set("form_id", v)
	}
	if v := strings.TrimSpace(r.URL.Query().Get("q")); v != "" {
		q.Set("q", v)
	}
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		q.Set("limit", v)
	}
	if v := strings.TrimSpace(r.URL.Query().Get("offset")); v != "" {
		q.Set("offset", v)
	}
	target := "/api/form-results"
	if encoded := q.Encode(); encoded != "" {
		target += "?" + encoded
	}
	s.proxyResultsRequest(w, r, http.MethodGet, target)
}

func (s *cmsServer) handleAdminFormResultsDelete(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Ongeldig inzending-ID."})
		return
	}
	s.proxyResultsRequest(w, r, http.MethodDelete, "/api/form-results/"+strconv.FormatInt(id, 10))
}

func escapeCSVCell(raw string) string {
	if raw == "" {
		return ""
	}
	switch raw[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + raw
	default:
		return raw
	}
}

func formatSubmissionFieldValue(v any) string {
	if v == nil {
		return ""
	}
	switch tv := v.(type) {
	case string:
		return tv
	case []any:
		parts := make([]string, 0, len(tv))
		for _, item := range tv {
			parts = append(parts, fmt.Sprint(item))
		}
		return strings.Join(parts, "; ")
	default:
		return fmt.Sprint(tv)
	}
}

func (s *cmsServer) handleAdminFormResultsExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	formID := strings.TrimSpace(r.URL.Query().Get("form_id"))
	searchQ := strings.TrimSpace(r.URL.Query().Get("q"))
	source := r.URL.Query().Get("source")
	envLabel := "Live"
	envSlug := "live"
	if strings.EqualFold(strings.TrimSpace(source), "draft") {
		envLabel = "Draft"
		envSlug = "draft"
	}

	type remoteSubmission struct {
		ID          int64          `json:"id"`
		ReferenceID string         `json:"reference_id"`
		FormID      string         `json:"form_id"`
		FormTitle   string         `json:"form_title"`
		Data        map[string]any `json:"data"`
		SourcePage  string         `json:"source_page"`
		Lang        string         `json:"lang"`
		CreatedAt   string         `json:"created_at"`
	}

	var allItems []remoteSubmission
	const pageLimit = 200
	const maxPages = 10

	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		if formID != "" {
			q.Set("form_id", formID)
		}
		if searchQ != "" {
			q.Set("q", searchQ)
		}
		q.Set("limit", strconv.Itoa(pageLimit))
		q.Set("offset", strconv.Itoa(page*pageLimit))

		resp, err := s.doResultsBackendRequest(r, http.MethodGet, "/api/form-results?"+q.Encode(), source)
		if err != nil {
			log.Printf("cms: form-results export source=%s page=%d failed: %v", envLabel, page, err)
			status, msg := resultsBackendErrorResponse(envLabel, err)
			writeJSON(w, status, map[string]any{"ok": false, "error": msg})
			return
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Kon exportgegevens van " + envLabel + " API niet lezen."})
			return
		}
		if resp.StatusCode != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return
		}
		var parsed struct {
			OK    bool               `json:"ok"`
			Total int64              `json:"total"`
			Items []remoteSubmission `json:"items"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Ongeldig antwoord van " + envLabel + " API."})
			return
		}
		allItems = append(allItems, parsed.Items...)
		if len(parsed.Items) < pageLimit || int64(len(allItems)) >= parsed.Total {
			break
		}
	}

	fieldSet := make(map[string]bool)
	for _, item := range allItems {
		for k := range item.Data {
			fieldSet[k] = true
		}
	}
	fieldKeys := make([]string, 0, len(fieldSet))
	for k := range fieldSet {
		fieldKeys = append(fieldKeys, k)
	}
	sort.Strings(fieldKeys)

	safeName := "all"
	if forms.ValidFormID(formID) {
		safeName = formID
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="form-results-%s-%s.csv"`, envSlug, safeName))
	_, _ = w.Write([]byte("\xEF\xBB\xBF")) // UTF-8 BOM for Excel

	cw := csv.NewWriter(w)
	header := append([]string{"ID", "ReferenceID", "FormID", "FormTitle", "CreatedAt", "SourcePage", "Lang"}, fieldKeys...)
	for i := range header {
		header[i] = escapeCSVCell(header[i])
	}
	_ = cw.Write(header)

	for _, item := range allItems {
		row := []string{
			strconv.FormatInt(item.ID, 10),
			escapeCSVCell(item.ReferenceID),
			escapeCSVCell(item.FormID),
			escapeCSVCell(item.FormTitle),
			escapeCSVCell(item.CreatedAt),
			escapeCSVCell(item.SourcePage),
			escapeCSVCell(item.Lang),
		}
		for _, k := range fieldKeys {
			row = append(row, escapeCSVCell(formatSubmissionFieldValue(item.Data[k])))
		}
		_ = cw.Write(row)
	}
	cw.Flush()
}
