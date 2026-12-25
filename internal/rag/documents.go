package rag

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"buddha-cms/internal/content"
	"github.com/dslipak/pdf"
)

const (
	maxDocumentBytes     = 50 << 20        // 50 MiB safety cap per document
	maxChunksPerDocument = 150             // cap chunks per document to keep rag/index.json compact
	maxExtractDuration   = 5 * time.Second // per-document timeout so malformed PDFs never hang CI
)

var (
	pdfToTextOnce sync.Once
	pdfToTextPath string
)

func findPDFToText() string {
	pdfToTextOnce.Do(func() {
		if p, err := exec.LookPath("pdftotext"); err == nil {
			pdfToTextPath = p
		}
	})
	return pdfToTextPath
}

func extractPDFWithPoppler(filePath string, timeout time.Duration) (string, error) {
	bin := findPDFToText()
	if bin == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// #nosec G204 -- fixed pdftotext binary from PATH with '--' separating filePath
	cmd := exec.CommandContext(ctx, bin, "-q", "-enc", "UTF-8", "--", filePath, "-")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("pdftotext timed out after %s", timeout)
		}
		return "", fmt.Errorf("pdftotext: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return normalizeExtractedText(stdout.String()), nil
}

// indexableDocumentExts defines the media_lib document formats supported by the RAG indexer.
var indexableDocumentExts = map[string]bool{
	".pdf":  true,
	".docx": true,
	".xlsx": true,
	".pptx": true,
	".txt":  true,
	".csv":  true,
}

// IsIndexableDocument reports whether filename has a document extension supported by RAG indexing.
func IsIndexableDocument(filename string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	return indexableDocumentExts[ext]
}

// ExtractDocumentText reads filePath from disk and extracts its plain text for RAG indexing.
func ExtractDocumentText(filePath string) (string, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("rag: %s is a directory", filePath)
	}
	if info.Size() == 0 {
		return "", nil
	}
	if info.Size() > maxDocumentBytes {
		return "", fmt.Errorf("rag: document %s exceeds max size (%d bytes)", filepath.Base(filePath), maxDocumentBytes)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", err
	}
	return ExtractDocumentBytes(filepath.Ext(filePath), data)
}

// ExtractDocumentBytes extracts plain text from raw document bytes based on extension.
func ExtractDocumentBytes(ext string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".txt":
		return normalizeExtractedText(string(data)), nil
	case ".csv":
		return extractCSV(data), nil
	case ".docx":
		return extractDOCX(data)
	case ".xlsx":
		return extractXLSX(data)
	case ".pptx":
		return extractPPTX(data)
	case ".pdf":
		return extractPDF(data)
	default:
		return "", fmt.Errorf("rag: unsupported document extension %q", ext)
	}
}

const maxCSVRows = 50000

func extractCSV(data []byte) string {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	var sb strings.Builder
	rows := 0
	for rows < maxCSVRows && int64(sb.Len()) < maxDocUncompressedBytes {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			if rows == 0 {
				limited := data
				if int64(len(limited)) > maxDocUncompressedBytes {
					limited = limited[:maxDocUncompressedBytes]
				}
				return normalizeExtractedText(string(limited))
			}
			break
		}
		rows++
		var cells []string
		for _, c := range row {
			c = strings.TrimSpace(c)
			if c != "" {
				cells = append(cells, c)
			}
		}
		if len(cells) > 0 {
			line := strings.Join(cells, " ")
			if int64(sb.Len())+int64(len(line))+1 > maxDocUncompressedBytes {
				break
			}
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	return normalizeExtractedText(sb.String())
}

const (
	maxDocUncompressedBytes int64 = 16 << 20 // 16 MiB cumulative uncompressed cap per document
	maxDocZipEntries              = 200
	maxXLSXSharedStrings          = 100000
	maxPDFPages                   = 500
)

type limitedQuotaReader struct {
	r         io.Reader
	remaining *int64
}

func (l *limitedQuotaReader) Read(p []byte) (int, error) {
	if *l.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > *l.remaining {
		p = p[:*l.remaining]
	}
	n, err := l.r.Read(p)
	*l.remaining -= int64(n)
	return n, err
}

func extractDOCX(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("rag: open docx zip: %w", err)
	}
	var sb strings.Builder
	remaining := maxDocUncompressedBytes
	processed := 0
	for _, f := range zr.File {
		if processed >= maxDocZipEntries || remaining <= 0 {
			break
		}
		name := strings.ToLower(f.Name)
		if name == "word/document.xml" ||
			(strings.HasPrefix(name, "word/header") && strings.HasSuffix(name, ".xml")) ||
			(strings.HasPrefix(name, "word/footer") && strings.HasSuffix(name, ".xml")) {
			processed++
			rc, err := f.Open()
			if err != nil {
				continue
			}
			txt := extractWordXMLText(&limitedQuotaReader{r: rc, remaining: &remaining})
			_ = rc.Close()
			if txt != "" {
				sb.WriteString(txt)
				sb.WriteByte('\n')
			}
		}
	}
	return normalizeExtractedText(sb.String()), nil
}

