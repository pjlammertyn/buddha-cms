package forms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"buddha-cms/internal/gitstore"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// ErrNotFound is returned when a requested form definition does not exist in storage.
var ErrNotFound = errors.New("forms: form not found")

// ErrConflict is returned when a conditional Save fails because the form definition
// was modified concurrently by another editor.
var ErrConflict = errors.New("forms: concurrent modification conflict")

// FormContentSHA returns a deterministic SHA-256 hex hash of the serialized form YAML.
func FormContentSHA(f *Form) string {
	if f == nil {
		return ""
	}
	yamlBytes, err := MarshalYAML(f)
	if err != nil {
		return ""
	}
	return gitstore.ContentSHA(yamlBytes)
}

// Storage loads and persists generic form definitions across local disk, Git, S3, or SFTP.
type Storage interface {
	Mode() string
	LoadAll(ctx context.Context) (map[string]*Form, error)
	Get(ctx context.Context, id string) (*Form, error)
	Save(ctx context.Context, form *Form) error
	Delete(ctx context.Context, id string) error
}

func newFormsS3HTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// StorageConfig configures the active form definition storage backend.
type StorageConfig struct {
	Mode     string // "local" (default), "git", "s3", or "sftp"
	LocalDir string // default "./site/forms"

	// Git settings (when Mode == "git")
	GitProvider gitstore.Provider
	GitBranch   string // default "draft"
	GitDir      string // default "site/forms"

	// S3 settings (when Mode == "s3")
	S3Bucket    string
	S3Region    string // default "us-east-1"
	S3Endpoint  string // optional custom S3-compatible endpoint (MinIO, R2, Scaleway)
	S3AccessKey string
	S3SecretKey string
	S3Prefix    string // default "forms"
	HTTPClient  *http.Client

	// SFTP settings (when Mode == "sftp")
	SFTPHost                  string
	SFTPPort                  string // default "22"
	SFTPUser                  string
	SFTPPassword              string
	SFTPKeyPath               string
	SFTPRemoteDir             string // default "/forms"
	SFTPKnownHostsPath        string
	SFTPHostKey               string
	SFTPInsecureIgnoreHostKey bool
}

