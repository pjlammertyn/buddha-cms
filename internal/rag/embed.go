package rag

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultEmbedBatchSize = 32
	defaultMinCosine      = 0.38
	rrfConstant           = 60.0
)

// EncodeVector L2-normalizes v, quantizes it to signed int8 [-127, 127], and encodes
// [4-byte little-endian float32 scale][int8...] as a compact base64 string.
func EncodeVector(v []float32) (string, int) {
	if len(v) == 0 {
		return "", 0
	}
	var sumSq float64
	for _, x := range v {
		fx := float64(x)
		if math.IsNaN(fx) || math.IsInf(fx, 0) {
			return "", 0
		}
		sumSq += fx * fx
	}
	norm := math.Sqrt(sumSq)
	if norm == 0 {
		return "", 0
	}

	unit := make([]float64, len(v))
	var maxAbs float64
	for i, x := range v {
		u := float64(x) / norm
		unit[i] = u
		if a := math.Abs(u); a > maxAbs {
			maxAbs = a
		}
	}
	if maxAbs == 0 {
		return "", 0
	}

	raw := make([]byte, 4+len(unit))
	binary.LittleEndian.PutUint32(raw[:4], math.Float32bits(float32(maxAbs)))
	for i, u := range unit {
		q := math.Round((u / maxAbs) * 127.0)
		if q > 127 {
			q = 127
		} else if q < -127 {
			q = -127
		}
		// #nosec G115 -- intentional int8 quantization clamped to [-127, 127]
		raw[4+i] = byte(int8(q))
	}
	return base64.StdEncoding.EncodeToString(raw), len(unit)
}

// DecodeVector decodes a base64 quantized vector back into a unit-normalized float32 slice.
func DecodeVector(b64 string) []float32 {
	if b64 == "" {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) < 5 {
		return nil
	}
	scale := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[:4])))
	if scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return nil
	}

	dims := len(raw) - 4
	out := make([]float32, dims)
	var sumSq float64
	for i := 0; i < dims; i++ {
		// #nosec G115 -- intentional int8 two's-complement decoding
		val := (float64(int8(raw[4+i])) / 127.0) * scale
		out[i] = float32(val)
		sumSq += val * val
	}
	norm := math.Sqrt(sumSq)
	if norm == 0 {
		return nil
	}
	inv := float32(1.0 / norm)
	for i := range out {
		out[i] *= inv
	}
	return out
}

