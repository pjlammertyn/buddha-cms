package media

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 255), G: uint8(y % 255), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestProcessImageNoUpscaleAndWebP(t *testing.T) {
	raw := makeTestPNG(1000, 600)
	res, err := ProcessImage(raw, "Dr. Jan Peeters", "Portrait")
	if err != nil {
		t.Fatalf("ProcessImage failed: %v", err)
	}

	if len(res.Asset.Widths) != 5 || res.Asset.Widths[0] != 64 || res.Asset.Widths[1] != 200 || res.Asset.Widths[2] != 400 || res.Asset.Widths[3] != 768 || res.Asset.Widths[4] != 1000 {
		t.Fatalf("expected widths [64 200 400 768 1000] without upscaling, got %v", res.Asset.Widths)
	}
	if !strings.HasPrefix(res.Asset.Base, "/static/media_lib/dr-jan-peeters-") {
		t.Fatalf("unexpected base path: %s", res.Asset.Base)
	}
	if len(res.Files) != 5 {
		t.Fatalf("expected 5 batch files, got %d", len(res.Files))
	}
	for _, f := range res.Files {
		if len(f.Content) < 12 || string(f.Content[:4]) != "RIFF" || string(f.Content[8:12]) != "WEBP" {
			t.Fatalf("file %s is not valid WebP", f.Path)
		}
	}
}

func TestProcessImageSmallOriginal(t *testing.T) {
	raw := makeTestPNG(40, 40)
	res, err := ProcessImage(raw, "avatar", "Avatar")
	if err != nil {
		t.Fatalf("ProcessImage failed: %v", err)
	}
	if len(res.Asset.Widths) != 1 || res.Asset.Widths[0] != 40 {
		t.Fatalf("expected fallback width [40], got %v", res.Asset.Widths)
	}
}

func TestPrepareMediaBatch(t *testing.T) {
	hashBytes := []byte("dummy-image-bytes-for-sha")
	variants := []VariantFile{
		{Width: 400, Content: []byte("RIFFxxxxWEBPfake400")},
		{Width: 800, Content: []byte("RIFFxxxxWEBPfake800")},
		{Width: 1200, Content: []byte("RIFFxxxxWEBPfake1200")},
	}

	item, files, err := PrepareMediaBatch("Dr. Sophie Claes", "Portret Dr. Sophie", hashBytes, variants)
	if err != nil {
		t.Fatalf("PrepareMediaBatch failed: %v", err)
	}

	if item.Slug != "dr-sophie-claes" {
		t.Errorf("expected slug 'dr-sophie-claes', got %q", item.Slug)
	}
	if len(item.Widths) != 3 || item.Widths[0] != 400 || item.Widths[2] != 1200 {
		t.Errorf("expected widths [400 800 1200], got %v", item.Widths)
	}
	if len(files) != 3 {
		t.Fatalf("expected 3 batch files, got %d", len(files))
	}
	if !strings.HasPrefix(files[0].Path, "site/media_lib/dr-sophie-claes-") {
		t.Errorf("unexpected file path: %s", files[0].Path)
	}
}

func TestLoadOrScanMedia(t *testing.T) {
	tmpDir := t.TempDir()
	mediaDir := filepath.Join(tmpDir, "media_lib")
	contentDir := filepath.Join(tmpDir, "content")
	_ = os.MkdirAll(filepath.Join(mediaDir, "hospital-view-12345678"), 0755)
	_ = os.MkdirAll(contentDir, 0755)

	_ = os.WriteFile(filepath.Join(mediaDir, "hospital-view-12345678", "400w.webp"), []byte("data"), 0644)
	_ = os.WriteFile(filepath.Join(mediaDir, "hospital-view-12345678", "800w.webp"), []byte("data"), 0644)

	items, err := LoadOrScanMedia(mediaDir, contentDir)
	if err != nil {
		t.Fatalf("LoadOrScanMedia failed: %v", err)
	}

	if len(items) != 1 {
		t.Fatalf("expected 1 discovered item, got %d", len(items))
	}
	if items[0].Base != "/static/media_lib/hospital-view-12345678" {
		t.Errorf("unexpected base: %s", items[0].Base)
	}
	if len(items[0].Widths) != 2 || items[0].Widths[0] != 400 || items[0].Widths[1] != 800 {
		t.Errorf("expected widths [400 800], got %v", items[0].Widths)
	}
}

