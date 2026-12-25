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

func makeTestWebP(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 255), G: uint8(y % 255), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := encodeWebP(&buf, img); err != nil {
		t.Fatalf("encodeWebP(%dx%d): %v", w, h, err)
	}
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
		{Width: 400, Content: makeTestWebP(t, 400, 200)},
		{Width: 800, Content: makeTestWebP(t, 800, 400)},
		{Width: 1200, Content: makeTestWebP(t, 1200, 600)},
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
		{Width: 64, Content: makeTestWebP(t, 64, 64)},
		{Width: 200, Content: makeTestWebP(t, 200, 120)},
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

func TestPrepareFileBatchMagicBytesAndWebPDecode(t *testing.T) {
	// Fake RIFF/WEBP header must fail real image.DecodeConfig check.
	if _, _, err := PrepareMediaBatch("spoof", "Spoof", []byte("seed"), []VariantFile{
		{Width: 400, Content: []byte("RIFFxxxxWEBPfake400")},
	}); err == nil {
		t.Fatal("expected spoofed WebP header to be rejected")
	}

	// Spoofed magic bytes must be rejected across document types.
	badFiles := []struct {
		name string
		data []byte
	}{
		{"doc.pdf", []byte("<html><script>alert(1)</script></html>")},
		{"sheet.xlsx", []byte("<html>not a zip</html>")},
		{"doc.docx", []byte("not-a-zip-archive")},
		{"note.txt", []byte("<!DOCTYPE html><html><body>x</body></html>")},
		{"table.csv", []byte("<script>alert(1)</script>")},
	}
	for _, tc := range badFiles {
		if _, _, err := PrepareFileBatch("f", "F", tc.name, "application/octet-stream", tc.data); err == nil {
			t.Errorf("expected spoofed %s upload to be rejected", tc.name)
		}
	}

	// Valid magic-byte payloads must be accepted.
	goodFiles := []struct {
		name string
		data []byte
	}{
		{"doc.pdf", []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n")},
		{"doc.docx", []byte("PK\x03\x04\x14\x00\x00\x00\x00\x00")},
		{"note.txt", []byte("Plain hospital info text.")},
		{"table.csv", []byte("col1,col2\nval1,val2\n")},
	}
	for _, tc := range goodFiles {
		if _, _, err := PrepareFileBatch("f", "F", tc.name, "application/octet-stream", tc.data); err != nil {
			t.Errorf("expected valid %s upload to succeed, got %v", tc.name, err)
		}
	}
}

func TestValidateSVGAllowlistAndBypassDefenses(t *testing.T) {
	malicious := []struct {
		name string
		svg  string
	}{
		{"namespaced_svg_script", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:s="http://www.w3.org/2000/svg"><s:script>alert(1)</s:script></svg>`},
		{"namespaced_xhtml_script", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><h:script>alert(1)</h:script></svg>`},
		{"namespaced_foreign_object", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:s="http://www.w3.org/2000/svg"><s:foreignObject><div/></s:foreignObject></svg>`},
		{"entity_encoded_javascript", `<svg xmlns="http://www.w3.org/2000/svg"><use href="&#106;avascript:alert(1)"/></svg>`},
		{"whitespace_obfuscated_javascript", `<svg xmlns="http://www.w3.org/2000/svg"><use href="java&#x09;script:alert(1)"/></svg>`},
		{"onload_attr", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`},
		{"uppercase_onclick_attr", `<svg xmlns="http://www.w3.org/2000/svg"><rect ONCLICK="alert(1)"/></svg>`},
		{"child_onmouseover_attr", `<svg xmlns="http://www.w3.org/2000/svg"><g><circle onmouseover="alert(1)" r="5"/></g></svg>`},
		{"smil_animate", `<svg xmlns="http://www.w3.org/2000/svg"><animate attributeName="href" to="javascript:alert(1)"/></svg>`},
		{"smil_set", `<svg xmlns="http://www.w3.org/2000/svg"><set attributeName="onbegin" to="alert(1)"/></svg>`},
		{"external_use_href", `<svg xmlns="http://www.w3.org/2000/svg"><use href="https://evil.example/x.svg#a"/></svg>`},
		{"data_use_xlink_href", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="data:image/svg+xml;base64,PHN2Zy8+"/></svg>`},
		{"image_element", `<svg xmlns="http://www.w3.org/2000/svg"><image href="https://evil.example/track.png"/></svg>`},
		{"feimage_element", `<svg xmlns="http://www.w3.org/2000/svg"><filter id="f"><feImage href="https://evil.example/x"/></filter></svg>`},
		{"handler_element", `<svg xmlns="http://www.w3.org/2000/svg"><handler>alert(1)</handler></svg>`},
		{"anchor_element", `<svg xmlns="http://www.w3.org/2000/svg"><a><text>click</text></a></svg>`},
		{"xml_stylesheet_pi", `<?xml-stylesheet type="text/xsl" href="https://evil.example/x.xsl"?><svg xmlns="http://www.w3.org/2000/svg"/>`},
		{"doctype_entity", `<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><svg xmlns="http://www.w3.org/2000/svg"><text>&xxe;</text></svg>`},
		{"style_import", `<svg xmlns="http://www.w3.org/2000/svg"><style>@import url("https://evil.example/a.css");</style></svg>`},
		{"style_import_xml_comment_split", `<svg xmlns="http://www.w3.org/2000/svg"><style>@imp<!-- -->ort url("https://evil.example/a.css");</style></svg>`},
		{"style_import_css_comment_split", `<svg xmlns="http://www.w3.org/2000/svg"><style>@imp/*x*/ort url("https://evil.example/a.css");</style></svg>`},
		{"style_css_backslash_escape", `<svg xmlns="http://www.w3.org/2000/svg"><style>@\69 mport "x";</style></svg>`},
		{"style_attr_external_url", `<svg xmlns="http://www.w3.org/2000/svg"><rect style="fill: url(https://evil.example/track.svg#a)"/></svg>`},
		{"fill_attr_external_url", `<svg xmlns="http://www.w3.org/2000/svg"><rect fill="url(https://evil.example/g#a)"/></svg>`},
		{"malformed_xml", `<svg xmlns="http://www.w3.org/2000/svg"><unclosed>`},
		{"non_svg_root", `<html><body/></html>`},
		{"empty_payload", `   `},
		{"nul_byte", "<svg xmlns=\"http://www.w3.org/2000/svg\">\x00</svg>"},
	}

	for _, tc := range malicious {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if err := ValidateSVG([]byte(tc.svg)); err == nil {
				t.Fatalf("expected malicious SVG %q to be rejected, but ValidateSVG returned nil", tc.name)
			}
		})
	}

	benign := []struct {
		name string
		svg  string
	}{
		{"simple_shapes", `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 40"><rect x="1" y="1" width="98" height="38" fill="#fff"/><circle cx="20" cy="20" r="10"/><path d="M10 10h20"/><text x="40" y="25">Hello</text></svg>`},
		{"rich_static_svg", `<?xml version="1.0" encoding="UTF-8"?>
<!-- decorative icon -->
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 64 64" data-name="Layer 1">
  <defs>
    <linearGradient id="g1" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="#0f766e"/>
      <stop offset="100%" stop-color="#14b8a6"/>
    </linearGradient>
    <clipPath id="c1"><rect x="0" y="0" width="64" height="64" rx="8"/></clipPath>
    <filter id="blur1"><feGaussianBlur stdDeviation="2"/></filter>
    <path id="p1" d="M8 8h48v48H8z"/>
  </defs>
  <style>.cls-1 { fill: url(#g1); stroke: #0f766e; }</style>
  <g clip-path="url(#c1)" filter="url(#blur1)">
    <use href="#p1" class="cls-1"/>
    <use xlink:href="#p1" style="fill:#0f766e;opacity:0.9"/>
  </g>
</svg>`},
	}

	for _, tc := range benign {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			if err := ValidateSVG([]byte(tc.svg)); err != nil {
				t.Fatalf("expected benign SVG %q to be accepted, got error: %v", tc.name, err)
			}
		})
	}

	// Validate real repo SVGs when present.
	for _, pattern := range []string{
		filepath.Join("..", "..", "site", "media_lib", "*", "*.svg"),
		filepath.Join("..", "..", "starters", "*", "static", "*.svg"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %q: %v", pattern, err)
		}
		for _, match := range matches {
			raw, err := os.ReadFile(match)
			if err != nil {
				t.Fatalf("read %s: %v", match, err)
			}
			if err := ValidateSVG(raw); err != nil {
				t.Fatalf("expected repo SVG %s to pass ValidateSVG, got error: %v", match, err)
			}
		}
	}
}