// NewStorage constructs a Storage implementation from cfg.
func NewStorage(cfg StorageConfig) (Storage, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = "local"
	}
	switch mode {
	case "local":
		dir := strings.TrimSpace(cfg.LocalDir)
		if dir == "" {
			dir = "./site/forms"
		}
		return &LocalStorage{Dir: dir}, nil

	case "git":
		if cfg.GitProvider == nil {
			return nil, fmt.Errorf("forms storage git: git provider is required")
		}
		branch := strings.TrimSpace(cfg.GitBranch)
		if branch == "" {
			branch = "draft"
		}
		dir := strings.Trim(path.Clean("/"+strings.TrimSpace(cfg.GitDir)), "/")
		if dir == "" || dir == "." {
			dir = "site/forms"
		}
		return &GitStorage{
			Provider: cfg.GitProvider,
			Branch:   branch,
			Dir:      dir,
		}, nil

	case "s3":
		bucket := strings.TrimSpace(cfg.S3Bucket)
		if bucket == "" {
			return nil, fmt.Errorf("forms storage s3: bucket is required")
		}
		accessKey := strings.TrimSpace(cfg.S3AccessKey)
		secretKey := strings.TrimSpace(cfg.S3SecretKey)
		if accessKey == "" || secretKey == "" {
			return nil, fmt.Errorf("forms storage s3: access key and secret key are required")
		}
		region := strings.TrimSpace(cfg.S3Region)
		if region == "" {
			region = "us-east-1"
		}
		prefix := strings.Trim(strings.TrimSpace(cfg.S3Prefix), "/")
		if prefix == "" {
			prefix = "forms"
		}
		client := cfg.HTTPClient
		if client == nil {
			client = newFormsS3HTTPClient()
		}
		return &S3Storage{
			Bucket:    bucket,
			Region:    region,
			Endpoint:  strings.TrimRight(strings.TrimSpace(cfg.S3Endpoint), "/"),
			AccessKey: accessKey,
			SecretKey: secretKey,
			Prefix:    prefix,
			Client:    client,
		}, nil

	case "sftp":
		host := strings.TrimSpace(cfg.SFTPHost)
		user := strings.TrimSpace(cfg.SFTPUser)
		if host == "" || user == "" {
			return nil, fmt.Errorf("forms storage sftp: host and user are required")
		}
		if strings.TrimSpace(cfg.SFTPKeyPath) == "" && cfg.SFTPPassword == "" {
			return nil, fmt.Errorf("forms storage sftp: key path or password are required")
		}
		port := strings.TrimSpace(cfg.SFTPPort)
		if port == "" {
			port = "22"
		}
		remoteDir := strings.TrimSpace(cfg.SFTPRemoteDir)
		if remoteDir == "" {
			remoteDir = "/forms"
		}
		if _, err := resolveSFTPHostKeyCallback(cfg.SFTPKnownHostsPath, cfg.SFTPHostKey, cfg.SFTPInsecureIgnoreHostKey); err != nil {
			return nil, err
		}
		return &SFTPStorage{
			Host:                  host,
			Port:                  port,
			User:                  user,
			Password:              cfg.SFTPPassword,
			KeyPath:               strings.TrimSpace(cfg.SFTPKeyPath),
			RemoteDir:             strings.TrimRight(remoteDir, "/"),
			KnownHostsPath:        strings.TrimSpace(cfg.SFTPKnownHostsPath),
			HostKey:               strings.TrimSpace(cfg.SFTPHostKey),
			InsecureIgnoreHostKey: cfg.SFTPInsecureIgnoreHostKey,
		}, nil

	default:
		return nil, fmt.Errorf("forms storage: unsupported mode %q (expected local, git, s3, or sftp)", cfg.Mode)
	}
}

func isFormFileExt(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	return ext == ".yaml" || ext == ".yml" || ext == ".json"
}

func parseFormFile(name string, raw []byte) (*Form, error) {
	if strings.EqualFold(path.Ext(strings.TrimSpace(name)), ".json") {
		return ParseJSON(raw)
	}
	return ParseYAML(raw)
}

func isGitNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gitstore.ErrNotFound) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "404")
}

// LocalStorage reads and writes form YAML files directly in Dir on the local filesystem.
type LocalStorage struct {
	Dir string
}

func (l *LocalStorage) Mode() string { return "local" }

func (l *LocalStorage) effectiveDir() string {
	dir := strings.TrimSpace(l.Dir)
	if dir == "" {
		return "./site/forms"
	}
	return dir
}

func (l *LocalStorage) LoadAll(_ context.Context) (map[string]*Form, error) {
	return LoadDir(l.effectiveDir())
}

func (l *LocalStorage) Get(_ context.Context, id string) (*Form, error) {
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return nil, ErrNotFound
	}
	dir := l.effectiveDir()
	for _, ext := range []string{".yaml", ".yml", ".json"} {
		full := filepath.Join(dir, cleanID+ext)
		raw, err := os.ReadFile(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("forms local read %s: %w", full, err)
		}
		f, parseErr := parseFormFile(full, raw)
		if parseErr != nil {
			return nil, fmt.Errorf("forms local %s: %w", full, parseErr)
		}
		return f, nil
	}
	return nil, ErrNotFound
}

func (l *LocalStorage) Save(_ context.Context, form *Form) error {
	yamlBytes, err := MarshalYAML(form)
	if err != nil {
		return err
	}
	dir := l.effectiveDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("forms local mkdir %s: %w", dir, err)
	}
	dest := filepath.Join(dir, form.ID+".yaml")
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, yamlBytes, 0o644); err != nil {
		return fmt.Errorf("forms local write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		if writeErr := os.WriteFile(dest, yamlBytes, 0o644); writeErr != nil {
			return fmt.Errorf("forms local write %s: %w", dest, writeErr)
		}
	}
	return nil
}

