package renderer

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	xhtml "golang.org/x/net/html"
)

// InjectStrictScriptCSPMeta computes SHA-256 hashes for every inline non-data <script>
// element in htmlBytes and injects a <meta http-equiv="Content-Security-Policy"> tag
// restricting script-src without 'unsafe-inline'. Because browsers enforce the intersection
// of HTTP and <meta> CSP policies, this neutralizes any broader 'unsafe-inline' header
// while allowing only the exact server-rendered inline scripts (importmap, LangScript,
// LazySearchScript, speculationrules, and Draft visual-edit overlay).
func InjectStrictScriptCSPMeta(htmlBytes []byte) []byte {
	if len(htmlBytes) == 0 {
		return htmlBytes
	}
	lower := bytes.ToLower(htmlBytes)
	headIdx := bytes.Index(lower, []byte("<head"))
	if headIdx < 0 {
		return htmlBytes
	}
	headCloseRel := bytes.IndexByte(htmlBytes[headIdx:], '>')
	if headCloseRel < 0 {
		return htmlBytes
	}
	insertAt := headIdx + headCloseRel + 1

	z := xhtml.NewTokenizer(bytes.NewReader(htmlBytes))
	var (
		inScript            bool
		hashThisScript      bool
		hasSpeculationRules bool
		scriptBuf           bytes.Buffer
		hashes              []string
		seenHash            = make(map[string]bool)
	)
	for {
		tt := z.Next()
		switch tt {
		case xhtml.ErrorToken:
			goto done
		case xhtml.StartTagToken:
			tn, hasAttr := z.TagName()
			if bytes.EqualFold(tn, []byte("script")) {
				hasSrc := false
				scriptType := ""
				for hasAttr {
					var key, val []byte
					key, val, hasAttr = z.TagAttr()
					if bytes.EqualFold(key, []byte("src")) {
						hasSrc = true
					} else if bytes.EqualFold(key, []byte("type")) {
						scriptType = strings.ToLower(strings.TrimSpace(string(val)))
					}
				}
				inScript = true
				scriptBuf.Reset()
				// Skip external scripts and pure JSON data blocks.
				if hasSrc || scriptType == "application/json" || scriptType == "application/ld+json" {
					hashThisScript = false
				} else {
					hashThisScript = true
					if scriptType == "speculationrules" {
						hasSpeculationRules = true
					}
				}
			}
		case xhtml.TextToken:
			if inScript && hashThisScript {
				scriptBuf.Write(z.Raw())
			}
		case xhtml.EndTagToken:
			tn, _ := z.TagName()
			if inScript && bytes.EqualFold(tn, []byte("script")) {
				if hashThisScript && scriptBuf.Len() > 0 {
					// Normalize CRLF/CR to LF to match HTML5 parser text node normalization.
					norm := bytes.ReplaceAll(scriptBuf.Bytes(), []byte("\r\n"), []byte("\n"))
					norm = bytes.ReplaceAll(norm, []byte("\r"), []byte("\n"))
					sum := sha256.Sum256(norm)
					tok := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
					if !seenHash[tok] {
						seenHash[tok] = true
						hashes = append(hashes, tok)
					}
				}
				inScript = false
				hashThisScript = false
				scriptBuf.Reset()
			}
		}
	}

done:
	var csp strings.Builder
	csp.WriteString("script-src 'self' 'wasm-unsafe-eval'")
	if hasSpeculationRules {
		csp.WriteString(" 'inline-speculation-rules'")
	}
	for _, h := range hashes {
		csp.WriteByte(' ')
		csp.WriteString(h)
	}
	metaTag := `<meta http-equiv="Content-Security-Policy" content="` + csp.String() + `">`

	// Place immediately after <meta charset=...> if present near the start of <head>,
	// otherwise right after <head>.
	if csIdx := bytes.Index(lower[insertAt:], []byte("<meta charset=")); csIdx >= 0 && csIdx < 256 {
		if csEnd := bytes.IndexByte(htmlBytes[insertAt+csIdx:], '>'); csEnd >= 0 {
			insertAt = insertAt + csIdx + csEnd + 1
		}
	}

	var out bytes.Buffer
	out.Grow(len(htmlBytes) + len(metaTag) + 1)
	out.Write(htmlBytes[:insertAt])
	out.WriteByte('\n')
	out.WriteString(metaTag)
	out.Write(htmlBytes[insertAt:])
	return out.Bytes()
}
