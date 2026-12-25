package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"gopkg.in/yaml.v3"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
)

// ResponsiveWidths defines the target WebP widths (including 200w/400w for avatars/cards/mobile and 768w–2560w for responsive hero/content preloads).
var ResponsiveWidths = []int{64, 200, 400, 768, 1000, 1920, 2560}

const defaultWebPQuality = 82

var (
	nonSlugChars       = regexp.MustCompile(`[^a-z0-9]+`)
	svgFragmentIDRegex = regexp.MustCompile(`^#[A-Za-z0-9_.:-]+$`)
	svgURLOpenRegex    = regexp.MustCompile(`(?is)url\s*\(`)
	svgCSSCommentRegex = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

const (
	maxImageDimension = 20000
	maxImagePixels    = 100_000_000
	maxMediaWidth     = 8192
	maxSVGDepth       = 128
)

var allowedSVGElements = map[string]bool{
	// Structure & metadata
	"svg":      true,
	"g":        true,
	"defs":     true,
	"symbol":   true,
	"use":      true,
	"switch":   true,
	"title":    true,
	"desc":     true,
	"metadata": true,
	"view":     true,
	// Shapes
	"path":     true,
	"circle":   true,
	"ellipse":  true,
	"rect":     true,
	"line":     true,
	"polyline": true,
	"polygon":  true,
	// Text
	"text":     true,
	"tspan":    true,
	"textpath": true,
	// Paint servers, clipping, masking, markers
	"lineargradient": true,
	"radialgradient": true,
	"stop":           true,
	"pattern":        true,
	"clippath":       true,
	"mask":           true,
	"marker":         true,
	// Styling (validated strictly)
	"style": true,
	// Graphical filters (no feImage)
	"filter":              true,
	"feblend":             true,
	"fecolormatrix":       true,
	"fecomponenttransfer": true,
	"fecomposite":         true,
	"feconvolvematrix":    true,
	"fediffuselighting":   true,
	"fedisplacementmap":   true,
	"fedistantlight":      true,
	"fedropshadow":        true,
	"feflood":             true,
	"fefunca":             true,
	"fefuncb":             true,
	"fefuncg":             true,
	"fefuncr":             true,
	"fegaussianblur":      true,
	"femerge":             true,
	"femergenode":         true,
	"femorphology":        true,
	"feoffset":            true,
	"fepointlight":        true,
	"fespecularlighting":  true,
	"fespotlight":         true,
	"fetile":              true,
	"feturbulence":        true,
}

var blockedSVGAttrs = map[string]bool{
	"src":        true,
	"srcdoc":     true,
	"action":     true,
	"formaction": true,
	"data":       true,
	"codebase":   true,
	"dynsrc":     true,
	"lowsrc":     true,
	"ping":       true,
	"poster":     true,
	"background": true,
}

// ValidateSVG parses data as strict XML and enforces an allowlist of safe static SVG elements,
// namespaces, attributes, fragment-only references, and restricted inline CSS.
func ValidateSVG(data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("media: empty SVG upload")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("media: unsafe SVG content (NUL byte not allowed)")
	}

	dec := xml.NewDecoder(bytes.NewReader(data))
	var (
		seenRoot   bool
		depth      int
		styleDepth int
		styleBuf   strings.Builder
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("media: invalid SVG XML: %w", err)
		}

		switch t := tok.(type) {
		case xml.Directive:
			return fmt.Errorf("media: unsafe SVG content (XML directives not allowed)")
		case xml.ProcInst:
			if !strings.EqualFold(t.Target, "xml") {
				return fmt.Errorf("media: unsafe SVG content (processing instruction %q not allowed)", t.Target)
			}
		case xml.StartElement:
			depth++
			if depth > maxSVGDepth {
				return fmt.Errorf("media: unsafe SVG content (nesting depth exceeds %d)", maxSVGDepth)
			}
			local := strings.ToLower(strings.TrimSpace(t.Name.Local))
			space := strings.ToLower(strings.TrimSpace(t.Name.Space))
			if !seenRoot {
				if local != "svg" {
					return fmt.Errorf("media: invalid SVG (root element must be <svg>, got <%s>)", t.Name.Local)
				}
				seenRoot = true
			}
			if space != "" && space != "http://www.w3.org/2000/svg" {
				return fmt.Errorf("media: unsafe SVG namespace %q on <%s> not allowed", t.Name.Space, t.Name.Local)
			}
			if !allowedSVGElements[local] {
				return fmt.Errorf("media: unsafe SVG element <%s> not allowed", t.Name.Local)
			}
			for _, attr := range t.Attr {
				if err := validateSVGAttr(attr); err != nil {
					return err
				}
			}
			if local == "style" {
				if styleDepth == 0 {
					styleBuf.Reset()
				}
				styleDepth++
			}
		case xml.CharData:
			if styleDepth > 0 {
				styleBuf.Write(t)
			}
		case xml.EndElement:
			if depth > 0 {
				depth--
			}
			if strings.ToLower(strings.TrimSpace(t.Name.Local)) == "style" && styleDepth > 0 {
				styleDepth--
				if styleDepth == 0 {
					if err := validateSVGCSS(styleBuf.String()); err != nil {
						return err
					}
					styleBuf.Reset()
				}
			}
		}
	}

	if !seenRoot {
		return fmt.Errorf("media: invalid SVG (missing <svg> root element)")
	}
	return nil
}