func (l *LocalStorage) Delete(_ context.Context, id string) error {
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return ErrNotFound
	}
	dir := l.effectiveDir()
	deleted := false
	for _, ext := range []string{".yaml", ".yml", ".json"} {
		full := filepath.Join(dir, cleanID+ext)
		err := os.Remove(full)
		if err == nil {
			deleted = true
			continue
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("forms local delete %s: %w", full, err)
		}
	}
	if !deleted {
		return ErrNotFound
	}
	return nil
}

// GitStorage stores and reads form YAML definitions directly in a Git repository
// branch via gitstore.Provider with zero local disk writes.
type GitStorage struct {
	Provider gitstore.Provider
	Branch   string
	Dir      string
}

func (g *GitStorage) Mode() string { return "git" }

func (g *GitStorage) branch() string {
	if b := strings.TrimSpace(g.Branch); b != "" {
		return b
	}
	return "draft"
}

func (g *GitStorage) dir() string {
	if d := strings.Trim(path.Clean("/"+strings.TrimSpace(g.Dir)), "/"); d != "" && d != "." {
		return d
	}
	return "site/forms"
}

func (g *GitStorage) LoadAll(ctx context.Context) (map[string]*Form, error) {
	if g.Provider == nil {
		return nil, errors.New("forms storage git: provider is nil")
	}
	branch := g.branch()
	dir := g.dir()
	files, err := g.Provider.ListFiles(ctx, branch, dir)
	if err != nil {
		if isGitNotFoundErr(err) {
			return map[string]*Form{}, nil
		}
		return nil, fmt.Errorf("forms git list %s (%s): %w", dir, branch, err)
	}

	var formFiles []string
	for _, fp := range files {
		if isFormFileExt(fp) {
			formFiles = append(formFiles, fp)
		}
	}
	sort.Strings(formFiles)
	if len(formFiles) == 0 {
		return map[string]*Form{}, nil
	}

	const maxWorkers = 6
	sem := make(chan struct{}, maxWorkers)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	out := make(map[string]*Form, len(formFiles))

	for _, fp := range formFiles {
		fp := fp
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				mu.Unlock()
				return
			}
			fc, getErr := g.Provider.GetFile(ctx, branch, fp)
			if getErr != nil {
				if isGitNotFoundErr(getErr) {
					return
				}
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("forms git get %s: %w", fp, getErr)
				}
				mu.Unlock()
				return
			}
			f, parseErr := parseFormFile(fp, fc.Content)
			if parseErr != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("forms git %s: %w", fp, parseErr)
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			out[f.ID] = f
			mu.Unlock()
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (g *GitStorage) Get(ctx context.Context, id string) (*Form, error) {
	if g.Provider == nil {
		return nil, errors.New("forms storage git: provider is nil")
	}
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return nil, ErrNotFound
	}
	branch := g.branch()
	dir := g.dir()
	for _, ext := range []string{".yaml", ".yml"} {
		repoPath := path.Join(dir, cleanID+ext)
		fc, err := g.Provider.GetFile(ctx, branch, repoPath)
		if err != nil {
			if isGitNotFoundErr(err) {
				continue
			}
			return nil, fmt.Errorf("forms git get %s: %w", repoPath, err)
		}
		f, parseErr := parseFormFile(repoPath, fc.Content)
		if parseErr != nil {
			return nil, fmt.Errorf("forms git %s: %w", repoPath, parseErr)
		}
		return f, nil
	}
	return nil, ErrNotFound
}

func (g *GitStorage) Save(ctx context.Context, form *Form) error {
	if g.Provider == nil {
		return errors.New("forms storage git: provider is nil")
	}
	yamlBytes, err := MarshalYAML(form)
	if err != nil {
		return err
	}
	repoPath := path.Join(g.dir(), form.ID+".yaml")
	if err := g.Provider.SaveFile(ctx, g.branch(), repoPath, yamlBytes, "cms: save form "+form.ID); err != nil {
		if errors.Is(err, gitstore.ErrConflict) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return err
	}
	return nil
}

