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
)

// ForgejoProvider implements Provider using the Forgejo / Gitea REST API v1.
type ForgejoProvider struct {
	baseURL     string
	token       string
	owner       string
	repo        string
	authorName  string
	authorEmail string
	client      *http.Client
}

// NewForgejoProvider creates a Forgejo / Gitea REST API provider.
func NewForgejoProvider(cfg Config) (*ForgejoProvider, error) {
	if cfg.Owner == "" || cfg.Repo == "" {
		return nil, fmt.Errorf("gitstore/forgejo: owner and repo are required")
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		return nil, fmt.Errorf("gitstore/forgejo: baseURL is required")
	}
	return &ForgejoProvider{
		baseURL:     baseURL,
		token:       cfg.Token,
		owner:       cfg.Owner,
		repo:        cfg.Repo,
		authorName:  cfg.AuthorName,
		authorEmail: cfg.AuthorEmail,
		client:      cfg.HTTPClient,
	}, nil
}

func (f *ForgejoProvider) headers() map[string]string {
	h := map[string]string{}
	if f.token != "" {
		h["Authorization"] = "token " + f.token
	}
	return h
}

func (f *ForgejoProvider) repoURL(suffix string) string {
	return fmt.Sprintf("%s/api/v1/repos/%s/%s%s", f.baseURL, url.PathEscape(f.owner), url.PathEscape(f.repo), suffix)
}

func (f *ForgejoProvider) GetFile(ctx context.Context, branch, path string) (*FileContent, error) {
	cleanPath := escapeGitPath(strings.TrimLeft(path, "/"))
	endpoint := fmt.Sprintf("%s?ref=%s", f.repoURL("/contents/"+cleanPath), url.QueryEscape(branch))

	var resp struct {
		Path    string `json:"path"`
		SHA     string `json:"sha"`
		Content string `json:"content"`
	}
	if err := doJSON(ctx, f.client, http.MethodGet, endpoint, f.headers(), nil, &resp); err != nil {
		return nil, err
	}

	raw := strings.ReplaceAll(resp.Content, "\n", "")
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("gitstore/forgejo: decode base64 for %s: %w", path, err)
	}
	return &FileContent{
		Path:    resp.Path,
		Content: decoded,
		SHA:     resp.SHA,
	}, nil
}

func (f *ForgejoProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	cleanDir := escapeGitPath(strings.Trim(dir, "/"))
	endpoint := fmt.Sprintf("%s?ref=%s", f.repoURL("/contents/"+cleanDir), url.QueryEscape(branch))

	var entries []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := doJSON(ctx, f.client, http.MethodGet, endpoint, f.headers(), nil, &entries); err != nil {
		return nil, err
	}

	var files []string
	for _, e := range entries {
		switch e.Type {
		case "file":
			files = append(files, e.Path)
		case "dir":
			sub, err := f.ListFiles(ctx, branch, e.Path)
			if err != nil {
				return nil, err
			}
			files = append(files, sub...)
		}
	}
	sort.Strings(files)
	return files, nil
}

func (f *ForgejoProvider) SaveFile(ctx context.Context, branch, path string, content []byte, message string) error {
	cleanPath := strings.TrimLeft(path, "/")
	expected, hasExpected := ExpectedSHAFromContext(ctx)
	createOnly := !hasExpected && CreateOnlyFromContext(ctx)

	method := http.MethodPut
	var sha string
	switch {
	case hasExpected:
		sha = expected
	case createOnly:
		method = http.MethodPost
	default:
		existing, err := f.GetFile(ctx, branch, cleanPath)
		if err == nil {
			sha = existing.SHA
		} else if errors.Is(err, ErrNotFound) {
			method = http.MethodPost
		} else {
			return err
		}
	}

	author := AuthorFromContext(ctx, f.authorName, f.authorEmail)
	identity := map[string]string{
		"name":  author.Name,
		"email": author.Email,
	}
	payload := map[string]any{
		"branch":    branch,
		"content":   base64.StdEncoding.EncodeToString(content),
		"message":   message,
		"author":    identity,
		"committer": identity,
	}
	if sha != "" {
		payload["sha"] = sha
	}
	endpoint := f.repoURL("/contents/" + escapeGitPath(cleanPath))
	err := doJSON(ctx, f.client, method, endpoint, f.headers(), payload, nil)
	if err != nil && (hasExpected || createOnly) {
		if hasExpected && errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		var apiErr *apiError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusConflict || apiErr.StatusCode == http.StatusUnprocessableEntity) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
	}
	return err
}