func normalizeUnit(v []float32) []float32 {
	if len(v) == 0 {
		return nil
	}
	var sumSq float64
	for _, x := range v {
		fx := float64(x)
		if math.IsNaN(fx) || math.IsInf(fx, 0) {
			return nil
		}
		sumSq += fx * fx
	}
	norm := math.Sqrt(sumSq)
	if norm == 0 {
		return nil
	}
	out := make([]float32, len(v))
	inv := float32(1.0 / norm)
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func dotProduct(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// EmbedClient calls an OpenAI-compatible (/v1/embeddings) or Ollama (/api/embed, /api/embeddings)
// embedding endpoint using only the Go standard library.
type EmbedClient struct {
	APIURL     string
	Model      string
	APIKey     string
	KeepAlive  string
	HTTPClient *http.Client
	BatchSize  int
}

func formatEmbedText(model, text string, isQuery bool) string {
	low := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(low, "e5"):
		if isQuery {
			return "query: " + text
		}
		return "passage: " + text
	case strings.Contains(low, "nomic-embed"):
		if isQuery {
			return "search_query: " + text
		}
		return "search_document: " + text
	default:
		return text
	}
}

func parseEmbedKeepAlive(v string) any {
	v = strings.TrimSpace(v)
	if v == "" {
		return -1
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return v
}

// EmbedQuery embeds a single search query.
func (c *EmbedClient) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	if c == nil || strings.TrimSpace(c.APIURL) == "" {
		return nil, errors.New("rag: embedding API URL not configured")
	}
	formatted := formatEmbedText(c.Model, strings.TrimSpace(query), true)
	vecs, err := c.embedBatch(ctx, []string{formatted})
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 || len(vecs[0]) == 0 {
		return nil, errors.New("rag: empty embedding returned for query")
	}
	return vecs[0], nil
}

// EmbedPassages embeds a batch of document/passage texts.
func (c *EmbedClient) EmbedPassages(ctx context.Context, texts []string) ([][]float32, error) {
	if c == nil || strings.TrimSpace(c.APIURL) == "" {
		return nil, errors.New("rag: embedding API URL not configured")
	}
	if len(texts) == 0 {
		return nil, nil
	}
	formatted := make([]string, len(texts))
	for i, text := range texts {
		formatted[i] = formatEmbedText(c.Model, text, false)
	}
	return c.embedBatch(ctx, formatted)
}

func (c *EmbedClient) embedBatch(ctx context.Context, inputs []string) ([][]float32, error) {
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	endpoint := strings.TrimSpace(c.APIURL)
	if strings.HasSuffix(endpoint, "/api/embeddings") {
		// Legacy Ollama single-prompt /api/embeddings endpoint
		out := make([][]float32, len(inputs))
		for i, input := range inputs {
			payload := map[string]any{
				"model":      c.Model,
				"prompt":     input,
				"keep_alive": parseEmbedKeepAlive(c.KeepAlive),
			}
			var resp struct {
				Embedding []float32 `json:"embedding"`
			}
			if err := c.doEmbedPOST(ctx, client, endpoint, payload, &resp); err != nil {
				return nil, err
			}
			if len(resp.Embedding) == 0 {
				return nil, fmt.Errorf("rag: empty embedding at index %d", i)
			}
			out[i] = resp.Embedding
		}
		return out, nil
	}

	if strings.HasSuffix(endpoint, "/api/embed") {
		payload := map[string]any{
			"model":      c.Model,
			"input":      inputs,
			"keep_alive": parseEmbedKeepAlive(c.KeepAlive),
		}
		var resp struct {
			Embeddings [][]float32 `json:"embeddings"`
		}
		if err := c.doEmbedPOST(ctx, client, endpoint, payload, &resp); err != nil {
			return nil, err
		}
		if len(resp.Embeddings) != len(inputs) {
			return nil, fmt.Errorf("rag: expected %d embeddings, got %d", len(inputs), len(resp.Embeddings))
		}
		return resp.Embeddings, nil
	}

	// OpenAI-compatible /v1/embeddings format (Ollama /v1/embeddings, llama.cpp, vLLM, OpenAI)
	payload := map[string]any{
		"model": c.Model,
		"input": inputs,
	}
	var resp struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := c.doEmbedPOST(ctx, client, endpoint, payload, &resp); err != nil {
		return nil, err
	}
	if len(resp.Data) != len(inputs) {
		return nil, fmt.Errorf("rag: expected %d embeddings, got %d", len(inputs), len(resp.Data))
	}
	out := make([][]float32, len(inputs))
	for pos, item := range resp.Data {
		idxPos := item.Index
		if idxPos < 0 || idxPos >= len(inputs) {
			idxPos = pos
		}
		if len(item.Embedding) == 0 {
			return nil, fmt.Errorf("rag: empty embedding at index %d", idxPos)
		}
		out[idxPos] = item.Embedding
	}
	for i, vec := range out {
		if len(vec) == 0 {
			return nil, fmt.Errorf("rag: missing embedding at index %d", i)
		}
	}
	return out, nil
}

func (c *EmbedClient) doEmbedPOST(ctx context.Context, client *http.Client, endpoint string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.APIKey))
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("rag: embedding API status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}

// EmbedCache persists quantized chunk embeddings keyed by sha256(model + "\x00" + formatted_text).
type EmbedCache struct {
	Model   string            `json:"model"`
	Dims    int               `json:"dims"`
	Vectors map[string]string `json:"vectors"`
}

// EmbedStats summarizes cache reuse and newly computed embeddings during index generation.
type EmbedStats struct {
	Total    int
	Cached   int
	Computed int
	Dims     int
	Model    string
}

func chunkEmbedKey(model, text string) string {
	formatted := formatEmbedText(model, text, false)
	sum := sha256.Sum256([]byte(strings.TrimSpace(model) + "\x00" + formatted))
	return hex.EncodeToString(sum[:])
}

// PopulateEmbeddings computes or reuses cached int8-quantized embeddings for every chunk in idx.
func PopulateEmbeddings(ctx context.Context, idx *Index, client *EmbedClient, cachePath string) (EmbedStats, error) {
	if idx == nil || len(idx.Chunks) == 0 {
		return EmbedStats{}, nil
	}
	if client == nil || strings.TrimSpace(client.APIURL) == "" {
		return EmbedStats{}, errors.New("rag: embedding client not configured")
	}

	model := strings.TrimSpace(client.Model)
	stats := EmbedStats{Total: len(idx.Chunks), Model: model}

	cachedVectors := make(map[string]string)
	if cachePath != "" {
		if raw, err := os.ReadFile(cachePath); err == nil {
			var cache EmbedCache
			if json.Unmarshal(raw, &cache) == nil && cache.Model == model && len(cache.Vectors) > 0 {
				cachedVectors = cache.Vectors
			}
		}
	}

	chunkKeys := make([]string, len(idx.Chunks))
	encodedByKey := make(map[string]string, len(idx.Chunks))
	var missKeys []string
	var missTexts []string
	missSeen := make(map[string]bool)

	for i, ch := range idx.Chunks {
		k := chunkEmbedKey(model, ch.Text)
		chunkKeys[i] = k
		if b64, ok := cachedVectors[k]; ok && len(DecodeVector(b64)) > 0 {
			encodedByKey[k] = b64
			stats.Cached++
			continue
		}
		if !missSeen[k] {
			missSeen[k] = true
			missKeys = append(missKeys, k)
			missTexts = append(missTexts, ch.Text)
		}
	}

	batchSize := client.BatchSize
	if batchSize <= 0 {
		batchSize = defaultEmbedBatchSize
	}

	for start := 0; start < len(missTexts); start += batchSize {
		end := start + batchSize
		if end > len(missTexts) {
			end = len(missTexts)
		}
		vecs, err := client.EmbedPassages(ctx, missTexts[start:end])
		if err != nil {
			return stats, err
		}
		for offset, vec := range vecs {
			b64, dims := EncodeVector(vec)
			if b64 == "" || dims == 0 {
				return stats, fmt.Errorf("rag: invalid embedding vector at batch offset %d", start+offset)
			}
			encodedByKey[missKeys[start+offset]] = b64
		}
	}
	stats.Computed = len(missKeys)

	var dims int
	nextCache := make(map[string]string, len(encodedByKey))
	for i := range idx.Chunks {
		k := chunkKeys[i]
		b64 := encodedByKey[k]
		vec := DecodeVector(b64)
		if len(vec) == 0 {
			return stats, fmt.Errorf("rag: failed to decode vector for chunk %s", idx.Chunks[i].ID)
		}
		if dims == 0 {
			dims = len(vec)
		} else if len(vec) != dims {
			return stats, fmt.Errorf("rag: inconsistent embedding dimensions (%d vs %d)", len(vec), dims)
		}
		idx.Chunks[i].EmbeddingB64 = b64
		idx.Chunks[i].vec = vec
		nextCache[k] = b64
	}

	idx.Version = 3
	idx.EmbedModel = model
	idx.EmbedDims = dims
	stats.Dims = dims

	if cachePath != "" {
		if err := writeEmbedCacheAtomic(cachePath, EmbedCache{
			Model:   model,
			Dims:    dims,
			Vectors: nextCache,
		}); err != nil {
			return stats, fmt.Errorf("rag: save embed cache: %w", err)
		}
	}
	return stats, nil
}

func writeEmbedCacheAtomic(cachePath string, cache EmbedCache) error {
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	tmp := cachePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, cachePath)
}

