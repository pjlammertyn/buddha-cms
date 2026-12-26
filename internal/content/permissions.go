package content

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ClaimRule defines allow and deny (disallow) JWT claim rules for a CMS section or content type.
// Each map key is a JWT claim name (e.g. "roles", "groups", "email", "preferred_username")
// and the value is a list of matching claim values.
// Evaluation order (fail-closed):
//  1. If any claim matches Deny, access is denied.
//  2. If Allow is empty, access is denied.
//  3. Access is granted only if at least one claim matches Allow.
type ClaimRule struct {
	Allow map[string][]string `yaml:"allow,omitempty" json:"allow,omitempty"`
	Deny  map[string][]string `yaml:"deny,omitempty" json:"deny,omitempty"`
}

// Allowed reports whether claims satisfy this ClaimRule.
// Fails closed when Allow is empty or Deny matches.
func (r ClaimRule) Allowed(claims map[string]any) bool {
	if len(r.Deny) > 0 && matchesAnyClaim(r.Deny, claims) {
		return false
	}
	if len(r.Allow) == 0 {
		return false
	}
	return matchesAnyClaim(r.Allow, claims)
}

// AdminPermissions holds claim-based allow/deny rules for admin sections and specific content types,
// loaded from content/permissions.yaml.
type AdminPermissions struct {
	Media        ClaimRule            `yaml:"media,omitempty" json:"media,omitempty"`
	Forms        ClaimRule            `yaml:"forms,omitempty" json:"forms,omitempty"`
	Templates    ClaimRule            `yaml:"templates,omitempty" json:"templates,omitempty"`
	Widgets      ClaimRule            `yaml:"widgets,omitempty" json:"widgets,omitempty"`
	Schemas      ClaimRule            `yaml:"schemas,omitempty" json:"schemas,omitempty"`
	CSS          ClaimRule            `yaml:"css,omitempty" json:"css,omitempty"`
	Publish      ClaimRule            `yaml:"publish,omitempty" json:"publish,omitempty"`
	MCP          ClaimRule            `yaml:"mcp,omitempty" json:"mcp,omitempty"`
	ContentTypes map[string]ClaimRule `yaml:"content_types,omitempty" json:"content_types,omitempty"`
}

// ParseAdminPermissions decodes content/permissions.yaml.
func ParseAdminPermissions(data []byte) (*AdminPermissions, error) {
	var p AdminPermissions
	if err := yaml.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("content: parse admin permissions: %w", err)
	}
	return &p, nil
}

// AllowSection checks whether claims grant access to an admin section:
// "media", "forms", "templates", "widgets", "schemas", "css", "publish", or "mcp".
// Fails closed when p is nil, the section's allow map is empty/omitted, or the section is unknown.
func (p *AdminPermissions) AllowSection(section string, claims map[string]any) bool {
	if p == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(section)) {
	case "media":
		return p.Media.Allowed(claims)
	case "forms":
		return p.Forms.Allowed(claims)
	case "templates":
		return p.Templates.Allowed(claims)
	case "widgets":
		return p.Widgets.Allowed(claims)
	case "schemas":
		return p.Schemas.Allowed(claims)
	case "css":
		return p.CSS.Allowed(claims)
	case "publish":
		return p.Publish.Allowed(claims)
	case "mcp":
		return p.MCP.Allowed(claims)
	default:
		return false
	}
}

// WidgetsHasNonPublisherGrant reports whether permissions.yaml grants the `widgets` section
// to any claim value that does not also satisfy the `publish` section rules.
func (p *AdminPermissions) WidgetsHasNonPublisherGrant() bool {
	if p == nil || len(p.Widgets.Allow) == 0 {
		return false
	}
	for claimKey, vals := range p.Widgets.Allow {
		for _, raw := range vals {
			v := strings.TrimSpace(raw)
			if v == "" {
				continue
			}
			synthetic := map[string]any{claimKey: []string{v}}
			if p.Widgets.Allowed(synthetic) && !p.Publish.Allowed(synthetic) {
				return true
			}
		}
	}
	return false
}

// HasContentTypeRule reports whether permissions.yaml declares an explicit content_types rule for entityType.
func (p *AdminPermissions) HasContentTypeRule(entityType string) bool {
	if p == nil || len(p.ContentTypes) == 0 {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(entityType))
	if _, ok := p.ContentTypes[key]; ok {
		return true
	}
	canonical := strings.TrimSuffix(key, "s")
	_, ok := p.ContentTypes[canonical]
	return ok
}

// AllowContentTypeAccess evaluates combined permissions.yaml + schema claim rules for a content type.
// Writes always fail closed when permissions.write is omitted or empty; reads fail closed when neither
// permissions.yaml nor the schema declares a rule for the content type.
func AllowContentTypeAccess(perms *AdminPermissions, sc *Schema, claims map[string]any, requireWrite bool) bool {
	if sc == nil {
		return false
	}
	if requireWrite {
		return perms.AllowContentType(sc.Name, claims) && sc.CanWrite(claims)
	}
	if !perms.HasContentTypeRule(sc.Name) && !sc.HasPermissionRule() {
		return false
	}
	return perms.AllowContentType(sc.Name, claims) && sc.CanRead(claims)
}

// AllowContentType checks whether claims grant access to a specific content type (e.g. "doctor", "specialism", "settings").
func (p *AdminPermissions) AllowContentType(entityType string, claims map[string]any) bool {
	if p == nil || len(p.ContentTypes) == 0 {
		return true
	}
	key := strings.ToLower(strings.TrimSpace(entityType))
	if rule, ok := p.ContentTypes[key]; ok {
		return rule.Allowed(claims)
	}
	canonical := strings.TrimSuffix(key, "s")
	if rule, ok := p.ContentTypes[canonical]; ok {
		return rule.Allowed(claims)
	}
	return true
}
