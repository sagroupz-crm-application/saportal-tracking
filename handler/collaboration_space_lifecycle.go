package handler

import (
	"encoding/json"
	"net/http"

	"tracking/services"
)

func collaborationAuditDetails(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `{}`
	}
	return string(encoded)
}

func normalizeCollaborationStatus(value string) (string, error) {
	switch value {
	case "active", "inactive":
		return value, nil
	default:
		return "", services.BadRequest("status must be active or inactive")
	}
}

func requireMutableCollaborationSpace(space collaborationSpaceDTO) error {
	if !space.IsActive {
		return services.Conflict("this space is in Trash; restore it before making changes")
	}
	if space.Status != "active" {
		return services.Conflict("this space is inactive; reactivate it before making changes")
	}
	return nil
}

// RequireMutableCollaborationSpace protects existing member/task mutations and
// new note mutations without changing their established endpoint contracts.
func (h *Handler) RequireMutableCollaborationSpace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := services.FromContext(r.Context())
		id, err := collaborationSpaceID(r)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		space, err := h.collaborationSpaceAccess(r, p, id)
		if err == nil {
			err = requireMutableCollaborationSpace(space)
		}
		if err != nil {
			services.Error(w, r, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) UpdateCollaborationSpace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, id)
	if err == nil {
		err = requireSpaceOwner(space)
	}
	if err == nil && !space.IsActive {
		err = services.Conflict("restore this space before editing its details")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req collaborationSpaceRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeCollaborationSpaceRequest(&req, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	_, err = h.DB.Exec(r.Context(), `UPDATE collaboration_spaces
		SET name=$2,purpose=NULLIF($3,''),updated_at=now() WHERE id=$1`, id, req.Name, req.Purpose)
	if err != nil {
		services.Error(w, r, collaborationSpaceWriteError(err))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_space", id, "updated",
		collaborationAuditDetails(map[string]any{"name": space.Name, "purpose": space.Purpose}),
		collaborationAuditDetails(map[string]any{"name": req.Name, "purpose": req.Purpose}))
	updated, err := h.collaborationSpaceAccess(r, p, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": updated})
}

func (h *Handler) UpdateCollaborationSpaceStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, id)
	if err == nil {
		err = requireSpaceOwner(space)
	}
	if err == nil && !space.IsActive {
		err = services.Conflict("restore this space before changing its status")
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
	if _, err := h.DB.Exec(r.Context(), `UPDATE collaboration_spaces SET status=$2,updated_at=now()
		WHERE id=$1 AND is_active`, id, status); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_space", id, "status_changed",
		collaborationAuditDetails(map[string]any{"status": space.Status}), collaborationAuditDetails(map[string]any{"status": status}))
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "status": status}})
}

// DeleteCollaborationSpace is deliberately a soft delete. The space, notes,
// revisions, task links, and tasks themselves remain available for recovery.
func (h *Handler) DeleteCollaborationSpace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, id)
	if err == nil {
		err = requireSpaceOwner(space)
	}
	if err == nil && !space.IsActive {
		err = services.Conflict("this space is already in Trash")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE collaboration_spaces
		SET is_active=false,deleted_at=now(),deleted_by=$2,updated_at=now() WHERE id=$1 AND is_active`, id, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_space", id, "soft_deleted", `{}`, `{"is_active":false}`)
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "is_active": false}})
}

func (h *Handler) RestoreCollaborationSpace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, id)
	if err == nil {
		err = requireSpaceOwner(space)
	}
	if err == nil && space.IsActive {
		err = services.Conflict("this space is not in Trash")
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE collaboration_spaces
		SET is_active=true,status='inactive',deleted_at=NULL,deleted_by=NULL,updated_at=now()
		WHERE id=$1 AND NOT is_active`, id); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_space", id, "restored", `{"is_active":false}`, `{"is_active":true,"status":"inactive"}`)
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "is_active": true, "status": "inactive"}})
}