func extractWordXMLText(r io.Reader) string {
	dec := xml.NewDecoder(r)
	var sb strings.Builder
	inText := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab", "br":
				sb.WriteByte(' ')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "tc":
				sb.WriteByte(' ')
			case "p":
				sb.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				sb.Write(t)
			}
		}
	}
	return sb.String()
}

func extractXLSX(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("rag: open xlsx zip: %w", err)
	}
	var sharedStrings []string
	var sheetFiles []*zip.File
	remaining := maxDocUncompressedBytes

	for _, f := range zr.File {
		name := strings.ToLower(f.Name)
		if name == "xl/sharedstrings.xml" {
			if rc, err := f.Open(); err == nil {
				sharedStrings = parseXLSXSharedStrings(&limitedQuotaReader{r: rc, remaining: &remaining})
				_ = rc.Close()
			}
		} else if strings.HasPrefix(name, "xl/worksheets/sheet") && strings.HasSuffix(name, ".xml") {
			sheetFiles = append(sheetFiles, f)
		}
	}
	sortZipFilesNumerically(sheetFiles)

	var sb strings.Builder
	for i, f := range sheetFiles {
		if i >= maxDocZipEntries || remaining <= 0 {
			break
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		txt := parseXLSXSheet(&limitedQuotaReader{r: rc, remaining: &remaining}, sharedStrings)
		_ = rc.Close()
		if txt != "" {
			sb.WriteString(txt)
			sb.WriteByte('\n')
		}
	}
	return normalizeExtractedText(sb.String()), nil
}

func parseXLSXSharedStrings(r io.Reader) []string {
	dec := xml.NewDecoder(r)
	var out []string
	var cur strings.Builder
	inSI := false
	inT := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				if inSI {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				out = append(out, cur.String())
				inSI = false
				if len(out) >= maxXLSXSharedStrings {
					return out
				}
			}
		case xml.CharData:
			if inSI && inT {
				cur.Write(t)
			}
		}
	}
	return out
}

func parseXLSXSheet(r io.Reader, sharedStrings []string) string {
	dec := xml.NewDecoder(r)
	var sb strings.Builder
	var rowCells []string
	var cellVal strings.Builder
	cellType := ""
	inV := false
	inInlineT := false

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				rowCells = rowCells[:0]
			case "c":
				cellType = ""
				cellVal.Reset()
				for _, attr := range t.Attr {
					if attr.Name.Local == "t" {
						cellType = attr.Value
						break
					}
				}
			case "v":
				inV = true
			case "t":
				if cellType == "inlineStr" {
					inInlineT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "t":
				inInlineT = false
			case "c":
				val := strings.TrimSpace(cellVal.String())
				if cellType == "s" && val != "" {
					if idx, err := strconv.Atoi(val); err == nil && idx >= 0 && idx < len(sharedStrings) {
						val = strings.TrimSpace(sharedStrings[idx])
					} else {
						val = ""
					}
				}
				if val != "" {
					rowCells = append(rowCells, val)
				}
			case "row":
				if len(rowCells) > 0 {
					sb.WriteString(strings.Join(rowCells, " "))
					sb.WriteByte('\n')
				}
			}
		case xml.CharData:
			if inV || inInlineT {
				cellVal.Write(t)
			}
		}
	}
	return sb.String()
}

