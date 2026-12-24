package gitstore

import (
	"context"
	"path"
	"strings"
)

var siteRootDirs = []string{
	"content",
	"schemas",
	"templates",
	"styles",
	"components",
	"widgets",
	"static",
	"forms",
	"media_lib",
}

// SitePrefixProvider wraps a Provider to translate canonical CMS paths ("site/content/...",
// "site/templates/...", "content/...") to and from a repository's actual site root prefix.
//
// When remotePrefix is "" (default for standalone site repositories such as buddha-cms-example),
// outgoing "site/content/..." maps to "content/..." in Git, and incoming "content/..." maps back
// to "site/content/..." for the CMS engine.
// When remotePrefix is "site" (legacy monorepo layout), site paths map to "site/..." in Git.
type SitePrefixProvider struct {
	inner        Provider
	remotePrefix string
}

// NewSitePrefixProvider wraps inner with path translation for remotePrefix ("" or e.g. "site").
func NewSitePrefixProvider(inner Provider, remotePrefix string) Provider {
	if inner == nil {
		return nil
	}
	clean := strings.Trim(path.Clean("/"+strings.TrimSpace(remotePrefix)), "/")
	if clean == "." {
		clean = ""
	}
	return &SitePrefixProvider{
		inner:        inner,
		remotePrefix: clean,
	}
}

// Unwrap returns the underlying Provider.
func (p *SitePrefixProvider) Unwrap() Provider {
	if p == nil {
		return nil
	}
	return p.inner
}

// RemotePrefix returns the configured repository site prefix ("" for root-level site repos).
func (p *SitePrefixProvider) RemotePrefix() string {
	if p == nil {
		return ""
	}
	return p.remotePrefix
}

func isSiteSubpath(clean string) bool {
	for _, dir := range siteRootDirs {
		if clean == dir || strings.HasPrefix(clean, dir+"/") {
			return true
		}
	}
	return false
}

func (p *SitePrefixProvider) toRemote(repoPath string) string {
	trimmed := strings.TrimSpace(repoPath)
	if trimmed == "" {
		return ""
	}
	clean := strings.Trim(path.Clean("/"+strings.ReplaceAll(trimmed, "\\", "/")), "/")
	if clean == "" || clean == "." {
		return ""
	}
	rel := ""
	switch {
	case clean == "site":
		rel = ""
	case strings.HasPrefix(clean, "site/"):
		rel = strings.TrimPrefix(clean, "site/")
	case isSiteSubpath(clean):
		rel = clean
	default:
		return clean
	}
	if p.remotePrefix == "" {
		return rel
	}
	if rel == "" {
		return p.remotePrefix
	}
	return p.remotePrefix + "/" + rel
}

func (p *SitePrefixProvider) fromRemote(remotePath string) string {
	trimmed := strings.TrimSpace(remotePath)
	if trimmed == "" {
		return ""
	}
	clean := strings.Trim(path.Clean("/"+strings.ReplaceAll(trimmed, "\\", "/")), "/")
	if clean == "" || clean == "." {
		return ""
	}
	if p.remotePrefix != "" {
		if clean == p.remotePrefix {
			return "site"
		}
		if strings.HasPrefix(clean, p.remotePrefix+"/") {
			return "site/" + strings.TrimPrefix(clean, p.remotePrefix+"/")
		}
		return clean
	}
	if clean == "site" || strings.HasPrefix(clean, "site/") {
		return clean
	}
	if isSiteSubpath(clean) {
		return "site/" + clean
	}
	return clean
}

func (p *SitePrefixProvider) GetFile(ctx context.Context, branch, filePath string) (*FileContent, error) {
	fc, err := p.inner.GetFile(ctx, branch, p.toRemote(filePath))
	if err != nil || fc == nil {
		return fc, err
	}
	cp := *fc
	cp.Path = p.fromRemote(fc.Path)
	return &cp, nil
}

func (p *SitePrefixProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	files, err := p.inner.ListFiles(ctx, branch, p.toRemote(dir))
	if err != nil {
		return nil, err
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = p.fromRemote(f)
	}
	return out, nil
}

func (p *SitePrefixProvider) SaveFile(ctx context.Context, branch, filePath string, content []byte, message string) error {
	return p.inner.SaveFile(ctx, branch, p.toRemote(filePath), content, message)
}

func (p *SitePrefixProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	mapped := make([]BatchFile, len(files))
	for i, f := range files {
		mapped[i] = f
		mapped[i].Path = p.toRemote(f.Path)
	}
	return p.inner.CommitBatch(ctx, branch, mapped, message)
}

func (p *SitePrefixProvider) CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error) {
	diff, err := p.inner.CompareBranches(ctx, base, head)
	if err != nil || diff == nil {
		return diff, err
	}
	cp := *diff
	if len(diff.Files) > 0 {
		cp.Files = make([]DiffFile, len(diff.Files))
		for i, f := range diff.Files {
			cp.Files[i] = f
			cp.Files[i].Path = p.fromRemote(f.Path)
			if f.PreviousPath != "" {
				cp.Files[i].PreviousPath = p.fromRemote(f.PreviousPath)
			}
		}
	}
	return &cp, nil
}

func (p *SitePrefixProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error) {
	return p.inner.CreateAndMergePR(ctx, sourceBranch, targetBranch, title, body)
}

func (p *SitePrefixProvider) ListFileHistory(ctx context.Context, branch, filePath string, limit int) ([]FileCommit, error) {
	if strings.TrimSpace(filePath) == "" {
		return p.inner.ListFileHistory(ctx, branch, "", limit)
	}
	return p.inner.ListFileHistory(ctx, branch, p.toRemote(filePath), limit)
}

func (p *SitePrefixProvider) GetFileAtRef(ctx context.Context, ref, filePath string) (*FileContent, error) {
	fc, err := p.inner.GetFileAtRef(ctx, ref, p.toRemote(filePath))
	if err != nil || fc == nil {
		return fc, err
	}
	cp := *fc
	cp.Path = p.fromRemote(fc.Path)
	return &cp, nil
}
