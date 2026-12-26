package media

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Storage persists responsive WebP variants or arbitrary document files to local disk, Git, S3, or SFTP.
type Storage interface {
	Mode() string
	StoreVariants(ctx context.Context, folderSlug string, variants []VariantFile) (publicBase string, err error)
	StoreFile(ctx context.Context, folderSlug, filename, contentType string, data []byte) (publicURL string, err error)
	DeleteMedia(ctx context.Context, folderSlug string, filenames []string) error
}

func newS3HTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// StorageConfig configures the active media storage backend.
type StorageConfig struct {
	Mode          string // "local" (default), "git", "s3", or "sftp"
	LocalDir      string // e.g. "./media_lib" -> writes under ./media_lib/<folderSlug>/
	PublicBaseURL string // optional public URL prefix for s3/sftp (e.g. "https://cdn.example.com" or "/static/media_lib")

	// S3 settings
	S3Bucket    string
	S3Region    string
	S3Endpoint  string // optional custom endpoint (MinIO, Cloudflare R2, Scaleway)
	S3AccessKey string
	S3SecretKey string
	S3Prefix    string // default "media_lib"

	// SFTP settings
	SFTPHost                  string
	SFTPPort                  string // default "22"
	SFTPUser                  string
	SFTPPassword              string
	SFTPKeyPath               string
	SFTPRemoteDir             string // default "/media_lib"
	SFTPKnownHostsPath        string // path to OpenSSH known_hosts file
	SFTPHostKey               string // expected SSH host public key (authorized_keys format)
	SFTPInsecureIgnoreHostKey bool   // explicit opt-in only; never enabled by default
}

// NewStorage constructs a Storage implementation from cfg.
func NewStorage(cfg StorageConfig) (Storage, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = "local"
	}
	switch mode {
	case "local":
		dir := cfg.LocalDir
		if dir == "" {
			dir = "./site/media_lib"
		}
		return &LocalStorage{
			MediaDir:      dir,
			PublicBaseURL: strings.TrimRight(cfg.PublicBaseURL, "/"),
		}, nil

	case "git":
		return &GitStorage{
			PublicBaseURL: strings.TrimRight(cfg.PublicBaseURL, "/"),
		}, nil

	case "s3":
		if cfg.S3Bucket == "" {
			return nil, fmt.Errorf("media storage s3: bucket is required")
		}
		if cfg.S3AccessKey == "" || cfg.S3SecretKey == "" {
			return nil, fmt.Errorf("media storage s3: access key and secret key are required")
		}
		region := cfg.S3Region
		if region == "" {
			region = "us-east-1"
		}
		prefix := strings.Trim(cfg.S3Prefix, "/")
		if prefix == "" {
			prefix = "media_lib"
		}
		return &S3Storage{
			Bucket:        cfg.S3Bucket,
			Region:        region,
			Endpoint:      strings.TrimRight(cfg.S3Endpoint, "/"),
			AccessKey:     cfg.S3AccessKey,
			SecretKey:     cfg.S3SecretKey,
			Prefix:        prefix,
			PublicBaseURL: strings.TrimRight(cfg.PublicBaseURL, "/"),
			Client:        newS3HTTPClient(),
		}, nil

	case "sftp":
		if cfg.SFTPHost == "" || cfg.SFTPUser == "" {
			return nil, fmt.Errorf("media storage sftp: host and user are required")
		}
		if cfg.SFTPKeyPath == "" && cfg.SFTPPassword == "" {
			return nil, fmt.Errorf("media storage sftp: key path or password are required")
		}
		port := cfg.SFTPPort
		if port == "" {
			port = "22"
		}
		remoteDir := cfg.SFTPRemoteDir
		if remoteDir == "" {
			remoteDir = "/media_lib"
		}
		if _, err := resolveSFTPHostKeyCallback(cfg.SFTPKnownHostsPath, cfg.SFTPHostKey, cfg.SFTPInsecureIgnoreHostKey); err != nil {
			return nil, err
		}
		return &SFTPStorage{
			Host:                  cfg.SFTPHost,
			Port:                  port,
			User:                  cfg.SFTPUser,
			Password:              cfg.SFTPPassword,
			KeyPath:               cfg.SFTPKeyPath,
			RemoteDir:             strings.TrimRight(remoteDir, "/"),
			PublicBaseURL:         strings.TrimRight(cfg.PublicBaseURL, "/"),
			KnownHostsPath:        cfg.SFTPKnownHostsPath,
			HostKey:               cfg.SFTPHostKey,
			InsecureIgnoreHostKey: cfg.SFTPInsecureIgnoreHostKey,
		}, nil

	default:
		return nil, fmt.Errorf("media storage: unsupported mode %q (expected local, git, s3, or sftp)", cfg.Mode)
	}
}

