// Command lighthouse audits every URL in a site's sitemap.xml using Google Lighthouse,
// displays live terminal progress, saves per-page HTML/JSON detail reports, and
// generates a sortable interactive HTML summary dashboard.
//
// Usage:
//
//	go run ./cmd/lighthouse
//	go run ./cmd/lighthouse -url https://www.example.com -preset desktop -limit 10
//	go run ./cmd/lighthouse -resume
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultEnvFile     = ".env"
	defaultOutDir      = "./lighthouse-report"
	defaultTimeoutSec  = 90
	defaultConcurrency = 1
)

type options struct {
	envFile         string
	baseURL         string
	sitemapURL      string
	keepSitemapHost bool
	outDir          string
	preset          string
	concurrency     int
	limit           int
	filter          string
	resume          bool
	chromePath      string
	timeoutSec      int
}

type pageResult struct {
	URL           string   `json:"url"`
	Path          string   `json:"path"`
	Slug          string   `json:"slug"`
	ReportFile    string   `json:"reportFile"`
	FetchTime     string   `json:"fetchTime"`
	Performance   *int     `json:"performance"`
	Accessibility *int     `json:"accessibility"`
	BestPractices *int     `json:"bestPractices"`
	SEO           *int     `json:"seo"`
	LCPMs         *float64 `json:"lcpMs"`
	CLS           *float64 `json:"cls"`
	TBTMs         *float64 `json:"tbtMs"`
	TotalBytes    *float64 `json:"totalBytes"`
	Error         *string  `json:"error"`
}

type summaryMeta struct {
	SitemapURL   string `json:"sitemapUrl"`
	Preset       string `json:"preset"`
	StartedAt    string `json:"startedAt"`
	GeneratedAt  string `json:"generatedAt"`
	TotalPlanned int    `json:"totalPlanned"`
}

type summaryFile struct {
	summaryMeta
	Results []pageResult `json:"results"`
}

type sitemapIndexXML struct {
	Sitemaps []struct {
		Loc string `xml:"loc"`
	} `xml:"sitemap"`
}

type urlSetXML struct {
	URLs []struct {
		Loc string `xml:"loc"`
	} `xml:"url"`
}

type lighthouseJSON struct {
	FetchTime  string `json:"fetchTime"`
	Categories map[string]struct {
		Score *float64 `json:"score"`
	} `json:"categories"`
	Audits map[string]struct {
		NumericValue *float64 `json:"numericValue"`
	} `json:"audits"`
}

type lighthouseRunner struct {
	cmd        string
	prefixArgs []string
}

type sharedChrome struct {
	port        int
	cmd         *exec.Cmd
	userDataDir string
}

func (c *sharedChrome) close() {
	if c == nil {
		return
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_, _ = c.cmd.Process.Wait()
	}
	if c.userDataDir != "" {
		_ = os.RemoveAll(c.userDataDir)
	}
}

// loadDotEnv parses a simple KEY=VALUE .env file and sets any variables not already
// present in the process environment.
func loadDotEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	loaded := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if key == "" {
			continue
		}
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		loaded[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return loaded, nil
}

func envOrDotEnv(key string, dotEnv map[string]string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return strings.TrimSpace(dotEnv[key])
}

