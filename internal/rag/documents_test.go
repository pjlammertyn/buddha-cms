package rag

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

// buildMinimalTestPDF constructs a valid single-page PDF 1.4 containing the given ASCII text.
func buildMinimalTestPDF(text string) []byte {
	escaped := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(text)
	stream := fmt.Sprintf("BT\n/F1 12 Tf\n72 720 Td\n(%s) Tj\nET\n", escaped)

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 6)

	writeObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 >>`)
	writeObj(3, `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>`)
	writeObj(4, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))
	writeObj(5, `<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`)

	xrefPos := buf.Len()
	buf.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefPos)
	return buf.Bytes()
}

func TestExtractDocumentBytesAllSupportedFormats(t *testing.T) {
	// 1. TXT
	txtOut, err := ExtractDocumentBytes(".txt", []byte("Bezoekuren afdeling cardiologie\nDagelijks 14:00 - 20:00"))
	if err != nil {
		t.Fatalf("extract txt: %v", err)
	}
	if !strings.Contains(txtOut, "cardiologie") || !strings.Contains(txtOut, "14:00") {
		t.Fatalf("unexpected txt output: %q", txtOut)
	}

	// 2. CSV
	csvOut, err := ExtractDocumentBytes(".csv", []byte("Afdeling,Telefoon\nSpoedgevallen,\"+1 555 0100\"\n"))
	if err != nil {
		t.Fatalf("extract csv: %v", err)
	}
	if !strings.Contains(csvOut, "Spoedgevallen") || !strings.Contains(csvOut, "+1 555 0100") {
		t.Fatalf("unexpected csv output: %q", csvOut)
	}

	// 3. DOCX
	docxBytes := buildTestZip(t, map[string]string{
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>Patiëntenbrochure</w:t></w:r><w:r><w:tab/></w:r><w:r><w:t>Orthopedie</w:t></w:r></w:p>
    <w:p><w:r><w:t>Breng uw identiteitskaart mee.</w:t></w:r></w:p>
  </w:body>
</w:document>`,
	})
	docxOut, err := ExtractDocumentBytes(".docx", docxBytes)
	if err != nil {
		t.Fatalf("extract docx: %v", err)
	}
	if !strings.Contains(docxOut, "Orthopedie") || !strings.Contains(docxOut, "identiteitskaart") {
		t.Fatalf("unexpected docx output: %q", docxOut)
	}

	// 4. XLSX
	xlsxBytes := buildTestZip(t, map[string]string{
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si><t>Tarieven</t></si>
  <si><t>Dagopname</t></si>
</sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>
    <row r="2"><c r="A2"><v>42.50</v></c><c r="B2" t="inlineStr"><is><t>Standaardkamer</t></is></c></row>
  </sheetData>
</worksheet>`,
	})
	xlsxOut, err := ExtractDocumentBytes(".xlsx", xlsxBytes)
	if err != nil {
		t.Fatalf("extract xlsx: %v", err)
	}
	for _, want := range []string{"Tarieven", "Dagopname", "42.50", "Standaardkamer"} {
		if !strings.Contains(xlsxOut, want) {
			t.Fatalf("expected xlsx output to contain %q, got %q", want, xlsxOut)
		}
	}

	// 5. PPTX
	pptxBytes := buildTestZip(t, map[string]string{
		"ppt/slides/slide1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>Jaarverslag 2026</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:sld>`,
		"ppt/notesSlides/notesSlide1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<p:notes xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>Presentatienotities kwaliteit</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:notes>`,
	})
	pptxOut, err := ExtractDocumentBytes(".pptx", pptxBytes)
	if err != nil {
		t.Fatalf("extract pptx: %v", err)
	}
	if !strings.Contains(pptxOut, "Jaarverslag 2026") || !strings.Contains(pptxOut, "Presentatienotities kwaliteit") {
		t.Fatalf("unexpected pptx output: %q", pptxOut)
	}

	// 6. PDF
	pdfBytes := buildMinimalTestPDF("Parkeertarief bezoekers 2 euro per uur")
	pdfOut, err := ExtractDocumentBytes(".pdf", pdfBytes)
	if err != nil {
		t.Fatalf("extract pdf: %v", err)
	}
	if !strings.Contains(pdfOut, "Parkeertarief") || !strings.Contains(pdfOut, "bezoekers") {
		t.Fatalf("unexpected pdf output: %q", pdfOut)
	}
}

