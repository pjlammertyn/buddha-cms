package main

import (
	"context"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"buddha-cms/internal/media"
)

// MediaUploadConfig configures optional incremental upload of changed media_lib/ files
// directly to S3 or SFTP during prerender (e.g. when MEDIA_STORAGE=git).
type MediaUploadConfig struct {
	Target                    string // "", "s3", or "sftp"
	S3Bucket                  string
	S3Region                  string
	S3Endpoint                string
	S3AccessKey               string
	S3SecretKey               string
	S3Prefix                  string // default "static/media_lib"
	SFTPHost                  string
	SFTPPort                  string
	SFTPUser                  string
	SFTPPassword              string
	SFTPKeyPath               string
	SFTPRemoteDir             string // default "/static/media_lib"
	SFTPKnownHostsPath        string
	SFTPHostKey               string
	SFTPInsecureIgnoreHostKey bool
}

func (c MediaUploadConfig) Enabled() bool {
	t := strings.ToLower(strings.TrimSpace(c.Target))
	return t == "s3" || t == "sftp"
}

func (c MediaUploadConfig) BuildStorage() (media.Storage, error) {
	if !c.Enabled() {
		return nil, nil
	}
	prefix := strings.Trim(c.S3Prefix, "/")
	if prefix == "" {
		prefix = "static/media_lib"
	}
	remoteDir := strings.TrimRight(c.SFTPRemoteDir, "/")
	if remoteDir == "" {
		remoteDir = "/static/media_lib"
	}
	return media.NewStorage(media.StorageConfig{
		Mode:                      strings.ToLower(strings.TrimSpace(c.Target)),
		S3Bucket:                  c.S3Bucket,
		S3Region:                  c.S3Region,
		S3Endpoint:                c.S3Endpoint,
		S3AccessKey:               c.S3AccessKey,
		S3SecretKey:               c.S3SecretKey,
		S3Prefix:                  prefix,
		SFTPHost:                  c.SFTPHost,
		SFTPPort:                  c.SFTPPort,
		SFTPUser:                  c.SFTPUser,
		SFTPPassword:              c.SFTPPassword,
		SFTPKeyPath:               c.SFTPKeyPath,
		SFTPRemoteDir:             remoteDir,
		SFTPKnownHostsPath:        c.SFTPKnownHostsPath,
		SFTPHostKey:               c.SFTPHostKey,
		SFTPInsecureIgnoreHostKey: c.SFTPInsecureIgnoreHostKey,
	})
}

// syncMediaToOutDir copies media_lib/ files into staticOut/media_lib/ incrementally.
// When changed and deleted are both empty (full rebuild) or staticOut/media_lib does not yet exist,
// it scans mediaDir and copies every file that is missing or newer/different in staticOut/media_lib.
// Otherwise, it copies ONLY changed media_lib/* paths and returns both copiedRel and deletedRel
// relative paths (e.g. "dr-jan-12345678/768w.webp") for optional remote upload.
func trimMediaLibPrefix(p string) (string, bool) {
	if strings.HasPrefix(p, "site/media_lib/") {
		return strings.TrimPrefix(p, "site/media_lib/"), true
	}
	if strings.HasPrefix(p, "media_lib/") {
		return strings.TrimPrefix(p, "media_lib/"), true
	}
	return "", false
}