// GitStorage stores media directly in the Git repository under media_lib/<folderSlug>/
// via the CMS gitstore.Provider (zero local disk writes). During Live prerender,
// changed media files are copied into dist/static/media_lib/ and optionally uploaded
// incrementally to S3 or SFTP.
type GitStorage struct {
	PublicBaseURL string
}

var validMediaSegmentRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func sanitizeMediaFolderSlug(raw string, allowEmpty bool) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.ContainsRune(s, 0) || strings.Contains(s, "\\") {
		return "", fmt.Errorf("media storage: invalid folder slug %q", raw)
	}
	if s == "" {
		if allowEmpty {
			return "", nil
		}
		return "", fmt.Errorf("media storage: empty folder slug")
	}
	if strings.HasPrefix(s, "/") {
		return "", fmt.Errorf("media storage: absolute folder slug forbidden: %q", raw)
	}
	parts := strings.Split(s, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || !validMediaSegmentRegex.MatchString(seg) {
			return "", fmt.Errorf("media storage: invalid folder slug segment %q in %q", seg, raw)
		}
	}
	return strings.Join(parts, "/"), nil
}

func sanitizeMediaFilename(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "." || s == ".." ||
		strings.ContainsRune(s, 0) ||
		strings.ContainsAny(s, "/\\") ||
		!validMediaSegmentRegex.MatchString(s) {
		return "", fmt.Errorf("media storage: invalid filename %q", raw)
	}
	return s, nil
}

func resolveLocalMediaDir(mediaDir, cleanFolder string, allowRoot bool) (string, error) {
	absRoot, err := filepath.Abs(mediaDir)
	if err != nil {
		return "", fmt.Errorf("media storage: resolve root dir: %w", err)
	}
	target := absRoot
	if cleanFolder != "" {
		target = filepath.Join(absRoot, filepath.FromSlash(cleanFolder))
	} else if !allowRoot {
		return "", fmt.Errorf("media storage: empty folder slug")
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("media storage: resolve target dir: %w", err)
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return "", fmt.Errorf("media storage: check containment: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("media storage: folder path escapes root: %q", cleanFolder)
	}
	if !allowRoot && rel == "." {
		return "", fmt.Errorf("media storage: refusing operation on media root")
	}
	return absTarget, nil
}

func joinMediaURL(base, cleanFolder, cleanName string) string {
	parts := []string{strings.TrimRight(base, "/")}
	if cleanFolder != "" {
		parts = append(parts, cleanFolder)
	}
	if cleanName != "" {
		parts = append(parts, cleanName)
	}
	return strings.Join(parts, "/")
}

func (g *GitStorage) Mode() string { return "git" }

func (g *GitStorage) StoreVariants(_ context.Context, folderSlug string, _ []VariantFile) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, false)
	if err != nil {
		return "", err
	}
	if g.PublicBaseURL != "" {
		return joinMediaURL(g.PublicBaseURL, cleanFolder, ""), nil
	}
	return joinMediaURL("/static/media_lib", cleanFolder, ""), nil
}

func (g *GitStorage) StoreFile(_ context.Context, folderSlug, filename, _ string, _ []byte) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, true)
	if err != nil {
		return "", err
	}
	cleanName, err := sanitizeMediaFilename(filename)
	if err != nil {
		return "", err
	}
	if g.PublicBaseURL != "" {
		return joinMediaURL(g.PublicBaseURL, cleanFolder, cleanName), nil
	}
	return joinMediaURL("/static/media_lib", cleanFolder, cleanName), nil
}

func (g *GitStorage) DeleteMedia(_ context.Context, _ string, _ []string) error {
	return nil
}

// LocalStorage writes responsive WebP variants and files directly to <MediaDir>/<folderSlug>/.
type LocalStorage struct {
	MediaDir      string
	PublicBaseURL string
}

func (l *LocalStorage) Mode() string { return "local" }

