package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"buddha-cms/internal/rag"
)

type chatRequest struct {
	Question string `json:"question"`
	Website  string `json:"website"` // Honeypot
}

type chatResponse struct {
	OK         bool            `json:"ok"`
	Mode       string          `json:"mode,omitempty"` // "llm" | "retrieval_fallback" | "no_match"
	Answer     string          `json:"answer,omitempty"`
	Sources    []rag.SourceRef `json:"sources,omitempty"`
	Grounded   bool            `json:"grounded"`
	Cached     bool            `json:"cached,omitempty"`
	Disclaimer string          `json:"disclaimer,omitempty"`
	Error      string          `json:"error,omitempty"`
}

type cacheEntry struct {
	resp      chatResponse
	expiresAt time.Time
}

type inflightCall struct {
	done   chan struct{}
	status int
	resp   chatResponse
}

const defaultMaxRateClients = 10000

var defaultTrustedProxies = parseTrustedCIDRs([]string{
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
})

func parseTrustedCIDRs(cidrs []string) []*net.IPNet {
	var out []*net.IPNet
	for _, entry := range cidrs {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			out = append(out, network)
		}
	}
	return out
}

func parseTrustedProxies(raw string) []*net.IPNet {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		out := make([]*net.IPNet, len(defaultTrustedProxies))
		copy(out, defaultTrustedProxies)
		return out
	}
	if strings.EqualFold(trimmed, "none") {
		return []*net.IPNet{}
	}
	parsed := parseTrustedCIDRs(strings.Split(trimmed, ","))
	if len(parsed) == 0 {
		out := make([]*net.IPNet, len(defaultTrustedProxies))
		copy(out, defaultTrustedProxies)
		return out
	}
	return parsed
}

func isTrustedProxy(ip net.IP, trusted []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, network := range trusted {
		if network != nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

type rateLimiter struct {
	mu         sync.Mutex
	window     time.Duration
	limit      int
	maxClients int
	clients    map[string][]time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		limit:      limit,
		window:     window,
		maxClients: defaultMaxRateClients,
		clients:    make(map[string][]time.Time),
	}
}

func (rl *rateLimiter) allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-rl.window)
	ts, exists := rl.clients[ip]
	if !exists && rl.maxClients > 0 && len(rl.clients) >= rl.maxClients {
		for k, list := range rl.clients {
			keptK := list[:0]
			for _, entry := range list {
				if entry.After(cutoff) {
					keptK = append(keptK, entry)
				}
			}
			if len(keptK) == 0 {
				delete(rl.clients, k)
			} else {
				rl.clients[k] = keptK
			}
		}
		if len(rl.clients) >= rl.maxClients {
			var oldestIP string
			var oldestTS time.Time
			first := true
			for k, list := range rl.clients {
				last := list[len(list)-1]
				if first || last.Before(oldestTS) {
					oldestIP = k
					oldestTS = last
					first = false
				}
			}
			if !first {
				delete(rl.clients, oldestIP)
			}
		}
	}

	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= rl.limit {
		if len(kept) == 0 {
			delete(rl.clients, ip)
		} else {
			rl.clients[ip] = kept
		}
		return false
	}
	rl.clients[ip] = append(kept, now)
	return true
}

type botServer struct {
	index               *rag.Index
	botCfg              rag.BotConfig
	embedClient         *rag.EmbedClient
	embedTimeout        time.Duration
	llmURL              string
	llmModel            string
	llmAPIKey           string
	llmKeepAlive        string
	llmThink            bool
	minScore            float64
	limiter             *rateLimiter
	trustedProxies      []*net.IPNet
	trustCFConnectingIP bool
	sem                 chan struct{}
	cacheMu             sync.RWMutex
	cache               map[string]cacheEntry
	cacheTTL            time.Duration
	inflightMu          sync.Mutex
	inflight            map[string]*inflightCall
	httpClient          *http.Client
}

