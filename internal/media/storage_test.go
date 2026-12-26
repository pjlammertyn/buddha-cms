package media

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestLocalStorageStoreVariants(t *testing.T) {
	tmp := t.TempDir()
	st, err := NewStorage(StorageConfig{Mode: "local", LocalDir: tmp})
	if err != nil {
		t.Fatalf("NewStorage local failed: %v", err)
	}
	base, err := st.StoreVariants(context.Background(), "dr-jan-12345678", []VariantFile{
		{Width: 400, Content: []byte("webp400")},
		{Width: 800, Content: []byte("webp800")},
	})
	if err != nil {
		t.Fatalf("StoreVariants failed: %v", err)
	}
	if base != "/static/media_lib/dr-jan-12345678" {
		t.Fatalf("unexpected base %q", base)
	}
	for _, w := range []string{"400w.webp", "800w.webp"} {
		if _, err := os.Stat(filepath.Join(tmp, "dr-jan-12345678", w)); err != nil {
			t.Fatalf("expected file %s to exist: %v", w, err)
		}
	}
}

func TestS3StorageStoreVariants(t *testing.T) {
	var uploadedPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Errorf("missing SigV4 Authorization header: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Content-Type") != "image/webp" {
			t.Errorf("expected image/webp content-type, got %q", r.Header.Get("Content-Type"))
		}
		if !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("expected immutable cache-control, got %q", r.Header.Get("Cache-Control"))
		}
		uploadedPaths = append(uploadedPaths, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	st, err := NewStorage(StorageConfig{
		Mode:          "s3",
		S3Bucket:      "my-bucket",
		S3Region:      "eu-west-1",
		S3Endpoint:    srv.URL,
		S3AccessKey:   "AKIAIOSFODNN7EXAMPLE",
		S3SecretKey:   "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		S3Prefix:      "media_lib",
		PublicBaseURL: "https://cdn.example.com",
	})
	if err != nil {
		t.Fatalf("NewStorage s3 failed: %v", err)
	}
	base, err := st.StoreVariants(context.Background(), "dr-jan-abcdef01", []VariantFile{
		{Width: 400, Content: []byte("fakewebp")},
	})
	if err != nil {
		t.Fatalf("S3 StoreVariants failed: %v", err)
	}
	if base != "https://cdn.example.com/media_lib/dr-jan-abcdef01" {
		t.Fatalf("unexpected S3 public base %q", base)
	}
	if len(uploadedPaths) != 1 || uploadedPaths[0] != "/my-bucket/media_lib/dr-jan-abcdef01/400w.webp" {
		t.Fatalf("unexpected uploaded paths: %+v", uploadedPaths)
	}
}