func extractPPTX(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("rag: open pptx zip: %w", err)
	}
	var slideFiles []*zip.File
	var noteFiles []*zip.File
	for _, f := range zr.File {
		name := strings.ToLower(f.Name)
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") {
			slideFiles = append(slideFiles, f)
		} else if strings.HasPrefix(name, "ppt/notesslides/notesslide") && strings.HasSuffix(name, ".xml") {
			noteFiles = append(noteFiles, f)
		}
	}
	sortZipFilesNumerically(slideFiles)
	sortZipFilesNumerically(noteFiles)

	var sb strings.Builder
	remaining := maxDocUncompressedBytes
	for i, f := range append(slideFiles, noteFiles...) {
		if i >= maxDocZipEntries || remaining <= 0 {
			break
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		txt := extractDrawingXMLText(&limitedQuotaReader{r: rc, remaining: &remaining})
		_ = rc.Close()
		if txt != "" {
			sb.WriteString(txt)
			sb.WriteByte('\n')
		}
	}
	return normalizeExtractedText(sb.String()), nil
}

func extractDrawingXMLText(r io.Reader) string {
	dec := xml.NewDecoder(r)
	var sb strings.Builder
	inText := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "t" {
				inText = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				sb.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				sb.Write(t)
			}
		}
	}
	return sb.String()
}

func extractPDF(data []byte) (out string, retErr error) {
	defer func() {
		if r := recover(); r != nil {
			retErr = fmt.Errorf("rag: pdf parser panic: %v", r)
		}
	}()
	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("rag: open pdf: %w", err)
	}
	plain, err := reader.GetPlainText()
	if err == nil && plain != nil {
		raw, readErr := io.ReadAll(io.LimitReader(plain, maxDocUncompressedBytes))
		if readErr == nil && len(bytes.TrimSpace(raw)) > 0 {
			return normalizeExtractedText(string(raw)), nil
		}
	}
	// Fallback: iterate pages individually
	var sb strings.Builder
	numPages := reader.NumPage()
	if numPages > maxPDFPages {
		numPages = maxPDFPages
	}
	for i := 1; i <= numPages; i++ {
		if int64(sb.Len()) >= maxDocUncompressedBytes {
			break
		}
		p := reader.Page(i)
		if p.V.IsNull() {
			continue
		}
		txt, pErr := p.GetPlainText(nil)
		if pErr == nil && strings.TrimSpace(txt) != "" {
			sb.WriteString(txt)
			sb.WriteByte('\n')
		}
	}
	return normalizeExtractedText(sb.String()), nil
}

var digitsRe = regexp.MustCompile(`\d+`)

func sortZipFilesNumerically(files []*zip.File) {
	sort.Slice(files, func(i, j int) bool {
		ni := extractTrailingNumber(files[i].Name)
		nj := extractTrailingNumber(files[j].Name)
		if ni != nj {
			return ni < nj
		}
		return files[i].Name < files[j].Name
	})
}

func extractTrailingNumber(s string) int {
	matches := digitsRe.FindAllString(s, -1)
	if len(matches) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(matches[len(matches)-1])
	return n
}