func TestPrepareFileBatchSecurityControls(t *testing.T) {
	// 1. Client-supplied MIME type is ignored in favor of server allowlist MIME
	item, _, err := PrepareFileBatch("guide", "Guide", "guide.pdf", "text/html", []byte("%PDF-1.4"))
	if err != nil {
		t.Fatalf("PrepareFileBatch PDF failed: %v", err)
	}
	if item.MimeType != "application/pdf" {
		t.Fatalf("expected server-enforced MIME application/pdf, got %q", item.MimeType)
	}

	// 2. Dangerous SVGs are rejected
	for _, badSVG := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><circle r="5"/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><a href="javascript:alert(1)">x</a></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><foreignObject><body><iframe/></body></foreignObject></svg>`,
	} {
		if _, _, err := PrepareFileBatch("icon", "Icon", "icon.svg", "image/svg+xml", []byte(badSVG)); err == nil {
			t.Fatalf("expected unsafe SVG to be rejected: %s", badSVG)
		}
	}

	// 3. Clean SVG is accepted
	cleanSVG := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`
	svgItem, _, err := PrepareFileBatch("icon", "Icon", "icon.svg", "text/html", []byte(cleanSVG))
	if err != nil {
		t.Fatalf("expected clean SVG to succeed, got %v", err)
	}
	if svgItem.MimeType != "image/svg+xml" {
		t.Fatalf("expected image/svg+xml, got %q", svgItem.MimeType)
	}
}

func TestPrepareMediaBatchRejectsNonWebPAndBadWidth(t *testing.T) {
	if _, _, err := PrepareMediaBatch("bad", "Bad", []byte("seed"), []VariantFile{
		{Width: 400, Content: []byte("<html><script>alert(1)</script></html>")},
	}); err == nil {
		t.Fatal("expected non-WebP payload to be rejected")
	}
	if _, _, err := PrepareMediaBatch("huge", "Huge", []byte("seed"), []VariantFile{
		{Width: 99999, Content: []byte("RIFFxxxxWEBPfake")},
	}); err == nil {
		t.Fatal("expected width > 8192 to be rejected")
	}
}

func TestPrepareReplaceMediaBatchAndFileBatch(t *testing.T) {
	existingImg := MediaItem{
		Base:        "/static/media_lib/dr-jan-a1b2c3d4",
		Widths:      []int{64, 200, 768, 1000},
		Title:       "Dr. Jan",
		Description: "Portrait",
		Alt:         "Dr. Jan Alt",
		Credit:      "Studio",
		Slug:        "dr-jan",
		CreatedAt:   "2026-01-01T00:00:00Z",
	}
	variants := []VariantFile{
		{Width: 64, Content: []byte("RIFFxxxxWEBPnew64")},
		{Width: 200, Content: []byte("RIFFxxxxWEBPnew200")},
	}
	updatedImg, imgFiles, err := PrepareReplaceMediaBatch(existingImg, variants)
	if err != nil {
		t.Fatalf("PrepareReplaceMediaBatch failed: %v", err)
	}
	if updatedImg.Base != existingImg.Base || updatedImg.Title != "Dr. Jan" || updatedImg.Credit != "Studio" {
		t.Fatalf("expected metadata and Base preserved, got %+v", updatedImg)
	}
	if len(updatedImg.Widths) != 2 || updatedImg.Widths[0] != 64 || updatedImg.Widths[1] != 200 {
		t.Fatalf("expected updated widths [64 200], got %v", updatedImg.Widths)
	}
	if len(imgFiles) != 2 || imgFiles[0].Path != "site/media_lib/dr-jan-a1b2c3d4/64w.webp" {
		t.Fatalf("unexpected batch file paths: %+v", imgFiles)
	}

	existingDoc := MediaItem{
		Base:      "/static/media_lib/brochure-deadbeef",
		URL:       "/static/media_lib/brochure-deadbeef/brochure.pdf",
		Kind:      "file",
		Filename:  "brochure.pdf",
		MimeType:  "application/pdf",
		Size:      10,
		Title:     "Brochure",
		Alt:       "Brochure Alt",
		Slug:      "brochure",
		CreatedAt: "2026-01-01T00:00:00Z",
	}
	updatedDoc, docFiles, err := PrepareReplaceFileBatch(existingDoc, "new-upload.pdf", []byte("%PDF-1.7-updated"))
	if err != nil {
		t.Fatalf("PrepareReplaceFileBatch failed: %v", err)
	}
	if updatedDoc.Base != existingDoc.Base || updatedDoc.URL != existingDoc.URL || updatedDoc.Filename != "brochure.pdf" {
		t.Fatalf("expected Base, URL, and Filename preserved, got %+v", updatedDoc)
	}
	if updatedDoc.Size != int64(len("%PDF-1.7-updated")) || updatedDoc.Title != "Brochure" {
		t.Fatalf("expected updated size and preserved title, got %+v", updatedDoc)
	}
	if len(docFiles) != 1 || docFiles[0].Path != "site/media_lib/brochure-deadbeef/brochure.pdf" {
		t.Fatalf("unexpected doc batch file path: %+v", docFiles)
	}

	if _, _, err := PrepareReplaceFileBatch(existingDoc, "wrong.docx", []byte("docxdata")); err == nil {
		t.Fatal("expected extension mismatch to be rejected")
	}

	existingSVG := MediaItem{
		Base:     "/static/media_lib/icon-12345678",
		URL:      "/static/media_lib/icon-12345678/icon.svg",
		Kind:     "file",
		Filename: "icon.svg",
		MimeType: "image/svg+xml",
		Slug:     "icon",
	}
	if _, _, err := PrepareReplaceFileBatch(existingSVG, "bad.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)); err == nil {
		t.Fatal("expected unsafe SVG overwrite to be rejected")
	}
}
