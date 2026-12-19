package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEncodeDecodeDCZ(t *testing.T) {
	// Realistic ~12 KB bundle v1 -> v2 with a small localized change
	var v1Buf bytes.Buffer
	for i := 0; i < 200; i++ {
		v1Buf.WriteString("export function renderSection_" + string(rune('a'+(i%26))) + "(ctx){return ctx.title + ' — Hospital Portal';}\n")
	}
	v1 := v1Buf.Bytes()
	v2 := bytes.Replace(append([]byte(nil), v1...), []byte("Hospital Portal"), []byte("Hospital Portal v2"), 1)

	dcz, err := encodeDCZ(v2, v1)
	if err != nil {
		t.Fatalf("encodeDCZ failed: %v", err)
	}
	if len(dcz) < 40 {
		t.Fatalf("expected RFC 9842 40-byte header + payload, got %d bytes", len(dcz))
	}
	if !bytes.Equal(dcz[:8], dczSkippableMagic) {
		t.Fatalf("unexpected dcz magic bytes: %x", dcz[:8])
	}
	expectedSum := sha256.Sum256(v1)
	if !bytes.Equal(dcz[8:40], expectedSum[:]) {
		t.Fatalf("expected 32-byte dictionary SHA-256 in header")
	}

	br, err := compressBrotli(v2)
	if err != nil {
		t.Fatalf("compressBrotli failed: %v", err)
	}
	if len(dcz) >= len(br) {
		t.Fatalf("expected dcz (%d bytes) to be smaller than standalone brotli (%d bytes)", len(dcz), len(br))
	}

	decoded, err := decodeDCZ(dcz, v1)
	if err != nil {
		t.Fatalf("decodeDCZ failed: %v", err)
	}
	if !bytes.Equal(decoded, v2) {
		t.Fatalf("decoded payload mismatch (got %d bytes, want %d bytes)", len(decoded), len(v2))
	}
}

func TestGenerateAssetDeltasAnd14DayCleanup(t *testing.T) {
	frontendDir := t.TempDir()
	staticOut := t.TempDir()
	assetsDir := filepath.Join(staticOut, "assets")
	if err := os.MkdirAll(filepath.Join(frontendDir, ".vite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	manifest := `{
  "src/main.ts": {
    "file": "assets/main-33333333.js",
    "isEntry": true
  }
}`
	if err := os.WriteFile(filepath.Join(frontendDir, ".vite", "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	baseBody := strings.Repeat("export const hospitalModule = 'Zenith Medical Center patient portal content';\n", 80)
	v1Bytes := []byte(baseBody + "// version 1\n")
	v2Bytes := []byte(baseBody + "// version 2\n")
	v3Bytes := []byte(baseBody + "// version 3\n")

	now := time.Now()
	oldTime := now.Add(-20 * 24 * time.Hour)
	recentTime := now.Add(-5 * 24 * time.Hour)

	writeWithTime := func(name string, data []byte, mt time.Time) {
		p := filepath.Join(assetsDir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	writeWithTime("main-11111111.js", v1Bytes, oldTime)
	writeWithTime("main-22222222.js", v2Bytes, recentTime)
	writeWithTime("main-33333333.js", v3Bytes, now)
	if v3Br, err := compressBrotli(v3Bytes); err == nil {
		writeWithTime("main-33333333.js.br", v3Br, now)
	}

	// Tiny asset where dcz header (40 bytes) exceeds Brotli size -> must NOT emit .dcz
	writeWithTime("theme-light-aaaaaaaa.css", []byte("body{color:#111}"), recentTime)
	writeWithTime("theme-light-bbbbbbbb.css", []byte("body{color:#222}"), now)
	if tinyBr, err := compressBrotli([]byte("body{color:#222}")); err == nil {
		writeWithTime("theme-light-bbbbbbbb.css.br", tinyBr, now)
	}

	dm, generated, err := generateAssetDeltas(frontendDir, staticOut, "/static/assets/theme-light-bbbbbbbb.css")
	if err != nil {
		t.Fatalf("generateAssetDeltas failed: %v", err)
	}
	if generated != 2 {
		t.Fatalf("expected 2 generated dcz deltas (v1->v3 and v2->v3), got %d", generated)
	}
	if len(dm.Deltas) != 2 {
		t.Fatalf("expected 2 manifest entries, got %d", len(dm.Deltas))
	}

	// Tiny CSS must not emit a .dcz sidecar because 40-byte header >= brotli size
	if _, err := os.Stat(filepath.Join(assetsDir, "theme-light-bbbbbbbb.css.dcz.aaaaaaaa")); !os.IsNotExist(err) {
		t.Fatal("expected tiny asset delta larger than brotli to be skipped")
	}

	// Both v1->v3 and v2->v3 deltas should exist and decode cleanly
	dczV1, err := os.ReadFile(filepath.Join(assetsDir, "main-33333333.js.dcz.11111111"))
	if err != nil {
		t.Fatalf("read v1->v3 delta: %v", err)
	}
	if dec, err := decodeDCZ(dczV1, v1Bytes); err != nil || !bytes.Equal(dec, v3Bytes) {
		t.Fatalf("decode v1->v3 failed: %v", err)
	}

	// Simulate 14-day cleanup_old_assets: v1 (20d old) and its .dcz.11111111 must be pruned,
	// while v2 (5d old) and .dcz.22222222 + active v3 must be preserved.
	removed, err := pruneStaleHashedAssets(frontendDir, staticOut, "/static/assets/theme-light-bbbbbbbb.css", 14*24*time.Hour, now)
	if err != nil {
		t.Fatalf("pruneStaleHashedAssets failed: %v", err)
	}
	if removed != 2 {
		t.Fatalf("expected 2 pruned files (main-11111111.js + main-33333333.js.dcz.11111111), got %d", removed)
	}

	for _, gone := range []string{"main-11111111.js", "main-33333333.js.dcz.11111111"} {
		if _, err := os.Stat(filepath.Join(assetsDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be pruned", gone)
		}
	}
	for _, kept := range []string{"main-22222222.js", "main-33333333.js", "main-33333333.js.dcz.22222222", "deltas.json"} {
		if _, err := os.Stat(filepath.Join(assetsDir, kept)); err != nil {
			t.Fatalf("expected %s to remain: %v", kept, err)
		}
	}

	// Refresh deltas.json after cleanup (as runTask does) and verify only v2->v3 remains
	dm2, generated2, err := generateAssetDeltas(frontendDir, staticOut, "/static/assets/theme-light-bbbbbbbb.css")
	if err != nil {
		t.Fatalf("second generateAssetDeltas failed: %v", err)
	}
	if generated2 != 0 {
		t.Fatalf("expected 0 newly generated deltas (v2->v3 reused), got %d", generated2)
	}
	if len(dm2.Deltas) != 1 || dm2.Deltas[0].DictID != "22222222" {
		t.Fatalf("expected only DictID 22222222 in refreshed manifest, got %+v", dm2.Deltas)
	}

	rawJSON, err := os.ReadFile(filepath.Join(assetsDir, "deltas.json"))
	if err != nil {
		t.Fatalf("read deltas.json: %v", err)
	}
	var parsed AssetDeltaManifest
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		t.Fatalf("parse deltas.json: %v", err)
	}
	if len(parsed.Deltas) != 1 || parsed.Deltas[0].DeltaFile != "main-33333333.js.dcz.22222222" {
		t.Fatalf("unexpected deltas.json content: %+v", parsed)
	}
}
