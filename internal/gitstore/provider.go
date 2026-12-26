package gitstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ErrNotFound is returned when a requested file or resource does not exist on the target branch.
var ErrNotFound = errors.New("gitstore: resource not found")

// ErrHistoryUnsupported is returned by non-Git backends (such as LocalFSProvider) that do not store commit history.
var ErrHistoryUnsupported = errors.New("gitstore: file history requires a Git backend")

// ErrConflict is returned when a conditional SaveFile fails because the target
// file was modified or created concurrently by another editor.
var ErrConflict = errors.New("gitstore: concurrent modification conflict")

// ContentSHA returns a deterministic hex content hash for providers without native Git blob OIDs.
func ContentSHA(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

type expectedSHAContextKey struct{}
type createOnlyContextKey struct{}

// WithExpectedSHA attaches an expected blob/content SHA to ctx so SaveFile fails with ErrConflict
// if the remote file no longer matches.
func WithExpectedSHA(ctx context.Context, sha string) context.Context {
	clean := strings.TrimSpace(sha)
	if clean == "" {
		return ctx
	}
	return context.WithValue(ctx, expectedSHAContextKey{}, clean)
}

// ExpectedSHAFromContext returns the expected SHA from ctx if set and non-empty.
func ExpectedSHAFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	sha, ok := ctx.Value(expectedSHAContextKey{}).(string)
	clean := strings.TrimSpace(sha)
	if !ok || clean == "" {
		return "", false
	}
	return clean, true
}

// WithCreateOnly marks ctx so SaveFile fails with ErrConflict if the target file already exists.
func WithCreateOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, createOnlyContextKey{}, true)
}

// CreateOnlyFromContext reports whether SaveFile should only succeed for a new file.
func CreateOnlyFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(createOnlyContextKey{}).(bool)
	return ok && v
}

// FileCommit describes a historical Git commit that touched a specific file.
type FileCommit struct {
	SHA     string `json:"sha"`
	Short   string `json:"short"`
	Message string `json:"message"`
	Author  string `json:"author"`
	Email   string `json:"email,omitempty"`
	Date    string `json:"date"`
	URL     string `json:"url,omitempty"`
}

// FileContent represents a file retrieved from a Git repository branch.
type FileContent struct {
	Path    string
	Content []byte
	SHA     string
}

// BatchFile describes a single file mutation inside a multi-file commit.
type BatchFile struct {
	Path    string
	Content []byte
	Delete  bool
}

// DiffFile represents a single changed file in a branch comparison.
type DiffFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	Status       string `json:"status"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Patch        string `json:"patch"`
}

// BranchDiff represents the unified diff between two branches (e.g. live -> draft).
type BranchDiff struct {
	BaseBranch string     `json:"base_branch"`
	HeadBranch string     `json:"head_branch"`
	AheadBy    int        `json:"ahead_by"`
	BehindBy   int        `json:"behind_by"`
	Files      []DiffFile `json:"files"`
}

// PullRequest represents a created and merged pull/merge request.
type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
}

// CommitAuthor identifies the human editor to attribute in Git commit metadata.
type CommitAuthor struct {
	Name  string
	Email string
}

type authorContextKey struct{}

// WithAuthor attaches a per-request CommitAuthor to ctx so SaveFile and CommitBatch
// attribute commits to the authenticated CMS editor.
func WithAuthor(ctx context.Context, author CommitAuthor) context.Context {
	return context.WithValue(ctx, authorContextKey{}, author)
}

// AuthorFromContext returns the CommitAuthor from ctx if email is non-empty,
// otherwise falling back to the configured default author.
func AuthorFromContext(ctx context.Context, fallbackName, fallbackEmail string) CommitAuthor {
	if a, ok := ctx.Value(authorContextKey{}).(CommitAuthor); ok && strings.TrimSpace(a.Email) != "" {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = a.Email
		}
		return CommitAuthor{Name: name, Email: a.Email}
	}
	return CommitAuthor{Name: fallbackName, Email: fallbackEmail}
}

// Provider defines the provider-agnostic Git REST API abstraction.
// All CMS state and content mutations go through this interface against draft/live.
type Provider interface {
	GetFile(ctx context.Context, branch, path string) (*FileContent, error)
	ListFiles(ctx context.Context, branch, dir string) ([]string, error)
	SaveFile(ctx context.Context, branch, path string, content []byte, message string) error
	CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error
	CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error)
	CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error)
	ListFileHistory(ctx context.Context, branch, path string, limit int) ([]FileCommit, error)
	GetFileAtRef(ctx context.Context, ref, path string) (*FileContent, error)
}

// Config configures a Git provider adapter.
type Config struct {
	Provider    string // "github", "gitlab", "forgejo"
	BaseURL     string // Optional custom API base URL (required for Forgejo / self-hosted GitLab)
	Token       string
	Owner       string
	Repo        string
	AuthorName  string
	AuthorEmail string
	HTTPClient  *http.Client
}

// NewProvider constructs the configured Git provider implementation.
func NewProvider(cfg Config) (Provider, error) {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if cfg.AuthorName == "" {
		cfg.AuthorName = "CMS Bot"
	}
	if cfg.AuthorEmail == "" {
		cfg.AuthorEmail = "cms@example.com"
	}

	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "github":
		return NewGitHubProvider(cfg)
	case "gitlab":
		return NewGitLabProvider(cfg)
	case "forgejo", "gitea":
		return NewForgejoProvider(cfg)
	default:
		return nil, fmt.Errorf("gitstore: unsupported provider %q (expected github, gitlab, or forgejo)", cfg.Provider)
	}
}