func (l *LocalStorage) StoreVariants(_ context.Context, folderSlug string, variants []VariantFile) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, false)
	if err != nil {
		return "", err
	}
	targetDir, err := resolveLocalMediaDir(l.MediaDir, cleanFolder, false)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", fmt.Errorf("local media mkdir %s: %w", targetDir, err)
	}
	for _, v := range variants {
		if v.Width <= 0 || len(v.Content) == 0 {
			continue
		}
		p := filepath.Join(targetDir, fmt.Sprintf("%dw.webp", v.Width))
		if err := os.WriteFile(p, v.Content, 0o644); err != nil {
			return "", fmt.Errorf("local media write %s: %w", p, err)
		}
	}
	if l.PublicBaseURL != "" {
		return joinMediaURL(l.PublicBaseURL, cleanFolder, ""), nil
	}
	return joinMediaURL("/static/media_lib", cleanFolder, ""), nil
}

func (l *LocalStorage) StoreFile(_ context.Context, folderSlug, filename, _ string, data []byte) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, true)
	if err != nil {
		return "", err
	}
	cleanName, err := sanitizeMediaFilename(filename)
	if err != nil {
		return "", err
	}
	targetDir, err := resolveLocalMediaDir(l.MediaDir, cleanFolder, true)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", fmt.Errorf("local media mkdir %s: %w", targetDir, err)
	}
	p := filepath.Join(targetDir, cleanName)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", fmt.Errorf("local media write %s: %w", p, err)
	}
	if l.PublicBaseURL != "" {
		return joinMediaURL(l.PublicBaseURL, cleanFolder, cleanName), nil
	}
	return joinMediaURL("/static/media_lib", cleanFolder, cleanName), nil
}

func (l *LocalStorage) DeleteMedia(_ context.Context, folderSlug string, _ []string) error {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, false)
	if err != nil {
		return fmt.Errorf("local media delete: %w", err)
	}
	targetDir, err := resolveLocalMediaDir(l.MediaDir, cleanFolder, false)
	if err != nil {
		return fmt.Errorf("local media delete: %w", err)
	}
	if err := os.RemoveAll(targetDir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("local media remove %s: %w", targetDir, err)
	}
	return nil
}

// S3Storage uploads WebP variants to S3-compatible object storage using AWS SigV4 (zero SDK dependencies).
type S3Storage struct {
	Bucket        string
	Region        string
	Endpoint      string
	AccessKey     string
	SecretKey     string
	Prefix        string
	PublicBaseURL string
	Client        *http.Client
}

func (s *S3Storage) Mode() string { return "s3" }

func (s *S3Storage) objectURL(key string) (string, error) {
	cleanKey := strings.TrimPrefix(key, "/")
	if s.Endpoint != "" {
		return fmt.Sprintf("%s/%s/%s", s.Endpoint, s.Bucket, cleanKey), nil
	}
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", s.Bucket, s.Region, cleanKey), nil
}

func (s *S3Storage) StoreVariants(ctx context.Context, folderSlug string, variants []VariantFile) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, false)
	if err != nil {
		return "", err
	}
	client := s.Client
	if client == nil {
		client = newS3HTTPClient()
	}
	for _, v := range variants {
		if v.Width <= 0 || len(v.Content) == 0 {
			continue
		}
		key := path.Join(s.Prefix, cleanFolder, fmt.Sprintf("%dw.webp", v.Width))
		rawURL, err := s.objectURL(key)
		if err != nil {
			return "", err
		}
		if err := s.putObject(ctx, client, rawURL, "image/webp", "", v.Content); err != nil {
			return "", fmt.Errorf("s3 upload %s: %w", key, err)
		}
	}
	if s.PublicBaseURL != "" {
		return s.PublicBaseURL + "/" + path.Join(s.Prefix, cleanFolder), nil
	}
	if s.Endpoint != "" {
		return fmt.Sprintf("%s/%s/%s", s.Endpoint, s.Bucket, path.Join(s.Prefix, cleanFolder)), nil
	}
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", s.Bucket, s.Region, path.Join(s.Prefix, cleanFolder)), nil
}

