package renderer

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

func TestInjectStrictScriptCSPMeta(t *testing.T) {
	inlineJS := `const x = 1 + 2; console.log(x);`
	sum := sha256.Sum256([]byte(inlineJS))
	wantHash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"

	jsonData := `{"a":1}`
	jsonSum := sha256.Sum256([]byte(jsonData))
	jsonHash := "'sha256-" + base64.StdEncoding.EncodeToString(jsonSum[:]) + "'"

	specJSON := `{"prerender":[{"where":{"href_matches":"/*"}}]}`
	specSum := sha256.Sum256([]byte(specJSON))
	specHash := "'sha256-" + base64.StdEncoding.EncodeToString(specSum[:]) + "'"

	in := []byte(`<!DOCTYPE html><html><head><meta charset="UTF-8"><title>Test</title><script type="module">` + inlineJS + `</script><script type="application/json">` + jsonData + `</script><script type="speculationrules">` + specJSON + `</script><script type="module" src="/static/assets/main.js"></script></head><body>Hi</body></html>`)
	got := string(InjectStrictScriptCSPMeta(in))

	if !strings.Contains(got, `http-equiv="Content-Security-Policy"`) {
		t.Fatalf("expected injected CSP meta tag, got:\n%s", got)
	}
	if strings.Contains(got, "'unsafe-inline'") {
		t.Fatalf("strict script-src CSP meta must not contain 'unsafe-inline', got:\n%s", got)
	}
	if !strings.Contains(got, wantHash) {
		t.Fatalf("expected inline script hash %s in CSP meta, got:\n%s", wantHash, got)
	}
	if !strings.Contains(got, specHash) || !strings.Contains(got, "'inline-speculation-rules'") {
		t.Fatalf("expected speculationrules hash and directive in CSP meta, got:\n%s", got)
	}
	if strings.Contains(got, jsonHash) {
		t.Fatalf("application/json data block hash must not be included, got:\n%s", got)
	}
	metaPos := strings.Index(got, `http-equiv="Content-Security-Policy"`)
	scriptPos := strings.Index(got, `<script type="module">`)
	if metaPos < 0 || scriptPos < 0 || metaPos > scriptPos {
		t.Fatalf("expected CSP meta before first script tag (metaPos=%d scriptPos=%d)", metaPos, scriptPos)
	}
}

func TestStampDraftTrustedScriptNonces(t *testing.T) {
	langJS := `const lang = "en";`
	importMap := `{"imports":{"main":"/static/assets/main.js"}}`
	evilJS := `fetch('/api/review/publish',{method:'POST'});`
	nonce := "abc123NONCE"

	in := []byte(`<!DOCTYPE html><html><head><meta charset="UTF-8"><script type="importmap">` + importMap + `</script><script type="module">` + langJS + `</script></head><body>` +
		`<script>` + evilJS + `</script>` +
		`<script nonce="forged">` + evilJS + `</script>` +
		`<script type="module" src="/evil.js"></script>` +
		`<script type="module" src="/static/assets/main.js"></script>` +
		`</body></html>`)

	got := string(StampDraftTrustedScriptNonces(in, nonce, []string{langJS, importMap}, []string{"/static/assets/main.js"}))

	wantMeta := `content="script-src 'self' 'wasm-unsafe-eval' 'nonce-abc123NONCE'"`
	if !strings.Contains(got, wantMeta) {
		t.Fatalf("expected nonce CSP meta %q, got:\n%s", wantMeta, got)
	}
	if strings.Contains(got, "sha256-") {
		t.Fatalf("draft nonce CSP meta must not contain sha256 script hashes, got:\n%s", got)
	}
	if !strings.Contains(got, `<script type="importmap" nonce="abc123NONCE">`) {
		t.Fatalf("expected importmap stamped with nonce, got:\n%s", got)
	}
	if !strings.Contains(got, `<script type="module" nonce="abc123NONCE">`+langJS) {
		t.Fatalf("expected lang script stamped with nonce, got:\n%s", got)
	}
	if !strings.Contains(got, `<script type="module" src="/static/assets/main.js" nonce="abc123NONCE"></script>`) {
		t.Fatalf("expected main module script stamped with nonce, got:\n%s", got)
	}
	if !strings.Contains(got, `<script>`+evilJS+`</script>`) {
		t.Fatalf("expected untrusted inline script to remain un-nonced, got:\n%s", got)
	}
	if strings.Contains(got, `<script nonce="forged" nonce=`) {
		t.Fatalf("expected forged script not to receive real nonce, got:\n%s", got)
	}
	if !strings.Contains(got, `<script type="module" src="/evil.js"></script>`) {
		t.Fatalf("expected untrusted external script to remain un-nonced, got:\n%s", got)
	}
}