func parseFlags(args []string) (options, error) {
	fs := flag.NewFlagSet("lighthouse", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)

	var opts options
	fs.StringVar(&opts.envFile, "env-file", defaultEnvFile, "Path to .env file for LIGHTHOUSE_* variables")
	fs.StringVar(&opts.baseURL, "url", "", "Base site URL (defaults to LIGHTHOUSE_URL from .env)")
	fs.StringVar(&opts.sitemapURL, "sitemap", "", "Explicit sitemap.xml URL (defaults to LIGHTHOUSE_SITEMAP_URL or <url>/sitemap.xml)")
	fs.BoolVar(&opts.keepSitemapHost, "keep-sitemap-host", false, "Audit <loc> hosts from sitemap.xml verbatim instead of rewriting them to match -url / LIGHTHOUSE_URL")
	fs.StringVar(&opts.outDir, "out", "", "Output directory for reports (defaults to LIGHTHOUSE_OUT_DIR from .env, or "+defaultOutDir+")")
	fs.StringVar(&opts.preset, "preset", "mobile", "Lighthouse preset: mobile or desktop")
	fs.IntVar(&opts.concurrency, "concurrency", 0, "Number of parallel Lighthouse workers (defaults to LIGHTHOUSE_CONCURRENCY from .env, or 1)")
	fs.IntVar(&opts.limit, "limit", 0, "Only audit the first N URLs (0 = all)")
	fs.StringVar(&opts.filter, "filter", "", "Only audit URLs containing this substring")
	fs.BoolVar(&opts.resume, "resume", false, "Skip URLs that already have saved reports in <out>/reports/")
	fs.StringVar(&opts.chromePath, "chrome-path", "", "Path to Chrome/Edge executable (auto-detected by default)")
	fs.IntVar(&opts.timeoutSec, "timeout", defaultTimeoutSec, "Per-page Lighthouse timeout in seconds")

	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Lighthouse Sitemap Auditor\n\nUsage:\n  go run ./cmd/lighthouse [options] [base-url-or-sitemap-url]\n\nOptions:\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return opts, err
	}

	var dotEnv map[string]string
	if opts.envFile != "" {
		m, err := loadDotEnv(opts.envFile)
		if err != nil && (!errors.Is(err, os.ErrNotExist) || opts.envFile != defaultEnvFile) {
			return opts, fmt.Errorf("load env file %s: %w", opts.envFile, err)
		}
		dotEnv = m
	}

	if fs.NArg() > 0 {
		pos := strings.TrimSpace(fs.Arg(0))
		if strings.HasSuffix(strings.ToLower(pos), ".xml") {
			if opts.sitemapURL == "" {
				opts.sitemapURL = pos
			}
		} else if opts.baseURL == "" {
			opts.baseURL = pos
		}
	}

	explicitURL := opts.baseURL != ""
	explicitSitemap := opts.sitemapURL != ""

	if !explicitURL && !explicitSitemap {
		opts.baseURL = envOrDotEnv("LIGHTHOUSE_URL", dotEnv)
		opts.sitemapURL = envOrDotEnv("LIGHTHOUSE_SITEMAP_URL", dotEnv)
	} else if explicitSitemap && !explicitURL {
		// Derive target host from the explicit -sitemap URL so LIGHTHOUSE_URL in .env
		// does not rewrite a different site's sitemap back to the default host.
		if parsed, err := url.Parse(opts.sitemapURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			opts.baseURL = parsed.Scheme + "://" + parsed.Host
		}
	}

	opts.baseURL = strings.TrimRight(opts.baseURL, "/")
	if opts.sitemapURL == "" {
		if opts.baseURL == "" {
			return opts, errors.New("no target URL configured: set LIGHTHOUSE_URL in .env or pass -url / -sitemap")
		}
		opts.sitemapURL = opts.baseURL + "/sitemap.xml"
	}

	if opts.outDir == "" {
		if envOut := envOrDotEnv("LIGHTHOUSE_OUT_DIR", dotEnv); envOut != "" {
			opts.outDir = envOut
		} else {
			opts.outDir = defaultOutDir
		}
	}

	if opts.concurrency <= 0 {
		if raw := envOrDotEnv("LIGHTHOUSE_CONCURRENCY", dotEnv); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 {
				return opts, fmt.Errorf("invalid LIGHTHOUSE_CONCURRENCY %q: expected integer >= 1", raw)
			}
			opts.concurrency = n
		} else {
			opts.concurrency = defaultConcurrency
		}
	}

	opts.preset = strings.ToLower(strings.TrimSpace(opts.preset))
	if opts.preset != "mobile" && opts.preset != "desktop" {
		return opts, fmt.Errorf("invalid -preset %q: expected \"mobile\" or \"desktop\"", opts.preset)
	}
	if opts.limit < 0 {
		opts.limit = 0
	}
	if opts.timeoutSec < 15 {
		opts.timeoutSec = 15
	}
	return opts, nil
}

func fetchSitemapURLs(ctx context.Context, client *http.Client, sitemapURL string, visited map[string]bool) ([]string, error) {
	if visited[sitemapURL] {
		return nil, nil
	}
	visited[sitemapURL] = true

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sitemapURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "buddha-cms-lighthouse-auditor/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch sitemap %s: %w", sitemapURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch sitemap %s: HTTP %s", sitemapURL, resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read sitemap %s: %w", sitemapURL, err)
	}

	return parseSitemapXML(ctx, client, body, visited)
}

func parseSitemapXML(ctx context.Context, client *http.Client, data []byte, visited map[string]bool) ([]string, error) {
	var idx sitemapIndexXML
	if err := xml.Unmarshal(data, &idx); err == nil && len(idx.Sitemaps) > 0 {
		seen := make(map[string]bool)
		var out []string
		for _, sm := range idx.Sitemaps {
			loc := strings.TrimSpace(sm.Loc)
			if loc == "" {
				continue
			}
			sub, err := fetchSitemapURLs(ctx, client, loc, visited)
			if err != nil {
				return nil, err
			}
			for _, u := range sub {
				if !seen[u] {
					seen[u] = true
					out = append(out, u)
				}
			}
		}
		return out, nil
	}

	var us urlSetXML
	if err := xml.Unmarshal(data, &us); err != nil {
		return nil, fmt.Errorf("parse sitemap XML: %w", err)
	}
	seen := make(map[string]bool, len(us.URLs))
	out := make([]string, 0, len(us.URLs))
	for _, entry := range us.URLs {
		loc := strings.TrimSpace(entry.Loc)
		if loc != "" && !seen[loc] {
			seen[loc] = true
			out = append(out, loc)
		}
	}
	return out, nil
}

var (
	nonSlugRe  = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	multiHypRe = regexp.MustCompile(`-+`)
)

func slugForURL(rawURL string) string {
	p := rawURL
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		p = u.Path
		if u.RawQuery != "" {
			p += "?" + u.RawQuery
		}
	}
	clean := strings.Trim(p, "/")
	clean = nonSlugRe.ReplaceAllString(clean, "-")
	clean = multiHypRe.ReplaceAllString(clean, "-")
	clean = strings.Trim(clean, "-")
	if len(clean) > 80 {
		clean = clean[:80]
	}
	if clean == "" {
		clean = "home"
	}
	sum := sha256.Sum256([]byte(rawURL))
	return fmt.Sprintf("%s-%s", clean, hex.EncodeToString(sum[:])[:8])
}

