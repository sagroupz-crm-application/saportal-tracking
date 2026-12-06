package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"tracking/services"
)

const maxCollaborationNoteDocumentBytes = 1000000

type collaborationNoteRequest struct {
	Title           string          `json:"title"`
	Content         json.RawMessage `json:"content"`
	ExpectedVersion int             `json:"expected_version"`
	ContentText     string          `json:"-"`
}

type collaborationNoteDTO struct {
	ID             uuid.UUID       `json:"id"`
	SpaceID        uuid.UUID       `json:"space_id"`
	Title          string          `json:"title"`
	Content        json.RawMessage `json:"content"`
	ContentText    string          `json:"content_text"`
	CurrentVersion int             `json:"current_version"`
	Status         string          `json:"status"`
	IsActive       bool            `json:"is_active"`
	CreatedBy      *uuid.UUID      `json:"created_by"`
	CreatorName    string          `json:"creator_name"`
	UpdatedBy      *uuid.UUID      `json:"updated_by"`
	UpdaterName    string          `json:"updater_name"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	DeletedAt      *time.Time      `json:"deleted_at"`
	DeletedBy      *uuid.UUID      `json:"deleted_by"`
}

type collaborationNoteVersionDTO struct {
	ID          uuid.UUID       `json:"id"`
	NoteID      uuid.UUID       `json:"note_id"`
	Version     int             `json:"version"`
	Title       string          `json:"title"`
	Content     json.RawMessage `json:"content"`
	ContentText string          `json:"content_text"`
	CreatedBy   *uuid.UUID      `json:"created_by"`
	CreatorName string          `json:"creator_name"`
	CreatedAt   time.Time       `json:"created_at"`
}

type collaborationDocumentNode struct {
	Type    string                      `json:"type"`
	Text    string                      `json:"text"`
	Content []collaborationDocumentNode `json:"content"`
}

func collaborationDocumentText(content json.RawMessage) (string, error) {
	if len(content) == 0 || len(content) > maxCollaborationNoteDocumentBytes || !json.Valid(content) {
		return "", services.BadRequest("note content must be a valid TipTap document of at most 1 MB")
	}
	var root collaborationDocumentNode
	if err := json.Unmarshal(content, &root); err != nil || root.Type != "doc" {
		return "", services.BadRequest("note content must be a TipTap document")
	}
	parts := []string{}
	var visit func(collaborationDocumentNode)
	visit = func(node collaborationDocumentNode) {
		if node.Type == "text" && strings.TrimSpace(node.Text) != "" {
			parts = append(parts, node.Text)
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	visit(root)
	text := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	if text == "" || len(text) > 200000 {
		return "", services.BadRequest("note content must contain searchable text of at most 200,000 characters")
	}
	return text, nil
}

func normalizeCollaborationNoteRequest(req *collaborationNoteRequest, editing bool) error {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 200 {
		return services.BadRequest("note title is required and must be at most 200 characters")
	}
	text, err := collaborationDocumentText(req.Content)
	if err != nil {
		return err
	}
	req.ContentText = text
	if editing && req.ExpectedVersion < 1 {
		return services.BadRequest("expected_version is required when editing a note")
	}
	return nil
}

func normalizeCollaborationNoteView(value string) (string, error) {
	if value == "" {
		return "all", nil
	}
	switch value {
	case "all", "active", "inactive", "deleted":
		return value, nil
	default:
		return "", services.BadRequest("view must be all, active, inactive, or deleted")
	}
}

func collaborationNoteID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(services.IDFromPath(r, "noteID"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, services.BadRequest("invalid collaboration note id")
	}
	return id, nil
}

const collaborationNoteSelect = `
SELECT n.id,n.space_id,n.title,to_json(n.content),n.content_text,n.current_version,n.status,n.is_active,
       n.created_by,COALESCE(creator.name,''),n.updated_by,COALESCE(updater.name,''),
       n.created_at,n.updated_at,n.deleted_at,n.deleted_by
FROM collaboration_notes n
LEFT JOIN users creator ON creator.id=n.created_by
LEFT JOIN users updater ON updater.id=n.updated_by`

func scanCollaborationNote(scan func(...any) error) (collaborationNoteDTO, error) {
	var note collaborationNoteDTO
	err := scan(&note.ID, &note.SpaceID, &note.Title, &note.Content, &note.ContentText,
		&note.CurrentVersion, &note.Status, &note.IsActive, &note.CreatedBy, &note.CreatorName,
		&note.UpdatedBy, &note.UpdaterName, &note.CreatedAt, &note.UpdatedAt, &note.DeletedAt, &note.DeletedBy)
	return note, err
}

func (h *Handler) collaborationNoteAccess(r *http.Request, spaceID, noteID uuid.UUID) (collaborationNoteDTO, error) {
	note, err := scanCollaborationNote(h.DB.QueryRow(r.Context(), collaborationNoteSelect+`
		WHERE n.id=$1 AND n.space_id=$2`, noteID, spaceID).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return collaborationNoteDTO{}, services.NotFound("collaboration note not found")
	}
	return note, err
}

func requireCollaborationNoteManager(space collaborationSpaceDTO, note collaborationNoteDTO, userID uuid.UUID) error {
	if space.MyRole == "owner" || (note.CreatedBy != nil && *note.CreatedBy == userID) {
		return nil
	}
	return services.Forbidden("only the note author or space owner can manage this note")
}

func (h *Handler) noteMutationAccess(r *http.Request, p services.Principal) (collaborationSpaceDTO, collaborationNoteDTO, error) {
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		return collaborationSpaceDTO{}, collaborationNoteDTO{}, err
	}
	noteID, err := collaborationNoteID(r)
	if err != nil {
		return collaborationSpaceDTO{}, collaborationNoteDTO{}, err
	}
	space, err := h.collaborationSpaceAccess(r, p, spaceID)
	if err != nil {
		return collaborationSpaceDTO{}, collaborationNoteDTO{}, err
	}
	note, err := h.collaborationNoteAccess(r, spaceID, noteID)
	if err != nil {
		return collaborationSpaceDTO{}, collaborationNoteDTO{}, err
	}
	return space, note, nil
}

func (h *Handler) ListCollaborationNotes(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.collaborationSpaceAccess(r, p, spaceID); err != nil {
		services.Error(w, r, err)
		return
	}
	view, err := normalizeCollaborationNoteView(r.URL.Query().Get("view"))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	rows, err := h.DB.Query(r.Context(), collaborationNoteSelect+`
		WHERE n.space_id=$1
		  AND (($2='deleted' AND NOT n.is_active) OR ($2<>'deleted' AND n.is_active))
		  AND ($2 NOT IN ('active','inactive') OR n.status=$2)
		  AND ($3='' OR n.title ILIKE '%'||$3||'%' OR n.content_text ILIKE '%'||$3||'%')
		ORDER BY n.updated_at DESC,n.title LIMIT 500`, spaceID, view, q)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	notes := []collaborationNoteDTO{}
	for rows.Next() {
		note, scanErr := scanCollaborationNote(rows.Scan)
		if scanErr != nil {
			services.Error(w, r, scanErr)
			return
		}
		notes = append(notes, note)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": notes})
}

func (h *Handler) GetCollaborationNote(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	_, note, err := h.noteMutationAccess(r, p)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": note})
}

func (h *Handler) CreateCollaborationNote(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, spaceID)
	if err == nil {
		err = requireMutableCollaborationSpace(space)
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req collaborationNoteRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeCollaborationNoteRequest(&req, false); err != nil {
		services.Error(w, r, err)
		return
	}
	var noteID uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO collaboration_notes
			(workspace_id,org_id,space_id,title,content,content_text,created_by,updated_by)
			VALUES($1,$2,$3,$4,$5::jsonb,$6,$7,$7) RETURNING id`, space.WorkspaceID, space.OrgID, spaceID,
			req.Title, string(req.Content), req.ContentText, p.UserID).Scan(&noteID); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO collaboration_note_versions
			(workspace_id,org_id,space_id,note_id,version,title,content,content_text,created_by)
			VALUES($1,$2,$3,$4,1,$5,$6::jsonb,$7,$8)`, space.WorkspaceID, space.OrgID, spaceID, noteID,
			req.Title, string(req.Content), req.ContentText, p.UserID); err != nil {
			return err
		}
		_, err := tx.Exec(r.Context(), `UPDATE collaboration_spaces SET updated_at=now() WHERE id=$1`, spaceID)
		return err
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_note", noteID, "created", `{}`,
		collaborationAuditDetails(map[string]any{"space_id": spaceID, "title": req.Title, "version": 1}))
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": noteID, "current_version": 1}})
}

func (h *Handler) UpdateCollaborationNote(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	space, note, err := h.noteMutationAccess(r, p)
	if err == nil {
		err = requireMutableCollaborationSpace(space)
	}
	if err == nil {
		err = requireCollaborationNoteManager(space, note, p.UserID)
	}
	if err == nil && (!note.IsActive || note.Status != "active") {
		err = services.Conflict("only active notes can be edited")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req collaborationNoteRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeCollaborationNoteRequest(&req, true); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.ExpectedVersion != note.CurrentVersion {
		services.Error(w, r, services.Conflict("this note changed after you opened it; reload the latest version before saving"))
		return
	}
	var nextVersion int
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		err := tx.QueryRow(r.Context(), `UPDATE collaboration_notes
			SET title=$3,content=$4::jsonb,content_text=$5,current_version=current_version+1,updated_by=$2,updated_at=now()
			WHERE id=$1 AND current_version=$6 AND is_active AND status='active' RETURNING current_version`,
			note.ID, p.UserID, req.Title, string(req.Content), req.ContentText, req.ExpectedVersion).Scan(&nextVersion)
		if errors.Is(err, pgx.ErrNoRows) {
			return services.Conflict("this note changed after you opened it; reload the latest version before saving")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO collaboration_note_versions
			(workspace_id,org_id,space_id,note_id,version,title,content,content_text,created_by)
			VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9)`, space.WorkspaceID, space.OrgID, space.ID, note.ID,
			nextVersion, req.Title, string(req.Content), req.ContentText, p.UserID); err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `UPDATE collaboration_spaces SET updated_at=now() WHERE id=$1`, space.ID)
		return err
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_note", note.ID, "updated",
		collaborationAuditDetails(map[string]any{"title": note.Title, "version": note.CurrentVersion}),
		collaborationAuditDetails(map[string]any{"title": req.Title, "version": nextVersion}))
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": note.ID, "current_version": nextVersion}})
}

func (h *Handler) UpdateCollaborationNoteStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	space, note, err := h.noteMutationAccess(r, p)
	if err == nil {
		err = requireMutableCollaborationSpace(space)
	}
	if err == nil {
		err = requireCollaborationNoteManager(space, note, p.UserID)
	}
	if err == nil && !note.IsActive {
		err = services.Conflict("restore this note before changing its status")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		Status string `json:"status"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	status, err := normalizeCollaborationStatus(req.Status)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE collaboration_notes SET status=$2,updated_by=$3,updated_at=now()
		WHERE id=$1 AND is_active`, note.ID, status, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_note", note.ID, "status_changed",
		collaborationAuditDetails(map[string]any{"status": note.Status}), collaborationAuditDetails(map[string]any{"status": status}))
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": note.ID, "status": status}})
}

func (h *Handler) DeleteCollaborationNote(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	space, note, err := h.noteMutationAccess(r, p)
	if err == nil {
		err = requireMutableCollaborationSpace(space)
	}
	if err == nil {
		err = requireCollaborationNoteManager(space, note, p.UserID)
	}
	if err == nil && !note.IsActive {
		err = services.Conflict("this note is already in Trash")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE collaboration_notes
		SET is_active=false,deleted_at=now(),deleted_by=$2,updated_by=$2,updated_at=now()
		WHERE id=$1 AND is_active`, note.ID, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_note", note.ID, "soft_deleted", `{}`, `{"is_active":false}`)
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": note.ID, "is_active": false}})
}

func (h *Handler) RestoreCollaborationNote(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	space, note, err := h.noteMutationAccess(r, p)
	if err == nil {
		err = requireMutableCollaborationSpace(space)
	}
	if err == nil {
		err = requireCollaborationNoteManager(space, note, p.UserID)
	}
	if err == nil && note.IsActive {
		err = services.Conflict("this note is not in Trash")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE collaboration_notes
		SET is_active=true,status='inactive',deleted_at=NULL,deleted_by=NULL,updated_by=$2,updated_at=now()
		WHERE id=$1 AND NOT is_active`, note.ID, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_note", note.ID, "restored", `{"is_active":false}`, `{"is_active":true,"status":"inactive"}`)
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": note.ID, "is_active": true, "status": "inactive"}})
}

func (h *Handler) ListCollaborationNoteVersions(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	_, note, err := h.noteMutationAccess(r, p)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	rows, err := h.DB.Query(r.Context(), `SELECT v.id,v.note_id,v.version,v.title,to_json(v.content),v.content_text,
		v.created_by,COALESCE(u.name,''),v.created_at
		FROM collaboration_note_versions v LEFT JOIN users u ON u.id=v.created_by
		WHERE v.note_id=$1 ORDER BY v.version DESC`, note.ID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	versions := []collaborationNoteVersionDTO{}
	for rows.Next() {
		var version collaborationNoteVersionDTO
		if scanErr := rows.Scan(&version.ID, &version.NoteID, &version.Version, &version.Title, &version.Content,
			&version.ContentText, &version.CreatedBy, &version.CreatorName, &version.CreatedAt); scanErr != nil {
			services.Error(w, r, scanErr)
			return
		}
		versions = append(versions, version)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": versions})
}
