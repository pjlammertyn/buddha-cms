package renderer

import (
	"path/filepath"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

func FuzzRenderMarkdownForSite(f *testing.F) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		f.Fatalf("renderer.New: %v", err)
	}
	seeds := []string{
		"# Hello\n\nSimple **markdown** [link](https://example.com).",
		"<script>alert(1)</script>",
		"[click](javascript:alert(1))",
		"<img src=x onerror=alert(1) data-cms-edit=\"evil\">",
		":::component:unknown\ntitle: \"x\"\n:::",
		"<style>@import url(https://evil.example);</style>",
		"",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 32<<10 {
			return
		}
		out, err := r.RenderMarkdownForSite(nil, "nl", input)
		if err != nil {
			return
		}
		z := xhtml.NewTokenizer(strings.NewReader(string(out)))
		for {
			tt := z.Next()
			if tt == xhtml.ErrorToken {
				break
			}
			if tt == xhtml.StartTagToken || tt == xhtml.SelfClosingTagToken {
				tn, hasAttr := z.TagName()
				tag := strings.ToLower(string(tn))
				if tag == "script" {
					t.Fatalf("rendered markdown contained <script> element: %q", out)
				}
				for hasAttr {
					var key, val []byte
					key, val, hasAttr = z.TagAttr()
					k := strings.ToLower(string(key))
					if strings.HasPrefix(k, "on") {
						t.Fatalf("rendered markdown contained event handler %q: %q", k, out)
					}
					if k == "href" || k == "src" || k == "action" || k == "formaction" || k == "xlink:href" {
						v := strings.ToLower(strings.TrimSpace(string(val)))
						if strings.HasPrefix(v, "javascript:") || strings.HasPrefix(v, "vbscript:") {
							t.Fatalf("rendered markdown contained unsafe %s=%q: %q", k, v, out)
						}
					}
				}
			}
		}
	})
}
