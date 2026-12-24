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

// GitHubProvider implements Provider using the GitHub REST API v3.
type GitHubProvider struct {
	baseURL     string
	token       string
	owner       string
	repo        string
	authorName  string
	authorEmail string
	client      *http.Client
}

// NewGitHubProvider creates a GitHub REST API provider.
func NewGitHubProvider(cfg Config) (*GitHubProvider, error) {
	if cfg.Owner == "" || cfg.Repo == "" {
		return nil, fmt.Errorf("gitstore/github: owner and repo are required")
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	return &GitHubProvider{
		baseURL:     baseURL,
		token:       cfg.Token,
		owner:       cfg.Owner,
		repo:        cfg.Repo,
		authorName:  cfg.AuthorName,
		authorEmail: cfg.AuthorEmail,
		client:      cfg.HTTPClient,
	}, nil
}

func (g *GitHubProvider) headers() map[string]string {
	h := map[string]string{
		"X-GitHub-Api-Version": "2022-11-28",
	}
	if g.token != "" {
		h["Authorization"] = "Bearer " + g.token
	}
	return h
}

func (g *GitHubProvider) repoURL(suffix string) string {
	return fmt.Sprintf("%s/repos/%s/%s%s", g.baseURL, url.PathEscape(g.owner), url.PathEscape(g.repo), suffix)
}

func (g *GitHubProvider) GetFile(ctx context.Context, branch, path string) (*FileContent, error) {
	cleanPath := escapeGitPath(strings.TrimLeft(path, "/"))
	endpoint := fmt.Sprintf("%s?ref=%s", g.repoURL("/contents/"+cleanPath), url.QueryEscape(branch))

	var resp struct {
		Path     string `json:"path"`
		SHA      string `json:"sha"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &resp); err != nil {
		return nil, err
	}

	raw := strings.ReplaceAll(resp.Content, "\n", "")
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("gitstore/github: decode base64 for %s: %w", path, err)
	}
	return &FileContent{
		Path:    resp.Path,
		Content: decoded,
		SHA:     resp.SHA,
	}, nil
}

func (g *GitHubProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	cleanDir := escapeGitPath(strings.Trim(dir, "/"))
	endpoint := fmt.Sprintf("%s?ref=%s", g.repoURL("/contents/"+cleanDir), url.QueryEscape(branch))

	var entries []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &entries); err != nil {
		return nil, err
	}

	var files []string
	for _, e := range entries {
		switch e.Type {
		case "file":
			files = append(files, e.Path)
		case "dir":
			sub, err := g.ListFiles(ctx, branch, e.Path)
			if err != nil {
				return nil, err
			}
			files = append(files, sub...)
		}
	}
	sort.Strings(files)
	return files, nil
}

func (g *GitHubProvider) SaveFile(ctx context.Context, branch, path string, content []byte, message string) error {
	cleanPath := strings.TrimLeft(path, "/")
	expected, hasExpected := ExpectedSHAFromContext(ctx)
	createOnly := !hasExpected && CreateOnlyFromContext(ctx)

	var sha string
	switch {
	case hasExpected:
		sha = expected
	case createOnly:
		// Omit sha so GitHub rejects creation if the file already exists.
	default:
		existing, err := g.GetFile(ctx, branch, cleanPath)
		if err == nil {
			sha = existing.SHA
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}

	author := AuthorFromContext(ctx, g.authorName, g.authorEmail)
	identity := map[string]string{
		"name":  author.Name,
		"email": author.Email,
	}
	payload := map[string]any{
		"message":   message,
		"content":   base64.StdEncoding.EncodeToString(content),
		"branch":    branch,
		"author":    identity,
		"committer": identity,
	}
	if sha != "" {
		payload["sha"] = sha
	}

	endpoint := g.repoURL("/contents/" + escapeGitPath(cleanPath))
	err := doJSON(ctx, g.client, http.MethodPut, endpoint, g.headers(), payload, nil)
	if err != nil && (hasExpected || createOnly) {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode == http.StatusConflict {
				return fmt.Errorf("%w: %v", ErrConflict, err)
			}
			if apiErr.StatusCode == http.StatusUnprocessableEntity {
				lowerBody := strings.ToLower(apiErr.Body)
				if strings.Contains(lowerBody, "sha") ||
					strings.Contains(lowerBody, "does not match") ||
					strings.Contains(lowerBody, "conflict") ||
					strings.Contains(lowerBody, "already exists") {
					return fmt.Errorf("%w: %v", ErrConflict, err)
				}
			}
		}
	}
	return err
}

func (g *GitHubProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	if len(files) == 0 {
		return nil
	}

	// 1. Get branch head commit SHA & base tree SHA helper
	refURL := g.repoURL("/git/ref/heads/" + url.PathEscape(branch))
	fetchHead := func() (string, string, error) {
		var refResp struct {
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		if err := doJSON(ctx, g.client, http.MethodGet, refURL, g.headers(), nil, &refResp); err != nil {
			return "", "", err
		}
		var commitResp struct {
			Tree struct {
				SHA string `json:"sha"`
			} `json:"tree"`
		}
		commitURL := g.repoURL("/git/commits/" + refResp.Object.SHA)
		if err := doJSON(ctx, g.client, http.MethodGet, commitURL, g.headers(), nil, &commitResp); err != nil {
			return "", "", err
		}
		return refResp.Object.SHA, commitResp.Tree.SHA, nil
	}

	headCommitSHA, baseTreeSHA, err := fetchHead()
	if err != nil {
		return err
	}

	// 2. Create blobs in parallel and build deterministic tree entries
	type treeEntry struct {
		Path string  `json:"path"`
		Mode string  `json:"mode"`
		Type string  `json:"type"`
		SHA  *string `json:"sha"`
	}
	entries := make([]treeEntry, len(files))
	blobIndices := make([]int, 0, len(files))
	for i, f := range files {
		cleanPath := strings.TrimLeft(f.Path, "/")
		if f.Delete {
			entries[i] = treeEntry{
				Path: cleanPath,
				Mode: "100644",
				Type: "blob",
				SHA:  nil,
			}
			continue
		}
		blobIndices = append(blobIndices, i)
	}

	err = runParallelIndex(ctx, blobIndices, func(workCtx context.Context, i int) error {
		f := files[i]
		cleanPath := strings.TrimLeft(f.Path, "/")
		var blobResp struct {
			SHA string `json:"sha"`
		}
		blobReq := map[string]string{
			"content":  base64.StdEncoding.EncodeToString(f.Content),
			"encoding": "base64",
		}
		if err := doJSON(workCtx, g.client, http.MethodPost, g.repoURL("/git/blobs"), g.headers(), blobReq, &blobResp); err != nil {
			return err
		}
		sha := blobResp.SHA
		entries[i] = treeEntry{
			Path: cleanPath,
			Mode: "100644",
			Type: "blob",
			SHA:  &sha,
		}
		return nil
	})
	if err != nil {
		return err
	}

	author := AuthorFromContext(ctx, g.authorName, g.authorEmail)
	identity := map[string]string{
		"name":  author.Name,
		"email": author.Email,
	}

	// 3. Create tree, commit, and update branch ref (retrying on concurrent non-fast-forward updates).
	const maxRefRetries = 2
	for attempt := 0; attempt <= maxRefRetries; attempt++ {
		if attempt > 0 {
			headCommitSHA, baseTreeSHA, err = fetchHead()
			if err != nil {
				return err
			}
		}

		var treeResp struct {
			SHA string `json:"sha"`
		}
		treeReq := map[string]any{
			"base_tree": baseTreeSHA,
			"tree":      entries,
		}
		if err := doJSON(ctx, g.client, http.MethodPost, g.repoURL("/git/trees"), g.headers(), treeReq, &treeResp); err != nil {
			return err
		}

		var newCommitResp struct {
			SHA string `json:"sha"`
		}
		newCommitReq := map[string]any{
			"message":   message,
			"tree":      treeResp.SHA,
			"parents":   []string{headCommitSHA},
			"author":    identity,
			"committer": identity,
		}
		if err := doJSON(ctx, g.client, http.MethodPost, g.repoURL("/git/commits"), g.headers(), newCommitReq, &newCommitResp); err != nil {
			return err
		}

		patchReq := map[string]any{
			"sha":   newCommitResp.SHA,
			"force": false,
		}
		err = doJSON(ctx, g.client, http.MethodPatch, refURL, g.headers(), patchReq, nil)
		if err == nil {
			return nil
		}
		var apiErr *apiError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusConflict || apiErr.StatusCode == http.StatusUnprocessableEntity) && attempt < maxRefRetries {
			continue
		}
		return err
	}
	return err
}

func (g *GitHubProvider) CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error) {
	endpoint := g.repoURL(fmt.Sprintf("/compare/%s...%s", url.PathEscape(base), url.PathEscape(head)))
	var resp struct {
		AheadBy  int `json:"ahead_by"`
		BehindBy int `json:"behind_by"`
		Files    []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Status           string `json:"status"`
			Additions        int    `json:"additions"`
			Deletions        int    `json:"deletions"`
			Patch            string `json:"patch"`
		} `json:"files"`
	}
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &resp); err != nil {
		return nil, err
	}

	diff := &BranchDiff{
		BaseBranch: base,
		HeadBranch: head,
		AheadBy:    resp.AheadBy,
		BehindBy:   resp.BehindBy,
		Files:      make([]DiffFile, 0, len(resp.Files)),
	}
	for _, f := range resp.Files {
		diff.Files = append(diff.Files, DiffFile{
			Path:         f.Filename,
			PreviousPath: f.PreviousFilename,
			Status:       f.Status,
			Additions:    f.Additions,
			Deletions:    f.Deletions,
			Patch:        f.Patch,
		})
	}
	return diff, nil
}

func (g *GitHubProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error) {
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
	if err := doJSON(ctx, g.client, http.MethodPost, g.repoURL("/pulls"), g.headers(), prReq, &prResp); err != nil {
		return nil, err
	}

	mergeURL := g.repoURL(fmt.Sprintf("/pulls/%d/merge", prResp.Number))
	var mergeResp struct {
		Merged bool `json:"merged"`
	}
	mergeReq := map[string]string{
		"commit_title": title,
		"merge_method": "merge",
	}
	if err := doJSON(ctx, g.client, http.MethodPut, mergeURL, g.headers(), mergeReq, &mergeResp); err != nil {
		return nil, err
	}

	return &PullRequest{
		Number: prResp.Number,
		URL:    prResp.HTMLURL,
		Title:  prResp.Title,
		State:  "closed",
		Merged: mergeResp.Merged,
	}, nil
}

func (g *GitHubProvider) ListFileHistory(ctx context.Context, branch, path string, limit int) ([]FileCommit, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	cleanPath := strings.TrimLeft(path, "/")
	endpoint := fmt.Sprintf("%s?sha=%s&path=%s&per_page=%d", g.repoURL("/commits"), url.QueryEscape(branch), url.QueryEscape(cleanPath), limit)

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
	if err := doJSON(ctx, g.client, http.MethodGet, endpoint, g.headers(), nil, &resp); err != nil {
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

func (g *GitHubProvider) GetFileAtRef(ctx context.Context, ref, path string) (*FileContent, error) {
	return g.GetFile(ctx, ref, path)
}
