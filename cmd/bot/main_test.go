package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go"

	"buddha-cms/internal/api"
	"buddha-cms/internal/content"
	"buddha-cms/internal/rag"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestHandleChatSingleflightSurvivesNavigationCancel(t *testing.T) {
	pageSchema := &content.Schema{Name: "doctors", Label: "Dokters"}
	site := &content.SiteData{
		Schemas: []*content.Schema{pageSchema},
		EntityLists: map[string][]*content.Entity{
			"doctors": {
				{
					Type:     "doctors",
					ID:       "elena-vance",
					Lang:     "nl",
					Route:    "/nl/dokters/elena-vance/",
					Title:    "Dr. Elena Vance",
					Markdown: "## Raadplegingen\nMaandag 14 - 19 u, Dinsdag 9 - 12 u.",
				},
			},
		},
	}
	idx := rag.BuildIndex(site)

	var llmCalls atomic.Int32
	llmStarted := make(chan struct{})
	releaseLLM := make(chan struct{})

	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if llmCalls.Add(1) == 1 {
			close(llmStarted)
		}
		select {
		case <-releaseLLM:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		body := `{"choices":[{"message":{"content":"Dr. Elena Vance heeft raadplegingen op maandag van 14 tot 19 uur en op dinsdag van 9 tot 12 uur [BRON 1]."}}]}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	bot := &botServer{
		index:        idx,
		llmURL:       "http://mock-llm/v1/chat/completions",
		llmModel:     "qwen2.5:7b",
		llmKeepAlive: "-1",
		minScore:     0.5,
		limiter:      newRateLimiter(5, time.Minute),
		sem:          make(chan struct{}, 2),
		cache:        make(map[string]cacheEntry),
		cacheTTL:     10 * time.Minute,
		inflight:     make(map[string]*inflightCall),
		httpClient:   &http.Client{Timeout: 5 * time.Second, Transport: transport},
	}

	reqBody := `{"question":"Wanneer heeft Elena Vance raadplegingen?"}`

	// 1. Page A sends the question and then navigates away (context canceled mid-flight)
	ctxA, cancelA := context.WithCancel(context.Background())
	reqA := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewBufferString(reqBody)).WithContext(ctxA)
	reqA.RemoteAddr = "192.0.2.1:1111"
	recA := httptest.NewRecorder()
	doneA := make(chan struct{})
	go func() {
		bot.handleChat(recA, reqA)
		close(doneA)
	}()

	<-llmStarted
	cancelA()
	<-doneA

	// 2. Page B resumes the same question while the detached LLM call is still running
	reqB := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewBufferString(reqBody))
	reqB.RemoteAddr = "192.0.2.1:2222"
	recB := httptest.NewRecorder()
	doneB := make(chan struct{})
	go func() {
		bot.handleChat(recB, reqB)
		close(doneB)
	}()

	// Give Page B a moment to attach to the in-flight call, then release the LLM response
	time.Sleep(25 * time.Millisecond)
	close(releaseLLM)
	<-doneB

	if recB.Code != http.StatusOK {
		t.Fatalf("Page B status = %d, want 200 (body=%s)", recB.Code, recB.Body.String())
	}
	var respB chatResponse
	if err := json.Unmarshal(recB.Body.Bytes(), &respB); err != nil {
		t.Fatalf("unmarshal Page B response: %v", err)
	}
	if !respB.OK || respB.Mode != "llm" || !strings.Contains(respB.Answer, "maandag") {
		t.Fatalf("unexpected Page B response: %+v", respB)
	}
	if got := llmCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream LLM call across navigation resume, got %d", got)
	}

	// 3. Subsequent request hits cache without calling LLM again
	reqC := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewBufferString(reqBody))
	reqC.RemoteAddr = "192.0.2.1:3333"
	recC := httptest.NewRecorder()
	bot.handleChat(recC, reqC)
	var respC chatResponse
	if err := json.Unmarshal(recC.Body.Bytes(), &respC); err != nil {
		t.Fatalf("unmarshal Page C response: %v", err)
	}
	if !respC.Cached || respC.Mode != "llm" {
		t.Fatalf("expected cached llm response on Page C, got %+v", respC)
	}
	if got := llmCalls.Load(); got != 1 {
		t.Fatalf("expected LLM calls to remain 1 after cache hit, got %d", got)
	}
}

func TestBotClientIPTrustAndBoundedRateLimiter(t *testing.T) {
	// Untrusted direct peer cannot spoof X-Forwarded-For.
	reqUntrusted := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	reqUntrusted.RemoteAddr = "198.51.100.77:9000"
	reqUntrusted.Header.Set("X-Forwarded-For", "203.0.113.1")
	if got := clientIP(reqUntrusted); got != "198.51.100.77" {
		t.Fatalf("expected untrusted peer XFF ignored, got %q", got)
	}

	// Direct RFC 1918 peer cannot spoof X-Real-IP under default loopback-only policy.
	reqPrivate := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	reqPrivate.RemoteAddr = "10.0.0.5:9000"
	reqPrivate.Header.Set("X-Real-IP", "203.0.113.1")
	if got := clientIP(reqPrivate); got != "10.0.0.5" {
		t.Fatalf("expected RFC 1918 peer X-Real-IP ignored by default, got %q", got)
	}

	// Trusted proxy peer: rightmost untrusted XFF wins (spoofed leftmost IP ignored).
	explicitTrusted := parseTrustedProxies("127.0.0.0/8,10.0.0.0/8,172.16.0.0/12")
	reqTrusted := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	reqTrusted.RemoteAddr = "10.0.0.5:9000"
	reqTrusted.Header.Set("X-Forwarded-For", "203.0.113.99, 198.51.100.88, 172.16.0.4")
	if got := clientIPWithTrusted(reqTrusted, explicitTrusted); got != "198.51.100.88" {
		t.Fatalf("expected rightmost untrusted IP 198.51.100.88, got %q", got)
	}

	// CF-Connecting-IP is ignored by default even from a trusted proxy, and honored only when opted in.
	reqTrusted.Header.Set("CF-Connecting-IP", "203.0.113.200")
	if got := clientIPWithTrusted(reqTrusted, explicitTrusted); got != "198.51.100.88" {
		t.Fatalf("expected CF-Connecting-IP ignored by default, got %q", got)
	}
	if got := clientIPWithOptions(reqTrusted, explicitTrusted, true); got != "203.0.113.200" {
		t.Fatalf("expected CF-Connecting-IP 203.0.113.200 when opt-in enabled from trusted proxy, got %q", got)
	}
	reqUntrusted.Header.Set("CF-Connecting-IP", "203.0.113.200")
	if got := clientIPWithOptions(reqUntrusted, defaultTrustedProxies, true); got != "198.51.100.77" {
		t.Fatalf("expected CF-Connecting-IP ignored from untrusted peer even when opt-in enabled, got %q", got)
	}

	// Rotating spoofed CF-Connecting-IP through a trusted proxy must NOT bypass handleChat rate limiting.
	bot := &botServer{
		index:          &rag.Index{DocFreq: make(map[string]int)},
		limiter:        newRateLimiter(1, time.Minute),
		trustedProxies: defaultTrustedProxies,
	}
	for i := 0; i < 2; i++ {
		chatReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(fmt.Sprintf(`{"question":"unmatched question %d"}`, i)))
		chatReq.RemoteAddr = "127.0.0.1:9000"
		chatReq.Header.Set("Content-Type", "application/json")
		chatReq.Header.Set("X-Forwarded-For", "198.51.100.88")
		chatReq.Header.Set("CF-Connecting-IP", fmt.Sprintf("203.0.113.%d", i+1))
		chatRec := httptest.NewRecorder()
		bot.handleChat(chatRec, chatReq)
		if i == 0 && chatRec.Code != http.StatusOK {
			t.Fatalf("expected first chat request allowed, got %d", chatRec.Code)
		}
		if i == 1 && chatRec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 when rotating spoofed CF-Connecting-IP, got %d", chatRec.Code)
		}
	}

	// Rate limiter enforces maxClients memory bound.
	rl := newRateLimiter(5, time.Minute)
	rl.maxClients = 3
	for i := 0; i < 10; i++ {
		rl.allow(fmt.Sprintf("198.51.100.%d", i))
	}
	if len(rl.clients) > 3 {
		t.Fatalf("expected bot rateLimiter clients bounded to 3, got %d", len(rl.clients))
	}
}

func TestBotSecurityHeadersAndJSONContentType(t *testing.T) {
	bot := &botServer{limiter: newRateLimiter(5, time.Minute)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/chat", bot.handleChat)
	h := securityHeadersMiddleware(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"question":"test vraag"}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain on /api/chat, got %d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing bot security headers: %+v", rec.Header())
	}
}

func TestHandleChatHybridRetrievalAndBM25Fallback(t *testing.T) {
	site := &content.SiteData{
		Schemas: []*content.Schema{
			{Name: "specialism", Label: "Specialismen"},
			{Name: "page", Label: "Pagina's"},
		},
		EntityLists: map[string][]*content.Entity{
			"specialism": {
				{
					Type:     "specialism",
					ID:       "oftalmologie",
					Lang:     "nl",
					Route:    "/nl/specialismen/oftalmologie/",
					Title:    "Oftalmologie",
					Markdown: "Behandeling van het netvlies en staar.",
				},
			},
			"page": {
				{Type: "page", ID: "parkeren", Lang: "nl", Route: "/nl/parkeren/", Title: "Parkeren", Markdown: "Bezoekersparking vooraan het ziekenhuis."},
				{Type: "page", ID: "bezoekuren", Lang: "nl", Route: "/nl/bezoekuren/", Title: "Bezoekuren", Markdown: "Dagelijks van 14u tot 20u."},
			},
		},
	}
	idx := rag.BuildIndex(site)
	mockEmbedTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/api/embed") {
			raw, _ := io.ReadAll(req.Body)
			bodyStr := string(raw)
			switch {
			case strings.Contains(bodyStr, "mijn bril"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"embeddings":[[0.95,0.05,0,0]]}`)),
				}, nil
			case strings.Contains(bodyStr, "input"):
				var p struct {
					Input []string `json:"input"`
				}
				_ = json.Unmarshal(raw, &p)
				vecs := make([][]float32, len(p.Input))
				for i, txt := range p.Input {
					if strings.Contains(txt, "Oftalmologie") {
						vecs[i] = []float32{0.95, 0.1, 0, 0}
					} else {
						vecs[i] = []float32{0, 0.9, 0.1, 0}
					}
				}
				out, _ := json.Marshal(map[string]any{"embeddings": vecs})
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(out))),
				}, nil
			}
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"Voor oogaandoeningen kan u terecht bij Oftalmologie [BRON 1]."}}]}`)),
		}, nil
	})
	embedClient := &rag.EmbedClient{
		APIURL:     "http://mock-embed/api/embed",
		Model:      "paraphrase-multilingual",
		HTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: mockEmbedTransport},
	}
	if _, err := rag.PopulateEmbeddings(context.Background(), idx, embedClient, ""); err != nil {
		t.Fatalf("PopulateEmbeddings failed: %v", err)
	}

	bot := &botServer{
		index:        idx,
		embedClient:  embedClient,
		embedTimeout: 2 * time.Second,
		llmURL:       "http://mock-llm/v1/chat/completions",
		llmModel:     "qwen2.5:7b",
		llmKeepAlive: "-1",
		minScore:     0.5,
		limiter:      newRateLimiter(10, time.Minute),
		sem:          make(chan struct{}, 2),
		cache:        make(map[string]cacheEntry),
		cacheTTL:     10 * time.Minute,
		inflight:     make(map[string]*inflightCall),
		httpClient:   &http.Client{Timeout: 5 * time.Second, Transport: mockEmbedTransport},
	}

	// 1. Paraphrase with zero keyword overlap ("oogarts voor mijn bril") succeeds via hybrid retrieval
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"question":"Welke dienst helpt voor mijn bril?"}`))
	req.RemoteAddr = "192.0.2.10:1111"
	rec := httptest.NewRecorder()
	bot.handleChat(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on hybrid query, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp chatResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode hybrid response: %v", err)
	}
	if !resp.OK || resp.Mode != "llm" || len(resp.Sources) == 0 || resp.Sources[0].URL != "/nl/specialismen/oftalmologie/" {
		t.Fatalf("unexpected hybrid chat response: %+v", resp)
	}

	// 2. When embedding server returns 503, handleChat gracefully falls back to BM25
	bot.embedClient = &rag.EmbedClient{
		APIURL: "http://mock-embed/api/embed",
		Model:  "paraphrase-multilingual",
		HTTPClient: &http.Client{
			Timeout: 2 * time.Second,
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
				}, nil
			}),
		},
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"question":"Wat behandelt Oftalmologie?"}`))
	req2.RemoteAddr = "192.0.2.11:2222"
	rec2 := httptest.NewRecorder()
	bot.handleChat(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on BM25 fallback, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 chatResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode fallback response: %v", err)
	}
	if !resp2.OK || resp2.Mode != "llm" || len(resp2.Sources) == 0 {
		t.Fatalf("expected BM25 fallback to answer via LLM, got %+v", resp2)
	}
}

func TestCallLLMThinkingModeControlAndStripThinkBlocks(t *testing.T) {
	var seen map[string]any
	callWith := func(llmURL, model string, llmThink bool, replyJSON string) (string, error) {
		seen = nil
		b := &botServer{
			llmURL:       llmURL,
			llmModel:     model,
			llmKeepAlive: "-1",
			llmThink:     llmThink,
			httpClient: &http.Client{
				Timeout: 2 * time.Second,
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					raw, _ := io.ReadAll(req.Body)
					_ = json.Unmarshal(raw, &seen)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(replyJSON)),
					}, nil
				}),
			},
		}
		return b.callLLM(context.Background(), "sys", "usr")
	}

	// 1. OpenAI endpoint + thinking model (qwen3.5:4b) with llmThink=false sets reasoning_effort=none and strips <think>.
	got, err := callWith(
		"http://mock/v1/chat/completions",
		"qwen3.5:4b",
		false,
		`{"choices":[{"message":{"content":"<think>internal reasoning</think>\nBezoekuren zijn van 14u tot 20u."}}]}`,
	)
	if err != nil {
		t.Fatalf("unexpected error for qwen3.5: %v", err)
	}
	if seen["reasoning_effort"] != "none" {
		t.Fatalf("expected reasoning_effort=none, got %#v", seen["reasoning_effort"])
	}
	if got != "Bezoekuren zijn van 14u tot 20u." {
		t.Fatalf("unexpected cleaned reply: %q", got)
	}

	// 2. OpenAI endpoint + non-thinking model (gemma3:4b) omits reasoning_effort.
	got, err = callWith(
		"http://mock/v1/chat/completions",
		"gemma3:4b",
		false,
		`{"choices":[{"message":{"content":"Direct antwoord."}}]}`,
	)
	if err != nil || got != "Direct antwoord." {
		t.Fatalf("unexpected result for gemma3:4b: got=%q err=%v", got, err)
	}
	if _, exists := seen["reasoning_effort"]; exists {
		t.Fatalf("did not expect reasoning_effort on non-thinking model gemma3:4b, got %#v", seen)
	}

	// 3. Native Ollama /api/chat with llmThink=false sets think=false.
	got, err = callWith(
		"http://mock/api/chat",
		"qwen4:35b-a3b",
		false,
		`{"message":{"content":"Antwoord van Qwen4."}}`,
	)
	if err != nil || got != "Antwoord van Qwen4." {
		t.Fatalf("unexpected result for qwen4: got=%q err=%v", got, err)
	}
	if thinkVal, ok := seen["think"].(bool); !ok || thinkVal {
		t.Fatalf("expected think=false on native Ollama /api/chat, got %#v", seen["think"])
	}

	// 4. Native Ollama /api/chat with llmThink=true omits think=false and still strips <think>.
	got, err = callWith(
		"http://mock/api/chat",
		"deepseek-r1:8b",
		true,
		`{"message":{"content":"<think>step 1</think>Definitief antwoord."}}`,
	)
	if err != nil || got != "Definitief antwoord." {
		t.Fatalf("unexpected result for deepseek-r1: got=%q err=%v", got, err)
	}
	if _, exists := seen["think"]; exists {
		t.Fatalf("expected think to be omitted when llmThink=true, got %#v", seen["think"])
	}

	// 5. Gemma 4 thought channel markers are stripped cleanly.
	got, err = callWith(
		"http://mock/v1/chat/completions",
		"gemma4:e4b",
		false,
		`{"choices":[{"message":{"content":"<|channel>thought\nchecking...\n<channel|>Antwoord"}}]}`,
	)
	if got != "Antwoord" {
		t.Fatalf("unexpected result for gemma4 channel marker: got=%q err=%v", got, err)
	}
}

func TestBotRequestLoggingMiddlewareLogsRequestsAndErrors(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	bot := &botServer{
		index:          &rag.Index{DocFreq: make(map[string]int)},
		llmModel:       "gemma3:4b",
		llmURL:         "http://127.0.0.1:11434",
		limiter:        newRateLimiter(5, time.Minute),
		trustedProxies: defaultTrustedProxies,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/chat/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /api/chat", bot.handleChat)
	h := requestLoggingMiddleware(bot.trustedProxies, securityHeadersMiddleware(mux))

	healthReq := httptest.NewRequest(http.MethodGet, "/api/chat/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:50001"
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/chat/health, got %d", healthRec.Code)
	}

	badReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"question":"test"}`))
	badReq.RemoteAddr = "127.0.0.1:50002"
	badReq.Header.Set("X-Forwarded-For", "198.51.100.42")
	badReq.Header.Set("Content-Type", "text/plain")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 on /api/chat, got %d", badRec.Code)
	}

	logged := buf.String()
	for _, want := range []string{
		`bot: method=GET path="/api/chat/health" status=200`,
		`bot: method=POST path="/api/chat" status=415`,
		`client_ip="198.51.100.42"`,
		`remote="127.0.0.1:50002"`,
		`xff="198.51.100.42"`,
		`error="Content-Type moet application/json zijn."`,
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected bot log to contain %s, got:\n%s", want, logged)
		}
	}
}