func (g *GitStorage) Delete(ctx context.Context, id string) error {
	if g.Provider == nil {
		return errors.New("forms storage git: provider is nil")
	}
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return ErrNotFound
	}
	branch := g.branch()
	dir := g.dir()
	targetPath := ""
	for _, ext := range []string{".yaml", ".yml"} {
		candidate := path.Join(dir, cleanID+ext)
		if _, err := g.Provider.GetFile(ctx, branch, candidate); err == nil {
			targetPath = candidate
			break
		} else if !isGitNotFoundErr(err) {
			return fmt.Errorf("forms git check %s: %w", candidate, err)
		}
	}
	if targetPath == "" {
		return ErrNotFound
	}
	if err := g.Provider.CommitBatch(
		ctx,
		branch,
		[]gitstore.BatchFile{{Path: targetPath, Delete: true}},
		"cms: delete form "+cleanID,
	); err != nil {
		if isGitNotFoundErr(err) {
			return ErrNotFound
		}
		return fmt.Errorf("forms git delete %s: %w", targetPath, err)
	}
	return nil
}

// S3Storage reads and writes form YAML files in an S3-compatible bucket using AWS SigV4.
type S3Storage struct {
	Bucket    string
	Region    string
	Endpoint  string
	AccessKey string
	SecretKey string
	Prefix    string
	Client    *http.Client
}

func (s *S3Storage) Mode() string { return "s3" }

func (s *S3Storage) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return newFormsS3HTTPClient()
}

func (s *S3Storage) objectURL(key string) string {
	cleanKey := strings.TrimPrefix(key, "/")
	if s.Endpoint != "" {
		return fmt.Sprintf("%s/%s/%s", s.Endpoint, s.Bucket, cleanKey)
	}
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", s.Bucket, s.Region, cleanKey)
}

func (s *S3Storage) listURL(prefix, continuationToken string) string {
	q := url.Values{}
	q.Set("list-type", "2")
	q.Set("prefix", prefix)
	if continuationToken != "" {
		q.Set("continuation-token", continuationToken)
	}
	encoded := strings.ReplaceAll(q.Encode(), "+", "%20")
	if s.Endpoint != "" {
		return fmt.Sprintf("%s/%s?%s", s.Endpoint, s.Bucket, encoded)
	}
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/?%s", s.Bucket, s.Region, encoded)
}

type s3ListBucketResult struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

func (s *S3Storage) LoadAll(ctx context.Context) (map[string]*Form, error) {
	prefix := strings.Trim(s.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	var keys []string
	token := ""
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.listURL(prefix, token), nil)
		if err != nil {
			return nil, err
		}
		signAWSV4(req, nil, s.AccessKey, s.SecretKey, s.Region, "s3", time.Now().UTC())
		resp, err := s.client().Do(req)
		if err != nil {
			return nil, fmt.Errorf("forms s3 list: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("forms s3 list read: %w", readErr)
		}
		if resp.StatusCode == http.StatusNotFound {
			return map[string]*Form{}, nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("forms s3 list: http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var parsed s3ListBucketResult
		if err := xml.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("forms s3 list parse xml: %w", err)
		}
		for _, item := range parsed.Contents {
			if isFormFileExt(item.Key) {
				keys = append(keys, item.Key)
			}
		}
		if !parsed.IsTruncated || parsed.NextContinuationToken == "" {
			break
		}
		token = parsed.NextContinuationToken
	}

	sort.Strings(keys)
	out := make(map[string]*Form, len(keys))
	for _, key := range keys {
		data, err := s.getObject(ctx, key)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		f, err := parseFormFile(key, data)
		if err != nil {
			return nil, fmt.Errorf("forms s3 %s: %w", key, err)
		}
		out[f.ID] = f
	}
	return out, nil
}

func (s *S3Storage) getObject(ctx context.Context, key string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.objectURL(key), nil)
	if err != nil {
		return nil, err
	}
	signAWSV4(req, nil, s.AccessKey, s.SecretKey, s.Region, "s3", time.Now().UTC())
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("forms s3 get %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("forms s3 read %s: %w", key, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("forms s3 get %s: http %d: %s", key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (s *S3Storage) Get(ctx context.Context, id string) (*Form, error) {
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return nil, ErrNotFound
	}
	for _, ext := range []string{".yaml", ".yml"} {
		key := path.Join(s.Prefix, cleanID+ext)
		raw, err := s.getObject(ctx, key)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		f, parseErr := parseFormFile(key, raw)
		if parseErr != nil {
			return nil, fmt.Errorf("forms s3 %s: %w", key, parseErr)
		}
		return f, nil
	}
	return nil, ErrNotFound
}

