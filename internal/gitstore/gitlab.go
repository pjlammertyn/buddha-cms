package gitstore

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// GitLabProvider implements Provider using the GitLab REST API v4.
type GitLabProvider struct {
	baseURL     string
	token       string
	projectPath string
	authorName  string
	authorEmail string
	client      *http.Client
}

// NewGitLabProvider creates a GitLab REST API v4 provider.
func NewGitLabProvider(cfg Config) (*GitLabProvider, error) {
	if cfg.Owner == "" || cfg.Repo == "" {
		return nil, fmt.Errorf("gitstore/gitlab: owner and repo are required")
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://gitlab.com"
	}
	return &GitLabProvider{
		baseURL:     baseURL,
		token:       cfg.Token,
		projectPath: cfg.Owner + "/" + cfg.Repo,
		authorName:  cfg.AuthorName,
		authorEmail: cfg.AuthorEmail,
		client:      cfg.HTTPClient,
	}, nil
}

func (g *GitLabProvider) headers() map[string]string {
	h := map[string]string{}
	if g.token != "" {
		h["PRIVATE-TOKEN"] = g.token
	}
	return h
}

func (g *GitLabProvider) projectURL(suffix string) string {
	return fmt.Sprintf("%s/api/v4/projects/%s%s", g.baseURL, url.PathEscape(g.projectPath), suffix)
}

func (g *GitLabProvider) getFileWithMeta(ctx context.Context, branch, path string) (*FileContent, string, error) {
	cleanPath := strings.TrimLeft(path, "/")
	endpoint := g.projectURL(fmt.Sprintf("/repository/files/%s?ref=%s", url.PathEscape(cleanPath), url.QueryEscape(branch)))

	var resp struct {
		FilePath     string `json:"file_path"`
		BlobID       string `json:"blob_id"`
		LastCommitID string `json:"last_commit_id"`
		Content      string `json:"content"`
	}
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &resp); err != nil {
		return nil, "", err
	}

	decoded, err := base64.StdEncoding.DecodeString(resp.Content)
	if err != nil {
		return nil, "", fmt.Errorf("gitstore/gitlab: decode base64 for %s: %w", path, err)
	}
	return &FileContent{
		Path:    resp.FilePath,
		Content: decoded,
		SHA:     resp.BlobID,
	}, resp.LastCommitID, nil
}

func (g *GitLabProvider) GetFile(ctx context.Context, branch, path string) (*FileContent, error) {
	fc, _, err := g.getFileWithMeta(ctx, branch, path)
	return fc, err
}

func (g *GitLabProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	cleanDir := strings.Trim(dir, "/")
	const perPage = 100
	var files []string
	for page := 1; ; page++ {
		endpoint := g.projectURL(fmt.Sprintf("/repository/tree?ref=%s&path=%s&recursive=true&per_page=%d&page=%d",
			url.QueryEscape(branch), url.QueryEscape(cleanDir), perPage, page))

		var entries []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &entries); err != nil {
			return nil, err
		}

		for _, e := range entries {
			if e.Type == "blob" {
				files = append(files, e.Path)
			}
		}
		if len(entries) < perPage {
			break
		}
	}
	sort.Strings(files)
	return files, nil
}

func (g *GitLabProvider) SaveFile(ctx context.Context, branch, path string, content []byte, message string) error {
	cleanPath := strings.TrimLeft(path, "/")
	expected, hasExpected := ExpectedSHAFromContext(ctx)
	createOnly := !hasExpected && CreateOnlyFromContext(ctx)

	method := http.MethodPut
	lastCommitID := ""
	switch {
	case hasExpected:
		existing, commitID, err := g.getFileWithMeta(ctx, branch, cleanPath)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: file was deleted concurrently", ErrConflict)
		}
		if err != nil {
			return err
		}
		if existing.SHA != expected {
			return fmt.Errorf("%w: remote blob_id %s does not match expected %s", ErrConflict, existing.SHA, expected)
		}
		lastCommitID = commitID
	case createOnly:
		method = http.MethodPost
	default:
		if _, err := g.GetFile(ctx, branch, cleanPath); errors.Is(err, ErrNotFound) {
			method = http.MethodPost
		} else if err != nil {
			return err
		}
	}

	author := AuthorFromContext(ctx, g.authorName, g.authorEmail)
	payload := map[string]string{
		"branch":         branch,
		"content":        base64.StdEncoding.EncodeToString(content),
		"encoding":       "base64",
		"commit_message": message,
		"author_name":    author.Name,
		"author_email":   author.Email,
	}
	if lastCommitID != "" {
		payload["last_commit_id"] = lastCommitID
	}
	endpoint := g.projectURL("/repository/files/" + url.PathEscape(cleanPath))
	err := doJSON(ctx, g.client, method, endpoint, g.headers(), payload, nil)
	if err != nil && (hasExpected || createOnly) {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode == http.StatusConflict {
				return fmt.Errorf("%w: %v", ErrConflict, err)
			}
			if apiErr.StatusCode == http.StatusBadRequest {
				lowerBody := strings.ToLower(apiErr.Body)
				if strings.Contains(lowerBody, "already exists") ||
					strings.Contains(lowerBody, "last_commit_id") ||
					strings.Contains(lowerBody, "doesn't match") ||
					strings.Contains(lowerBody, "conflict") {
					return fmt.Errorf("%w: %v", ErrConflict, err)
				}
			}
		}
	}
	return err
}