func rewriteURLOrigin(rawURL, baseURL string) (string, bool) {
	if baseURL == "" {
		return rawURL, false
	}
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return rawURL, false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return rawURL, false
	}
	if strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host) {
		return rawURL, false
	}
	u.Scheme = base.Scheme
	u.Host = base.Host
	return u.String(), true
}

func displayPath(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return rawURL
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

func findChromeBinary(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("-chrome-path not found: %s", explicit)
		}
		return explicit, nil
	}

	var candidates []string
	if env := os.Getenv("CHROME_PATH"); env != "" {
		candidates = append(candidates, env)
	}

	switch runtime.GOOS {
	case "windows":
		localAppData := os.Getenv("LOCALAPPDATA")
		candidates = append(candidates,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			filepath.Join(localAppData, `Google\Chrome\Application\chrome.exe`),
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		)
	case "darwin":
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		)
	default:
		candidates = append(candidates,
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/microsoft-edge",
		)
	}

	for _, c := range candidates {
		if c == "" {
			continue
		}
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}

	for _, bin := range []string{"google-chrome", "chromium", "chromium-browser", "chrome", "msedge"} {
		if p, err := exec.LookPath(bin); err == nil {
			return p, nil
		}
	}
	return "", nil
}

func getFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func launchSharedChrome(ctx context.Context, chromeBin string) *sharedChrome {
	if chromeBin == "" {
		return nil
	}
	port, err := getFreePort()
	if err != nil {
		return nil
	}
	userDataDir, err := os.MkdirTemp("", "lh-chrome-*")
	if err != nil {
		return nil
	}

	args := []string{
		"--headless=new",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		fmt.Sprintf("--user-data-dir=%s", userDataDir),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-extensions-with-background-pages",
		"--disable-default-apps",
		"--disable-extensions",
		"--mute-audio",
		"about:blank",
	}

	// #nosec G204 -- local CLI audit tool launching operator-selected Chrome binary
	cmd := exec.Command(chromeBin, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(userDataDir)
		return nil
	}

	sc := &sharedChrome{
		port:        port,
		cmd:         cmd,
		userDataDir: userDataDir,
	}

	probeClient := &http.Client{Timeout: 1 * time.Second}
	probeURL := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			sc.close()
			return nil
		}
		resp, err := probeClient.Get(probeURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return sc
			}
		}
		time.Sleep(200 * time.Millisecond)
	}

	sc.close()
	return nil
}

func resolveLighthouseRunner() lighthouseRunner {
	isWin := runtime.GOOS == "windows"
	localName := "lighthouse"
	if isWin {
		localName = "lighthouse.cmd"
	}
	if cwd, err := os.Getwd(); err == nil {
		localBin := filepath.Join(cwd, "node_modules", ".bin", localName)
		if _, err := os.Stat(localBin); err == nil {
			return lighthouseRunner{cmd: localBin}
		}
	}
	if p, err := exec.LookPath(localName); err == nil {
		return lighthouseRunner{cmd: p}
	}
	npxName := "npx"
	if isWin {
		npxName = "npx.cmd"
	}
	if p, err := exec.LookPath(npxName); err == nil {
		return lighthouseRunner{cmd: p, prefixArgs: []string{"--yes", "lighthouse"}}
	}
	return lighthouseRunner{cmd: npxName, prefixArgs: []string{"--yes", "lighthouse"}}
}

func runLighthouseForURL(ctx context.Context, runner lighthouseRunner, targetURL, outputBase, preset string, chromePort, timeoutSec int) (string, string, error) {
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	args := append([]string{}, runner.prefixArgs...)
	args = append(args,
		targetURL,
		"--output=html",
		"--output=json",
		"--output-path="+outputBase,
		"--only-categories=performance,accessibility,best-practices,seo",
		"--quiet",
	)
	if preset == "desktop" {
		args = append(args, "--preset=desktop")
	}
	if chromePort > 0 {
		args = append(args, fmt.Sprintf("--port=%d", chromePort))
	} else {
		args = append(args, "--chrome-flags=--headless=new --no-sandbox")
	}

	// #nosec G204 -- local CLI audit tool launching operator-selected Lighthouse binary
	cmd := exec.CommandContext(runCtx, runner.cmd, args...)
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr

	err := cmd.Run()
	jsonPath := outputBase + ".report.json"
	htmlPath := outputBase + ".report.html"

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return "", "", fmt.Errorf("timed out after %ds", timeoutSec)
	}
	if err != nil {
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if len(lines) > 3 {
			lines = lines[len(lines)-3:]
		}
		msg := strings.TrimSpace(strings.Join(lines, " | "))
		if msg == "" {
			msg = err.Error()
		}
		return "", "", errors.New(msg)
	}
	if _, statErr := os.Stat(jsonPath); statErr != nil {
		return "", "", fmt.Errorf("missing report JSON: %w", statErr)
	}
	return jsonPath, htmlPath, nil
}