func normalizeExtractedText(s string) string {
	// Strip control chars except newline/tab, collapse whitespace runs cleanly.
	var sb strings.Builder
	sb.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r == '\r' || r == '\n' {
			if !lastSpace && sb.Len() > 0 {
				sb.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace && sb.Len() > 0 {
				sb.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		sb.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(sb.String())
}

// mediaLibRefRe matches references to media_lib assets in Markdown, HTML, or frontmatter fields.
// Examples: /static/media_lib/report-a1b2c3d4/report.pdf, /media_lib/report.docx, https://cdn.../media_lib/a/b.xlsx
var mediaLibRefRe = regexp.MustCompile(`(?i)(?:/static)?/media_lib/([^\s"'()<>?#\\]+)`)

type referencedMediaDoc struct {
	RelPath      string
	DiskPath     string
	PublicURL    string
	Title        string
	Lang         string
	ReferencedBy []string
}

// collectReferencedMediaDocs scans published (non-noindex) entities in site for links/references
// to indexable documents in mediaDir and returns the deduplicated, sorted list of existing files.
func collectReferencedMediaDocs(site *content.SiteData, mediaDir string) []referencedMediaDoc {
	mediaDir = strings.TrimSpace(mediaDir)
	if site == nil || mediaDir == "" {
		return nil
	}
	absMediaDir, err := filepath.Abs(mediaDir)
	if err != nil {
		return nil
	}
	if info, err := os.Stat(absMediaDir); err != nil || !info.IsDir() {
		return nil
	}

	type docTracker struct {
		diskPath string
		langs    map[string]bool
		refBy    map[string]bool
	}
	tracked := make(map[string]*docTracker)

	recordFile := func(relPath, diskPath, lang, entityTitle string) {
		relPath = path.Clean("/" + strings.TrimPrefix(relPath, "/"))
		relPath = strings.TrimPrefix(relPath, "/")
		if relPath == "" || relPath == "." || !IsIndexableDocument(relPath) {
			return
		}
		dt, ok := tracked[relPath]
		if !ok {
			dt = &docTracker{
				diskPath: diskPath,
				langs:    make(map[string]bool),
				refBy:    make(map[string]bool),
			}
			tracked[relPath] = dt
		}
		if lang != "" {
			dt.langs[lang] = true
		}
		if t := strings.TrimSpace(entityTitle); t != "" {
			dt.refBy[t] = true
		}
	}

	resolveRef := func(rawRef, lang, entityTitle string) {
		rawRef = strings.TrimRight(rawRef, ".,;:")
		if unescaped, err := url.PathUnescape(rawRef); err == nil {
			rawRef = unescaped
		}
		cleaned := path.Clean("/" + strings.TrimPrefix(rawRef, "/"))
		cleaned = strings.TrimPrefix(cleaned, "/")
		if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
			return
		}
		candidate := filepath.Join(absMediaDir, filepath.FromSlash(cleaned))
		absCandidate, err := filepath.Abs(candidate)
		if err != nil {
			return
		}
		// Path traversal guard: must remain inside absMediaDir.
		relCheck, err := filepath.Rel(absMediaDir, absCandidate)
		if err != nil || strings.HasPrefix(relCheck, "..") {
			return
		}
		info, err := os.Stat(absCandidate)
		if err != nil {
			return
		}
		if !info.IsDir() {
			recordFile(cleaned, absCandidate, lang, entityTitle)
			return
		}
		// If the entity referenced the media folder base (e.g. /static/media_lib/brochure-a1b2c3d4),
		// index any supported document file directly inside that folder.
		entries, err := os.ReadDir(absCandidate)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if IsIndexableDocument(entry.Name()) {
				childRel := path.Join(cleaned, entry.Name())
				recordFile(childRel, filepath.Join(absCandidate, entry.Name()), lang, entityTitle)
			}
		}
	}

	scanText := func(text, lang, entityTitle string) {
		if text == "" || !strings.Contains(strings.ToLower(text), "media_lib/") {
			return
		}
		for _, m := range mediaLibRefRe.FindAllStringSubmatch(text, -1) {
			if len(m) >= 2 {
				resolveRef(m[1], lang, entityTitle)
			}
		}
	}

	var scanValue func(v any, lang, entityTitle string)
	scanValue = func(v any, lang, entityTitle string) {
		switch val := v.(type) {
		case string:
			scanText(val, lang, entityTitle)
		case []string:
			for _, s := range val {
				scanText(s, lang, entityTitle)
			}
		case []any:
			for _, item := range val {
				scanValue(item, lang, entityTitle)
			}
		case map[string]any:
			for _, item := range val {
				scanValue(item, lang, entityTitle)
			}
		case map[any]any:
			for _, item := range val {
				scanValue(item, lang, entityTitle)
			}
		}
	}

	for _, sc := range site.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		for _, e := range site.EntityLists[sc.Name] {
			if e == nil || e.SEO().NoIndex {
				continue
			}
			scanText(e.Markdown, e.Lang, e.Title)
			for _, v := range e.Fields {
				scanValue(v, e.Lang, e.Title)
			}
		}
	}

	if len(tracked) == 0 {
		return nil
	}

	keys := make([]string, 0, len(tracked))
	for k := range tracked {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	docs := make([]referencedMediaDoc, 0, len(keys))
	for _, relPath := range keys {
		dt := tracked[relPath]
		lang := ""
		if len(dt.langs) == 1 {
			for l := range dt.langs {
				lang = l
			}
		}
		refBy := make([]string, 0, len(dt.refBy))
		for title := range dt.refBy {
			refBy = append(refBy, title)
		}
		sort.Strings(refBy)
		if len(refBy) > 8 {
			refBy = refBy[:8]
		}
		docs = append(docs, referencedMediaDoc{
			RelPath:      relPath,
			DiskPath:     dt.diskPath,
			PublicURL:    "/static/media_lib/" + relPath,
			Title:        path.Base(relPath),
			Lang:         lang,
			ReferencedBy: refBy,
		})
	}
	return docs
}

// ExtractedDocument holds a referenced media_lib document and its extracted plain text.
type ExtractedDocument struct {
	RelPath      string
	PublicURL    string
	Title        string
	Lang         string
	ReferencedBy []string
	Text         string
}

// ExtractReferencedMediaDocs finds all supported media_lib documents referenced by non-noindex
// entities in site, extracts their plain text concurrently (with a per-document timeout),
// and returns the extracted documents along with the total extraction duration.
func ExtractReferencedMediaDocs(site *content.SiteData, mediaDir string) ([]ExtractedDocument, time.Duration) {
	start := time.Now()
	refs := collectReferencedMediaDocs(site, mediaDir)
	if len(refs) == 0 {
		return nil, time.Since(start)
	}

	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > len(refs) {
		workers = len(refs)
	}

	results := make([]*ExtractedDocument, len(refs))
	jobs := make(chan int, len(refs))
	for i := range refs {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				ref := refs[i]
				docStart := time.Now()
				text, err := extractDocumentTextWithTimeout(ref.DiskPath, maxExtractDuration)
				docElapsed := time.Since(docStart)
				if err != nil {
					log.Printf("rag: skip document %s (%s): %v", ref.RelPath, docElapsed.Round(time.Millisecond), err)
					continue
				}
				if docElapsed > 1*time.Second {
					log.Printf("rag: slow document %s extracted in %s", ref.RelPath, docElapsed.Round(time.Millisecond))
				}
				if text == "" {
					continue
				}
				results[i] = &ExtractedDocument{
					RelPath:      ref.RelPath,
					PublicURL:    ref.PublicURL,
					Title:        ref.Title,
					Lang:         ref.Lang,
					ReferencedBy: ref.ReferencedBy,
					Text:         text,
				}
			}
		}()
	}
	wg.Wait()

	out := make([]ExtractedDocument, 0, len(refs))
	for _, r := range results {
		if r != nil {
			out = append(out, *r)
		}
	}
	return out, time.Since(start)
}