func TestS3StorageContentDispositionAttachmentOnlyForFiles(t *testing.T) {
	gotDisposition := make(map[string]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDisposition[r.URL.Path] = r.Header.Get("Content-Disposition")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	st, err := NewStorage(StorageConfig{
		Mode:          "s3",
		S3Bucket:      "my-bucket",
		S3Region:      "eu-west-1",
		S3Endpoint:    srv.URL,
		S3AccessKey:   "AKIAIOSFODNN7EXAMPLE",
		S3SecretKey:   "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		S3Prefix:      "media_lib",
		PublicBaseURL: "https://cdn.example.com",
	})
	if err != nil {
		t.Fatalf("NewStorage s3 failed: %v", err)
	}
	if _, err := st.StoreFile(context.Background(), "guide-abcd1234", "guide.pdf", "application/pdf", []byte("%PDF-1.4")); err != nil {
		t.Fatalf("StoreFile failed: %v", err)
	}
	if _, err := st.StoreVariants(context.Background(), "img-12345678", []VariantFile{{Width: 400, Content: []byte("webp")}}); err != nil {
		t.Fatalf("StoreVariants failed: %v", err)
	}
	if got := gotDisposition["/my-bucket/media_lib/guide-abcd1234/guide.pdf"]; got != "attachment" {
		t.Fatalf("expected Content-Disposition: attachment for StoreFile, got %q", got)
	}
	if got := gotDisposition["/my-bucket/media_lib/img-12345678/400w.webp"]; got != "" {
		t.Fatalf("expected empty Content-Disposition for StoreVariants, got %q", got)
	}
}

func TestPaginateMedia(t *testing.T) {
	items := []MediaItem{
		{Base: "/static/uploads/a-1", Kind: "image", Widths: []int{400}, Slug: "cardiology", Alt: "Heart", CreatedAt: "2026-11-25T10:00:00Z"},
		{Base: "/static/uploads/b-2", Kind: "file", URL: "/static/uploads/b-2/brochure.pdf", Filename: "brochure.pdf", MimeType: "application/pdf", Slug: "brochure", Alt: "Patient Brochure", CreatedAt: "2026-11-24T10:00:00Z"},
		{Base: "/static/uploads/c-3", Kind: "image", Widths: []int{400}, Slug: "dr-jan", Alt: "Doctor Jan", CreatedAt: "2026-11-23T10:00:00Z"},
	}

	p1 := PaginateMedia(items, "", "", nil, 1, 2)
	if p1.Total != 3 || p1.TotalPages != 2 || len(p1.Items) != 2 || p1.Page != 1 {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	p2 := PaginateMedia(items, "", "", nil, 2, 2)
	if len(p2.Items) != 1 || p2.Items[0].Slug != "dr-jan" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	onlyFiles := PaginateMedia(items, "", "file", nil, 1, 24)
	if onlyFiles.Total != 1 || onlyFiles.Items[0].Filename != "brochure.pdf" {
		t.Fatalf("unexpected kind=file filter result: %+v", onlyFiles)
	}

	onlyImages := PaginateMedia(items, "", "image", nil, 1, 24)
	if onlyImages.Total != 2 {
		t.Fatalf("unexpected kind=image filter result: %+v", onlyImages)
	}

	filtered := PaginateMedia(items, "brochure.pdf", "", nil, 1, 24)
	if filtered.Total != 1 || filtered.Items[0].Slug != "brochure" {
		t.Fatalf("unexpected query filter result: %+v", filtered)
	}

	byBases := PaginateMedia(items, "", "", map[string]bool{"/static/uploads/b-2": true}, 1, 24)
	if byBases.Total != 1 || byBases.Items[0].Slug != "brochure" {
		t.Fatalf("unexpected bases filter result: %+v", byBases)
	}
}

func TestPrepareFileBatch(t *testing.T) {
	item, files, err := PrepareFileBatch("patient-guide", "Patient Guide PDF", "guide.pdf", "application/pdf", []byte("%PDF-1.4 mock"))
	if err != nil {
		t.Fatalf("PrepareFileBatch PDF failed: %v", err)
	}
	if item.Kind != "file" || item.Filename != "patient-guide.pdf" || !strings.HasSuffix(item.URL, "/patient-guide.pdf") {
		t.Fatalf("unexpected file item: %+v", item)
	}
	if len(files) != 1 || !strings.HasSuffix(files[0].Path, "/patient-guide.pdf") {
		t.Fatalf("unexpected batch files: %+v", files)
	}

	if _, _, err := PrepareFileBatch("malware", "bad", "run.exe", "application/octet-stream", []byte("MZ")); err == nil {
		t.Fatal("expected .exe upload to be rejected")
	}
}

func TestGitStorageBackend(t *testing.T) {
	st, err := NewStorage(StorageConfig{Mode: "git"})
	if err != nil {
		t.Fatalf("NewStorage git failed: %v", err)
	}
	if st.Mode() != "git" {
		t.Fatalf("expected mode git, got %q", st.Mode())
	}
	base, err := st.StoreVariants(context.Background(), "dr-jan-12345678", []VariantFile{{Width: 768, Content: []byte("webp")}})
	if err != nil || base != "/static/media_lib/dr-jan-12345678" {
		t.Fatalf("unexpected git StoreVariants result: base=%q err=%v", base, err)
	}
	fileURL, err := st.StoreFile(context.Background(), "guide-abcd1234", "guide.pdf", "application/pdf", []byte("%PDF"))
	if err != nil || fileURL != "/static/media_lib/guide-abcd1234/guide.pdf" {
		t.Fatalf("unexpected git StoreFile result: url=%q err=%v", fileURL, err)
	}
	if err := st.DeleteMedia(context.Background(), "dr-jan-12345678", []string{"768w.webp"}); err != nil {
		t.Fatalf("unexpected git DeleteMedia error: %v", err)
	}

	cdnSt, err := NewStorage(StorageConfig{Mode: "git", PublicBaseURL: "https://cdn.example.com/static/media_lib"})
	if err != nil {
		t.Fatalf("NewStorage git with PublicBaseURL failed: %v", err)
	}
	cdnBase, err := cdnSt.StoreVariants(context.Background(), "hero-99999999", nil)
	if err != nil || cdnBase != "https://cdn.example.com/static/media_lib/hero-99999999" {
		t.Fatalf("unexpected git CDN base: %q err=%v", cdnBase, err)
	}
}

func TestSFTPStorageHostKeyVerification(t *testing.T) {
	baseCfg := StorageConfig{
		Mode:         "sftp",
		SFTPHost:     "sftp.example.com",
		SFTPPort:     "22",
		SFTPUser:     "deploy",
		SFTPPassword: "secret",
	}

	// Default configuration with no host key or known_hosts MUST fail closed.
	if _, err := NewStorage(baseCfg); err == nil {
		t.Fatal("expected NewStorage(sftp) without host key verification to fail")
	}

	// Malformed literal host key must fail.
	badCfg := baseCfg
	badCfg.SFTPHostKey = "not-a-valid-ssh-key"
	if _, err := NewStorage(badCfg); err == nil {
		t.Fatal("expected NewStorage(sftp) with malformed SFTPHostKey to fail")
	}

	// Direct struct instantiation without host key config must also fail closed in dialSFTP.
	direct := &SFTPStorage{Host: "127.0.0.1", Port: "22", User: "u", Password: "p"}
	if _, _, err := direct.dialSFTP(); err == nil || !strings.Contains(err.Error(), "host key verification is required") {
		t.Fatalf("expected dialSFTP without host key verification to fail closed, got: %v", err)
	}

	// Generate two distinct ED25519 host keys to test FixedHostKey and known_hosts validation.
	pub1, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 1: %v", err)
	}
	sshPub1, err := ssh.NewPublicKey(pub1)
	if err != nil {
		t.Fatalf("NewPublicKey 1: %v", err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 2: %v", err)
	}
	sshPub2, err := ssh.NewPublicKey(pub2)
	if err != nil {
		t.Fatalf("NewPublicKey 2: %v", err)
	}

	fixedCfg := baseCfg
	fixedCfg.SFTPHostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub1)))
	if _, err := NewStorage(fixedCfg); err != nil {
		t.Fatalf("NewStorage with SFTPHostKey failed: %v", err)
	}
	cbFixed, err := resolveSFTPHostKeyCallback("", fixedCfg.SFTPHostKey, false)
	if err != nil {
		t.Fatalf("resolveSFTPHostKeyCallback fixed: %v", err)
	}
	addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 22}
	if err := cbFixed("sftp.example.com:22", addr, sshPub1); err != nil {
		t.Fatalf("expected matching host key to succeed: %v", err)
	}
	if err := cbFixed("sftp.example.com:22", addr, sshPub2); err == nil {
		t.Fatal("expected mismatched host key to fail FixedHostKey check")
	}

	// Test known_hosts verification.
	khPath := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{"sftp.example.com"}, sshPub1) + "\n"
	if err := os.WriteFile(khPath, []byte(line), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}
	khCfg := baseCfg
	khCfg.SFTPKnownHostsPath = khPath
	if _, err := NewStorage(khCfg); err != nil {
		t.Fatalf("NewStorage with SFTPKnownHostsPath failed: %v", err)
	}
	cbKH, err := resolveSFTPHostKeyCallback(khPath, "", false)
	if err != nil {
		t.Fatalf("resolveSFTPHostKeyCallback known_hosts: %v", err)
	}
	if err := cbKH("sftp.example.com:22", addr, sshPub1); err != nil {
		t.Fatalf("expected matching known_hosts key to succeed: %v", err)
	}
	if err := cbKH("sftp.example.com:22", addr, sshPub2); err == nil {
		t.Fatal("expected mismatched known_hosts key to fail verification")
	}

	// Explicit insecure opt-in must still be accepted when configured.
	insecureCfg := baseCfg
	insecureCfg.SFTPInsecureIgnoreHostKey = true
	if _, err := NewStorage(insecureCfg); err != nil {
		t.Fatalf("NewStorage with SFTPInsecureIgnoreHostKey failed: %v", err)
	}
}

