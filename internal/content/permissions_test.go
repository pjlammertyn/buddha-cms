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

	// Admin has access to explicitly configured sections only.
	for _, sec := range []string{"media", "templates", "css"} {
		if !perms.AllowSection(sec, admin) {
			t.Fatalf("expected admin to have access to section %q", sec)
		}
	}
	// Sections omitted from permissions.yaml fail closed for all users.
	for _, sec := range []string{"widgets", "schemas", "publish", "forms", "mcp"} {
		if perms.AllowSection(sec, admin) {
			t.Fatalf("expected admin to be denied omitted section %q", sec)
		}
		if perms.AllowSection(sec, editor) {
			t.Fatalf("expected editor to be denied omitted section %q", sec)
		}
	}
	if !perms.AllowContentType("settings", admin) {
		t.Fatal("expected admin to have settings access")
	}
}

func TestAdminPermissionsFailClosed(t *testing.T) {
	admin := map[string]any{"roles": []string{"cms.admin"}, "groups": []string{"staff"}}

	// Nil AdminPermissions (missing permissions.yaml) denies all sections.
	var nilPerms *AdminPermissions
	for _, sec := range []string{"media", "forms", "templates", "widgets", "schemas", "css", "publish", "mcp", "unknown", ""} {
		if nilPerms.AllowSection(sec, admin) {
			t.Fatalf("expected nil AdminPermissions to deny section %q", sec)
		}
	}

	// ClaimRule with empty or missing allow map fails closed.
	emptyRules := []struct {
		name string
		rule ClaimRule
	}{
		{"zero_value", ClaimRule{}},
		{"empty_allow_map", ClaimRule{Allow: map[string][]string{}}},
		{"empty_allow_slice", ClaimRule{Allow: map[string][]string{"roles": {}}}},
		{"deny_only", ClaimRule{Deny: map[string][]string{"groups": {"blocked"}}}},
	}
	for _, tc := range emptyRules {
		if tc.rule.Allowed(admin) {
			t.Fatalf("expected ClaimRule %s to deny admin claims", tc.name)
		}
		if tc.rule.Allowed(nil) {
			t.Fatalf("expected ClaimRule %s to deny nil claims", tc.name)
		}
	}

	// Parsed YAML with empty allow maps, omitted sections, or deny-only rules fails closed.
	raw := []byte(`
media:
  allow: {}
  deny: {}
forms: {}
templates:
  deny:
    groups: [blocked]
content_types:
  settings: {}
`)
	perms, err := ParseAdminPermissions(raw)
	if err != nil {
		t.Fatalf("ParseAdminPermissions failed: %v", err)
	}
	for _, sec := range []string{"media", "forms", "templates", "schemas", "unknown"} {
		if perms.AllowSection(sec, admin) {
			t.Fatalf("expected section %q to fail closed for admin", sec)
		}
	}
	if perms.AllowContentType("settings", admin) {
		t.Fatal("expected explicit content_types entry with empty allow to fail closed")
	}
	if !perms.AllowContentType("page", admin) {
		t.Fatal("expected unlisted content type to defer to schema permissions")
	}

	// Explicit widgets rule grants access only to matching claims, independent of templates/admin.
	widgetPerms, err := ParseAdminPermissions([]byte(`
templates:
  allow:
    roles: [cms.admin, cms.developer]
widgets:
  allow:
    roles: [cms.widget_dev]
`))
	if err != nil {
		t.Fatalf("ParseAdminPermissions widget rules failed: %v", err)
	}
	widgetDev := map[string]any{"roles": []string{"cms.widget_dev"}}
	templateDev := map[string]any{"roles": []string{"cms.developer"}}
	if !widgetPerms.AllowSection("widgets", widgetDev) {
		t.Fatal("expected cms.widget_dev to have widgets access")
	}
	if widgetPerms.AllowSection("templates", widgetDev) {
		t.Fatal("expected cms.widget_dev to be denied templates access")
	}
	if widgetPerms.AllowSection("widgets", templateDev) || widgetPerms.AllowSection("widgets", admin) {
		t.Fatal("expected non-widget roles to be denied widgets access")
	}
}
