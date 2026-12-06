package handler

import (
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/google/uuid"
	"tracking/services"
)

func (h *Handler) SignBeatAttachmentUpload(w http.ResponseWriter, r *http.Request) {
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
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("document storage is not configured"))
		return
	}
	var req struct {
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		SizeBytes   int64  `json:"size_bytes"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Filename = path.Base(strings.TrimSpace(req.Filename))
	if req.Filename == "" || req.Filename == "." {
		services.Error(w, r, services.BadRequest("filename is required"))
		return
	}
	if req.SizeBytes <= 0 || req.SizeBytes > 25*1024*1024 {
		services.Error(w, r, services.BadRequest("file size must be between 1 byte and 25 MB"))
		return
	}
	if req.ContentType == "" {
		req.ContentType = "application/octet-stream"
	}
	key := fmt.Sprintf("%s/beat-tasks/%s/%s-%s", p.OrgID, id, uuid.NewString()[:10], req.Filename)
	uploadURL, err := h.Blob.UploadURL(r.Context(), key, req.ContentType)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var attachmentID uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO beat_task_attachments(org_id,task_id,filename,content_type,size_bytes,blob_key,uploaded_by)
			VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`, p.OrgID, id, req.Filename, req.ContentType, req.SizeBytes, key, p.UserID).Scan(&attachmentID); err != nil {
			return err
		}
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "attachment_uploaded", `{}`)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"attachment_id": attachmentID, "upload_url": uploadURL, "expires_in": 900}})
}

func (h *Handler) GetBeatAttachment(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	attachmentID, attachmentErr := uuid.Parse(services.IDFromPath(r, "attachmentID"))
	if err != nil || attachmentErr != nil {
		services.Error(w, r, services.BadRequest("invalid attachment"))
		return
	}
	if _, err := h.beatTaskAccess(r, p, id); err != nil {
		services.Error(w, r, err)
		return
	}
	var filename string
	var key, external *string
	if err := h.DB.QueryRow(r.Context(), `SELECT filename,blob_key,external_url FROM beat_task_attachments
		WHERE id=$1 AND task_id=$2`, attachmentID, id).Scan(&filename, &key, &external); err != nil {
		services.Error(w, r, services.NotFound("attachment not found"))
		return
	}
	if external != nil {
		services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"filename": filename, "download_url": *external}})
		return
	}
	if key == nil || h.Blob == nil {
		services.Error(w, r, services.NotFound("stored attachment is unavailable"))
		return
	}
	downloadURL, err := h.Blob.DownloadURL(r.Context(), *key)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"filename": filename, "download_url": downloadURL, "expires_in": 900}})
}
