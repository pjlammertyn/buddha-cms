package rag

import "testing"

func FuzzExtractDocumentBytes(f *testing.F) {
	exts := []string{".txt", ".csv", ".docx", ".xlsx", ".pptx", ".pdf"}
	seeds := []struct {
		ext  string
		data []byte
	}{
		{".txt", []byte("Hello world\nline 2")},
		{".csv", []byte("a,b\n\"1,2\",3\n")},
		{".docx", []byte("PK\x03\x04broken")},
		{".xlsx", []byte("PK\x03\x04broken")},
		{".pptx", []byte("PK\x03\x04broken")},
		{".pdf", []byte("%PDF-1.4\nbroken")},
	}
	for _, s := range seeds {
		f.Add(s.ext, s.data)
	}
	f.Fuzz(func(t *testing.T, ext string, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		valid := false
		for _, allowed := range exts {
			if ext == allowed {
				valid = true
				break
			}
		}
		if !valid {
			ext = exts[0]
		}
		_, _ = ExtractDocumentBytes(ext, data)
	})
}
