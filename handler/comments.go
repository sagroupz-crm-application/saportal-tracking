// Package handler — comments.go: append-only visit remarks with @mentions.
package handler

import (
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"

	"tracking/services"
)

var mentionRe = regexp.MustCompile(`@([\w.+-]+@[\w-]+\.[\w.]+)`)

// AddComment appends a comment; @emails trigger in-app + email notifications.
func (h *Handler) AddComment(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	visitID := services.IDFromPath(r, "id")
	var req struct {
		Body string `json:"body"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Body == "" {
		services.Error(w, r, services.BadRequest("body is required"))
		return
	}
	// Parse @mentions server-side and resolve to organization users (FR-6.5).
	mentions := mentionRe.FindAllStringSubmatch(req.Body, -1)
	mentionedIDs := []uuid.UUID{}
	for _, m := range mentions {
		var uid uuid.UUID
		err := h.DB.QueryRow(r.Context(),
			`SELECT id FROM users WHERE org_id = $1 AND lower(email::text) = lower($2) AND is_active`,
			p.OrgID, m[1]).Scan(&uid)
		if err == nil {
			mentionedIDs = append(mentionedIDs, uid)
		}
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO visit_comments (org_id, visit_id, user_id, body, mentioned)
		VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		p.OrgID, visitID, p.UserID, req.Body, mentionedIDs).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	// One in-app notification per mentioned user; the notification service
	// dispatches the email (FR-6.4/6.5).
	for _, uid := range mentionedIDs {
		h.notify(r, uid, "mention", "You were mentioned in a visit remark",
			req.Body, "/visits/"+visitID)
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "mentioned": mentionedIDs})
}

// ListComments returns the append-only comment thread of a visit.
func (h *Handler) ListComments(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT c.id, c.user_id, u.name, c.body, c.mentioned, c.created_at
		FROM visit_comments c JOIN users u ON u.id = c.user_id
		WHERE c.visit_id = $1 AND c.org_id = $2 ORDER BY c.created_at`,
		services.IDFromPath(r, "id"), p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, uid uuid.UUID
		var uname, body string
		var mentioned []uuid.UUID
		var at time.Time
		if err := rows.Scan(&id, &uid, &uname, &body, &mentioned, &at); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "user_id": uid, "user_name": uname,
			"body": body, "mentioned": mentioned, "created_at": at})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}
