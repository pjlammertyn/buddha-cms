package rag

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"buddha-cms/internal/content"
)

type mockRoundTrip func(*http.Request) (*http.Response, error)

func (f mockRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDeterministicContextEnrichmentRelationsAndDocuments(t *testing.T) {
	mediaDir := t.TempDir()
	docPath := filepath.Join(mediaDir, "brochure-1111aaaa", "revalidatie.txt")
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docPath, []byte("Oefentherapie voor schouder en knie na een ingreep."), 0o644); err != nil {
		t.Fatal(err)
	}

	specSchema := &content.Schema{Name: "specialism", Label: "Specialismen", Folder: "content/specialisms"}
	docSchema := &content.Schema{Name: "doctor", Label: "Artsen", Folder: "content/doctors"}

	specEnt := &content.Entity{
		Type:     "specialism",
		ID:       "orthopedie-nl",
		Lang:     "nl",
		Title:    "Orthopedie",
		Route:    "/specialismen/orthopedie/",
		Markdown: "## Werking\nBehandeling van botten en gewrichten. Zie /static/media_lib/brochure-1111aaaa/revalidatie.txt.",
	}
	drEnt := &content.Entity{
		Type:     "doctor",
		ID:       "dr-claes-nl",
		Lang:     "nl",
		Title:    "Dr. Sofie Claes",
		Route:    "/artsen/dr-claes/",
		Markdown: "Specialist schouder en knie.",
	}
	specEnt.Backlinks = map[string][]*content.Entity{"doctor": {drEnt}}
	drEnt.Relations = map[string][]*content.Entity{"specialism": {specEnt}}

	site := &content.SiteData{
		Schemas: []*content.Schema{specSchema, docSchema},
		EntityLists: map[string][]*content.Entity{
			"specialism": {specEnt},
			"doctor":     {drEnt},
		},
	}

	idx := BuildIndexWithMedia(site, nil, mediaDir)

	var foundSpec, foundDoc bool
	for _, ch := range idx.Chunks {
		if ch.Type == "specialism" {
			foundSpec = true
			if !strings.HasPrefix(ch.Text, "[Specialismen | Artsen: Dr. Sofie Claes] Orthopedie — Werking:") {
				t.Fatalf("unexpected enriched specialism text: %q", ch.Text)
			}
		}
		if ch.Type == "document" {
			foundDoc = true
			if !strings.HasPrefix(ch.Text, "[Document | Gerelateerd: Orthopedie] revalidatie.txt:") {
				t.Fatalf("unexpected enriched document text: %q", ch.Text)
			}
		}
	}
	if !foundSpec || !foundDoc {
		t.Fatalf("expected both specialism (%v) and document (%v) chunks", foundSpec, foundDoc)
	}
}

func TestVectorQuantizeEncodeDecodeAccuracy(t *testing.T) {
	orig := []float32{0.6, -0.8, 0.15, 0.33, -0.05, 0.91}
	b64, dims := EncodeVector(orig)
	if b64 == "" || dims != len(orig) {
		t.Fatalf("EncodeVector failed: b64=%q dims=%d", b64, dims)
	}
	decoded := DecodeVector(b64)
	if len(decoded) != len(orig) {
		t.Fatalf("DecodeVector len=%d want %d", len(decoded), len(orig))
	}
	cos := dotProduct(normalizeUnit(orig), decoded)
	if cos < 0.999 {
		t.Fatalf("expected quantized cosine >= 0.999, got %f", cos)
	}
}

