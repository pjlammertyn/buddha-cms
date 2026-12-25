package main

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func (s *cmsServer) loadAdminPermissions(ctx context.Context) (*content.AdminPermissions, error) {
	fc, err := s.store.GetFile(ctx, s.draftBranch, "site/content/permissions.yaml")
	if err != nil && errors.Is(err, gitstore.ErrNotFound) {
		fc, err = s.store.GetFile(ctx, s.draftBranch, "content/permissions.yaml")
	}
	if err != nil {
		if errors.Is(err, gitstore.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return content.ParseAdminPermissions(fc.Content)
}

func (s *cmsServer) checkSectionAccess(ctx context.Context, r *http.Request, section string) (bool, error) {
	if s.auth == nil || !s.auth.Enabled() {
		return true, nil
	}
	perms, err := s.loadAdminPermissions(ctx)
	if err != nil {
		return false, err
	}
	return perms.AllowSection(section, s.userClaims(r)), nil
}

// hasAssignedRoles reports whether the OIDC claims contain at least one non-empty role.
func hasAssignedRoles(claims map[string]any) bool {
	if len(claims) == 0 {
		return false
	}
	raw, ok := claims["roles"]
	if !ok || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case []string:
		for _, item := range v {
			if strings.TrimSpace(item) != "" {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return true
			}
		}
	}
	return false
}

func (s *cmsServer) adminAccess(ctx context.Context, r *http.Request) renderer.AdminAccess {
	acc := renderer.DefaultAdminAccess()
	acc.CSPNonce = cspNonceFromContext(r.Context())
	if s.auth == nil || !s.auth.Enabled() {
		return acc
	}
	if !hasAssignedRoles(s.userClaims(r)) {
		return renderer.AdminAccess{
			NoRolesAssigned: true,
			CSPNonce:        acc.CSPNonce,
		}
	}
	acc.Settings, _ = s.checkSchemaAccess(ctx, r, "settings", false)
	return acc
}

func (s *cmsServer) filterVisibleSchemas(ctx context.Context, r *http.Request, schemas []*content.Schema) []*content.Schema {
	visible := make([]*content.Schema, 0, len(schemas))
	if s.auth != nil && s.auth.Enabled() && !hasAssignedRoles(s.userClaims(r)) {
		return visible
	}
	for _, sc := range schemas {
		if sc == nil {
			continue
		}
		if s.auth != nil && s.auth.Enabled() {
			allowed, err := s.checkSchemaAccess(ctx, r, sc.Name, false)
			if err != nil || !allowed {
				continue
			}
		}
		visible = append(visible, sc)
	}
	return visible
}

func (s *cmsServer) requireAssignedRoleAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth != nil && s.auth.Enabled() && !hasAssignedRoles(s.userClaims(r)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: no OIDC roles assigned"})
			return
		}
		h(w, r)
	}
}

func (s *cmsServer) requireAssignedRolePage(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth != nil && s.auth.Enabled() && !hasAssignedRoles(s.userClaims(r)) {
			http.Error(w, "403 Forbidden: no OIDC roles assigned", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func (s *cmsServer) requireSectionAPI(section string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		allowed, err := s.checkSectionAccess(r.Context(), r, section)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if !allowed {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient OIDC claims for " + section})
			return
		}
		h(w, r)
	}
}

func (s *cmsServer) requireAnySectionAPI(sections []string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil || !s.auth.Enabled() {
			h(w, r)
			return
		}
		perms, err := s.loadAdminPermissions(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		claims := s.userClaims(r)
		for _, section := range sections {
			if perms.AllowSection(section, claims) {
				h(w, r)
				return
			}
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient OIDC claims"})
	}
}

func (s *cmsServer) requireSectionPage(section string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		allowed, err := s.checkSectionAccess(r.Context(), r, section)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !allowed {
			http.Error(w, "403 Forbidden: insufficient OIDC claims for "+section, http.StatusForbidden)
			return
		}
		h(w, r)
	}
}
