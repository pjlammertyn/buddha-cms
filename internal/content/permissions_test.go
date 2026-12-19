package content

import "testing"

func TestAdminPermissionsAllowAndDeny(t *testing.T) {
	raw := []byte(`
media:
  allow:
    roles: [cms.editor, cms.admin]
  deny:
    groups: [blocked-media]
templates:
  allow:
    roles: [cms.admin, cms.developer]
css:
  allow:
    roles: [cms.admin]
content_types:
  doctor:
    allow:
      roles: [cms.editor, cms.admin]
    deny:
      email: [suspended@example.com]
  settings:
    allow:
      roles: [cms.admin]
`)
	perms, err := ParseAdminPermissions(raw)
	if err != nil {
		t.Fatalf("ParseAdminPermissions failed: %v", err)
	}

	editor := map[string]any{"roles": []string{"cms.editor"}, "email": "editor@example.com"}
	blockedEditor := map[string]any{"roles": []string{"cms.editor"}, "groups": []string{"blocked-media"}}
	suspendedEditor := map[string]any{"roles": []string{"cms.editor"}, "email": "suspended@example.com"}
	admin := map[string]any{"roles": []string{"cms.admin"}}

	// Editor can access media and doctor, but not templates, css, or settings
	if !perms.AllowSection("media", editor) {
		t.Fatal("expected editor to have media access")
	}
	if perms.AllowSection("templates", editor) {
		t.Fatal("expected editor to be denied templates access")
	}
	if perms.AllowSection("css", editor) {
		t.Fatal("expected editor to be denied css access")
	}
	if !perms.AllowContentType("doctor", editor) {
		t.Fatal("expected editor to have doctor content type access")
	}
	if perms.AllowContentType("settings", editor) {
		t.Fatal("expected editor to be denied settings content type access")
	}

	// Deny always takes precedence over allow
	if perms.AllowSection("media", blockedEditor) {
		t.Fatal("expected deny group to override allow role for media")
	}
	if perms.AllowContentType("doctor", suspendedEditor) {
		t.Fatal("expected deny email to override allow role for doctor")
	}

	// Admin has full access
	for _, sec := range []string{"media", "templates", "schemas", "css", "publish"} {
		if !perms.AllowSection(sec, admin) {
			t.Fatalf("expected admin to have access to section %q", sec)
		}
	}
	if !perms.AllowContentType("settings", admin) {
		t.Fatal("expected admin to have settings access")
	}
}