func (g *GitLabProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	if len(files) == 0 {
		return nil
	}

	type commitAction struct {
		Action   string `json:"action"`
		FilePath string `json:"file_path"`
		Content  string `json:"content,omitempty"`
		Encoding string `json:"encoding,omitempty"`
	}

	actions := make([]commitAction, len(files))
	checkIndices := make([]int, 0, len(files))
	for i, f := range files {
		cleanPath := strings.TrimLeft(f.Path, "/")
		if f.Delete {
			actions[i] = commitAction{
				Action:   "delete",
				FilePath: cleanPath,
			}
			continue
		}
		checkIndices = append(checkIndices, i)
	}

	err := runParallelIndex(ctx, checkIndices, func(workCtx context.Context, i int) error {
		f := files[i]
		cleanPath := strings.TrimLeft(f.Path, "/")
		action := "update"
		if _, err := g.GetFile(workCtx, branch, cleanPath); errors.Is(err, ErrNotFound) {
			action = "create"
		} else if err != nil {
			return err
		}
		actions[i] = commitAction{
			Action:   action,
			FilePath: cleanPath,
			Content:  base64.StdEncoding.EncodeToString(f.Content),
			Encoding: "base64",
		}
		return nil
	})
	if err != nil {
		return err
	}

	author := AuthorFromContext(ctx, g.authorName, g.authorEmail)
	payload := map[string]any{
		"branch":         branch,
		"commit_message": message,
		"author_name":    author.Name,
		"author_email":   author.Email,
		"actions":        actions,
	}
	return doJSON(ctx, g.client, http.MethodPost, g.projectURL("/repository/commits"), g.headers(), payload, nil)
}

func (g *GitLabProvider) CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error) {
	endpoint := g.projectURL(fmt.Sprintf("/repository/compare?from=%s&to=%s", url.QueryEscape(base), url.QueryEscape(head)))
	var resp struct {
		Commits []any `json:"commits"`
		Diffs   []struct {
			NewPath     string `json:"new_path"`
			OldPath     string `json:"old_path"`
			NewFile     bool   `json:"new_file"`
			DeletedFile bool   `json:"deleted_file"`
			Diff        string `json:"diff"`
		} `json:"diffs"`
	}
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &resp); err != nil {
		return nil, err
	}

	diff := &BranchDiff{
		BaseBranch: base,
		HeadBranch: head,
		AheadBy:    len(resp.Commits),
		Files:      make([]DiffFile, 0, len(resp.Diffs)),
	}
	for _, d := range resp.Diffs {
		status := "modified"
		path := d.NewPath
		prevPath := ""
		if d.NewFile {
			status = "added"
		} else if d.DeletedFile {
			status = "removed"
			path = d.OldPath
		} else if d.OldPath != "" && d.OldPath != d.NewPath {
			status = "renamed"
			prevPath = d.OldPath
		}
		diff.Files = append(diff.Files, DiffFile{
			Path:         path,
			PreviousPath: prevPath,
			Status:       status,
			Patch:        d.Diff,
		})
	}
	return diff, nil
}

var gitlabMergeRetryDelays = []time.Duration{
	500 * time.Millisecond,
	750 * time.Millisecond,
	1 * time.Second,
	1500 * time.Millisecond,
	2 * time.Second,
	2 * time.Second,
	2 * time.Second,
}

func isGitLabRetryableMergeErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "status 405") ||
		strings.Contains(msg, "status 406") ||
		strings.Contains(msg, "status 422")
}

