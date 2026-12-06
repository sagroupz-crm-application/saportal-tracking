package routes

import (
	"net/http"
	"strings"

	"tracking/services"
)

// RequireFeature blocks an API module only when its workspace flag is the JSON
// boolean false. Optional prefixes let tracking protect attendance separately
// from visits and beat plans.
func RequireFeature(db *services.Pool, feature string, prefixes ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(prefixes) > 0 {
				matched := false
				for _, prefix := range prefixes {
					if strings.HasPrefix(r.URL.Path, prefix) {
						matched = true
						break
					}
				}
				if !matched {
					next.ServeHTTP(w, r)
					return
				}
			}
			p, ok := services.FromContext(r.Context())
			if !ok {
				services.Error(w, r, services.Unauthorized("unauthenticated"))
				return
			}
			var enabled bool
			if err := db.QueryRow(r.Context(), `SELECT COALESCE(settings->'features'->$2,'true'::jsonb) <> 'false'::jsonb
				FROM client_workspaces WHERE id=client_workspace_id($1)`, p.OrgID, feature).Scan(&enabled); err != nil {
				services.Error(w, r, err)
				return
			}
			if !enabled {
				services.Error(w, r, services.Forbidden(feature+" is disabled for this client workspace"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