func (s *S3Storage) Save(ctx context.Context, form *Form) error {
	yamlBytes, err := MarshalYAML(form)
	if err != nil {
		return err
	}
	key := path.Join(s.Prefix, form.ID+".yaml")
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.objectURL(key), bytes.NewReader(yamlBytes))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(yamlBytes))
	req.Header.Set("Content-Type", "application/yaml")
	req.Header.Set("Cache-Control", "private, max-age=60")
	signAWSV4(req, yamlBytes, s.AccessKey, s.SecretKey, s.Region, "s3", time.Now().UTC())

	resp, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("forms s3 put %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("forms s3 put %s: http %d: %s", key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (s *S3Storage) Delete(ctx context.Context, id string) error {
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return ErrNotFound
	}
	key := path.Join(s.Prefix, cleanID+".yaml")
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.objectURL(key), nil)
	if err != nil {
		return err
	}
	signAWSV4(req, nil, s.AccessKey, s.SecretKey, s.Region, "s3", time.Now().UTC())
	resp, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("forms s3 delete %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("forms s3 delete %s: http %d: %s", key, resp.StatusCode, strings.TrimSpace(string(body)))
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
	canonicalQuery := strings.ReplaceAll(req.URL.Query().Encode(), "+", "%20")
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
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

// SFTPStorage reads and writes form YAML files over SSH/SFTP with strict host-key verification.
type SFTPStorage struct {
	Host                  string
	Port                  string
	User                  string
	Password              string
	KeyPath               string
	RemoteDir             string
	KnownHostsPath        string
	HostKey               string
	InsecureIgnoreHostKey bool
}

func (s *SFTPStorage) Mode() string { return "sftp" }

func resolveSFTPHostKeyCallback(knownHostsPath, hostKey string, insecureIgnore bool) (ssh.HostKeyCallback, error) {
	if trimmedKey := strings.TrimSpace(hostKey); trimmedKey != "" {
		pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmedKey))
		if err != nil {
			return nil, fmt.Errorf("forms storage sftp: invalid host key: %w", err)
		}
		return ssh.FixedHostKey(pubKey), nil
	}
	if khPath := strings.TrimSpace(knownHostsPath); khPath != "" {
		cb, err := knownhosts.New(khPath)
		if err != nil {
			return nil, fmt.Errorf("forms storage sftp: load known_hosts %s: %w", khPath, err)
		}
		return cb, nil
	}
	if insecureIgnore {
		// #nosec G106 -- explicit opt-in via *_INSECURE_IGNORE_HOST_KEY; fail-closed by default
		return ssh.InsecureIgnoreHostKey(), nil
	}
	return nil, fmt.Errorf("forms storage sftp: host key verification is required (provide SFTPHostKey or SFTPKnownHostsPath, or set SFTPInsecureIgnoreHostKey)")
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
			return nil, nil, fmt.Errorf("forms sftp read key %s: %w", s.KeyPath, err)
		}
		signer, err := ssh.ParsePrivateKey(keyBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("forms sftp parse key: %w", err)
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
		return nil, nil, fmt.Errorf("forms sftp dial %s: %w", addr, err)
	}

	client, err := sftp.NewClient(conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("forms sftp client: %w", err)
	}
	return conn, client, nil
}