func parseReportSummary(rawURL, slug, jsonPath string) (pageResult, error) {
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		return pageResult{}, err
	}
	var report lighthouseJSON
	if err := json.Unmarshal(data, &report); err != nil {
		return pageResult{}, err
	}

	scoreOf := func(cat string) *int {
		c, ok := report.Categories[cat]
		if !ok || c.Score == nil {
			return nil
		}
		v := int(math.Round(*c.Score * 100))
		return &v
	}
	metricOf := func(id string) *float64 {
		a, ok := report.Audits[id]
		if !ok || a.NumericValue == nil {
			return nil
		}
		v := *a.NumericValue
		return &v
	}

	fetchTime := report.FetchTime
	if fetchTime == "" {
		fetchTime = time.Now().UTC().Format(time.RFC3339)
	}

	return pageResult{
		URL:           rawURL,
		Path:          displayPath(rawURL),
		Slug:          slug,
		ReportFile:    "reports/" + slug + ".report.html",
		FetchTime:     fetchTime,
		Performance:   scoreOf("performance"),
		Accessibility: scoreOf("accessibility"),
		BestPractices: scoreOf("best-practices"),
		SEO:           scoreOf("seo"),
		LCPMs:         metricOf("largest-contentful-paint"),
		CLS:           metricOf("cumulative-layout-shift"),
		TBTMs:         metricOf("total-blocking-time"),
		TotalBytes:    metricOf("total-byte-weight"),
	}, nil
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		return "--:--"
	}
	totalSec := int(math.Round(d.Seconds()))
	m := totalSec / 60
	s := totalSec % 60
	return fmt.Sprintf("%dm %02ds", m, s)
}

func colorScore(v *int) string {
	if v == nil {
		return "\x1b[90m --\x1b[0m"
	}
	s := fmt.Sprintf("%3d", *v)
	switch {
	case *v >= 90:
		return "\x1b[32m" + s + "\x1b[0m"
	case *v >= 50:
		return "\x1b[33m" + s + "\x1b[0m"
	default:
		return "\x1b[31m" + s + "\x1b[0m"
	}
}

func buildSummaryHTML(meta summaryMeta, results []pageResult) (string, error) {
	rawJSON, err := json.Marshal(results)
	if err != nil {
		return "", err
	}
	safeJSON := strings.ReplaceAll(string(rawJSON), "</", `<\/`)

	generated := time.Now().Format("2006-01-02 15:04:05")
	started := meta.StartedAt
	if t, err := time.Parse(time.RFC3339, meta.StartedAt); err == nil {
		started = t.Local().Format("2006-01-02 15:04:05")
	}

	replacer := strings.NewReplacer(
		"__SITEMAP_URL__", html.EscapeString(meta.SitemapURL),
		"__PRESET__", html.EscapeString(meta.Preset),
		"__GENERATED__", html.EscapeString(generated),
		"__STARTED__", html.EscapeString(started),
		"__TOTAL_PLANNED__", fmt.Sprintf("%d", meta.TotalPlanned),
		"__DATA_JSON__", safeJSON,
	)
	return replacer.Replace(summaryHTMLTemplate), nil
}