// parseKeepAlive returns an integer when v parses as an int (e.g. -1 or 0 for Ollama)
// and otherwise returns the trimmed duration string (e.g. "24h", "30m").
func parseKeepAlive(v string) any {
	v = strings.TrimSpace(v)
	if v == "" {
		return -1
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return v
}

// warmupModel sends a lightweight Ollama /api/generate preload request on startup
// so the configured model is loaded into memory and kept alive (LLM_KEEP_ALIVE)
// before the first visitor asks a question.
func (b *botServer) warmupModel() {
	b.warmupEmbedder()
	if b.llmURL == "" || b.llmModel == "" {
		return
	}
	var genURL string
	switch {
	case strings.HasSuffix(b.llmURL, "/v1/chat/completions"):
		genURL = strings.TrimSuffix(b.llmURL, "/v1/chat/completions") + "/api/generate"
	case strings.HasSuffix(b.llmURL, "/api/chat"):
		genURL = strings.TrimSuffix(b.llmURL, "/api/chat") + "/api/generate"
	default:
		return
	}
	payload := map[string]any{
		"model":      b.llmModel,
		"keep_alive": parseKeepAlive(b.llmKeepAlive),
	}
	raw, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, genURL, bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if b.llmAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.llmAPIKey)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("llm warmup skipped (url=%s model=%s): %v", genURL, b.llmModel, err)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		log.Printf("llm warmup ready (model=%s keep_alive=%s elapsed=%s)", b.llmModel, b.llmKeepAlive, time.Since(start).Round(time.Millisecond))
	} else {
		log.Printf("llm warmup returned status %d (url=%s model=%s)", resp.StatusCode, genURL, b.llmModel)
	}
}

func (b *botServer) warmupEmbedder() {
	if b.embedClient == nil || !b.index.HasEmbeddings() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := b.embedClient.EmbedQuery(ctx, "warmup"); err != nil {
		log.Printf("rag embed warmup skipped (model=%s): %v", b.embedClient.Model, err)
		return
	}
	log.Printf("rag embed warmup ready (model=%s elapsed=%s)", b.embedClient.Model, time.Since(start).Round(time.Millisecond))
}

func resolveBotConfig(idx *rag.Index) rag.BotConfig {
	var cfg rag.BotConfig
	if idx != nil {
		cfg = idx.Bot
	}
	if v := strings.TrimSpace(os.Getenv("BOT_SITE_NAME")); v != "" {
		cfg.SiteName = v
	}
	if v := strings.TrimSpace(os.Getenv("BOT_CONTACT_PHONE")); v != "" {
		cfg.ContactPhone = v
	}
	if v := strings.TrimSpace(os.Getenv("BOT_CONTACT_URL")); v != "" {
		cfg.ContactURL = v
	}
	if v := strings.TrimSpace(os.Getenv("BOT_EMERGENCY_NUMBER")); v != "" {
		cfg.EmergencyNumber = v
	}
	if v := strings.TrimSpace(os.Getenv("BOT_FALLBACK_NO_INFO")); v != "" {
		cfg.FallbackNoInfo = v
	}
	if v := strings.TrimSpace(os.Getenv("BOT_MEDICAL_DISCLAIMER")); v != "" {
		cfg.MedicalDisclaimer = v
	}
	if v := strings.TrimSpace(os.Getenv("BOT_SYSTEM_PROMPT")); v != "" {
		cfg.SystemPrompt = v
	}
	return cfg
}

func (b *botServer) effectiveBotConfig() rag.BotConfig {
	cfg := b.botCfg
	if cfg.SiteName == "" && b.index != nil {
		cfg.SiteName = b.index.Bot.SiteName
	}
	if cfg.ContactPhone == "" && b.index != nil {
		cfg.ContactPhone = b.index.Bot.ContactPhone
	}
	if cfg.ContactURL == "" && b.index != nil {
		cfg.ContactURL = b.index.Bot.ContactURL
	}
	if cfg.EmergencyNumber == "" && b.index != nil {
		cfg.EmergencyNumber = b.index.Bot.EmergencyNumber
	}
	if cfg.FallbackNoInfo == "" && b.index != nil {
		cfg.FallbackNoInfo = b.index.Bot.FallbackNoInfo
	}
	if cfg.MedicalDisclaimer == "" && b.index != nil {
		cfg.MedicalDisclaimer = b.index.Bot.MedicalDisclaimer
	}
	if cfg.SystemPrompt == "" && b.index != nil {
		cfg.SystemPrompt = b.index.Bot.SystemPrompt
	}
	if len(cfg.AllowedPhones) == 0 && b.index != nil {
		cfg.AllowedPhones = b.index.Bot.AllowedPhones
	}
	return cfg
}

