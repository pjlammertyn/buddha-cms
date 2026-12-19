package forms

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"buddha-cms/internal/gitstore"
	"golang.org/x/crypto/ssh"
)

func sampleForm(id, title string) *Form {
	return &Form{
		ID:          id,
		Title:       title,
		SubmitLabel: "Verzenden",
		Fields: []Field{
			{Name: "name", Label: "Naam", Type: "text", Required: true},
			{Name: "email", Label: "E-mail", Type: "email", Required: true},
		},
	}
}

func TestLocalFormStorageCRUD(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "forms")
	st, err := NewStorage(StorageConfig{Mode: "local", LocalDir: dir})
	if err != nil {
		t.Fatalf("NewStorage(local): %v", err)
	}
	if st.Mode() != "local" {
		t.Fatalf("expected mode local, got %q", st.Mode())
	}

	ctx := context.Background()
	if err := st.Save(ctx, sampleForm("contact", "Contactformulier")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "contact.yaml")); err != nil {
		t.Fatalf("expected contact.yaml on disk: %v", err)
	}

	got, err := st.Get(ctx, "contact")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != "Contactformulier" {
		t.Fatalf("unexpected title %q", got.Title)
	}

	all, err := st.LoadAll(ctx)
	if err != nil || len(all) != 1 || all["contact"] == nil {
		t.Fatalf("LoadAll failed: len=%d err=%v", len(all), err)
	}

	if err := st.Delete(ctx, "contact"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(ctx, "contact"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestGitFormStorageCRUDZeroDiskWrites(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	wd := t.TempDir()
	origWD, _ := os.Getwd()
	if err := os.Chdir(wd); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	st, err := NewStorage(StorageConfig{
		Mode:        "git",
		GitProvider: mem,
		GitBranch:   "draft",
		GitDir:      "site/forms",
	})
	if err != nil {
		t.Fatalf("NewStorage(git): %v", err)
	}
	if st.Mode() != "git" {
		t.Fatalf("expected mode git, got %q", st.Mode())
	}

	ctx := context.Background()
	if err := st.Save(ctx, sampleForm("stage-aanvraag", "Stage aanvragen")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Verify zero local disk writes occurred
	if _, err := os.Stat(filepath.Join(wd, "site", "forms")); !os.IsNotExist(err) {
		t.Fatalf("expected zero local disk writes in Git mode, stat err=%v", err)
	}

	all, err := st.LoadAll(ctx)
	if err != nil || len(all) != 1 || all["stage-aanvraag"] == nil {
		t.Fatalf("LoadAll(git): len=%d err=%v", len(all), err)
	}

	got, err := st.Get(ctx, "stage-aanvraag")
	if err != nil || got.Title != "Stage aanvragen" {
		t.Fatalf("Get(git): got=%+v err=%v", got, err)
	}

	if err := st.Delete(ctx, "stage-aanvraag"); err != nil {
		t.Fatalf("Delete(git): %v", err)
	}
	if _, err := st.Get(ctx, "stage-aanvraag"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := st.Delete(ctx, "stage-aanvraag"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing form, got %v", err)
	}
}

func TestS3FormStorageCRUD(t *testing.T) {
	var (
		mu      sync.Mutex
		objects = make(map[string][]byte)
		auths   []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()

		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			http.Error(w, "missing SigV4 header", http.StatusForbidden)
			return
		}

		// Path-style endpoint: /<bucket>/<key...>
		trim := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(trim, "/", 2)
		if len(parts) == 0 || parts[0] != "cms-bucket" {
			http.Error(w, "bad bucket", http.StatusNotFound)
			return
		}
		key := ""
		if len(parts) == 2 {
			key = parts[1]
		}

		if r.Method == http.MethodGet && key == "" && r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			mu.Lock()
			var matched []string
			for k := range objects {
				if strings.HasPrefix(k, prefix) {
					matched = append(matched, k)
				}
			}
			mu.Unlock()
			sort.Strings(matched)
			type xmlObj struct {
				Key string `xml:"Key"`
			}
			type xmlResp struct {
				XMLName     xml.Name `xml:"ListBucketResult"`
				IsTruncated bool     `xml:"IsTruncated"`
				Contents    []xmlObj `xml:"Contents"`
			}
			res := xmlResp{}
			for _, k := range matched {
				res.Contents = append(res.Contents, xmlObj{Key: k})
			}
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(res)
			return
		}

		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		case http.MethodDelete:
			mu.Lock()
			_, ok := objects[key]
			delete(objects, key)
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	st, err := NewStorage(StorageConfig{
		Mode:        "s3",
		S3Bucket:    "cms-bucket",
		S3Region:    "eu-west-1",
		S3Endpoint:  srv.URL,
		S3AccessKey: "test-ak",
		S3SecretKey: "test-sk",
		S3Prefix:    "forms",
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewStorage(s3): %v", err)
	}

	ctx := context.Background()
	if err := st.Save(ctx, sampleForm("klacht", "Klacht melden")); err != nil {
		t.Fatalf("Save(s3): %v", err)
	}
	got, err := st.Get(ctx, "klacht")
	if err != nil || got.Title != "Klacht melden" {
		t.Fatalf("Get(s3): got=%+v err=%v", got, err)
	}
	all, err := st.LoadAll(ctx)
	if err != nil || len(all) != 1 || all["klacht"] == nil {
		t.Fatalf("LoadAll(s3): len=%d err=%v", len(all), err)
	}
	if err := st.Delete(ctx, "klacht"); err != nil {
		t.Fatalf("Delete(s3): %v", err)
	}
	if _, err := st.Get(ctx, "klacht"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestSFTPFormStorageConfigValidation(t *testing.T) {
	// Missing host key verification fails closed
	if _, err := NewStorage(StorageConfig{
		Mode:         "sftp",
		SFTPHost:     "sftp.example.com",
		SFTPUser:     "deploy",
		SFTPPassword: "secret",
	}); err == nil || !strings.Contains(err.Error(), "host key verification is required") {
		t.Fatalf("expected host key verification error, got %v", err)
	}

	// Explicit host key succeeds
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("NewPublicKey: %v", err)
	}
	authKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	st, err := NewStorage(StorageConfig{
		Mode:         "sftp",
		SFTPHost:     "sftp.example.com",
		SFTPUser:     "deploy",
		SFTPPassword: "secret",
		SFTPHostKey:  authKey,
	})
	if err != nil {
		t.Fatalf("expected valid SFTP storage with host key, got %v", err)
	}
	if st.Mode() != "sftp" {
		t.Fatalf("expected mode sftp, got %q", st.Mode())
	}
}