func (g *GitLabProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error) {
	var mrResp struct {
		IID    int    `json:"iid"`
		WebURL string `json:"web_url"`
		Title  string `json:"title"`
		State  string `json:"state"`
	}
	mrReq := map[string]string{
		"source_branch": sourceBranch,
		"target_branch": targetBranch,
		"title":         title,
		"description":   body,
	}
	if err := doJSON(ctx, g.client, http.MethodPost, g.projectURL("/merge_requests"), g.headers(), mrReq, &mrResp); err != nil {
		// If an open MR already exists for sourceBranch -> targetBranch (409 Conflict), reuse it.
		if !strings.Contains(err.Error(), "status 409") {
			return nil, err
		}
		listURL := g.projectURL(fmt.Sprintf("/merge_requests?state=opened&source_branch=%s&target_branch=%s&per_page=1",
			url.QueryEscape(sourceBranch), url.QueryEscape(targetBranch)))
		var existing []struct {
			IID    int    `json:"iid"`
			WebURL string `json:"web_url"`
			Title  string `json:"title"`
			State  string `json:"state"`
		}
		if listErr := doJSON(ctx, g.client, http.MethodGet, listURL, g.headers(), nil, &existing); listErr != nil || len(existing) == 0 {
			return nil, err
		}
		mrResp = existing[0]
	}

	mergeURL := g.projectURL(fmt.Sprintf("/merge_requests/%d/merge", mrResp.IID))
	mergePayload := map[string]any{}
	author := AuthorFromContext(ctx, "", "")
	if author.Email != "" {
		mergePayload["merge_commit_message"] = fmt.Sprintf("%s\n\nPublished by %s <%s>", title, author.Name, author.Email)
	}
	var mergeResp struct {
		State string `json:"state"`
	}
	// GitLab computes mergeability asynchronously after MR creation; an immediate PUT /merge
	// often returns 405/406/422 while detailed_merge_status is "checking" or "preparing".
	var mergeErr error
	for attempt := 0; attempt <= len(gitlabMergeRetryDelays); attempt++ {
		mergeErr = doJSON(ctx, g.client, http.MethodPut, mergeURL, g.headers(), mergePayload, &mergeResp)
		if mergeErr == nil {
			break
		}
		if !isGitLabRetryableMergeErr(mergeErr) || attempt == len(gitlabMergeRetryDelays) {
			break
		}
		timer := time.NewTimer(gitlabMergeRetryDelays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if mergeErr != nil {
		// Fetch GitLab's detailed_merge_status so callers get an actionable reason (e.g. ci_must_pass, conflict, not_approved).
		var detail struct {
			DetailedMergeStatus string `json:"detailed_merge_status"`
			MergeError          string `json:"merge_error"`
		}
		if dErr := doJSON(ctx, g.client, http.MethodGet, g.projectURL(fmt.Sprintf("/merge_requests/%d", mrResp.IID)), g.headers(), nil, &detail); dErr == nil {
			if detail.MergeError != "" {
				return nil, fmt.Errorf("merge MR !%d failed (%s: %s): %w", mrResp.IID, detail.DetailedMergeStatus, detail.MergeError, mergeErr)
			}
			if detail.DetailedMergeStatus != "" {
				return nil, fmt.Errorf("merge MR !%d failed (status=%s): %w", mrResp.IID, detail.DetailedMergeStatus, mergeErr)
			}
		}
		return nil, mergeErr
	}

	return &PullRequest{
		Number: mrResp.IID,
		URL:    mrResp.WebURL,
		Title:  mrResp.Title,
		State:  mergeResp.State,
		Merged: mergeResp.State == "merged",
	}, nil
}

func (g *GitLabProvider) ListFileHistory(ctx context.Context, branch, path string, limit int) ([]FileCommit, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	cleanPath := strings.TrimLeft(path, "/")
	endpoint := g.projectURL(fmt.Sprintf("/repository/commits?ref_name=%s&path=%s&per_page=%d", url.QueryEscape(branch), url.QueryEscape(cleanPath), limit))

	var resp []struct {
		ID          string `json:"id"`
		ShortID     string `json:"short_id"`
		Title       string `json:"title"`
		Message     string `json:"message"`
		AuthorName  string `json:"author_name"`
		AuthorEmail string `json:"author_email"`
		CreatedAt   string `json:"created_at"`
		WebURL      string `json:"web_url"`
	}
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &resp); err != nil {
		return nil, err
	}

	commits := make([]FileCommit, 0, len(resp))
	for _, c := range resp {
		msg := strings.TrimSpace(c.Title)
		if msg == "" {
			msg = firstLine(c.Message)
		}
		short := c.ShortID
		if short == "" {
			short = shortSHA(c.ID)
		}
		commits = append(commits, FileCommit{
			SHA:     c.ID,
			Short:   short,
			Message: msg,
			Author:  c.AuthorName,
			Email:   c.AuthorEmail,
			Date:    c.CreatedAt,
			URL:     c.WebURL,
		})
	}
	return commits, nil
}

func (g *GitLabProvider) GetFileAtRef(ctx context.Context, ref, path string) (*FileContent, error) {
	return g.GetFile(ctx, ref, path)
}