func (f *ForgejoProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	if len(files) == 0 {
		return nil
	}

	type batchOp struct {
		Operation string `json:"operation"`
		Path      string `json:"path"`
		Content   string `json:"content,omitempty"`
		SHA       string `json:"sha,omitempty"`
	}

	opsSlots := make([]*batchOp, len(files))
	indices := make([]int, len(files))
	for i := range files {
		indices[i] = i
	}
	err := runParallelIndex(ctx, indices, func(workCtx context.Context, i int) error {
		file := files[i]
		cleanPath := strings.TrimLeft(file.Path, "/")
		existing, err := f.GetFile(workCtx, branch, cleanPath)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}

		if file.Delete {
			if existing == nil {
				return nil
			}
			opsSlots[i] = &batchOp{
				Operation: "delete",
				Path:      cleanPath,
				SHA:       existing.SHA,
			}
			return nil
		}

		op := "create"
		var sha string
		if existing != nil {
			op = "update"
			sha = existing.SHA
		}
		opsSlots[i] = &batchOp{
			Operation: op,
			Path:      cleanPath,
			Content:   base64.StdEncoding.EncodeToString(file.Content),
			SHA:       sha,
		}
		return nil
	})
	if err != nil {
		return err
	}

	ops := make([]batchOp, 0, len(files))
	for _, op := range opsSlots {
		if op != nil {
			ops = append(ops, *op)
		}
	}

	if len(ops) == 0 {
		return nil
	}

	author := AuthorFromContext(ctx, f.authorName, f.authorEmail)
	identity := map[string]string{
		"name":  author.Name,
		"email": author.Email,
	}
	payload := map[string]any{
		"branch":    branch,
		"message":   message,
		"author":    identity,
		"committer": identity,
		"files":     ops,
	}
	return doJSON(ctx, f.client, http.MethodPost, f.repoURL("/contents"), f.headers(), payload, nil)
}

func (f *ForgejoProvider) CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error) {
	endpoint := f.repoURL(fmt.Sprintf("/compare/%s...%s", url.PathEscape(base), url.PathEscape(head)))
	var resp struct {
		TotalCommits int `json:"total_commits"`
		Files        []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Status           string `json:"status"`
			Additions        int    `json:"additions"`
			Deletions        int    `json:"deletions"`
		} `json:"files"`
	}
	if err := doJSON(ctx, f.client, http.MethodGet, endpoint, f.headers(), nil, &resp); err != nil {
		return nil, err
	}

	diff := &BranchDiff{
		BaseBranch: base,
		HeadBranch: head,
		AheadBy:    resp.TotalCommits,
		Files:      make([]DiffFile, 0, len(resp.Files)),
	}
	for _, file := range resp.Files {
		diff.Files = append(diff.Files, DiffFile{
			Path:         file.Filename,
			PreviousPath: file.PreviousFilename,
			Status:       file.Status,
			Additions:    file.Additions,
			Deletions:    file.Deletions,
		})
	}
	return diff, nil
}

func (f *ForgejoProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error) {
	var prResp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Title   string `json:"title"`
		State   string `json:"state"`
	}
	prReq := map[string]string{
		"title": title,
		"body":  body,
		"head":  sourceBranch,
		"base":  targetBranch,
	}
	if err := doJSON(ctx, f.client, http.MethodPost, f.repoURL("/pulls"), f.headers(), prReq, &prResp); err != nil {
		return nil, err
	}

	mergeURL := f.repoURL(fmt.Sprintf("/pulls/%d/merge", prResp.Number))
	mergeReq := map[string]string{
		"Do":          "merge",
		"MergeTitle":  title,
		"MergeCommit": body,
	}
	if err := doJSON(ctx, f.client, http.MethodPost, mergeURL, f.headers(), mergeReq, nil); err != nil {
		return nil, err
	}

	return &PullRequest{
		Number: prResp.Number,
		URL:    prResp.HTMLURL,
		Title:  prResp.Title,
		State:  "closed",
		Merged: true,
	}, nil
}

func (f *ForgejoProvider) ListFileHistory(ctx context.Context, branch, path string, limit int) ([]FileCommit, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	cleanPath := strings.TrimLeft(path, "/")
	endpoint := fmt.Sprintf("%s?sha=%s&path=%s&limit=%d", f.repoURL("/commits"), url.QueryEscape(branch), url.QueryEscape(cleanPath), limit)

	var resp []struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name  string `json:"name"`
				Email string `json:"email"`
				Date  string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
	}
	if err := doJSON(ctx, f.client, http.MethodGet, endpoint, f.headers(), nil, &resp); err != nil {
		return nil, err
	}

	commits := make([]FileCommit, 0, len(resp))
	for _, c := range resp {
		commits = append(commits, FileCommit{
			SHA:     c.SHA,
			Short:   shortSHA(c.SHA),
			Message: firstLine(c.Commit.Message),
			Author:  c.Commit.Author.Name,
			Email:   c.Commit.Author.Email,
			Date:    c.Commit.Author.Date,
			URL:     c.HTMLURL,
		})
	}
	return commits, nil
}

func (f *ForgejoProvider) GetFileAtRef(ctx context.Context, ref, path string) (*FileContent, error) {
	return f.GetFile(ctx, ref, path)
}
