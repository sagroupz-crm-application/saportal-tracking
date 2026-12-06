package handler

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"tracking/services"
)

func (h *Handler) AddBeatChecklistItem(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Title    string `json:"title"`
		Position int    `json:"position"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 300 {
		services.Error(w, r, services.BadRequest("checklist title is required and must be at most 300 characters"))
		return
	}
	var itemID uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO beat_task_checklist(org_id,task_id,title,position)
			VALUES($1,$2,$3,$4) RETURNING id`, p.OrgID, id, req.Title, req.Position).Scan(&itemID); err != nil {
			return err
		}
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "checklist_added", `{"title":"`+req.Title+`"}`)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": itemID}})
}

func (h *Handler) UpdateBeatChecklistItem(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	itemID, itemErr := uuid.Parse(services.IDFromPath(r, "itemID"))
	if err != nil || itemErr != nil {
		services.Error(w, r, services.BadRequest("invalid checklist item"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Title    *string `json:"title"`
		Done     *bool   `json:"done"`
		Position *int    `json:"position"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Title != nil {
		trimmed := strings.TrimSpace(*req.Title)
		if trimmed == "" || len(trimmed) > 300 {
			services.Error(w, r, services.BadRequest("invalid checklist title"))
			return
		}
		req.Title = &trimmed
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE beat_task_checklist SET title=COALESCE($3,title),position=COALESCE($4,position),
		completed_at=CASE WHEN $5::boolean IS NULL THEN completed_at WHEN $5::boolean THEN COALESCE(completed_at,now()) ELSE NULL END,
		completed_by=CASE WHEN $5::boolean IS NULL THEN completed_by WHEN $5::boolean THEN $6 ELSE NULL END
		WHERE id=$1 AND task_id=$2`, itemID, id, req.Title, req.Position, req.Done, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("checklist item not found"))
		return
	}
	_ = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "checklist_updated", `{}`)
	})
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"updated": true}})
}

func (h *Handler) DeleteBeatChecklistItem(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	itemID, itemErr := uuid.Parse(services.IDFromPath(r, "itemID"))
	if err != nil || itemErr != nil {
		services.Error(w, r, services.BadRequest("invalid checklist item"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM beat_task_checklist WHERE id=$1 AND task_id=$2`, itemID, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("checklist item not found"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) AddBeatTaskComment(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Body         string      `json:"body"`
		MentionedIDs []uuid.UUID `json:"mentioned_ids"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Body = strings.TrimSpace(req.Body)
	if req.Body == "" || len(req.Body) > 10000 {
		services.Error(w, r, services.BadRequest("comment is required and must be at most 10000 characters"))
		return
	}
	mentioned := []uuid.UUID{}
	seen := map[uuid.UUID]bool{}
	for _, uid := range req.MentionedIDs {
		if seen[uid] {
			continue
		}
		var ok bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1
			AND workspace_id=client_workspace_id($2) AND is_active)`, uid, p.OrgID).Scan(&ok); err == nil && ok {
			mentioned = append(mentioned, uid)
			seen[uid] = true
		}
	}
	var commentID uuid.UUID
	var title string
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO beat_task_comments(org_id,task_id,author_id,body,mentioned)
			VALUES($1,$2,$3,$4,$5) RETURNING id`, p.OrgID, id, p.UserID, req.Body, mentioned).Scan(&commentID); err != nil {
			return err
		}
		_ = h.DB.QueryRow(r.Context(), `SELECT title FROM beat_tasks WHERE id=$1`, id).Scan(&title)
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "commented", `{}`)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	recipients := map[uuid.UUID]bool{}
	rows, _ := h.DB.Query(r.Context(), `SELECT user_id FROM beat_task_assignees WHERE task_id=$1 UNION SELECT created_by FROM beat_tasks WHERE id=$1 AND created_by IS NOT NULL`, id)
	if rows != nil {
		for rows.Next() {
			var uid uuid.UUID
			if rows.Scan(&uid) == nil && uid != p.UserID {
				recipients[uid] = true
			}
		}
		rows.Close()
	}
	for uid := range recipients {
		h.notify(r, uid, "follow_up", "New comment on "+title, req.Body, "/beat-plans?task="+id.String())
	}
	for _, uid := range mentioned {
		if uid != p.UserID {
			h.notify(r, uid, "mention", "You were mentioned on "+title, req.Body, "/beat-plans?task="+id.String())
		}
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": commentID, "mentioned": mentioned}})
}

func (h *Handler) ToggleBeatReaction(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Reaction  string     `json:"reaction"`
		CommentID *uuid.UUID `json:"comment_id"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if !map[string]bool{"like": true, "love": true, "acknowledged": true, "celebrate": true}[req.Reaction] {
		services.Error(w, r, services.BadRequest("invalid reaction"))
		return
	}
	var existing uuid.UUID
	query := `SELECT id FROM beat_task_reactions WHERE task_id=$1 AND user_id=$2 AND reaction=$3 AND comment_id IS NULL`
	args := []any{id, p.UserID, req.Reaction}
	if req.CommentID != nil {
		query = `SELECT id FROM beat_task_reactions WHERE task_id=$1 AND user_id=$2 AND reaction=$3 AND comment_id=$4`
		args = append(args, *req.CommentID)
	}
	_ = h.DB.QueryRow(r.Context(), query, args...).Scan(&existing)
	active := false
	if existing != uuid.Nil {
		_, err = h.DB.Exec(r.Context(), `DELETE FROM beat_task_reactions WHERE id=$1`, existing)
	} else {
		err = h.DB.QueryRow(r.Context(), `INSERT INTO beat_task_reactions(org_id,task_id,comment_id,user_id,reaction)
			VALUES($1,$2,$3,$4,$5) RETURNING id`, p.OrgID, id, req.CommentID, p.UserID, req.Reaction).Scan(&existing)
		active = err == nil
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"active": active, "reaction": req.Reaction}})
}

func (h *Handler) NudgeBeatTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var title string
	if err := h.DB.QueryRow(r.Context(), `SELECT title FROM beat_tasks WHERE id=$1`, id).Scan(&title); err != nil {
		services.Error(w, r, services.NotFound("task not found"))
		return
	}
	count := 0
	rows, err := h.DB.Query(r.Context(), `SELECT user_id FROM beat_task_assignees WHERE task_id=$1 AND user_id<>$2`, id, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for rows.Next() {
		var uid uuid.UUID
		if rows.Scan(&uid) == nil {
			h.notify(r, uid, "reminder", "Follow-up requested: "+title, "A teammate asked for an update.", "/beat-plans?task="+id.String())
			count++
		}
	}
	rows.Close()
	_ = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "nudged", `{}`)
	})
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"notified": count}})
}

func (h *Handler) AddBeatExternalAttachment(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Filename string `json:"filename"`
		URL      string `json:"url"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	parsed, parseErr := url.ParseRequestURI(strings.TrimSpace(req.URL))
	if parseErr != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		services.Error(w, r, services.BadRequest("a valid http or https URL is required"))
		return
	}
	req.Filename = strings.TrimSpace(req.Filename)
	if req.Filename == "" {
		req.Filename = parsed.Hostname()
	}
	var attachmentID uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO beat_task_attachments(org_id,task_id,filename,external_url,uploaded_by)
			VALUES($1,$2,$3,$4,$5) RETURNING id`, p.OrgID, id, req.Filename, parsed.String(), p.UserID).Scan(&attachmentID); err != nil {
			return err
		}
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "attachment_added", `{}`)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": attachmentID}})
}