func TestPopulateEmbeddingsWithCacheAndBatching(t *testing.T) {
	site := &content.SiteData{
		Schemas: []*content.Schema{{Name: "page", Label: "Pagina's"}},
		EntityLists: map[string][]*content.Entity{
			"page": {
				{ID: "p1", Type: "page", Lang: "nl", Title: "Oogziekten", Route: "/oogziekten/", Markdown: "Oftalmologie en netvliesonderzoek."},
				{ID: "p2", Type: "page", Lang: "nl", Title: "Parkeren", Route: "/parkeren/", Markdown: "Bezoekersparking vooraan het ziekenhuis."},
				{ID: "p3", Type: "page", Lang: "nl", Title: "Labo", Route: "/labo/", Markdown: "Bloedafname zonder afspraak."},
			},
		},
	}
	idx := BuildIndex(site)

	var apiCalls atomic.Int32
	var sawE5Passage bool
	client := &EmbedClient{
		APIURL:    "http://mock-embed/api/embed",
		Model:     "multilingual-e5-small",
		BatchSize: 2,
		HTTPClient: &http.Client{
			Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
				apiCalls.Add(1)
				raw, _ := io.ReadAll(req.Body)
				var payload struct {
					Model string   `json:"model"`
					Input []string `json:"input"`
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Fatalf("decode embed request: %v", err)
				}
				vecs := make([][]float32, len(payload.Input))
				for i, text := range payload.Input {
					if strings.HasPrefix(text, "passage: ") {
						sawE5Passage = true
					}
					switch {
					case strings.Contains(text, "Oftalmologie"):
						vecs[i] = []float32{1, 0, 0, 0}
					case strings.Contains(text, "Bezoekersparking"):
						vecs[i] = []float32{0, 1, 0, 0}
					default:
						vecs[i] = []float32{0, 0, 1, 0}
					}
				}
				respRaw, _ := json.Marshal(map[string]any{"embeddings": vecs})
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(respRaw))),
				}, nil
			}),
		},
	}

	cachePath := filepath.Join(t.TempDir(), "embed-cache.json")
	stats1, err := PopulateEmbeddings(context.Background(), idx, client, cachePath)
	if err != nil {
		t.Fatalf("PopulateEmbeddings #1 failed: %v", err)
	}
	if !sawE5Passage {
		t.Fatal("expected e5 model to prepend 'passage: ' prefix")
	}
	if stats1.Computed != 3 || stats1.Cached != 0 || stats1.Dims != 4 {
		t.Fatalf("unexpected stats1: %+v", stats1)
	}
	if got := apiCalls.Load(); got != 2 {
		t.Fatalf("expected 2 batched HTTP calls (3 chunks / batch 2), got %d", got)
	}

	// Second run with same cache must hit 100% cache and make 0 HTTP calls
	idx2 := BuildIndex(site)
	stats2, err := PopulateEmbeddings(context.Background(), idx2, client, cachePath)
	if err != nil {
		t.Fatalf("PopulateEmbeddings #2 failed: %v", err)
	}
	if stats2.Cached != 3 || stats2.Computed != 0 || apiCalls.Load() != 2 {
		t.Fatalf("expected full cache hit on run #2, got stats=%+v calls=%d", stats2, apiCalls.Load())
	}

	// SaveIndex + LoadIndex roundtrip preserves embeddings
	indexPath := filepath.Join(t.TempDir(), "index.json")
	if err := SaveIndex(indexPath, idx2); err != nil {
		t.Fatalf("SaveIndex failed: %v", err)
	}
	loaded, err := LoadIndex(indexPath)
	if err != nil {
		t.Fatalf("LoadIndex failed: %v", err)
	}
	if !loaded.HasEmbeddings() || loaded.EmbedModel != "multilingual-e5-small" || loaded.EmbedDims != 4 {
		t.Fatalf("expected loaded index to have decoded embeddings, got model=%q dims=%d", loaded.EmbedModel, loaded.EmbedDims)
	}

	// Model change invalidates previous cache cleanly
	client.Model = "bge-m3"
	idx3 := BuildIndex(site)
	stats3, err := PopulateEmbeddings(context.Background(), idx3, client, cachePath)
	if err != nil {
		t.Fatalf("PopulateEmbeddings model change failed: %v", err)
	}
	if stats3.Cached != 0 || stats3.Computed != 3 {
		t.Fatalf("expected cache invalidation on model change, got %+v", stats3)
	}
}

func TestSearchHybridRRFAndFallback(t *testing.T) {
	site := &content.SiteData{
		Schemas: []*content.Schema{{Name: "page", Label: "Pagina's"}},
		EntityLists: map[string][]*content.Entity{
			"page": {
				{ID: "oog", Type: "page", Lang: "nl", Title: "Oftalmologie", Route: "/oftalmologie/", Markdown: "Aandoeningen van het netvlies en staar."},
				{ID: "park", Type: "page", Lang: "nl", Title: "Parking", Route: "/parking/", Markdown: "Tarieven voor bezoekers."},
			},
		},
	}
	idx := BuildIndex(site)
	idx.Version = 3
	idx.EmbedModel = "paraphrase-multilingual"
	idx.EmbedDims = 4
	for i := range idx.Chunks {
		var vec []float32
		if idx.Chunks[i].URL == "/oftalmologie/" {
			vec = []float32{0.95, 0.1, 0, 0}
		} else {
			vec = []float32{0, 0.95, 0.1, 0}
		}
		b64, _ := EncodeVector(vec)
		idx.Chunks[i].EmbeddingB64 = b64
		idx.Chunks[i].vec = DecodeVector(b64)
	}

	// 1. Paraphrase with zero BM25 keyword overlap ("oogarts voor mijn bril") succeeds via dense cosine
	hits := idx.SearchHybrid("oogarts voor mijn bril", []float32{0.95, 0.05, 0, 0}, 4, 1.2)
	if len(hits) == 0 || hits[0].Chunk.URL != "/oftalmologie/" {
		t.Fatalf("expected /oftalmologie/ top hit via dense retrieval, got %+v", hits)
	}

	// 2. Unrelated query below minCosine and 0 BM25 returns nil
	none := idx.SearchHybrid("appeltaart bakken", []float32{0, 0, 0, 1}, 4, 1.2)
	if len(none) != 0 {
		t.Fatalf("expected 0 hits for unrelated query, got %+v", none)
	}

	// 3. Mismatched/nil query vector falls back gracefully to BM25
	fb := idx.SearchHybrid("oftalmologie", nil, 4, 0.5)
	if len(fb) == 0 || fb[0].Chunk.URL != "/oftalmologie/" || math.IsNaN(fb[0].Score) {
		t.Fatalf("expected BM25 fallback hit on nil queryVec, got %+v", fb)
	}
}