func TestDeployProxyConfigsSandboxMediaLibCSP(t *testing.T) {
	const wantSandboxCSP = `default-src 'none'; style-src 'unsafe-inline'; sandbox`

	proxyFiles := []string{
		filepath.Join("..", "..", "deploy", "nginx.live.conf"),
		filepath.Join("..", "..", "deploy", "nginx.live.compose.conf"),
		filepath.Join("..", "..", "deploy", "nginx.draft.conf"),
		filepath.Join("..", "..", "deploy", "nginx.draft.compose.conf"),
		filepath.Join("..", "..", "deploy", "Caddyfile.live"),
		filepath.Join("..", "..", "deploy", "Caddyfile.draft"),
		filepath.Join("..", "..", "deploy", "haproxy.live.cfg"),
		filepath.Join("..", "..", "deploy", "haproxy.draft.cfg"),
	}

	for _, file := range proxyFiles {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		content := string(raw)
		if !strings.Contains(content, "/static/media_lib/") {
			t.Fatalf("%s must configure /static/media_lib/ explicitly", file)
		}
		if !strings.Contains(content, wantSandboxCSP) {
			t.Fatalf("%s must enforce sandboxed CSP %q for /static/media_lib/", file, wantSandboxCSP)
		}

		if strings.Contains(filepath.Base(file), "nginx.") {
			start := strings.Index(content, "location /static/media_lib/")
			if start < 0 {
				t.Fatalf("%s missing location /static/media_lib/ block", file)
			}
			block := content[start:]
			end := strings.IndexByte(block, '}')
			if end < 0 {
				t.Fatalf("%s unclosed location /static/media_lib/ block", file)
			}
			block = block[:end+1]
			var activeLines []string
			for _, line := range strings.Split(block, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "#") {
					continue
				}
				activeLines = append(activeLines, trimmed)
			}
			active := strings.Join(activeLines, "\n")
			if strings.Contains(active, "security-headers.conf") {
				t.Fatalf("%s location /static/media_lib/ must not include security-headers.conf", file)
			}
			if strings.Contains(active, "script-src") {
				t.Fatalf("%s location /static/media_lib/ must not contain script-src", file)
			}
		}
	}
}
