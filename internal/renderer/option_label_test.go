package renderer

import (
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestRenderDoctorTranslatesSelectAndRadioOptions(t *testing.T) {
	rend, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("renderer.New failed: %v", err)
	}

	files := map[string][]byte{
		"content/doctors/dr-jan-nl.md": []byte("---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\nrole: Senior Consultant\navailability: accepting\n---\n\nBio NL.\n"),
		"content/doctors/dr-jan-fr.md": []byte("---\nlang: fr\nurl: /fr/medecins/dr-jan\ntitle: Dr. Jan\nrole: Senior Consultant\navailability: accepting\n---\n\nBio FR.\n"),
	}
	site, err := content.LoadFromFiles(files)
	if err != nil {
		t.Fatalf("LoadFromFiles failed: %v", err)
	}

	nlHTML, err := rend.RenderEntity(site, site.Entities["doctor"]["dr-jan-nl"], nil, false)
	if err != nil {
		t.Fatalf("RenderEntity nl failed: %v", err)
	}
	if !strings.Contains(string(nlHTML), "Senior Consulent") || !strings.Contains(string(nlHTML), "Nieuwe patiënten welkom") {
		t.Fatalf("expected Dutch translated role & availability in rendered HTML, got:\n%s", string(nlHTML))
	}

	frHTML, err := rend.RenderEntity(site, site.Entities["doctor"]["dr-jan-fr"], nil, false)
	if err != nil {
		t.Fatalf("RenderEntity fr failed: %v", err)
	}
	if !strings.Contains(string(frHTML), "Consultant Senior") || !strings.Contains(string(frHTML), "Nouveaux patients acceptés") {
		t.Fatalf("expected French translated role & availability in rendered HTML, got:\n%s", string(frHTML))
	}
}