func writeSummaryFiles(outDir string, meta summaryMeta, results []pageResult) error {
	meta.GeneratedAt = time.Now().UTC().Format(time.RFC3339)

	sf := summaryFile{
		summaryMeta: meta,
		Results:     results,
	}
	jsonBytes, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "summary.json"), jsonBytes, 0o644); err != nil {
		return err
	}

	htmlDoc, err := buildSummaryHTML(meta, results)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "index.html"), []byte(htmlDoc), 0o644)
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func run(args []string) error {
	opts, err := parseFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	outDir, err := filepath.Abs(opts.outDir)
	if err != nil {
		return err
	}
	reportsDir := filepath.Join(outDir, "reports")
	if err := os.MkdirAll(reportsDir, 0o755); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Printf("Fetching sitemap: %s\n", opts.sitemapURL)
	httpClient := &http.Client{Timeout: 30 * time.Second}
	urls, err := fetchSitemapURLs(ctx, httpClient, opts.sitemapURL, make(map[string]bool))
	if err != nil {
		return err
	}

	if !opts.keepSitemapHost && opts.baseURL != "" {
		rewrittenCount := 0
		var origHost string
		for i, u := range urls {
			if next, changed := rewriteURLOrigin(u, opts.baseURL); changed {
				if origHost == "" {
					if parsed, err := url.Parse(u); err == nil {
						origHost = parsed.Host
					}
				}
				urls[i] = next
				rewrittenCount++
			}
		}
		if rewrittenCount > 0 {
			fmt.Printf("Rewrote %d sitemap URL(s) from %s -> %s (pass -keep-sitemap-host to disable)\n", rewrittenCount, origHost, opts.baseURL)
		}
	}

	if opts.filter != "" {
		filtered := urls[:0]
		for _, u := range urls {
			if strings.Contains(u, opts.filter) {
				filtered = append(filtered, u)
			}
		}
		urls = filtered
	}
	if opts.limit > 0 && len(urls) > opts.limit {
		urls = urls[:opts.limit]
	}
	if len(urls) == 0 {
		return errors.New("no URLs found to audit")
	}

	workers := opts.concurrency
	if workers > len(urls) {
		workers = len(urls)
	}
	fmt.Printf("Found %d URL(s). Preset: %s. Concurrency: %d. Output: %s\n", len(urls), opts.preset, workers, outDir)

	runner := resolveLighthouseRunner()
	chromeBin, err := findChromeBinary(opts.chromePath)
	if err != nil {
		return err
	}
	if chromeBin != "" {
		fmt.Printf("Launching %d isolated headless browser instance(s) (%s)\n", workers, filepath.Base(chromeBin))
	} else {
		fmt.Println("Launching Chrome per audit via Lighthouse chrome-launcher")
	}

	startedAt := time.Now()
	meta := summaryMeta{
		SitemapURL:   opts.sitemapURL,
		Preset:       opts.preset,
		StartedAt:    startedAt.UTC().Format(time.RFC3339),
		TotalPlanned: len(urls),
	}

	type auditJob struct {
		index int
		url   string
	}

	jobs := make(chan auditJob, len(urls))
	for i, u := range urls {
		jobs <- auditJob{index: i, url: u}
	}
	close(jobs)

	slots := make([]*pageResult, len(urls))
	width := len(fmt.Sprintf("%d", len(urls)))

	var (
		mu              sync.Mutex
		completed       int
		auditedNow      int
		auditStart      time.Time
		writeErr        error
		interruptedNote bool
	)

	collectCompleted := func() []pageResult {
		out := make([]pageResult, 0, completed)
		for _, r := range slots {
			if r != nil {
				out = append(out, *r)
			}
		}
		return out
	}

	recordResult := func(idx int, item pageResult, resumed bool) {
		mu.Lock()
		defer mu.Unlock()

		slots[idx] = &item
		completed++
		if !resumed {
			if auditedNow == 0 {
				auditStart = startedAt
			}
			auditedNow++
		}

		pct := int(math.Round(float64(completed) / float64(len(urls)) * 100))
		prefix := fmt.Sprintf("[%*d/%d] %3d%%", width, completed, len(urls), pct)
		linePrefix := ""
		if workers == 1 {
			linePrefix = "\r\x1b[K"
		}

		switch {
		case resumed:
			fmt.Printf("%s%s | RESUMED    | P:%s A:%s BP:%s SEO:%s | %s\n",
				linePrefix, prefix,
				colorScore(item.Performance),
				colorScore(item.Accessibility),
				colorScore(item.BestPractices),
				colorScore(item.SEO),
				item.Path,
			)
		case item.Error != nil:
			fmt.Printf("%s%s | ERROR      | %s -> %s\n", linePrefix, prefix, item.Path, *item.Error)
		default:
			remaining := len(urls) - completed
			eta := "--:--"
			if auditedNow > 0 && remaining >= 0 {
				avgWall := time.Since(auditStart) / time.Duration(auditedNow)
				eta = formatDuration(avgWall * time.Duration(remaining))
			}
			fmt.Printf("%s%s | ETA %6s | P:%s A:%s BP:%s SEO:%s | %s\n",
				linePrefix, prefix, eta,
				colorScore(item.Performance),
				colorScore(item.Accessibility),
				colorScore(item.BestPractices),
				colorScore(item.SEO),
				item.Path,
			)
		}

		if err := writeSummaryFiles(outDir, meta, collectCompleted()); err != nil && writeErr == nil {
			writeErr = err
		}
	}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			chrome := launchSharedChrome(ctx, chromeBin)
			defer chrome.close()

			chromePort := 0
			if chrome != nil {
				chromePort = chrome.port
			}

			for job := range jobs {
				if ctx.Err() != nil {
					mu.Lock()
					if !interruptedNote {
						interruptedNote = true
						fmt.Println("\nInterrupted — saving partial summary report...")
					}
					mu.Unlock()
					return
				}

				slug := slugForURL(job.url)
				outputBase := filepath.Join(reportsDir, slug)
				jsonPath := outputBase + ".report.json"
				htmlPath := outputBase + ".report.html"

				if opts.resume && fileExists(jsonPath) && fileExists(htmlPath) {
					if item, err := parseReportSummary(job.url, slug, jsonPath); err == nil {
						recordResult(job.index, item, true)
						continue
					}
				}

				if workers == 1 {
					mu.Lock()
					pct := int(math.Round(float64(completed+1) / float64(len(urls)) * 100))
					fmt.Printf("[%*d/%d] %3d%% | Auditing %s ...", width, completed+1, len(urls), pct, displayPath(job.url))
					mu.Unlock()
				}

				_, _, runErr := runLighthouseForURL(ctx, runner, job.url, outputBase, opts.preset, chromePort, opts.timeoutSec)
				if runErr != nil {
					if ctx.Err() != nil {
						mu.Lock()
						if !interruptedNote {
							interruptedNote = true
							fmt.Println("\nInterrupted — saving partial summary report...")
						}
						mu.Unlock()
						return
					}
					errMsg := runErr.Error()
					recordResult(job.index, pageResult{
						URL:       job.url,
						Path:      displayPath(job.url),
						Slug:      slug,
						FetchTime: time.Now().UTC().Format(time.RFC3339),
						Error:     &errMsg,
					}, false)
					continue
				}

				item, parseErr := parseReportSummary(job.url, slug, jsonPath)
				if parseErr != nil {
					errMsg := parseErr.Error()
					recordResult(job.index, pageResult{
						URL:       job.url,
						Path:      displayPath(job.url),
						Slug:      slug,
						FetchTime: time.Now().UTC().Format(time.RFC3339),
						Error:     &errMsg,
					}, false)
					continue
				}

				recordResult(job.index, item, false)
			}
		}()
	}
	wg.Wait()

	if writeErr != nil {
		return fmt.Errorf("write summary report: %w", writeErr)
	}

	fmt.Printf("\nDone in %s.\n", formatDuration(time.Since(startedAt)))
	fmt.Printf("Summary report: %s\n", filepath.Join(outDir, "index.html"))
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

const summaryHTMLTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>Lighthouse Sitemap Report — __SITEMAP_URL__</title>
  <style>
    :root {
      --bg: #f8fafc;
      --surface: #ffffff;
      --border: #e2e8f0;
      --text: #0f172a;
      --muted: #64748b;
      --primary: #0369a1;
      --good-bg: #dcfce7;
      --good-fg: #166534;
      --avg-bg: #fef3c7;
      --avg-fg: #92400e;
      --poor-bg: #fee2e2;
      --poor-fg: #991b1b;
      --radius: 10px;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      background: var(--bg);
      color: var(--text);
      line-height: 1.5;
    }
    .wrap {
      max-width: 1320px;
      margin: 0 auto;
      padding: 1.5rem 1.25rem 3rem;
    }
    header {
      display: flex;
      flex-wrap: wrap;
      justify-content: space-between;
      align-items: flex-end;
      gap: 1rem;
      margin-bottom: 1.5rem;
    }
    h1 {
      margin: 0 0 0.25rem;
      font-size: 1.6rem;
    }
    .meta {
      color: var(--muted);
      font-size: 0.9rem;
    }
    .meta a { color: var(--primary); }
    .cards {
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(165px, 1fr));
      gap: 0.85rem;
      margin-bottom: 1.5rem;
    }
    .card {
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: var(--radius);
      padding: 0.95rem 1.1rem;
    }
    .card-label {
      font-size: 0.78rem;
      text-transform: uppercase;
      letter-spacing: 0.04em;
      color: var(--muted);
      margin-bottom: 0.25rem;
    }
    .card-value {
      font-size: 1.75rem;
      font-weight: 700;
    }
    .card-sub {
      margin-top: 0.3rem;
      font-size: 0.8rem;
      color: var(--muted);
    }
    .toolbar {
      display: flex;
      flex-wrap: wrap;
      gap: 0.65rem;
      align-items: center;
      margin-bottom: 1rem;
    }
    .search {
      flex: 1 1 260px;
      padding: 0.55rem 0.85rem;
      border: 1px solid var(--border);
      border-radius: 8px;
      font-size: 0.95rem;
      background: var(--surface);
      color: var(--text);
    }
    .btn {
      padding: 0.5rem 0.85rem;
      border: 1px solid var(--border);
      border-radius: 8px;
      background: var(--surface);
      color: var(--text);
      font-size: 0.875rem;
      cursor: pointer;
    }
    .btn:hover { background: #f1f5f9; }
    .btn.active {
      background: var(--primary);
      border-color: var(--primary);
      color: #fff;
    }
    .table-wrap {
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: var(--radius);
      overflow-x: auto;
    }
    table {
      width: 100%;
      border-collapse: collapse;
      font-size: 0.92rem;
    }
    th, td {
      padding: 0.7rem 0.85rem;
      border-bottom: 1px solid var(--border);
      text-align: left;
      white-space: nowrap;
    }
    thead th {
      background: #f1f5f9;
      position: sticky;
      top: 0;
      z-index: 1;
      padding: 0;
    }
    th button.sort-btn {
      width: 100%;
      display: flex;
      align-items: center;
      gap: 0.35rem;
      padding: 0.75rem 0.85rem;
      background: none;
      border: 0;
      font: inherit;
      font-weight: 600;
      color: var(--text);
      cursor: pointer;
      text-align: left;
    }
    th button.sort-btn:hover { background: #e2e8f0; }
    th.num button.sort-btn { justify-content: center; }
    td.num { text-align: center; }
    td.url-cell {
      white-space: normal;
      word-break: break-word;
      max-width: 420px;
    }
    td.url-cell a {
      color: var(--text);
      text-decoration: none;
      font-weight: 500;
    }
    td.url-cell a:hover {
      color: var(--primary);
      text-decoration: underline;
    }
    tbody tr:hover { background: #f8fafc; }
    .pill {
      display: inline-block;
      min-width: 2.6rem;
      padding: 0.18rem 0.55rem;
      border-radius: 999px;
      font-weight: 700;
      font-size: 0.85rem;
      text-align: center;
    }
    .pill-good { background: var(--good-bg); color: var(--good-fg); }
    .pill-avg { background: var(--avg-bg); color: var(--avg-fg); }
    .pill-poor { background: var(--poor-bg); color: var(--poor-fg); }
    .pill-na { background: #e2e8f0; color: var(--muted); }
    .detail-link {
      display: inline-block;
      padding: 0.32rem 0.7rem;
      border-radius: 6px;
      background: #e0f2fe;
      color: #0369a1;
      text-decoration: none;
      font-weight: 600;
      font-size: 0.84rem;
    }
    .detail-link:hover { background: #bae6fd; }
    .err-text { color: var(--poor-fg); font-size: 0.84rem; }
    .sort-ind { font-size: 0.75rem; color: var(--muted); }
    th[aria-sort="ascending"] .sort-ind,
    th[aria-sort="descending"] .sort-ind { color: var(--primary); }
    .count-note { color: var(--muted); font-size: 0.86rem; margin-left: auto; }
  </style>
</head>
<body>
  <div class="wrap">
    <header>
      <div>
        <h1>Lighthouse Sitemap Report</h1>
        <div class="meta">
          Sitemap: <a href="__SITEMAP_URL__" target="_blank" rel="noopener">__SITEMAP_URL__</a>
          &middot; Preset: <strong>__PRESET__</strong>
          &middot; Generated: __GENERATED__
          &middot; Started: __STARTED__
        </div>
      </div>
      <div>
        <button type="button" class="btn" id="exportCsv">Download CSV</button>
      </div>
    </header>

    <section class="cards" id="summaryCards"></section>

    <div class="toolbar">
      <input type="search" class="search" id="searchInput" placeholder="Filter by URL path (e.g. /over-ons/ or /dokters/)..." aria-label="Filter pages by URL" />
      <button type="button" class="btn active" data-filter="all">All</button>
      <button type="button" class="btn" data-filter="below90">Any &lt; 90</button>
      <button type="button" class="btn" data-filter="perf90">Perf &lt; 90</button>
      <button type="button" class="btn" data-filter="a11y90">A11y &lt; 90</button>
      <button type="button" class="btn" data-filter="errors">Errors</button>
      <span class="count-note" id="countNote"></span>
    </div>

    <div class="table-wrap">
      <table>
        <thead>
          <tr>
            <th data-col="path"><button type="button" class="sort-btn">Page <span class="sort-ind"></span></button></th>
            <th class="num" data-col="performance"><button type="button" class="sort-btn">Performance <span class="sort-ind"></span></button></th>
            <th class="num" data-col="accessibility"><button type="button" class="sort-btn">Accessibility <span class="sort-ind"></span></button></th>
            <th class="num" data-col="bestPractices"><button type="button" class="sort-btn">Best Practices <span class="sort-ind"></span></button></th>
            <th class="num" data-col="seo"><button type="button" class="sort-btn">SEO <span class="sort-ind"></span></button></th>
            <th class="num" data-col="lcpMs"><button type="button" class="sort-btn">LCP <span class="sort-ind"></span></button></th>
            <th class="num" data-col="cls"><button type="button" class="sort-btn">CLS <span class="sort-ind"></span></button></th>
            <th class="num" data-col="totalBytes"><button type="button" class="sort-btn">Size <span class="sort-ind"></span></button></th>
            <th class="num"><button type="button" class="sort-btn" disabled style="cursor:default">Details</button></th>
          </tr>
        </thead>
        <tbody id="tableBody"></tbody>
      </table>
    </div>
  </div>

  <script>
    const TOTAL_PLANNED = __TOTAL_PLANNED__;
    const DATA = __DATA_JSON__;

    let sortCol = 'performance';
    let sortDir = 'asc';
    let filterMode = 'all';
    let searchQuery = '';

    function pillClass(v) {
      if (v === null || v === undefined) return 'pill-na';
      if (v >= 90) return 'pill-good';
      if (v >= 50) return 'pill-avg';
      return 'pill-poor';
    }

    function stats(key) {
      const vals = DATA.map((r) => r[key]).filter((v) => typeof v === 'number');
      if (!vals.length) return { avg: null, avgText: '—', min: null };
      const sum = vals.reduce((a, b) => a + b, 0);
      const mean = sum / vals.length;
      const min = Math.min(...vals);
      let avgText;
      if (min === 100 && mean === 100) {
        avgText = '100';
      } else {
        const floored = Math.floor(mean * 10) / 10;
        avgText = Math.min(99.9, floored).toFixed(1);
      }
      return { avg: mean, avgText, min };
    }

    function fmtLcp(ms) {
      if (typeof ms !== 'number') return '—';
      return (ms / 1000).toFixed(2) + ' s';
    }

    function fmtBytes(b) {
      if (typeof b !== 'number') return '—';
      if (b >= 1024 * 1024) return (b / (1024 * 1024)).toFixed(2) + ' MB';
      return Math.round(b / 1024) + ' KiB';
    }

    function esc(s) {
      return String(s ?? '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;');
    }

    function renderCards() {
      const stP = stats('performance');
      const stA = stats('accessibility');
      const stB = stats('bestPractices');
      const stS = stats('seo');
      const below90 = DATA.filter((r) =>
        [r.performance, r.accessibility, r.bestPractices, r.seo].some((v) => typeof v === 'number' && v < 90)
      ).length;
      const errors = DATA.filter((r) => Boolean(r.error)).length;

      document.getElementById('summaryCards').innerHTML = [
        { label: 'Pages Audited', value: DATA.length + ' / ' + TOTAL_PLANNED, cls: '', sub: errors > 0 ? errors + ' error(s)' : 'All completed' },
        { label: 'Avg Performance', value: stP.avgText, cls: pillClass(stP.avg), sub: stP.min !== null ? 'Min: ' + stP.min : '' },
        { label: 'Avg Accessibility', value: stA.avgText, cls: pillClass(stA.avg), sub: stA.min !== null ? 'Min: ' + stA.min : '' },
        { label: 'Avg Best Practices', value: stB.avgText, cls: pillClass(stB.avg), sub: stB.min !== null ? 'Min: ' + stB.min : '' },
        { label: 'Avg SEO', value: stS.avgText, cls: pillClass(stS.avg), sub: stS.min !== null ? 'Min: ' + stS.min : '' },
        { label: 'Pages With Score < 90', value: below90, cls: below90 > 0 ? 'pill-avg' : 'pill-good', sub: DATA.length ? ((below90 / DATA.length) * 100).toFixed(1) + '% of pages' : '' },
      ].map((c) =>
        '<div class="card"><div class="card-label">' + c.label + '</div>' +
        '<div class="card-value">' + (c.cls ? '<span class="pill ' + c.cls + '" style="font-size:1.35rem;padding:0.2rem 0.7rem">' + c.value + '</span>' : c.value) + '</div>' +
        (c.sub ? '<div class="card-sub">' + c.sub + '</div>' : '') + '</div>'
      ).join('');
    }

    function compare(a, b, col, dir) {
      const av = a[col];
      const bv = b[col];
      const aNull = av === null || av === undefined;
      const bNull = bv === null || bv === undefined;
      if (aNull && bNull) return 0;
      if (aNull) return 1;
      if (bNull) return -1;
      let cmp = 0;
      if (typeof av === 'string' && typeof bv === 'string') {
        cmp = av.localeCompare(bv);
      } else {
        cmp = av - bv;
      }
      return dir === 'asc' ? cmp : -cmp;
    }

    function renderTable() {
      const q = searchQuery.trim().toLowerCase();
      let rows = DATA.filter((r) => {
        if (q && !r.path.toLowerCase().includes(q) && !r.url.toLowerCase().includes(q)) return false;
        if (filterMode === 'below90') {
          return [r.performance, r.accessibility, r.bestPractices, r.seo].some((v) => typeof v === 'number' && v < 90);
        }
        if (filterMode === 'perf90') return typeof r.performance === 'number' && r.performance < 90;
        if (filterMode === 'a11y90') return typeof r.accessibility === 'number' && r.accessibility < 90;
        if (filterMode === 'errors') return Boolean(r.error);
        return true;
      });

      rows.sort((a, b) => compare(a, b, sortCol, sortDir));

      document.querySelectorAll('thead th[data-col]').forEach((th) => {
        const col = th.getAttribute('data-col');
        const ind = th.querySelector('.sort-ind');
        if (col === sortCol) {
          th.setAttribute('aria-sort', sortDir === 'asc' ? 'ascending' : 'descending');
          ind.textContent = sortDir === 'asc' ? '▲' : '▼';
        } else {
          th.setAttribute('aria-sort', 'none');
          ind.textContent = '⇅';
        }
      });

      document.getElementById('countNote').textContent = 'Showing ' + rows.length + ' of ' + DATA.length + ' pages';

      const tbody = document.getElementById('tableBody');
      if (!rows.length) {
        tbody.innerHTML = '<tr><td colspan="9" style="text-align:center;color:var(--muted);padding:2rem">No matching pages.</td></tr>';
        return;
      }

      tbody.innerHTML = rows.map((r) => {
        const scoreCell = (v) => '<td class="num"><span class="pill ' + pillClass(v) + '">' + (v ?? '—') + '</span></td>';
        const detail = r.error
          ? '<span class="err-text" title="' + esc(r.error) + '">Error</span>'
          : '<a class="detail-link" href="' + esc(r.reportFile) + '" target="_blank" rel="noopener">Details &rarr;</a>';
        return '<tr>' +
          '<td class="url-cell"><a href="' + esc(r.url) + '" target="_blank" rel="noopener">' + esc(r.path) + '</a></td>' +
          scoreCell(r.performance) +
          scoreCell(r.accessibility) +
          scoreCell(r.bestPractices) +
          scoreCell(r.seo) +
          '<td class="num">' + fmtLcp(r.lcpMs) + '</td>' +
          '<td class="num">' + (typeof r.cls === 'number' ? r.cls.toFixed(3) : '—') + '</td>' +
          '<td class="num">' + fmtBytes(r.totalBytes) + '</td>' +
          '<td class="num">' + detail + '</td>' +
        '</tr>';
      }).join('');
    }

    document.querySelectorAll('thead th[data-col] button.sort-btn').forEach((btn) => {
      btn.addEventListener('click', () => {
        const col = btn.closest('th').getAttribute('data-col');
        if (sortCol === col) {
          sortDir = sortDir === 'asc' ? 'desc' : 'asc';
        } else {
          sortCol = col;
          sortDir = 'asc';
        }
        renderTable();
      });
    });

    document.getElementById('searchInput').addEventListener('input', (e) => {
      searchQuery = e.target.value;
      renderTable();
    });

    document.querySelectorAll('.toolbar [data-filter]').forEach((btn) => {
      btn.addEventListener('click', () => {
        document.querySelectorAll('.toolbar [data-filter]').forEach((b) => b.classList.remove('active'));
        btn.classList.add('active');
        filterMode = btn.getAttribute('data-filter');
        renderTable();
      });
    });

    document.getElementById('exportCsv').addEventListener('click', () => {
      const header = ['URL', 'Performance', 'Accessibility', 'Best Practices', 'SEO', 'LCP (ms)', 'CLS', 'Total Bytes', 'Report File', 'Error'];
      const lines = [header.join(',')].concat(
        DATA.map((r) => [
          JSON.stringify(r.url),
          r.performance ?? '',
          r.accessibility ?? '',
          r.bestPractices ?? '',
          r.seo ?? '',
          r.lcpMs !== null ? Math.round(r.lcpMs) : '',
          r.cls !== null ? r.cls.toFixed(3) : '',
          r.totalBytes ?? '',
          JSON.stringify(r.reportFile || ''),
          JSON.stringify(r.error || ''),
        ].join(','))
      );
      const blob = new Blob([lines.join('\n')], { type: 'text/csv;charset=utf-8' });
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = 'lighthouse-summary.csv';
      a.click();
      URL.revokeObjectURL(a.href);
    });

    renderCards();
    renderTable();
  </script>
</body>
</html>
`