func (b *botServer) fallbackNoInfoMessage() string {
	cfg := b.effectiveBotConfig()
	if v := strings.TrimSpace(cfg.FallbackNoInfo); v != "" {
		return v
	}
	contactURL := strings.TrimSpace(cfg.ContactURL)
	if contactURL == "" {
		contactURL = "/contact/"
	}
	siteName := strings.TrimSpace(cfg.SiteName)
	phone := strings.TrimSpace(cfg.ContactPhone)
	switch {
	case siteName != "" && phone != "":
		return fmt.Sprintf("I could not find specific information about this on the %s website. Please contact us at %s or via the contact page (%s).", siteName, phone, contactURL)
	case siteName != "":
		return fmt.Sprintf("I could not find specific information about this on the %s website. Please visit our contact page (%s).", siteName, contactURL)
	default:
		return fmt.Sprintf("I could not find specific information about this on our website. Please visit our contact page (%s).", contactURL)
	}
}

func (b *botServer) medicalDisclaimerMessage() string {
	cfg := b.effectiveBotConfig()
	if v := strings.TrimSpace(cfg.MedicalDisclaimer); v != "" {
		return v
	}
	emergency := strings.TrimSpace(cfg.EmergencyNumber)
	if emergency == "" {
		emergency = "112 / 911"
	}
	return fmt.Sprintf("Note: this assistant only provides practical website information and not medical advice. In an emergency, call %s.", emergency)
}

func (b *botServer) retrievalFallbackMessage() string {
	cfg := b.effectiveBotConfig()
	if siteName := strings.TrimSpace(cfg.SiteName); siteName != "" {
		return fmt.Sprintf("I found the following relevant pages on the %s website:", siteName)
	}
	return "I found the following relevant pages on our website:"
}

func (b *botServer) unverifiedFallbackMessage() string {
	cfg := b.effectiveBotConfig()
	if phone := strings.TrimSpace(cfg.ContactPhone); phone != "" {
		return fmt.Sprintf("I cannot answer this with certainty based on our website. You may find the answer on one of these pages, or contact us at %s:", phone)
	}
	return "I cannot answer this with certainty based on our website. You may find the answer on one of these pages:"
}

func (b *botServer) allowedPhones() []string {
	cfg := b.effectiveBotConfig()
	out := append([]string(nil), cfg.AllowedPhones...)
	if cfg.ContactPhone != "" {
		out = append(out, cfg.ContactPhone)
	}
	if cfg.EmergencyNumber != "" {
		out = append(out, cfg.EmergencyNumber)
	}
	return out
}

func isThinkingModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, prefix := range []string{"qwen3", "qwen4", "gemma4", "deepseek-r1", "gpt-oss", "qwq"} {
		if strings.Contains(m, prefix) {
			return true
		}
	}
	return false
}

func stripTaggedBlock(s, openTag, closeTag string, caseInsensitive bool) string {
	for {
		haystack := s
		if caseInsensitive {
			haystack = strings.ToLower(s)
		}
		start := strings.Index(haystack, openTag)
		if start < 0 {
			return s
		}
		afterOpen := start + len(openTag)
		endRel := strings.Index(haystack[afterOpen:], closeTag)
		if endRel < 0 {
			// Unclosed thinking tag (e.g. token budget hit mid-thought): keep only preceding text.
			return s[:start]
		}
		end := afterOpen + endRel + len(closeTag)
		s = s[:start] + s[end:]
	}
}

func stripThinkBlocks(s string) string {
	s = stripTaggedBlock(s, "<think>", "</think>", true)
	s = stripTaggedBlock(s, "<|channel>thought", "<channel|>", false)
	return strings.TrimSpace(s)
}