func (s *S3Storage) StoreFile(ctx context.Context, folderSlug, filename, contentType string, data []byte) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, true)
	if err != nil {
		return "", err
	}
	cleanName, err := sanitizeMediaFilename(filename)
	if err != nil {
		return "", err
	}
	client := s.Client
	if client == nil {
		client = newS3HTTPClient()
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	key := path.Join(s.Prefix, cleanFolder, cleanName)
	rawURL, err := s.objectURL(key)
	if err != nil {
		return "", err
	}
	if err := s.putObject(ctx, client, rawURL, contentType, "attachment", data); err != nil {
		return "", fmt.Errorf("s3 upload %s: %w", key, err)
	}
	if s.PublicBaseURL != "" {
		return s.PublicBaseURL + "/" + key, nil
	}
	return rawURL, nil
}

func (s *S3Storage) DeleteMedia(ctx context.Context, folderSlug string, filenames []string) error {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, true)
	if err != nil {
		return err
	}
	cleanNames := make([]string, 0, len(filenames))
	for _, fn := range filenames {
		cleanName, nameErr := sanitizeMediaFilename(fn)
		if nameErr != nil {
			return nameErr
		}
		cleanNames = append(cleanNames, cleanName)
	}
	client := s.Client
	if client == nil {
		client = newS3HTTPClient()
	}
	for _, cleanName := range cleanNames {
		key := path.Join(s.Prefix, cleanFolder, cleanName)
		rawURL, err := s.objectURL(key)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, rawURL, nil)
		if err != nil {
			return err
		}
		signAWSV4(req, nil, s.AccessKey, s.SecretKey, s.Region, "s3", time.Now().UTC())
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("s3 delete %s: %w", key, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("s3 delete %s: http %d", key, resp.StatusCode)
		}
	}
	return nil
}

func (s *S3Storage) putObject(ctx context.Context, client *http.Client, rawURL, contentType, contentDisposition string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(payload))
	req.Header.Set("Content-Type", contentType)
	if contentDisposition != "" {
		req.Header.Set("Content-Disposition", contentDisposition)
	}
	req.Header.Set("Cache-Control", "public, max-age=31536000, immutable")

	signAWSV4(req, payload, s.AccessKey, s.SecretKey, s.Region, "s3", time.Now().UTC())

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func signAWSV4(req *http.Request, payload []byte, accessKey, secretKey, region, service string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHashSum := sha256.Sum256(payload)
	payloadHash := hex.EncodeToString(payloadHashSum[:])

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	host := req.URL.Host
	req.Host = host

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQuery := req.URL.Query().Encode()
	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	crSum := sha256.Sum256([]byte(canonicalRequest))
	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, credentialScope, signedHeaders, signature,
	)
	req.Header.Set("Authorization", authHeader)
	_ = url.QueryEscape // keep net/url referenced
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

// SFTPStorage uploads WebP variants over SSH/SFTP using native Go packages.
type SFTPStorage struct {
	Host                  string
	Port                  string
	User                  string
	Password              string
	KeyPath               string
	RemoteDir             string
	PublicBaseURL         string
	KnownHostsPath        string
	HostKey               string
	InsecureIgnoreHostKey bool
}

func (s *SFTPStorage) Mode() string { return "sftp" }

func resolveSFTPHostKeyCallback(knownHostsPath, hostKey string, insecureIgnore bool) (ssh.HostKeyCallback, error) {
	if trimmedKey := strings.TrimSpace(hostKey); trimmedKey != "" {
		pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmedKey))
		if err != nil {
			return nil, fmt.Errorf("media storage sftp: invalid host key: %w", err)
		}
		return ssh.FixedHostKey(pubKey), nil
	}
	if khPath := strings.TrimSpace(knownHostsPath); khPath != "" {
		cb, err := knownhosts.New(khPath)
		if err != nil {
			return nil, fmt.Errorf("media storage sftp: load known_hosts %s: %w", khPath, err)
		}
		return cb, nil
	}
	if insecureIgnore {
		// #nosec G106 -- explicit opt-in via *_INSECURE_IGNORE_HOST_KEY; fail-closed by default
		return ssh.InsecureIgnoreHostKey(), nil
	}
	return nil, fmt.Errorf("media storage sftp: host key verification is required (provide SFTPHostKey or SFTPKnownHostsPath, or set SFTPInsecureIgnoreHostKey)")
}