func TestBotHealthTrimmedCORSAndOptionalALTCHA(t *testing.T) {
	const hmacSecret = "test-bot-altcha-secret-at-least-32-chars"
	bot := &botServer{
		index:            &rag.Index{TotalDocs: 7, DocFreq: make(map[string]int)},
		llmURL:           "http://internal-ollama:11434/v1/chat/completions",
		llmModel:         "qwen2.5:7b",
		limiter:          newRateLimiter(5, time.Minute),
		trustedProxies:   defaultTrustedProxies,
		altchaRequired:   true,
		altchaHMACSecret: hmacSecret,
		replayStore:      api.NewReplayStore(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/chat/health", bot.handleHealth)
	mux.HandleFunc("POST /api/chat", bot.handleChat)
	h := api.CORSMiddleware("https://www.example.com", mux)

	// 1. Health payload exposes only status, chunks, hybrid (no internal LLM URL/model metadata).
	hReq := httptest.NewRequest(http.MethodGet, "/api/chat/health", nil)
	hReq.Header.Set("Origin", "https://www.example.com")
	hRec := httptest.NewRecorder()
	h.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/chat/health, got %d", hRec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(hRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	for _, secretKey := range []string{"llmUrl", "model", "embedModel", "embedDims"} {
		if _, leaked := health[secretKey]; leaked {
			t.Fatalf("health response must not expose %q, got %v", secretKey, health)
		}
	}
	if health["status"] != "ok" || health["chunks"] != float64(7) {
		t.Fatalf("unexpected health payload: %v", health)
	}
	if got := hRec.Header().Get("Access-Control-Allow-Origin"); got != "https://www.example.com" {
		t.Fatalf("expected CORS allow-origin for trusted origin, got %q", got)
	}

	// 2. Untrusted Origin does not receive Access-Control-Allow-Origin.
	badOriginReq := httptest.NewRequest(http.MethodGet, "/api/chat/health", nil)
	badOriginReq.Header.Set("Origin", "https://evil.example.net")
	badOriginRec := httptest.NewRecorder()
	h.ServeHTTP(badOriginRec, badOriginReq)
	if got := badOriginRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected no CORS allow-origin for untrusted origin, got %q", got)
	}

	// 3. Missing ALTCHA fails closed with 403.
	missingReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"question":"test vraag"}`))
	missingReq.Header.Set("Content-Type", "application/json")
	missingRec := httptest.NewRecorder()
	h.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing ALTCHA, got %d: %s", missingRec.Code, missingRec.Body.String())
	}

	// 4. Valid solved ALTCHA succeeds once, then replay is rejected with 403.
	exp := time.Now().Add(5 * time.Minute)
	ch, err := altcha.CreateChallenge(altcha.ChallengeOptions{
		HMACKey:   hmacSecret,
		MaxNumber: 1000,
		Expires:   &exp,
	})
	if err != nil {
		t.Fatalf("CreateChallenge: %v", err)
	}
	sol, err := altcha.SolveChallenge(ch.Challenge, ch.Salt, altcha.Algorithm(ch.Algorithm), int(ch.MaxNumber), 0, nil)
	if err != nil || sol == nil {
		t.Fatalf("SolveChallenge: %v", err)
	}
	payloadJSON, _ := json.Marshal(altcha.Payload{
		Algorithm: ch.Algorithm,
		Challenge: ch.Challenge,
		Number:    int64(sol.Number),
		Salt:      ch.Salt,
		Signature: ch.Signature,
	})
	altchaToken := base64.StdEncoding.EncodeToString(payloadJSON)
	chatBody := fmt.Sprintf(`{"question":"unmatched question","altcha":%q}`, altchaToken)

	okReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(chatBody))
	okReq.Header.Set("Content-Type", "application/json")
	okReq.RemoteAddr = "198.51.100.20:1111"
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid ALTCHA, got %d: %s", okRec.Code, okRec.Body.String())
	}

	replayReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(chatBody))
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.RemoteAddr = "198.51.100.21:2222"
	replayRec := httptest.NewRecorder()
	h.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on replayed ALTCHA token, got %d: %s", replayRec.Code, replayRec.Body.String())
	}

	// Whitespace-mutated JSON inside base64 payload must also be rejected as replayed.
	mutatedJSON := " { \"extra\": true, " + strings.TrimPrefix(string(payloadJSON), "{") + " \n"
	mutatedToken := base64.StdEncoding.EncodeToString([]byte(mutatedJSON))
	mutatedBody := fmt.Sprintf(`{"question":"unmatched question","altcha":%q}`, mutatedToken)
	mutatedReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(mutatedBody))
	mutatedReq.Header.Set("Content-Type", "application/json")
	mutatedReq.RemoteAddr = "198.51.100.22:3333"
	mutatedRec := httptest.NewRecorder()
	h.ServeHTTP(mutatedRec, mutatedReq)
	if mutatedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on whitespace-mutated ALTCHA replay, got %d: %s", mutatedRec.Code, mutatedRec.Body.String())
	}
}