func (b *botServer) callLLM(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	if b.llmURL == "" {
		return "", errors.New("LLM_API_URL not configured")
	}

	messages := []map[string]string{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": userPrompt},
	}

	var payload map[string]any
	if strings.Contains(b.llmURL, "/v1/chat/completions") {
		// OpenAI-compatible format (Ollama /v1, llama.cpp llama-server, vLLM, etc.)
		payload = map[string]any{
			"model":       b.llmModel,
			"stream":      false,
			"temperature": 0.0,
			"top_p":       0.1,
			"max_tokens":  320,
			"messages":    messages,
		}
		if !b.llmThink && isThinkingModel(b.llmModel) {
			payload["reasoning_effort"] = "none"
		}
	} else {
		// Native Ollama /api/chat format
		payload = map[string]any{
			"model":      b.llmModel,
			"stream":     false,
			"keep_alive": parseKeepAlive(b.llmKeepAlive),
			"options": map[string]any{
				"temperature": 0.0,
				"top_p":       0.1,
				"num_predict": 320,
			},
			"messages": messages,
		}
		if !b.llmThink {
			payload["think"] = false
		}
	}

	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.llmURL, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.llmAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.llmAPIKey)
	}

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", errors.New("llm upstream returned status " + strconv.Itoa(resp.StatusCode) + ": " + strings.TrimSpace(string(errBody)))
	}
	var parsed struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if clean := stripThinkBlocks(parsed.Message.Content); clean != "" {
		return clean, nil
	}
	if len(parsed.Choices) > 0 {
		if clean := stripThinkBlocks(parsed.Choices[0].Message.Content); clean != "" {
			return clean, nil
		}
	}
	return "", errors.New("empty llm response")
}

func clientIP(r *http.Request) string {
	return clientIPWithTrusted(r, defaultTrustedProxies)
}

func clientIPWithTrusted(r *http.Request, trusted []*net.IPNet) string {
	return clientIPWithOptions(r, trusted, false)
}