// HasEmbeddings reports whether idx contains decoded chunk embeddings ready for hybrid search.
func (idx *Index) HasEmbeddings() bool {
	if idx == nil || idx.EmbedDims <= 0 || len(idx.Chunks) == 0 {
		return false
	}
	idx.ensureLookup()
	for _, ch := range idx.Chunks {
		if len(ch.vec) == idx.EmbedDims {
			return true
		}
	}
	return false
}

// SearchHybrid combines BM25 lexical ranking with dense cosine similarity using Reciprocal Rank Fusion (RRF),
// falling back seamlessly to BM25-only Search when embeddings are absent or queryVec is invalid/mismatched.
func (idx *Index) SearchHybrid(query string, queryVec []float32, topK int, minBM25Score float64) []SearchHit {
	if idx == nil || idx.TotalDocs == 0 {
		return nil
	}
	if topK <= 0 {
		topK = 6
	}
	if !idx.HasEmbeddings() || len(queryVec) != idx.EmbedDims {
		return idx.Search(query, topK, minBM25Score)
	}
	qUnit := normalizeUnit(queryVec)
	if len(qUnit) != idx.EmbedDims {
		return idx.Search(query, topK, minBM25Score)
	}

	poolK := topK * 4
	if poolK < 24 {
		poolK = 24
	}

	bm25Pool := idx.scoreBM25(query, minBM25Score)
	if len(bm25Pool) > poolK {
		bm25Pool = bm25Pool[:poolK]
	}

	denseCandidates := make([]scoredChunk, 0, len(idx.Chunks))
	for ci := range idx.Chunks {
		vec := idx.Chunks[ci].vec
		if len(vec) != idx.EmbedDims {
			continue
		}
		cos := dotProduct(qUnit, vec)
		if cos > 0 {
			denseCandidates = append(denseCandidates, scoredChunk{chunkIdx: ci, score: cos})
		}
	}
	sort.Slice(denseCandidates, func(i, j int) bool {
		return denseCandidates[i].score > denseCandidates[j].score
	})

	minCosine := idx.MinCosine
	if minCosine <= 0 {
		minCosine = defaultMinCosine
	}
	var densePool []scoredChunk
	if len(denseCandidates) > 0 && denseCandidates[0].score >= minCosine {
		cosCutoff := denseCandidates[0].score * 0.72
		if cosCutoff < minCosine {
			cosCutoff = minCosine
		}
		for _, dc := range denseCandidates {
			if dc.score < cosCutoff || len(densePool) >= poolK {
				break
			}
			densePool = append(densePool, dc)
		}
	}

	if len(bm25Pool) == 0 && len(densePool) == 0 {
		return nil
	}

	fusedScores := make(map[int]float64, len(bm25Pool)+len(densePool))
	for rank, hit := range bm25Pool {
		fusedScores[hit.chunkIdx] += 1.0 / (rrfConstant + float64(rank+1))
	}
	for rank, hit := range densePool {
		fusedScores[hit.chunkIdx] += 1.0 / (rrfConstant + float64(rank+1))
	}

	fused := make([]scoredChunk, 0, len(fusedScores))
	for ci, score := range fusedScores {
		ch := idx.Chunks[ci]
		if boost, ok := idx.TypeBoosts[ch.Type]; ok && boost > 0 {
			score *= 0.5 + 0.5*boost
		}
		fused = append(fused, scoredChunk{chunkIdx: ci, score: score})
	}
	sort.Slice(fused, func(i, j int) bool {
		return fused[i].score > fused[j].score
	})

	cutoff := fused[0].score * 0.40
	seenURL := make(map[string]bool, topK)
	filtered := make([]SearchHit, 0, topK)
	for _, h := range fused {
		if h.score < cutoff {
			break
		}
		ch := idx.Chunks[h.chunkIdx]
		if ch.URL != "" {
			if seenURL[ch.URL] {
				continue
			}
			seenURL[ch.URL] = true
		}
		filtered = append(filtered, SearchHit{Chunk: ch, Score: h.score})
		if len(filtered) >= topK {
			break
		}
	}
	return filtered
}