func validateSVGAttr(attr xml.Attr) error {
	attrLocal := strings.ToLower(strings.TrimSpace(attr.Name.Local))
	attrSpace := strings.ToLower(strings.TrimSpace(attr.Name.Space))

	if attrLocal == "xmlns" || attrSpace == "xmlns" {
		low := strings.ToLower(strings.TrimSpace(attr.Value))
		for _, bad := range []string{"xhtml", "javascript:", "vbscript:", "data:"} {
			if strings.Contains(low, bad) {
				return fmt.Errorf("media: unsafe SVG content (disallowed xmlns %q)", attr.Value)
			}
		}
		return nil
	}
	if strings.HasPrefix(attrLocal, "on") {
		return fmt.Errorf("media: unsafe SVG content (event handler attribute %q not allowed)", attr.Name.Local)
	}
	if blockedSVGAttrs[attrLocal] {
		return fmt.Errorf("media: unsafe SVG content (attribute %q not allowed)", attr.Name.Local)
	}
	if attrLocal == "href" {
		if !svgFragmentIDRegex.MatchString(strings.TrimSpace(attr.Value)) {
			return fmt.Errorf("media: unsafe SVG content (href %q must be a same-document #fragment)", attr.Value)
		}
		return nil
	}
	if attrLocal == "style" {
		return validateSVGCSS(attr.Value)
	}
	return validateSVGAttrValue(attr.Value)
}

func compactLowerNoCtrl(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func validateSVGURLRefs(s string) error {
	for _, idx := range svgURLOpenRegex.FindAllStringIndex(s, -1) {
		rest := s[idx[1]:]
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return fmt.Errorf("media: unsafe SVG content (unclosed url() reference)")
		}
		inner := strings.TrimSpace(rest[:end])
		if len(inner) >= 2 && ((inner[0] == '\'' && inner[len(inner)-1] == '\'') || (inner[0] == '"' && inner[len(inner)-1] == '"')) {
			inner = strings.TrimSpace(inner[1 : len(inner)-1])
		}
		if !svgFragmentIDRegex.MatchString(inner) {
			return fmt.Errorf("media: unsafe SVG content (url(%s) must reference a local #fragment)", inner)
		}
	}
	return nil
}