func syncMediaToOutDir(mediaDir, staticOut string, changed, deleted []string) ([]string, []string, error) {
	dstRoot := filepath.Join(staticOut, "media_lib")

	var deletedRel []string
	for _, p := range deleted {
		if rel, ok := trimMediaLibPrefix(p); ok {
			if rel != "" && !strings.HasSuffix(rel, "/") {
				deletedRel = append(deletedRel, rel)
			}
		}
	}

	if _, err := os.Stat(mediaDir); os.IsNotExist(err) {
		sort.Strings(deletedRel)
		return nil, deletedRel, nil
	}

	_, dstErr := os.Stat(dstRoot)
	fullScan := (len(changed) == 0 && len(deleted) == 0) || os.IsNotExist(dstErr)

	var copiedRel []string
	if fullScan {
		err := filepath.WalkDir(mediaDir, func(srcPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			relOS, err := filepath.Rel(mediaDir, srcPath)
			if err != nil {
				return err
			}
			dstPath := filepath.Join(dstRoot, relOS)
			copied, err := copyFileIfChanged(srcPath, dstPath)
			if err != nil {
				return err
			}
			if copied {
				copiedRel = append(copiedRel, filepath.ToSlash(relOS))
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	} else {
		seen := make(map[string]bool)
		for _, p := range changed {
			rel, ok := trimMediaLibPrefix(p)
			if !ok {
				continue
			}
			if rel == "" || strings.HasSuffix(rel, "/") || seen[rel] {
				continue
			}
			seen[rel] = true
			srcPath := filepath.Join(mediaDir, filepath.FromSlash(rel))
			info, err := os.Stat(srcPath)
			if err != nil || info.IsDir() {
				continue
			}
			dstPath := filepath.Join(dstRoot, filepath.FromSlash(rel))
			copied, err := copyFileIfChanged(srcPath, dstPath)
			if err != nil {
				return nil, nil, err
			}
			if copied {
				copiedRel = append(copiedRel, rel)
			}
		}
	}

	sort.Strings(copiedRel)
	sort.Strings(deletedRel)
	return copiedRel, deletedRel, nil
}

func copyFileIfChanged(srcPath, dstPath string) (bool, error) {
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return false, err
	}
	if dstInfo, err := os.Stat(dstPath); err == nil {
		if dstInfo.Size() == srcInfo.Size() && !srcInfo.ModTime().After(dstInfo.ModTime()) {
			return false, nil
		}
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(dstPath, data, 0o644); err != nil {
		return false, err
	}
	_ = os.Chtimes(dstPath, srcInfo.ModTime(), srcInfo.ModTime())
	return true, nil
}

func mediaContentType(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == ".webp" {
		return "image/webp"
	}
	if ok, ct := media.IsAllowedDocumentFilename(filename); ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// uploadChangedMedia uploads ONLY copiedRel files to uploader (S3 or SFTP) and removes ONLY deletedRel files.
func uploadChangedMedia(ctx context.Context, uploader media.Storage, mediaDir string, copiedRel, deletedRel []string) (int, int, error) {
	if uploader == nil || (len(copiedRel) == 0 && len(deletedRel) == 0) {
		return 0, 0, nil
	}

	uploaded := 0
	for _, rel := range copiedRel {
		clean := path.Clean(strings.TrimLeft(rel, "/"))
		if clean == "." || clean == "" || strings.HasPrefix(clean, "..") {
			continue
		}
		folderSlug := path.Dir(clean)
		filename := path.Base(clean)
		if folderSlug == "." {
			folderSlug = ""
		}
		data, err := os.ReadFile(filepath.Join(mediaDir, filepath.FromSlash(clean)))
		if err != nil {
			return uploaded, 0, fmt.Errorf("read changed media %s: %w", clean, err)
		}
		if _, err := uploader.StoreFile(ctx, folderSlug, filename, mediaContentType(filename), data); err != nil {
			return uploaded, 0, fmt.Errorf("upload changed media %s: %w", clean, err)
		}
		uploaded++
	}

	delByFolder := make(map[string][]string)
	for _, rel := range deletedRel {
		clean := path.Clean(strings.TrimLeft(rel, "/"))
		if clean == "." || clean == "" || strings.HasPrefix(clean, "..") {
			continue
		}
		folderSlug := path.Dir(clean)
		filename := path.Base(clean)
		if folderSlug == "." {
			folderSlug = ""
		}
		delByFolder[folderSlug] = append(delByFolder[folderSlug], filename)
	}

	removed := 0
	for folderSlug, filenames := range delByFolder {
		if err := uploader.DeleteMedia(ctx, folderSlug, filenames); err != nil {
			return uploaded, removed, fmt.Errorf("delete remote media %s: %w", folderSlug, err)
		}
		removed += len(filenames)
	}

	return uploaded, removed, nil
}