func TestBuildIndexWithMediaIndexesOnlyReferencedDocuments(t *testing.T) {
	mediaDir := t.TempDir()

	writeMedia := func(rel string, data []byte) {
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	// Referenced in Markdown (PDF)
	writeMedia("brochure-1111aaaa/brochure.pdf", buildMinimalTestPDF("Kwaliteitslabel ziekenhuis accreditatie"))
	// Referenced in frontmatter field (DOCX)
	writeMedia("opname-2222bbbb/opname.docx", buildTestZip(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Voorbereiding nuchter blijven voor operatie</w:t></w:r></w:p></w:body></w:document>`,
	}))
	// Referenced by folder base only (CSV)
	writeMedia("tarieven-3333cccc/tarieven.csv", []byte("Item,Prijs\nRadiologie,18 euro\n"))
	// Unreferenced file (MUST NOT be indexed)
	writeMedia("orphan-4444dddd/geheim.txt", []byte("Dit niet-gelinkte document bevat geheimcode X999"))
	// Referenced ONLY by a noindex page (MUST NOT be indexed)
	writeMedia("draft-5555eeee/concept.txt", []byte("Conceptversie intern wachtwoord Z888"))

	pageSchema := &content.Schema{Name: "pages", Label: "Pages"}
	site := &content.SiteData{
		Schemas: []*content.Schema{pageSchema},
		EntityLists: map[string][]*content.Entity{
			"pages": {
				{
					Type:     "pages",
					ID:       "info",
					Lang:     "nl",
					Route:    "/nl/info/",
					Title:    "Praktische info",
					Markdown: "Lees onze [brochure](/static/media_lib/brochure-1111aaaa/brochure.pdf) en bekijk /static/media_lib/tarieven-3333cccc.",
					Fields: map[string]any{
						"attachment": "/static/media_lib/opname-2222bbbb/opname.docx",
						"bad_ref":    "/static/media_lib/../../etc/passwd",
					},
				},
				{
					Type:     "pages",
					ID:       "hidden-draft",
					Lang:     "nl",
					Route:    "/nl/draft/",
					Title:    "Concept",
					Markdown: "Zie [concept](/static/media_lib/draft-5555eeee/concept.txt).",
					Fields: map[string]any{
						"seo": map[string]any{"noindex": true},
					},
				},
			},
		},
	}

	idx := BuildIndexWithMedia(site, nil, mediaDir)

	// 1. Referenced PDF should be searchable and have Type="document" + public media URL
	pdfHits := idx.Search("accreditatie kwaliteitslabel", 5, 0.1)
	if len(pdfHits) == 0 || pdfHits[0].Chunk.Type != "document" || pdfHits[0].Chunk.URL != "/static/media_lib/brochure-1111aaaa/brochure.pdf" {
		t.Fatalf("expected referenced PDF hit, got %+v", pdfHits)
	}
	if pdfHits[0].Chunk.Lang != "nl" {
		t.Fatalf("expected Lang=nl from referencing page, got %q", pdfHits[0].Chunk.Lang)
	}

	// 2. Referenced DOCX via frontmatter field should be searchable
	docxHits := idx.Search("nuchter operatie", 5, 0.1)
	if len(docxHits) == 0 || docxHits[0].Chunk.URL != "/static/media_lib/opname-2222bbbb/opname.docx" {
		t.Fatalf("expected referenced DOCX hit, got %+v", docxHits)
	}

	// 3. Referenced folder-base CSV should be searchable
	csvHits := idx.Search("radiologie", 5, 0.1)
	if len(csvHits) == 0 || csvHits[0].Chunk.URL != "/static/media_lib/tarieven-3333cccc/tarieven.csv" {
		t.Fatalf("expected referenced CSV hit via folder base, got %+v", csvHits)
	}

	// 4. Unreferenced document MUST NOT be indexed
	if hits := idx.Search("geheimcode X999", 5, 0.1); len(hits) != 0 {
		t.Fatalf("unreferenced media_lib document should not be indexed, got %+v", hits)
	}

	// 5. Document referenced only by noindex page MUST NOT be indexed
	if hits := idx.Search("wachtwoord Z888", 5, 0.1); len(hits) != 0 {
		t.Fatalf("document referenced only by noindex page should not be indexed, got %+v", hits)
	}
}

func TestExtractDOCXBoundsDecompressionBomb(t *testing.T) {
	// Highly compressible XML payload (> 18 MiB uncompressed, tiny compressed ZIP).
	repeated := strings.Repeat("a", 18<<20)
	xmlDoc := `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>` + repeated + `</w:t></w:r></w:p></w:body></w:document>`
	zipBytes := buildTestZip(t, map[string]string{
		"word/document.xml": xmlDoc,
	})
	out, err := ExtractDocumentBytes(".docx", zipBytes)
	if err != nil {
		t.Fatalf("ExtractDocumentBytes(.docx) failed: %v", err)
	}
	if int64(len(out)) > maxDocUncompressedBytes {
		t.Fatalf("expected extracted text bounded <= %d bytes, got %d", maxDocUncompressedBytes, len(out))
	}
}

func TestExtractCSVBoundsRows(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < maxCSVRows+50; i++ {
		if i == maxCSVRows {
			sb.WriteString("OVER_LIMIT_SENTINEL\n")
		} else {
			sb.WriteString("r\n")
		}
	}
	out := extractCSV([]byte(sb.String()))
	if strings.Contains(out, "OVER_LIMIT_SENTINEL") {
		t.Fatalf("expected extractCSV to stop at maxCSVRows=%d", maxCSVRows)
	}
}