func clientIPWithOptions(r *http.Request, trusted []*net.IPNet, trustCF bool) string {
	remoteHost := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = strings.TrimSpace(h)
	}
	remoteIP := net.ParseIP(remoteHost)
	if remoteIP == nil || !isTrustedProxy(remoteIP, trusted) {
		return remoteHost
	}

	if trustCF {
		if raw := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); raw != "" {
			if ip := net.ParseIP(raw); ip != nil {
				return ip.String()
			}
		}
	}
	if raw := strings.TrimSpace(r.Header.Get("X-Real-IP")); raw != "" {
		if ip := net.ParseIP(raw); ip != nil {
			return ip.String()
		}
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		var leftmostValid net.IP
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			ip := net.ParseIP(candidate)
			if ip == nil {
				continue
			}
			leftmostValid = ip
			if !isTrustedProxy(ip, trusted) {
				return ip.String()
			}
		}
		if leftmostValid != nil {
			return leftmostValid.String()
		}
	}
	return remoteHost
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (b *botServer) handleChat(w http.ResponseWriter, r *http.Request) {
	chatStart := time.Now()
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, chatResponse{OK: false, Error: "Content-Type moet application/json zijn."})
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	defer r.Body.Close()

	var req chatRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, chatResponse{OK: false, Error: "Ongeldig JSON-verzoek."})
		return
	}
	if strings.TrimSpace(req.Website) != "" {
		writeJSON(w, http.StatusOK, chatResponse{OK: true, Mode: "no_match", Answer: b.fallbackNoInfoMessage(), Grounded: false})
		return
	}

	q := strings.TrimSpace(req.Question)
	if len(q) < 3 || len(q) > 400 {
		writeJSON(w, http.StatusBadRequest, chatResponse{OK: false, Error: "Stel een korte vraag (3 tot 400 tekens)."})
		return
	}

	cacheKey := strings.ToLower(strings.Join(strings.Fields(q), " "))
	b.cacheMu.RLock()
	if entry, ok := b.cache[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
		b.cacheMu.RUnlock()
		resp := entry.resp
		resp.Cached = true
		log.Printf("bot: chat cache hit (mode=%s, q_len=%d)", resp.Mode, len(q))
		writeJSON(w, http.StatusOK, resp)
		return
	}
	b.cacheMu.RUnlock()

	// Singleflight: if the exact same question is already being answered (e.g. visitor
	// navigated to another HTML page mid-request), attach to the in-flight call without
	// calling the LLM twice or burning an extra rate-limit token.
	b.inflightMu.Lock()
	if b.inflight == nil {
		b.inflight = make(map[string]*inflightCall)
	}
	if existing, ok := b.inflight[cacheKey]; ok {
		b.inflightMu.Unlock()
		select {
		case <-existing.done:
			writeJSON(w, existing.status, existing.resp)
		case <-r.Context().Done():
		}
		return
	}

	trusted := b.trustedProxies
	if trusted == nil {
		trusted = defaultTrustedProxies
	}
	clientIP := clientIPWithOptions(r, trusted, b.trustCFConnectingIP)
	if !b.limiter.allow(clientIP) {
		b.inflightMu.Unlock()
		log.Printf("bot: chat rate limited client_ip=%q", clientIP)
		writeJSON(w, http.StatusTooManyRequests, chatResponse{
			OK:    false,
			Error: "Te veel vragen achter elkaar. Wacht even een minuutje.",
		})
		return
	}

	call := &inflightCall{done: make(chan struct{})}
	b.inflight[cacheKey] = call
	b.inflightMu.Unlock()

	// Run retrieval + LLM on a detached context so navigating to another page does not
	// cancel the in-flight Ollama generation; the next page can immediately pick up the result.
	go func() {
		defer func() {
			b.inflightMu.Lock()
			delete(b.inflight, cacheKey)
			b.inflightMu.Unlock()
			close(call.done)
		}()

		var hits []rag.SearchHit
		if b.embedClient != nil && b.index.HasEmbeddings() {
			embedTimeout := b.embedTimeout
			if embedTimeout <= 0 {
				embedTimeout = 5 * time.Second
			}
			eCtx, eCancel := context.WithTimeout(context.Background(), embedTimeout)
			qVec, err := b.embedClient.EmbedQuery(eCtx, q)
			eCancel()
			if err != nil {
				log.Printf("rag embed fallback to BM25 (model=%s): %v", b.embedClient.Model, err)
				hits = b.index.Search(q, 6, b.minScore)
			} else {
				hits = b.index.SearchHybrid(q, qVec, 6, b.minScore)
			}
		} else {
			hits = b.index.Search(q, 6, b.minScore)
		}
		if len(hits) == 0 {
			log.Printf("bot: chat no_match (hits=0, q_len=%d, duration=%s)", len(q), time.Since(chatStart).Round(time.Millisecond))
			call.status = http.StatusOK
			call.resp = chatResponse{
				OK:       true,
				Mode:     "no_match",
				Answer:   b.fallbackNoInfoMessage(),
				Grounded: false,
			}
			return
		}

		sources := rag.UniqueSources(hits)
		disclaimer := ""
		if rag.IsMedicalQuery(q) {
			disclaimer = b.medicalDisclaimerMessage()
		}

		// Concurrency cap: never overload the local LLM container
		select {
		case b.sem <- struct{}{}:
			defer func() { <-b.sem }()
		default:
			log.Printf("bot: chat busy (503, q_len=%d)", len(q))
			call.status = http.StatusServiceUnavailable
			call.resp = chatResponse{
				OK:    false,
				Error: "De assistent is even druk bezet. Probeer over enkele seconden opnieuw.",
			}
			return
		}

		llmTimeout := b.httpClient.Timeout
		if llmTimeout <= 0 {
			llmTimeout = 120 * time.Second
		}
		llmCtx, cancel := context.WithTimeout(context.Background(), llmTimeout)
		defer cancel()

		sysPrompt, userPrompt := rag.BuildGroundedPromptWithConfig(q, hits, b.effectiveBotConfig())
		rawAnswer, err := b.callLLM(llmCtx, sysPrompt, userPrompt)
		var resp chatResponse
		shouldCache := false

		if err != nil {
			// Log the upstream error so developers can immediately diagnose Ollama/llama.cpp issues,
			// and DO NOT cache transient LLM failures.
			log.Printf("llm fallback (url=%s model=%s): %v", b.llmURL, b.llmModel, err)
			resp = chatResponse{
				OK:         true,
				Mode:       "retrieval_fallback",
				Answer:     b.retrievalFallbackMessage(),
				Sources:    sources,
				Grounded:   true,
				Disclaimer: disclaimer,
			}
		} else if verified, ok := rag.VerifyAnswerWithPhones(rawAnswer, hits, b.allowedPhones()); ok {
			resp = chatResponse{
				OK:         true,
				Mode:       "llm",
				Answer:     verified,
				Sources:    sources,
				Grounded:   true,
				Disclaimer: disclaimer,
			}
			shouldCache = true
		} else {
			resp = chatResponse{
				OK:         true,
				Mode:       "no_match",
				Answer:     b.unverifiedFallbackMessage(),
				Sources:    sources,
				Grounded:   false,
				Disclaimer: disclaimer,
			}
			shouldCache = true
		}

		if shouldCache {
			b.cacheMu.Lock()
			if len(b.cache) > 500 {
				b.cache = make(map[string]cacheEntry)
			}
			b.cache[cacheKey] = cacheEntry{resp: resp, expiresAt: time.Now().Add(b.cacheTTL)}
			b.cacheMu.Unlock()
		}

		log.Printf("bot: chat done (mode=%s, hits=%d, sources=%d, grounded=%v, duration=%s)", resp.Mode, len(hits), len(sources), resp.Grounded, time.Since(chatStart).Round(time.Millisecond))
		call.status = http.StatusOK
		call.resp = resp
	}()

	select {
	case <-call.done:
		writeJSON(w, call.status, call.resp)
	case <-r.Context().Done():
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(keys []string, fallback int) int {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				return n
			}
		}
	}
	return fallback
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

type botLoggingResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
	errBuf bytes.Buffer
}

func (lrw *botLoggingResponseWriter) WriteHeader(code int) {
	lrw.status = code
	lrw.ResponseWriter.WriteHeader(code)
}

func (lrw *botLoggingResponseWriter) Write(b []byte) (int, error) {
	if lrw.status == 0 {
		lrw.status = http.StatusOK
	}
	if lrw.status >= http.StatusBadRequest && lrw.errBuf.Len() < 512 {
		remaining := 512 - lrw.errBuf.Len()
		if len(b) < remaining {
			remaining = len(b)
		}
		_, _ = lrw.errBuf.Write(b[:remaining])
	}
	n, err := lrw.ResponseWriter.Write(b)
	lrw.bytes += n
	return n, err
}

func (lrw *botLoggingResponseWriter) Unwrap() http.ResponseWriter {
	return lrw.ResponseWriter
}

func extractBotLoggedError(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
		if msg := strings.TrimSpace(payload.Error); msg != "" {
			return msg
		}
	}
	if len(trimmed) > 200 {
		return trimmed[:200]
	}
	return trimmed
}

func requestLoggingMiddleware(trusted []*net.IPNet, next http.Handler) http.Handler {
	return requestLoggingMiddlewareWithOptions(trusted, false, next)
}

func requestLoggingMiddlewareWithOptions(trusted []*net.IPNet, trustCF bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lrw := &botLoggingResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(lrw, r)

		clientIP := clientIPWithOptions(r, trusted, trustCF)
		xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
		xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP"))

		var msg strings.Builder
		fmt.Fprintf(&msg, "bot: method=%s path=%q status=%d duration=%s bytes=%d client_ip=%q remote=%q",
			r.Method, r.URL.Path, lrw.status, time.Since(start).Round(time.Microsecond), lrw.bytes, clientIP, r.RemoteAddr)
		if xff != "" {
			fmt.Fprintf(&msg, " xff=%q", xff)
		}
		if xRealIP != "" {
			fmt.Fprintf(&msg, " x_real_ip=%q", xRealIP)
		}
		if lrw.status >= http.StatusBadRequest {
			if errMsg := extractBotLoggedError(lrw.errBuf.Bytes()); errMsg != "" {
				fmt.Fprintf(&msg, " error=%q", errMsg)
			}
		}
		log.Print(msg.String())
	})
}