func extractDocumentTextWithTimeout(filePath string, timeout time.Duration) (string, error) {
	if strings.EqualFold(filepath.Ext(filePath), ".pdf") && findPDFToText() != "" {
		info, err := os.Stat(filePath)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("rag: %s is a directory", filePath)
		}
		if info.Size() == 0 {
			return "", nil
		}
		if info.Size() > maxDocumentBytes {
			return "", fmt.Errorf("rag: document %s exceeds max size (%d bytes)", filepath.Base(filePath), maxDocumentBytes)
		}
		return extractPDFWithPoppler(filePath, timeout)
	}
	type res struct {
		text string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		t, err := ExtractDocumentText(filePath)
		ch <- res{text: t, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.text, r.err
	case <-timer.C:
		return "", fmt.Errorf("extraction timed out after %s", timeout)
	}
}

func indexReferencedMediaDocs(site *content.SiteData, mediaDir string, addChunk func(id, title, url, typ, lang, text, tokenText, boostText string)) {
	docs, elapsed := ExtractReferencedMediaDocs(site, mediaDir)
	if len(docs) > 0 {
		log.Printf("rag: extracted %d referenced media document(s) in %s", len(docs), elapsed.Round(time.Millisecond))
	}
	for _, doc := range docs {
		passages := splitIntoChunks(doc.Text, 220, 40)
		if len(passages) > maxChunksPerDocument {
			passages = passages[:maxChunksPerDocument]
		}
		docCtx := ""
		boost := doc.Title + " " + doc.Title
		if len(doc.ReferencedBy) > 0 {
			docCtx = fmt.Sprintf("[Document | Gerelateerd: %s]", strings.Join(doc.ReferencedBy, ", "))
			boost += " " + strings.Join(doc.ReferencedBy, " ")
		}
		for ci, passage := range passages {
			chunkText := passage
			if doc.Title != "" && !strings.HasPrefix(passage, doc.Title) {
				chunkText = doc.Title + ": " + passage
			}
			if docCtx != "" {
				chunkText = docCtx + " " + chunkText
			}
			addChunk(
				fmt.Sprintf("document:%s#%d", doc.RelPath, ci),
				doc.Title,
				doc.PublicURL,
				"document",
				doc.Lang,
				chunkText,
				chunkText,
				boost,
			)
		}
	}
}