func validateSVGCSS(css string) error {
	if strings.Contains(css, `\`) {
		return fmt.Errorf("media: unsafe SVG content (CSS escapes not allowed)")
	}
	stripped := svgCSSCommentRegex.ReplaceAllString(css, "")
	if strings.Contains(stripped, "/*") {
		return fmt.Errorf("media: unsafe SVG content (unclosed CSS comment)")
	}
	compact := compactLowerNoCtrl(stripped)
	for _, needle := range []string{
		"@import",
		"expression(",
		"-moz-binding",
		"behavior:",
		"javascript:",
		"vbscript:",
		"data:",
		"image-set(",
		"<script",
		"</style",
	} {
		if strings.Contains(compact, needle) {
			return fmt.Errorf("media: unsafe SVG content (CSS construct %q not allowed)", needle)
		}
	}
	return validateSVGURLRefs(stripped)
}

func validateSVGAttrValue(val string) error {
	compact := compactLowerNoCtrl(val)
	for _, needle := range []string{
		"javascript:",
		"vbscript:",
		"data:text/html",
		"data:image/svg",
		"data:application/",
		"expression(",
	} {
		if strings.Contains(compact, needle) {
			return fmt.Errorf("media: unsafe SVG content (value containing %q not allowed)", needle)
		}
	}
	return validateSVGURLRefs(val)
}

func isValidWebPHeader(data []byte) bool {
	if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "webp" {
		return false
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return false
	}
	return true
}

// validateDocumentMagicBytes verifies file content signatures match the allowlisted extension.
func validateDocumentMagicBytes(ext string, data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("media: empty file upload")
	}
	switch ext {
	case ".svg":
		return ValidateSVG(data)
	case ".pdf":
		head := data
		if len(head) > 16 {
			head = head[:16]
		}
		head = bytes.TrimPrefix(head, []byte("\xEF\xBB\xBF"))
		head = bytes.TrimLeft(head, " \t\r\n")
		if !bytes.HasPrefix(head, []byte("%PDF-")) {
			return fmt.Errorf("media: invalid PDF signature")
		}
	case ".zip", ".docx", ".xlsx", ".pptx", ".odt", ".ods", ".odp":
		if len(data) < 4 ||
			!(bytes.Equal(data[:4], []byte("PK\x03\x04")) ||
				bytes.Equal(data[:4], []byte("PK\x05\x06")) ||
				bytes.Equal(data[:4], []byte("PK\x07\x08"))) {
			return fmt.Errorf("media: invalid ZIP/OOXML signature for %s", ext)
		}
	case ".doc", ".xls", ".ppt":
		ole2 := []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}
		if len(data) < len(ole2) || !bytes.Equal(data[:len(ole2)], ole2) {
			return fmt.Errorf("media: invalid OLE2 signature for %s", ext)
		}
	case ".rtf":
		head := bytes.TrimLeft(data, " \t\r\n")
		if !bytes.HasPrefix(head, []byte(`{\rtf`)) {
			return fmt.Errorf("media: invalid RTF signature")
		}
	case ".mp3":
		isID3 := len(data) >= 3 && bytes.Equal(data[:3], []byte("ID3"))
		isMPEG := len(data) >= 2 && data[0] == 0xFF && (data[1]&0xE0) == 0xE0
		if !isID3 && !isMPEG {
			return fmt.Errorf("media: invalid MP3 signature")
		}
	case ".wav":
		if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WAVE")) {
			return fmt.Errorf("media: invalid WAV signature")
		}
	case ".mp4":
		if len(data) < 8 || !bytes.Equal(data[4:8], []byte("ftyp")) {
			return fmt.Errorf("media: invalid MP4 signature")
		}
	case ".webm":
		ebml := []byte{0x1A, 0x45, 0xDF, 0xA3}
		if len(data) < len(ebml) || !bytes.Equal(data[:len(ebml)], ebml) {
			return fmt.Errorf("media: invalid WebM signature")
		}
	case ".txt", ".csv":
		if bytes.IndexByte(data, 0) >= 0 {
			return fmt.Errorf("media: NUL byte not allowed in %s upload", ext)
		}
		head := data
		if len(head) > 512 {
			head = head[:512]
		}
		lowHead := strings.ToLower(strings.TrimLeft(string(bytes.TrimPrefix(head, []byte("\xEF\xBB\xBF"))), " \t\r\n"))
		for _, prefix := range []string{"<!doctype", "<html", "<script", "<svg"} {
			if strings.HasPrefix(lowHead, prefix) {
				return fmt.Errorf("media: markup content not allowed in %s upload", ext)
			}
		}
	}
	return nil
}

// MediaItem represents an uploaded media asset (responsive WebP image or document/file).
type MediaItem struct {
	Base        string `json:"base" yaml:"base"`
	URL         string `json:"url,omitempty" yaml:"url,omitempty"`
	Kind        string `json:"kind,omitempty" yaml:"kind,omitempty"` // "image" (default) or "file"
	Filename    string `json:"filename,omitempty" yaml:"filename,omitempty"`
	MimeType    string `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
	Size        int64  `json:"size,omitempty" yaml:"size,omitempty"`
	Widths      []int  `json:"widths,omitempty" yaml:"widths,omitempty"`
	Title       string `json:"title,omitempty" yaml:"title,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Alt         string `json:"alt" yaml:"alt"`
	Credit      string `json:"credit,omitempty" yaml:"credit,omitempty"`
	Slug        string `json:"slug" yaml:"slug"`
	CreatedAt   string `json:"created_at" yaml:"created_at"`
}

// EffectiveKind returns "file" for document/non-image items and "image" for images.
func (m MediaItem) EffectiveKind() string {
	if m.Kind == "file" || (len(m.Widths) == 0 && m.URL != "") {
		return "file"
	}
	return "image"
}

// AllowedDocumentExts defines safe non-image extensions accepted by the Media Library.
var AllowedDocumentExts = map[string]string{
	".pdf":  "application/pdf",
	".doc":  "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls":  "application/vnd.ms-excel",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt":  "application/vnd.ms-powerpoint",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".odt":  "application/vnd.oasis.opendocument.text",
	".ods":  "application/vnd.oasis.opendocument.spreadsheet",
	".odp":  "application/vnd.oasis.opendocument.presentation",
	".txt":  "text/plain; charset=utf-8",
	".csv":  "text/csv; charset=utf-8",
	".rtf":  "application/rtf",
	".zip":  "application/zip",
	".svg":  "image/svg+xml",
	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".mp4":  "video/mp4",
	".webm": "video/webm",
}

// IsAllowedDocumentFilename returns true and the normalized MIME type when filename has an allowed document/media extension.
func IsAllowedDocumentFilename(filename string) (bool, string) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	ct, ok := AllowedDocumentExts[ext]
	return ok, ct
}

// PrepareFileBatch validates a non-image document/file upload and prepares its MediaItem and Git BatchFile.
func PrepareFileBatch(slug, alt, origFilename, _ string, data []byte) (*MediaItem, []gitstore.BatchFile, error) {
	if len(data) == 0 {
		return nil, nil, fmt.Errorf("media: empty file upload")
	}
	ok, defaultMIME := IsAllowedDocumentFilename(origFilename)
	if !ok {
		return nil, nil, fmt.Errorf("media: unsupported file type %q", filepath.Ext(origFilename))
	}
	ext := strings.ToLower(filepath.Ext(origFilename))
	if err := validateDocumentMagicBytes(ext, data); err != nil {
		return nil, nil, err
	}
	baseName := strings.TrimSuffix(filepath.Base(origFilename), filepath.Ext(origFilename))
	cleanSlug := Slugify(slug)
	if strings.TrimSpace(slug) == "" {
		cleanSlug = Slugify(baseName)
	}
	safeFilename := cleanSlug + ext

	sum := sha256.Sum256(data)
	hash8 := hex.EncodeToString(sum[:])[:8]
	folderSlug := fmt.Sprintf("%s-%s", cleanSlug, hash8)
	repoPath := fmt.Sprintf("site/media_lib/%s/%s", folderSlug, safeFilename)
	publicBase := fmt.Sprintf("/static/media_lib/%s", folderSlug)
	publicURL := fmt.Sprintf("/static/media_lib/%s/%s", folderSlug, safeFilename)

	// Always enforce server-derived MIME type from extension allowlist; never trust client headers.
	mimeType := defaultMIME
	if strings.TrimSpace(alt) == "" {
		alt = baseName
	}

	item := &MediaItem{
		Base:      publicBase,
		URL:       publicURL,
		Kind:      "file",
		Filename:  safeFilename,
		MimeType:  mimeType,
		Size:      int64(len(data)),
		Alt:       alt,
		Slug:      cleanSlug,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	files := []gitstore.BatchFile{
		{
			Path:    repoPath,
			Content: data,
		},
	}
	return item, files, nil
}

func safeFolderSlugFromBase(base string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if trimmed == "" {
		return "", fmt.Errorf("media: invalid asset base %q", base)
	}
	folderSlug := path.Base(trimmed)
	if folderSlug == "" || folderSlug == "." || folderSlug == ".." || strings.ContainsAny(folderSlug, `/\`) {
		return "", fmt.Errorf("media: invalid asset folder slug %q", base)
	}
	return folderSlug, nil
}

// PrepareReplaceFileBatch validates a replacement document/file and overwrites the existing
// asset path in place, keeping Base, URL, Filename, Slug, and metadata intact.
func PrepareReplaceFileBatch(existing MediaItem, origFilename string, data []byte) (*MediaItem, []gitstore.BatchFile, error) {
	if len(data) == 0 {
		return nil, nil, fmt.Errorf("media: empty file upload")
	}
	folderSlug, err := safeFolderSlugFromBase(existing.Base)
	if err != nil {
		return nil, nil, err
	}
	ok, defaultMIME := IsAllowedDocumentFilename(origFilename)
	if !ok {
		return nil, nil, fmt.Errorf("media: unsupported file type %q", filepath.Ext(origFilename))
	}
	newExt := strings.ToLower(filepath.Ext(strings.TrimSpace(origFilename)))
	if err := validateDocumentMagicBytes(newExt, data); err != nil {
		return nil, nil, err
	}

	targetFilename := strings.TrimSpace(existing.Filename)
	if targetFilename == "" && existing.URL != "" {
		targetFilename = path.Base(strings.TrimSpace(existing.URL))
	}
	if targetFilename == "" {
		targetFilename = Slugify(existing.Slug) + newExt
	} else {
		existingExt := strings.ToLower(path.Ext(targetFilename))
		if existingExt != "" && existingExt != newExt {
			return nil, nil, fmt.Errorf("media: extension mismatch: expected %s to overwrite %s", existingExt, targetFilename)
		}
		if existingExt == "" {
			targetFilename = Slugify(existing.Slug) + newExt
		}
	}

	publicBase := strings.TrimRight(strings.TrimSpace(existing.Base), "/")
	publicURL := publicBase + "/" + targetFilename
	repoPath := fmt.Sprintf("site/media_lib/%s/%s", folderSlug, targetFilename)

	updated := existing
	updated.Base = publicBase
	updated.URL = publicURL
	updated.Kind = "file"
	updated.Filename = targetFilename
	updated.MimeType = defaultMIME
	updated.Size = int64(len(data))
	updated.Widths = nil
	updated.CreatedAt = time.Now().UTC().Format(time.RFC3339)

	files := []gitstore.BatchFile{
		{
			Path:    repoPath,
			Content: data,
		},
	}
	return &updated, files, nil
}

// DefaultSrc returns the best default thumbnail URL (preferring 768w, 400w, or 800w).
func (m *MediaItem) DefaultSrc() string {
	if m == nil || m.Base == "" || len(m.Widths) == 0 {
		return ""
	}
	base := strings.TrimRight(m.Base, "/")
	for _, pref := range []int{768, 400, 800, 1000} {
		for _, w := range m.Widths {
			if w == pref {
				return fmt.Sprintf("%s/%dw.webp", base, w)
			}
		}
	}
	return fmt.Sprintf("%s/%dw.webp", base, m.Widths[len(m.Widths)-1])
}

// ProcessResult contains the generated ImageAsset metadata and batch commit files.
type ProcessResult struct {
	Asset content.ImageAsset
	Files []gitstore.BatchFile
}

// Slugify converts an arbitrary filename or label into a safe lowercase URL slug.
func Slugify(input string) string {
	s := strings.ToLower(strings.TrimSpace(input))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = nonSlugChars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "image"
	}
	return s
}

// VariantFile represents a pre-converted WebP variant received from the client.
type VariantFile struct {
	Width   int
	Content []byte
}

func prepareVariantBatchFiles(folderSlug string, variants []VariantFile) ([]int, []gitstore.BatchFile, error) {
	if len(variants) == 0 {
		return nil, nil, fmt.Errorf("media: no variants provided")
	}
	repoDir := fmt.Sprintf("site/media_lib/%s", folderSlug)
	widths := make([]int, 0, len(variants))
	files := make([]gitstore.BatchFile, 0, len(variants))
	seenWidth := make(map[int]bool, len(variants))

	for _, v := range variants {
		if v.Width <= 0 || v.Width > maxMediaWidth {
			return nil, nil, fmt.Errorf("media: invalid variant width %d", v.Width)
		}
		if len(v.Content) == 0 || !isValidWebPHeader(v.Content) {
			return nil, nil, fmt.Errorf("media: invalid WebP payload for %dw variant", v.Width)
		}
		if seenWidth[v.Width] {
			continue
		}
		seenWidth[v.Width] = true
		widths = append(widths, v.Width)
		files = append(files, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%dw.webp", repoDir, v.Width),
			Content: v.Content,
		})
	}
	sort.Ints(widths)

	if len(widths) == 0 {
		return nil, nil, fmt.Errorf("media: no valid variants with content found")
	}
	return widths, files, nil
}

// PrepareMediaBatch constructs a MediaItem and Git batch files from client-side WebP variants.
func PrepareMediaBatch(slug, alt string, rawHashBytes []byte, variants []VariantFile) (*MediaItem, []gitstore.BatchFile, error) {
	if len(variants) == 0 {
		return nil, nil, fmt.Errorf("media: no variants provided")
	}

	cleanSlug := Slugify(slug)
	sum := sha256.Sum256(rawHashBytes)
	hash8 := hex.EncodeToString(sum[:])[:8]
	folderSlug := fmt.Sprintf("%s-%s", cleanSlug, hash8)
	publicBase := fmt.Sprintf("/static/media_lib/%s", folderSlug)

	widths, files, err := prepareVariantBatchFiles(folderSlug, variants)
	if err != nil {
		return nil, nil, err
	}

	item := &MediaItem{
		Base:      publicBase,
		Widths:    widths,
		Alt:       alt,
		Slug:      cleanSlug,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	return item, files, nil
}

// PrepareReplaceMediaBatch prepares responsive WebP variant files inside existing.Base's folder,
// preserving Base, Slug, Title, Description, Alt, and Credit while updating Widths and CreatedAt.
func PrepareReplaceMediaBatch(existing MediaItem, variants []VariantFile) (*MediaItem, []gitstore.BatchFile, error) {
	folderSlug, err := safeFolderSlugFromBase(existing.Base)
	if err != nil {
		return nil, nil, err
	}
	widths, files, err := prepareVariantBatchFiles(folderSlug, variants)
	if err != nil {
		return nil, nil, err
	}

	updated := existing
	updated.Base = strings.TrimRight(strings.TrimSpace(existing.Base), "/")
	updated.Widths = widths
	updated.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	return &updated, files, nil
}

func encodeImageVariants(raw []byte) ([]int, []VariantFile, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("media: decode image header: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, nil, fmt.Errorf("media: image dimensions %dx%d exceed safe limits", cfg.Width, cfg.Height)
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("media: decode image: %w", err)
	}

	bounds := src.Bounds()
	srcW := bounds.Dx()
	srcH := bounds.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, nil, fmt.Errorf("media: invalid image dimensions %dx%d", srcW, srcH)
	}

	targetWidths := make([]int, 0, len(ResponsiveWidths)+1)
	for _, w := range ResponsiveWidths {
		if w <= srcW {
			targetWidths = append(targetWidths, w)
		}
	}
	if len(targetWidths) == 0 {
		targetWidths = append(targetWidths, srcW)
	} else if maxW := targetWidths[len(targetWidths)-1]; maxW < 768 && srcW > maxW {
		// Preserve native resolution (without upscaling) when source image is between 65px and 767px
		// so medium photos/screenshots are never degraded to a blurry 64w-only thumbnail.
		targetWidths = append(targetWidths, srcW)
	}

	variants := make([]VariantFile, 0, len(targetWidths))
	for _, targetW := range targetWidths {
		targetH := max(1, (srcH*targetW)/srcW)
		dst := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)

		var buf bytes.Buffer
		if err := encodeWebP(&buf, dst); err != nil {
			return nil, nil, fmt.Errorf("media: encode webp %dw: %w", targetW, err)
		}

		variants = append(variants, VariantFile{
			Width:   targetW,
			Content: buf.Bytes(),
		})
	}
	return targetWidths, variants, nil
}

// ProcessImage decodes JPEG/PNG/WebP/GIF bytes, downscales to responsive widths,
// encodes each variant to WebP, and prepares batch files under site/media_lib/<slug>-<sha256_8>/.
func ProcessImage(raw []byte, slug, alt string) (*ProcessResult, error) {
	targetWidths, variants, err := encodeImageVariants(raw)
	if err != nil {
		return nil, err
	}

	sum := sha256.Sum256(raw)
	hash8 := hex.EncodeToString(sum[:])[:8]
	folderSlug := fmt.Sprintf("%s-%s", Slugify(slug), hash8)
	repoDir := fmt.Sprintf("site/media_lib/%s", folderSlug)
	publicBase := fmt.Sprintf("/static/media_lib/%s", folderSlug)

	files := make([]gitstore.BatchFile, 0, len(variants))
	for _, v := range variants {
		files = append(files, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%dw.webp", repoDir, v.Width),
			Content: v.Content,
		})
	}

	return &ProcessResult{
		Asset: content.ImageAsset{
			Base:   publicBase,
			Widths: targetWidths,
			Alt:    alt,
		},
		Files: files,
	}, nil
}

// ProcessImageInFolder decodes raw image bytes into responsive WebP variants and prepares
// replacement batch files inside existing.Base's folder, preserving metadata.
func ProcessImageInFolder(raw []byte, existing MediaItem) (*MediaItem, []VariantFile, []gitstore.BatchFile, error) {
	_, variants, err := encodeImageVariants(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	updated, files, err := PrepareReplaceMediaBatch(existing, variants)
	if err != nil {
		return nil, nil, nil, err
	}
	return updated, variants, files, nil
}

// LoadOrScanMedia loads media metadata from content/media.yaml and discovers any uploaded
// image folders on disk in mediaDir (e.g. ./media_lib).
func LoadOrScanMedia(mediaDir, contentDir string) ([]MediaItem, error) {
	itemsMap := make(map[string]MediaItem)

	// 1. Try reading content/media.yaml
	manifestPath := filepath.Join(contentDir, "media.yaml")
	if data, err := os.ReadFile(manifestPath); err == nil {
		var list []MediaItem
		if err := yaml.Unmarshal(data, &list); err == nil {
			for _, item := range list {
				if item.Base != "" {
					itemsMap[item.Base] = item
				}
			}
		}
	}

	// 2. Discover from mediaDir (e.g. ./media_lib)
	entries, err := os.ReadDir(mediaDir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			folderName := entry.Name()
			base := "/static/media_lib/" + folderName

			subEntries, err := os.ReadDir(filepath.Join(mediaDir, folderName))
			if err != nil {
				continue
			}

			var widths []int
			for _, se := range subEntries {
				if se.IsDir() {
					continue
				}
				name := se.Name()
				if strings.HasSuffix(name, "w.webp") {
					wStr := strings.TrimSuffix(name, "w.webp")
					if w, err := strconv.Atoi(wStr); err == nil && w > 0 {
						widths = append(widths, w)
					}
				}
			}
			sort.Ints(widths)

			if len(widths) > 0 {
				existing, exists := itemsMap[base]
				if exists {
					if len(existing.Widths) == 0 {
						existing.Widths = widths
						itemsMap[base] = existing
					}
				} else {
					slug := folderName
					if idx := strings.LastIndex(folderName, "-"); idx > 0 {
						slug = folderName[:idx]
					}
					itemsMap[base] = MediaItem{
						Base:      base,
						Widths:    widths,
						Slug:      slug,
						Alt:       slug,
						CreatedAt: time.Now().UTC().Format(time.RFC3339),
					}
				}
			}
		}
	}

	result := make([]MediaItem, 0, len(itemsMap))
	for _, it := range itemsMap {
		result = append(result, it)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt > result[j].CreatedAt || (result[i].CreatedAt == result[j].CreatedAt && result[i].Base < result[j].Base)
	})

	return result, nil
}

// PaginatedMedia represents a server-side paginated response for GET /api/media.
type PaginatedMedia struct {
	Items      []MediaItem `json:"items"`
	Page       int         `json:"page"`
	Limit      int         `json:"limit"`
	Total      int         `json:"total"`
	TotalPages int         `json:"total_pages"`
}

// ParseMediaManifest parses content/media.yaml bytes into a sorted slice of MediaItem.
func ParseMediaManifest(data []byte) ([]MediaItem, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return []MediaItem{}, nil
	}
	var items []MediaItem
	if err := yaml.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("media: parse manifest: %w", err)
	}
	sortMediaItems(items)
	return items, nil
}

// MarshalMediaManifest serializes MediaItems into YAML for content/media.yaml.
func MarshalMediaManifest(items []MediaItem) ([]byte, error) {
	sorted := make([]MediaItem, len(items))
	copy(sorted, items)
	sortMediaItems(sorted)
	return yaml.Marshal(sorted)
}

// UpsertMediaItem inserts or updates item by Base and returns a newly sorted slice.
func UpsertMediaItem(items []MediaItem, item MediaItem) []MediaItem {
	out := make([]MediaItem, 0, len(items)+1)
	replaced := false
	for _, existing := range items {
		if existing.Base == item.Base {
			out = append(out, item)
			replaced = true
		} else {
			out = append(out, existing)
		}
	}
	if !replaced {
		out = append([]MediaItem{item}, out...)
	}
	sortMediaItems(out)
	return out
}

// RemoveMediaItem removes the item matching base (or URL) and returns the remaining slice and removed item.
func RemoveMediaItem(items []MediaItem, targetBase string) ([]MediaItem, *MediaItem) {
	clean := strings.TrimRight(strings.TrimSpace(targetBase), "/")
	out := make([]MediaItem, 0, len(items))
	var removed *MediaItem
	for _, existing := range items {
		if strings.TrimRight(existing.Base, "/") == clean || (existing.URL != "" && strings.TrimRight(existing.URL, "/") == clean) {
			cp := existing
			removed = &cp
			continue
		}
		out = append(out, existing)
	}
	return out, removed
}

func sortMediaItems(items []MediaItem) {
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt > items[j].CreatedAt || (items[i].CreatedAt == items[j].CreatedAt && items[i].Base < items[j].Base)
	})
}

// PaginateMedia filters items by optional kind, query, or allowedBases set and slices the requested page.
func PaginateMedia(items []MediaItem, query, kind string, allowedBases map[string]bool, page, limit int) PaginatedMedia {
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 24
	}
	if limit > 100 {
		limit = 100
	}

	kFilter := strings.ToLower(strings.TrimSpace(kind))
	q := strings.ToLower(strings.TrimSpace(query))
	filtered := make([]MediaItem, 0, len(items))
	for _, it := range items {
		if kFilter == "image" || kFilter == "file" {
			if it.EffectiveKind() != kFilter {
				continue
			}
		}
		if allowedBases != nil {
			if !allowedBases[strings.TrimRight(it.Base, "/")] && !allowedBases[strings.TrimRight(it.URL, "/")] {
				continue
			}
		} else if q != "" {
			if !strings.Contains(strings.ToLower(it.Slug), q) &&
				!strings.Contains(strings.ToLower(it.Alt), q) &&
				!strings.Contains(strings.ToLower(it.Title), q) &&
				!strings.Contains(strings.ToLower(it.Description), q) &&
				!strings.Contains(strings.ToLower(it.Credit), q) &&
				!strings.Contains(strings.ToLower(it.Base), q) &&
				!strings.Contains(strings.ToLower(it.Filename), q) &&
				!strings.Contains(strings.ToLower(it.MimeType), q) {
				continue
			}
		}
		filtered = append(filtered, it)
	}

	total := len(filtered)
	totalPages := 1
	if total > 0 {
		totalPages = (total + limit - 1) / limit
	}
	if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * limit
	end := start + limit
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}

	pageItems := filtered[start:end]
	if pageItems == nil {
		pageItems = []MediaItem{}
	}

	return PaginatedMedia{
		Items:      pageItems,
		Page:       page,
		Limit:      limit,
		Total:      total,
		TotalPages: totalPages,
	}
}

// AppendMediaItem appends or updates a media item in content/media.yaml.
func AppendMediaItem(contentDir string, item MediaItem) error {
	manifestPath := filepath.Join(contentDir, "media.yaml")
	var items []MediaItem
	if data, err := os.ReadFile(manifestPath); err == nil {
		_ = yaml.Unmarshal(data, &items)
	}

	updated := false
	for i := range items {
		if items[i].Base == item.Base {
			items[i] = item
			updated = true
			break
		}
	}
	if !updated {
		items = append([]MediaItem{item}, items...)
	}

	out, err := yaml.Marshal(items)
	if err != nil {
		return err
	}
	return os.WriteFile(manifestPath, out, 0644)
}