func (s *SFTPStorage) dialSFTP() (*ssh.Client, *sftp.Client, error) {
	hostKeyCb, err := resolveSFTPHostKeyCallback(s.KnownHostsPath, s.HostKey, s.InsecureIgnoreHostKey)
	if err != nil {
		return nil, nil, err
	}

	var authMethods []ssh.AuthMethod
	if s.KeyPath != "" {
		keyBytes, err := os.ReadFile(s.KeyPath)
		if err != nil {
			return nil, nil, fmt.Errorf("sftp read key %s: %w", s.KeyPath, err)
		}
		signer, err := ssh.ParsePrivateKey(keyBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("sftp parse key: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if s.Password != "" {
		authMethods = append(authMethods, ssh.Password(s.Password))
	}

	sshCfg := &ssh.ClientConfig{
		User:            s.User,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCb,
		Timeout:         15 * time.Second,
	}

	port := s.Port
	if port == "" {
		port = "22"
	}
	addr := fmt.Sprintf("%s:%s", s.Host, port)
	conn, err := ssh.Dial("tcp", addr, sshCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("sftp dial %s: %w", addr, err)
	}

	client, err := sftp.NewClient(conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("sftp client: %w", err)
	}
	return conn, client, nil
}

func (s *SFTPStorage) StoreVariants(_ context.Context, folderSlug string, variants []VariantFile) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, false)
	if err != nil {
		return "", err
	}
	conn, client, err := s.dialSFTP()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	defer client.Close()

	remoteFolder := path.Join(s.RemoteDir, cleanFolder)
	if err := client.MkdirAll(remoteFolder); err != nil {
		return "", fmt.Errorf("sftp mkdir %s: %w", remoteFolder, err)
	}

	for _, v := range variants {
		if v.Width <= 0 || len(v.Content) == 0 {
			continue
		}
		remoteFile := path.Join(remoteFolder, fmt.Sprintf("%dw.webp", v.Width))
		f, err := client.Create(remoteFile)
		if err != nil {
			return "", fmt.Errorf("sftp create %s: %w", remoteFile, err)
		}
		if _, err := f.Write(v.Content); err != nil {
			_ = f.Close()
			return "", fmt.Errorf("sftp write %s: %w", remoteFile, err)
		}
		if err := f.Close(); err != nil {
			return "", fmt.Errorf("sftp close %s: %w", remoteFile, err)
		}
	}

	if s.PublicBaseURL != "" {
		return joinMediaURL(s.PublicBaseURL, cleanFolder, ""), nil
	}
	return joinMediaURL("/static/media_lib", cleanFolder, ""), nil
}

func (s *SFTPStorage) StoreFile(_ context.Context, folderSlug, filename, _ string, data []byte) (string, error) {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, true)
	if err != nil {
		return "", err
	}
	cleanName, err := sanitizeMediaFilename(filename)
	if err != nil {
		return "", err
	}
	conn, client, err := s.dialSFTP()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	defer client.Close()

	remoteFolder := path.Join(s.RemoteDir, cleanFolder)
	if err := client.MkdirAll(remoteFolder); err != nil {
		return "", fmt.Errorf("sftp mkdir %s: %w", remoteFolder, err)
	}

	remoteFile := path.Join(remoteFolder, cleanName)
	f, err := client.Create(remoteFile)
	if err != nil {
		return "", fmt.Errorf("sftp create %s: %w", remoteFile, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("sftp write %s: %w", remoteFile, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("sftp close %s: %w", remoteFile, err)
	}

	if s.PublicBaseURL != "" {
		return joinMediaURL(s.PublicBaseURL, cleanFolder, cleanName), nil
	}
	return joinMediaURL("/static/media_lib", cleanFolder, cleanName), nil
}

func (s *SFTPStorage) DeleteMedia(_ context.Context, folderSlug string, filenames []string) error {
	cleanFolder, err := sanitizeMediaFolderSlug(folderSlug, true)
	if err != nil {
		return err
	}
	cleanNames := make([]string, 0, len(filenames))
	for _, fn := range filenames {
		cleanName, nameErr := sanitizeMediaFilename(fn)
		if nameErr != nil {
			return nameErr
		}
		cleanNames = append(cleanNames, cleanName)
	}
	conn, client, err := s.dialSFTP()
	if err != nil {
		return err
	}
	defer conn.Close()
	defer client.Close()

	remoteFolder := path.Join(s.RemoteDir, cleanFolder)
	for _, cleanName := range cleanNames {
		_ = client.Remove(path.Join(remoteFolder, cleanName))
	}
	if cleanFolder != "" {
		_ = client.RemoveDirectory(remoteFolder)
	}
	return nil
}
