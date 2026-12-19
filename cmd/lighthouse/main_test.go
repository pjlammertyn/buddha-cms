package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFlags(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), ".env")
	envContent := "# comment\nLIGHTHOUSE_URL=\"https://from-dotenv.example.com/\"\nLIGHTHOUSE_CONCURRENCY=3\nLIGHTHOUSE_OUT_DIR=./custom-reports\n"
	if err := os.WriteFile(envPath, []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Reads LIGHTHOUSE_URL, LIGHTHOUSE_CONCURRENCY, and LIGHTHOUSE_OUT_DIR from .env
	t.Setenv("LIGHTHOUSE_URL", "")
	t.Setenv("LIGHTHOUSE_SITEMAP_URL", "")
	t.Setenv("LIGHTHOUSE_CONCURRENCY", "")
	t.Setenv("LIGHTHOUSE_OUT_DIR", "")
	opts, err := parseFlags([]string{"-env-file", envPath})
	if err != nil {
		t.Fatalf("parseFlags from .env failed: %v", err)
	}
	if opts.baseURL != "https://from-dotenv.example.com" {
		t.Fatalf("expected baseURL from .env, got %q", opts.baseURL)
	}
	if opts.sitemapURL != "https://from-dotenv.example.com/sitemap.xml" {
		t.Fatalf("expected sitemapURL from .env, got %q", opts.sitemapURL)
	}
	if opts.concurrency != 3 {
		t.Fatalf("expected concurrency=3 from .env, got %d", opts.concurrency)
	}
	if opts.outDir != "./custom-reports" {
		t.Fatalf("expected outDir from .env, got %q", opts.outDir)
	}

	// 2. Explicit -sitemap derives baseURL from sitemap origin (does not inherit LIGHTHOUSE_URL)
	opts, err = parseFlags([]string{"-env-file", envPath, "-sitemap", "https://old.example.org/sitemap.xml", "-out", "./old-report"})
	if err != nil {
		t.Fatalf("parseFlags explicit sitemap failed: %v", err)
	}
	if opts.sitemapURL != "https://old.example.org/sitemap.xml" || opts.baseURL != "https://old.example.org" {
		t.Fatalf("expected sitemap+baseURL from explicit -sitemap, got sitemap=%q base=%q", opts.sitemapURL, opts.baseURL)
	}
	if opts.outDir != "./old-report" {
		t.Fatalf("expected -out override, got %q", opts.outDir)
	}

	// 3. Positional .xml URL is treated as -sitemap
	opts, err = parseFlags([]string{"-env-file", envPath, "https://www.example.com/sitemap.xml"})
	if err != nil {
		t.Fatalf("parseFlags positional sitemap failed: %v", err)
	}
	if opts.sitemapURL != "https://www.example.com/sitemap.xml" || opts.baseURL != "https://www.example.com" {
		t.Fatalf("expected positional sitemap handling, got sitemap=%q base=%q", opts.sitemapURL, opts.baseURL)
	}

	// 4. CLI flags override .env values
	opts, err = parseFlags([]string{"-env-file", envPath, "-preset", "desktop", "-concurrency", "4", "-limit", "5", "-filter", "/over-ons/", "-resume", "https://example.com/"})
	if err != nil {
		t.Fatalf("parseFlags override failed: %v", err)
	}
	if opts.baseURL != "https://example.com" {
		t.Fatalf("expected trimmed baseURL, got %q", opts.baseURL)
	}
	if opts.sitemapURL != "https://example.com/sitemap.xml" {
		t.Fatalf("expected sitemapURL https://example.com/sitemap.xml, got %q", opts.sitemapURL)
	}
	if opts.preset != "desktop" || opts.concurrency != 4 || opts.limit != 5 || opts.filter != "/over-ons/" || !opts.resume {
		t.Fatalf("unexpected parsed options: %+v", opts)
	}

	// 5. Invalid preset fails
	if _, err := parseFlags([]string{"-env-file", envPath, "-preset", "tablet"}); err == nil {
		t.Fatal("expected error for invalid preset")
	}

	// 6. Missing URL when neither .env nor flags provide one (and default outDir is ./lighthouse-report)
	emptyEnv := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(emptyEnv, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseFlags([]string{"-env-file", emptyEnv}); err == nil {
		t.Fatal("expected error when no target URL is configured")
	}
	opts, err = parseFlags([]string{"-env-file", emptyEnv, "-sitemap", "https://example.com/sitemap.xml"})
	if err != nil {
		t.Fatalf("parseFlags with empty env and -sitemap failed: %v", err)
	}
	if opts.outDir != "./lighthouse-report" {
		t.Fatalf("expected default outDir ./lighthouse-report, got %q", opts.outDir)
	}
}

func TestParseSitemapXMLUrlSet(t *testing.T) {
	xmlData := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://live.example.com/</loc></url>
  <url><loc>https://live.example.com/over-ons/bestuur/</loc></url>
  <url><loc>https://live.example.com/over-ons/bestuur/</loc></url>
</urlset>`)

	urls, err := parseSitemapXML(context.Background(), &http.Client{}, xmlData, map[string]bool{})
	if err != nil {
		t.Fatalf("parseSitemapXML failed: %v", err)
	}
	if len(urls) != 2 {
		t.Fatalf("expected 2 deduplicated URLs, got %d: %v", len(urls), urls)
	}
	if urls[1] != "https://live.example.com/over-ons/bestuur/" {
		t.Fatalf("unexpected second URL: %q", urls[1])
	}
}

func TestSlugAndDisplayPath(t *testing.T) {
	slug := slugForURL("https://live.example.com/over-ons/bestuur/")
	if !strings.HasPrefix(slug, "over-ons-bestuur-") {
		t.Fatalf("unexpected slug: %q", slug)
	}
	if got := displayPath("https://live.example.com/over-ons/bestuur/"); got != "/over-ons/bestuur/" {
		t.Fatalf("unexpected displayPath: %q", got)
	}
	if got := slugForURL("https://live.example.com/"); !strings.HasPrefix(got, "home-") {
		t.Fatalf("expected home-* slug for root URL, got %q", got)
	}
}

func TestRewriteURLOrigin(t *testing.T) {
	got, changed := rewriteURLOrigin("https://www.example.com/over-ons/bestuur/?foo=1", "https://live.example.com")
	if !changed || got != "https://live.example.com/over-ons/bestuur/?foo=1" {
		t.Fatalf("expected rewritten URL, got (%q, %v)", got, changed)
	}
	got, changed = rewriteURLOrigin("https://live.example.com/over-ons/", "https://live.example.com")
	if changed || got != "https://live.example.com/over-ons/" {
		t.Fatalf("expected unchanged URL, got (%q, %v)", got, changed)
	}
}

func TestParseReportAndWriteSummaryFiles(t *testing.T) {
	tmp := t.TempDir()
	jsonPath := filepath.Join(tmp, "sample.report.json")
	sample := `{
		"fetchTime": "2026-12-03T08:00:00.000Z",
		"categories": {
			"performance": {"score": 0.96},
			"accessibility": {"score": 1.0},
			"best-practices": {"score": 0.95},
			"seo": {"score": 1.0}
		},
		"audits": {
			"largest-contentful-paint": {"numericValue": 1420.5},
			"cumulative-layout-shift": {"numericValue": 0.002},
			"total-blocking-time": {"numericValue": 12.0},
			"total-byte-weight": {"numericValue": 245760}
		}
	}`
	if err := os.WriteFile(jsonPath, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := parseReportSummary("https://live.example.com/over-ons/bestuur/", "over-ons-bestuur-12345678", jsonPath)
	if err != nil {
		t.Fatalf("parseReportSummary failed: %v", err)
	}
	if res.Performance == nil || *res.Performance != 96 {
		t.Fatalf("expected performance=96, got %v", res.Performance)
	}
	if res.Accessibility == nil || *res.Accessibility != 100 {
		t.Fatalf("expected accessibility=100, got %v", res.Accessibility)
	}
	if res.BestPractices == nil || *res.BestPractices != 95 {
		t.Fatalf("expected bestPractices=95, got %v", res.BestPractices)
	}
	if res.SEO == nil || *res.SEO != 100 {
		t.Fatalf("expected seo=100, got %v", res.SEO)
	}

	meta := summaryMeta{
		SitemapURL:   "https://live.example.com/sitemap.xml",
		Preset:       "mobile",
		StartedAt:    "2026-12-03T08:00:00Z",
		TotalPlanned: 1,
	}
	if err := writeSummaryFiles(tmp, meta, []pageResult{res}); err != nil {
		t.Fatalf("writeSummaryFiles failed: %v", err)
	}

	indexBytes, err := os.ReadFile(filepath.Join(tmp, "index.html"))
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	indexHTML := string(indexBytes)
	if !strings.Contains(indexHTML, "width: 100%;") {
		t.Fatal("expected intact CSS width: 100% in generated HTML")
	}
	if !strings.Contains(indexHTML, "reports/over-ons-bestuur-12345678.report.html") {
		t.Fatal("expected detail report link in generated HTML")
	}
	if strings.Contains(indexHTML, "__SITEMAP_URL__") || strings.Contains(indexHTML, "__DATA_JSON__") {
		t.Fatal("found unreplaced template placeholders in generated HTML")
	}
}