func TestStorageRejectsPathTraversal(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	mediaDir := filepath.Join(parent, "media_lib")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(parent, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	local := &LocalStorage{MediaDir: mediaDir}
	git := &GitStorage{}
	s3 := &S3Storage{
		Bucket:    "bucket",
		Region:    "eu-west-1",
		Endpoint:  "http://127.0.0.1:1",
		AccessKey: "k",
		SecretKey: "s",
		Prefix:    "media_lib",
	}
	sftpSt := &SFTPStorage{
		Host:                  "127.0.0.1",
		Port:                  "22",
		User:                  "u",
		Password:              "p",
		RemoteDir:             "/media_lib",
		InsecureIgnoreHostKey: true,
	}

	badSlugs := []string{"..", ".", "../escape", "a/../../escape", "/etc/passwd", `foo\..\bar`, "bad//slug"}
	for _, slug := range badSlugs {
		for _, st := range []Storage{local, git, s3, sftpSt} {
			if _, err := st.StoreVariants(ctx, slug, []VariantFile{{Width: 400, Content: []byte("x")}}); err == nil {
				t.Errorf("%s.StoreVariants(%q): expected traversal error, got nil", st.Mode(), slug)
			}
			if _, err := st.StoreFile(ctx, slug, "file.pdf", "application/pdf", []byte("x")); err == nil {
				t.Errorf("%s.StoreFile(%q): expected traversal error, got nil", st.Mode(), slug)
			}
		}
		for _, st := range []Storage{local, s3, sftpSt} {
			if err := st.DeleteMedia(ctx, slug, []string{"file.pdf"}); err == nil {
				t.Errorf("%s.DeleteMedia(%q): expected traversal error, got nil", st.Mode(), slug)
			}
		}
	}

	for _, st := range []Storage{local, git, s3, sftpSt} {
		if _, err := st.StoreVariants(ctx, "", []VariantFile{{Width: 400, Content: []byte("x")}}); err == nil {
			t.Errorf("%s.StoreVariants empty slug: expected error, got nil", st.Mode())
		}
	}
	if err := local.DeleteMedia(ctx, "", nil); err == nil {
		t.Errorf("local.DeleteMedia empty slug: expected error, got nil")
	}

	badNames := []string{"", ".", "..", "../evil.txt", "sub/file.pdf", `sub\file.pdf`}
	for _, name := range badNames {
		for _, st := range []Storage{local, git, s3, sftpSt} {
			if _, err := st.StoreFile(ctx, "valid-12345678", name, "application/pdf", []byte("x")); err == nil {
				t.Errorf("%s.StoreFile filename %q: expected error, got nil", st.Mode(), name)
			}
		}
		for _, st := range []Storage{s3, sftpSt} {
			if err := st.DeleteMedia(ctx, "valid-12345678", []string{name}); err == nil {
				t.Errorf("%s.DeleteMedia filename %q: expected error, got nil", st.Mode(), name)
			}
		}
	}

	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("sentinel file outside MediaDir must remain intact: %v", err)
	}
}