func main() {
	port := envOr("PORT", "8082")
	addr := os.Getenv("HOST") + ":" + port
	indexPath := envOr("RAG_INDEX_PATH", "./dist/rag/index.json")
	llmURL := envOr("LLM_API_URL", "http://127.0.0.1:11434/v1/chat/completions")
	llmModel := envOr("LLM_MODEL", "qwen2.5:7b")
	llmAPIKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	llmKeepAlive := envOr("LLM_KEEP_ALIVE", "-1")
	rawThink := strings.TrimSpace(os.Getenv("LLM_THINK"))
	llmThink := strings.EqualFold(rawThink, "true") || rawThink == "1"

	rateLimit := envIntOr([]string{"BOT_RATE_LIMIT_PER_MIN", "CHAT_RATE_LIMIT"}, 5)
	maxConc := envIntOr([]string{"BOT_MAX_CONCURRENT", "CHAT_MAX_CONCURRENT"}, 2)
	timeoutSec := envIntOr([]string{"LLM_TIMEOUT_SEC"}, 120)
	cacheTTLMin := envIntOr([]string{"BOT_CACHE_TTL_MIN"}, 30)

	idx, err := rag.LoadIndex(indexPath)
	if err != nil {
		log.Printf("warning: could not load RAG index at %s (%v); starting with empty index", indexPath, err)
		idx = &rag.Index{DocFreq: make(map[string]int)}
	} else {
		log.Printf("loaded RAG index: %d chunks from %s", idx.TotalDocs, indexPath)
	}

	embedURL := strings.TrimSpace(os.Getenv("RAG_EMBED_API_URL"))
	embedModel := strings.TrimSpace(os.Getenv("RAG_EMBED_MODEL"))
	if embedModel == "" {
		embedModel = strings.TrimSpace(idx.EmbedModel)
	}
	if embedModel == "" {
		embedModel = "bge-m3"
	}
	embedAPIKey := strings.TrimSpace(os.Getenv("RAG_EMBED_API_KEY"))
	if embedAPIKey == "" {
		embedAPIKey = llmAPIKey
	}
	embedTimeoutSec := envIntOr([]string{"RAG_EMBED_TIMEOUT_SEC"}, 5)

	var embedClient *rag.EmbedClient
	if embedURL != "" && idx.HasEmbeddings() {
		if idx.EmbedModel != "" && !strings.EqualFold(embedModel, idx.EmbedModel) {
			log.Printf("warning: RAG_EMBED_MODEL=%q differs from index embed_model=%q", embedModel, idx.EmbedModel)
		}
		embedClient = &rag.EmbedClient{
			APIURL:     embedURL,
			Model:      embedModel,
			APIKey:     embedAPIKey,
			KeepAlive:  llmKeepAlive,
			HTTPClient: &http.Client{Timeout: time.Duration(embedTimeoutSec) * time.Second},
		}
		log.Printf("rag hybrid retrieval enabled (model=%s dims=%d url=%s timeout=%ds)", embedModel, idx.EmbedDims, embedURL, embedTimeoutSec)
	} else if idx.HasEmbeddings() && embedURL == "" {
		log.Printf("rag index contains embeddings (model=%s dims=%d) but RAG_EMBED_API_URL is unset; using BM25-only retrieval", idx.EmbedModel, idx.EmbedDims)
	} else {
		log.Printf("rag using BM25-only retrieval")
	}

	rawTrustCF := strings.TrimSpace(os.Getenv("TRUST_CF_CONNECTING_IP"))
	trustCF := strings.EqualFold(rawTrustCF, "true") || rawTrustCF == "1"

	bot := &botServer{
		index:               idx,
		botCfg:              resolveBotConfig(idx),
		embedClient:         embedClient,
		embedTimeout:        time.Duration(embedTimeoutSec) * time.Second,
		llmURL:              llmURL,
		llmModel:            llmModel,
		llmAPIKey:           llmAPIKey,
		llmKeepAlive:        llmKeepAlive,
		llmThink:            llmThink,
		minScore:            1.2,
		limiter:             newRateLimiter(rateLimit, time.Minute),
		trustedProxies:      parseTrustedProxies(os.Getenv("TRUSTED_PROXIES")),
		trustCFConnectingIP: trustCF,
		sem:                 make(chan struct{}, maxConc),
		cache:               make(map[string]cacheEntry),
		cacheTTL:            time.Duration(cacheTTLMin) * time.Minute,
		inflight:            make(map[string]*inflightCall),
		httpClient:          &http.Client{Timeout: time.Duration(timeoutSec) * time.Second},
	}

	go bot.warmupModel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/chat/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "ok",
			"chunks":     bot.index.TotalDocs,
			"model":      bot.llmModel,
			"llmUrl":     bot.llmURL,
			"hybrid":     bot.embedClient != nil && bot.index.HasEmbeddings(),
			"embedModel": bot.index.EmbedModel,
			"embedDims":  bot.index.EmbedDims,
		})
	})
	mux.HandleFunc("POST /api/chat", bot.handleChat)

	srv := &http.Server{
		Addr:              addr,
		Handler:           requestLoggingMiddlewareWithOptions(bot.trustedProxies, bot.trustCFConnectingIP, securityHeadersMiddleware(mux)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      time.Duration(timeoutSec+15) * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("cmd/bot listening on %s (model=%s, llm=%s, keep_alive=%s, timeout=%ds, max_concurrent=%d, rate_limit=%d/min)", addr, llmModel, llmURL, llmKeepAlive, timeoutSec, maxConc, rateLimit)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("bot server error: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