func (s *SFTPStorage) LoadAll(_ context.Context) (map[string]*Form, error) {
	conn, client, err := s.dialSFTP()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer client.Close()

	entries, err := client.ReadDir(s.RemoteDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]*Form{}, nil
		}
		return nil, fmt.Errorf("forms sftp readdir %s: %w", s.RemoteDir, err)
	}

	out := make(map[string]*Form)
	for _, entry := range entries {
		if entry.IsDir() || !isFormFileExt(entry.Name()) {
			continue
		}
		remoteFile := path.Join(s.RemoteDir, entry.Name())
		f, err := client.Open(remoteFile)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("forms sftp open %s: %w", remoteFile, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, 2<<20))
		_ = f.Close()
		if readErr != nil {
			return nil, fmt.Errorf("forms sftp read %s: %w", remoteFile, readErr)
		}
		parsed, parseErr := parseFormFile(entry.Name(), raw)
		if parseErr != nil {
			return nil, fmt.Errorf("forms sftp %s: %w", remoteFile, parseErr)
		}
		out[parsed.ID] = parsed
	}
	return out, nil
}

func (s *SFTPStorage) Get(_ context.Context, id string) (*Form, error) {
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return nil, ErrNotFound
	}
	conn, client, err := s.dialSFTP()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer client.Close()

	for _, ext := range []string{".yaml", ".yml"} {
		remoteFile := path.Join(s.RemoteDir, cleanID+ext)
		f, openErr := client.Open(remoteFile)
		if openErr != nil {
			if errors.Is(openErr, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("forms sftp open %s: %w", remoteFile, openErr)
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, 2<<20))
		_ = f.Close()
		if readErr != nil {
			return nil, fmt.Errorf("forms sftp read %s: %w", remoteFile, readErr)
		}
		parsed, parseErr := parseFormFile(remoteFile, raw)
		if parseErr != nil {
			return nil, fmt.Errorf("forms sftp %s: %w", remoteFile, parseErr)
		}
		return parsed, nil
	}
	return nil, ErrNotFound
}

func (s *SFTPStorage) Save(_ context.Context, form *Form) error {
	yamlBytes, err := MarshalYAML(form)
	if err != nil {
		return err
	}
	conn, client, err := s.dialSFTP()
	if err != nil {
		return err
	}
	defer conn.Close()
	defer client.Close()

	if err := client.MkdirAll(s.RemoteDir); err != nil {
		return fmt.Errorf("forms sftp mkdir %s: %w", s.RemoteDir, err)
	}
	remoteFile := path.Join(s.RemoteDir, form.ID+".yaml")
	f, err := client.Create(remoteFile)
	if err != nil {
		return fmt.Errorf("forms sftp create %s: %w", remoteFile, err)
	}
	if _, err := f.Write(yamlBytes); err != nil {
		_ = f.Close()
		return fmt.Errorf("forms sftp write %s: %w", remoteFile, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("forms sftp close %s: %w", remoteFile, err)
	}
	return nil
}

func (s *SFTPStorage) Delete(_ context.Context, id string) error {
	cleanID := strings.TrimSpace(id)
	if !ValidFormID(cleanID) {
		return ErrNotFound
	}
	conn, client, err := s.dialSFTP()
	if err != nil {
		return err
	}
	defer conn.Close()
	defer client.Close()

	deleted := false
	for _, ext := range []string{".yaml", ".yml"} {
		remoteFile := path.Join(s.RemoteDir, cleanID+ext)
		rmErr := client.Remove(remoteFile)
		if rmErr == nil {
			deleted = true
			continue
		}
		if !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("forms sftp remove %s: %w", remoteFile, rmErr)
		}
	}
	if !deleted {
		return ErrNotFound
	}
	return nil
}
