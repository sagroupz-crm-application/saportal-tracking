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

type collaborationSpaceRequest struct {
	Name      string      `json:"name"`
	Purpose   string      `json:"purpose"`
	MemberIDs []uuid.UUID `json:"member_ids"`
}

type collaborationSpaceDTO struct {
	ID                 uuid.UUID  `json:"id"`
	WorkspaceID        uuid.UUID  `json:"workspace_id"`
	OrgID              uuid.UUID  `json:"org_id"`
	Name               string     `json:"name"`
	Purpose            *string    `json:"purpose"`
	CreatedBy          *uuid.UUID `json:"created_by"`
	CreatorName        string     `json:"creator_name"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	Status             string     `json:"status"`
	IsActive           bool       `json:"is_active"`
	DeletedAt          *time.Time `json:"deleted_at"`
	DeletedBy          *uuid.UUID `json:"deleted_by"`
	MyRole             string     `json:"my_role"`
	MemberCount        int        `json:"member_count"`
	TaskCount          int        `json:"task_count"`
	OpenTaskCount      int        `json:"open_task_count"`
	NoteCount          int        `json:"note_count"`
	OpenNoteCount      int        `json:"open_note_count"`
	LastTaskActivityAt *time.Time `json:"last_task_activity_at"`
}

type collaborationMemberDTO struct {
	UserID       uuid.UUID `json:"user_id"`
	Name         string    `json:"name"`
	EmployeeCode *string   `json:"employee_code"`
	Active       bool      `json:"is_active"`
	Role         string    `json:"role"`
	AddedAt      time.Time `json:"created_at"`
}

type collaborationActivityDTO struct {
	ID        int64           `json:"id"`
	TaskID    uuid.UUID       `json:"task_id"`
	TaskTitle string          `json:"task_title"`
	ActorName string          `json:"actor_name"`
	Action    string          `json:"action"`
	Details   json.RawMessage `json:"details"`
	CreatedAt time.Time       `json:"created_at"`
}

const collaborationSpaceSelect = `
SELECT s.id,s.workspace_id,s.org_id,s.name,s.purpose,s.created_by,COALESCE(creator.name,''),
       s.created_at,s.updated_at,s.status,s.is_active,s.deleted_at,s.deleted_by,m.role,
       (SELECT count(*) FROM collaboration_space_members sm WHERE sm.space_id=s.id),
       (SELECT count(*) FROM collaboration_space_tasks st WHERE st.space_id=s.id),
       (SELECT count(*) FROM collaboration_space_tasks st JOIN beat_tasks t ON t.id=st.task_id
         WHERE st.space_id=s.id AND t.status NOT IN ('done','cancelled')),
       (SELECT count(*) FROM collaboration_notes n WHERE n.space_id=s.id AND n.is_active),
       (SELECT count(*) FROM collaboration_notes n WHERE n.space_id=s.id AND n.is_active AND n.status='active'),
       (SELECT max(a.created_at) FROM collaboration_space_tasks st
         JOIN beat_task_activity a ON a.task_id=st.task_id WHERE st.space_id=s.id)
FROM collaboration_spaces s
JOIN collaboration_space_members m ON m.space_id=s.id
LEFT JOIN users creator ON creator.id=s.created_by`

func scanCollaborationSpace(scan func(...any) error) (collaborationSpaceDTO, error) {
	var space collaborationSpaceDTO
	err := scan(&space.ID, &space.WorkspaceID, &space.OrgID, &space.Name, &space.Purpose,
		&space.CreatedBy, &space.CreatorName, &space.CreatedAt, &space.UpdatedAt,
		&space.Status, &space.IsActive, &space.DeletedAt, &space.DeletedBy, &space.MyRole,
		&space.MemberCount, &space.TaskCount, &space.OpenTaskCount, &space.NoteCount, &space.OpenNoteCount,
		&space.LastTaskActivityAt)
	return space, err
}

func normalizeCollaborationSpaceRequest(req *collaborationSpaceRequest, ownerID uuid.UUID) error {
	req.Name = strings.TrimSpace(req.Name)
	req.Purpose = strings.TrimSpace(req.Purpose)
	if req.Name == "" || len(req.Name) > 160 {
		return services.BadRequest("space name is required and must be at most 160 characters")
	}
	if len(req.Purpose) > 2000 {
		return services.BadRequest("purpose must be at most 2000 characters")
	}
	seen := map[uuid.UUID]bool{ownerID: true}
	members := make([]uuid.UUID, 0, len(req.MemberIDs))
	for _, id := range req.MemberIDs {
		if id == uuid.Nil || seen[id] {
			continue
		}
		seen[id] = true
		members = append(members, id)
	}
	if len(members) > 100 {
		return services.BadRequest("a space can be created with at most 100 additional members")
	}
	req.MemberIDs = members
	return nil
}

func collaborationSpaceID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, services.BadRequest("invalid collaboration space id")
	}
	return id, nil
}

func (h *Handler) collaborationSpaceAccess(r *http.Request, p services.Principal, id uuid.UUID) (collaborationSpaceDTO, error) {
	space, err := scanCollaborationSpace(h.DB.QueryRow(r.Context(), collaborationSpaceSelect+`
		WHERE s.id=$1 AND m.user_id=$2 AND s.workspace_id=client_workspace_id($3)
		  AND org_in_subtree(s.org_id,$3)`, id, p.UserID, p.OrgID).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return collaborationSpaceDTO{}, services.NotFound("collaboration space not found or you are not a member")
	}
	return space, err
}

func requireSpaceOwner(space collaborationSpaceDTO) error {
	if space.MyRole != "owner" {
		return services.Forbidden("only the space owner can manage members")
	}
	return nil
}

func collaborationSpaceWriteError(err error) error {
	if err != nil && strings.Contains(err.Error(), "collaboration_spaces_workspace_name_key") {
		return services.Conflict("a collaboration space with this name already exists")
	}
	return err
}

func (h *Handler) ListCollaborationSpaces(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	rows, err := h.DB.Query(r.Context(), collaborationSpaceSelect+`
		WHERE m.user_id=$1 AND s.workspace_id=client_workspace_id($2)
		  AND org_in_subtree(s.org_id,$2)
		  AND ($3='' OR s.name ILIKE '%'||$3||'%' OR s.purpose ILIKE '%'||$3||'%')
		ORDER BY s.updated_at DESC,s.name LIMIT 500`, p.UserID, p.OrgID, q)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []collaborationSpaceDTO{}
	for rows.Next() {
		space, scanErr := scanCollaborationSpace(rows.Scan)
		if scanErr != nil {
			services.Error(w, r, scanErr)
			return
		}
		out = append(out, space)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) CreateCollaborationSpace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req collaborationSpaceRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeCollaborationSpaceRequest(&req, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req.MemberIDs) > 0 {
		var count int
		if err := h.DB.QueryRow(r.Context(), `SELECT count(*) FROM users
			WHERE id=ANY($1) AND workspace_id=client_workspace_id($2) AND is_active`, req.MemberIDs, p.OrgID).Scan(&count); err != nil {
			services.Error(w, r, err)
			return
		}
		if count != len(req.MemberIDs) {
			services.Error(w, r, services.BadRequest("one or more members are not active workspace users"))
			return
		}
	}
	var id uuid.UUID
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO collaboration_spaces
			(workspace_id,org_id,name,purpose,created_by)
			VALUES(client_workspace_id($1),$1,$2,NULLIF($3,''),$4) RETURNING id`,
			p.OrgID, req.Name, req.Purpose, p.UserID).Scan(&id); err != nil {
			return collaborationSpaceWriteError(err)
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO collaboration_space_members
			(workspace_id,org_id,space_id,user_id,role,added_by)
			VALUES(client_workspace_id($1),$1,$2,$3,'owner',$3)`, p.OrgID, id, p.UserID); err != nil {
			return err
		}
		for _, userID := range req.MemberIDs {
			if _, err := tx.Exec(r.Context(), `INSERT INTO collaboration_space_members
				(workspace_id,org_id,space_id,user_id,role,added_by)
				VALUES(client_workspace_id($1),$1,$2,$3,'member',$4)`, p.OrgID, id, userID, p.UserID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, collaborationSpaceWriteError(err))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_space", id, "created", `{}`, `{"name":"`+req.Name+`"}`)
	for _, userID := range req.MemberIDs {
		h.notify(r, userID, "follow_up", "Added to space: "+req.Name, "You can now collaborate on shared work.", "/collaboration?space="+id.String())
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": id}})
}

func (h *Handler) GetCollaborationSpace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}

	members := []collaborationMemberDTO{}
	memberRows, err := h.DB.Query(r.Context(), `SELECT m.user_id,u.name,u.employee_code,u.is_active,m.role,m.created_at
		FROM collaboration_space_members m JOIN users u ON u.id=m.user_id
		WHERE m.space_id=$1 ORDER BY CASE m.role WHEN 'owner' THEN 0 ELSE 1 END,u.name`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for memberRows.Next() {
		var member collaborationMemberDTO
		if scanErr := memberRows.Scan(&member.UserID, &member.Name, &member.EmployeeCode, &member.Active, &member.Role, &member.AddedAt); scanErr != nil {
			memberRows.Close()
			services.Error(w, r, scanErr)
			return
		}
		members = append(members, member)
	}
	memberRows.Close()

	tasks := []beatTaskDTO{}
	taskRows, err := h.DB.Query(r.Context(), beatTaskSelect+`
		JOIN collaboration_space_tasks st ON st.task_id=t.id
		WHERE st.space_id=$1
		ORDER BY CASE WHEN t.status IN ('done','cancelled') THEN 1 ELSE 0 END,
		         COALESCE(t.due_at,t.start_at,t.created_at),t.title`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for taskRows.Next() {
		task, scanErr := scanBeatTask(taskRows.Scan, !p.Role.IsFieldStaff())
		if scanErr != nil {
			taskRows.Close()
			services.Error(w, r, scanErr)
			return
		}
		if p.Role.IsFieldStaff() {
			task.CanManage = task.CreatedBy != nil && *task.CreatedBy == p.UserID
		}
		tasks = append(tasks, task)
	}
	taskRows.Close()

	activity := []collaborationActivityDTO{}
	activityRows, err := h.DB.Query(r.Context(), `SELECT a.id,a.task_id,t.title,COALESCE(u.name,'System'),a.action,
		to_json(a.details),a.created_at
		FROM collaboration_space_tasks st JOIN beat_task_activity a ON a.task_id=st.task_id
		JOIN beat_tasks t ON t.id=st.task_id LEFT JOIN users u ON u.id=a.actor_id
		WHERE st.space_id=$1 ORDER BY a.created_at DESC LIMIT 50`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for activityRows.Next() {
		var item collaborationActivityDTO
		if scanErr := activityRows.Scan(&item.ID, &item.TaskID, &item.TaskTitle, &item.ActorName, &item.Action, &item.Details, &item.CreatedAt); scanErr != nil {
			activityRows.Close()
			services.Error(w, r, scanErr)
			return
		}
		activity = append(activity, item)
	}
	activityRows.Close()
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"space": space, "members": members, "tasks": tasks, "activity": activity,
	}})
}

func (h *Handler) AddCollaborationMember(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, spaceID)
	if err == nil {
		err = requireSpaceOwner(space)
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		UserID uuid.UUID `json:"user_id"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var active bool
	if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1
		AND workspace_id=client_workspace_id($2) AND is_active)`, req.UserID, p.OrgID).Scan(&active); err != nil || !active {
		services.Error(w, r, services.BadRequest("member must be an active workspace user"))
		return
	}
	_, err = h.DB.Exec(r.Context(), `INSERT INTO collaboration_space_members
		(workspace_id,org_id,space_id,user_id,role,added_by)
		VALUES($1,$2,$3,$4,'member',$5) ON CONFLICT(space_id,user_id) DO NOTHING`,
		space.WorkspaceID, space.OrgID, spaceID, req.UserID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	_, _ = h.DB.Exec(r.Context(), `UPDATE collaboration_spaces SET updated_at=now() WHERE id=$1`, spaceID)
	h.notify(r, req.UserID, "follow_up", "Added to space: "+space.Name, "You can now collaborate on shared work.", "/collaboration?space="+spaceID.String())
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"space_id": spaceID, "user_id": req.UserID}})
}

func (h *Handler) RemoveCollaborationMember(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	userID, userErr := uuid.Parse(services.IDFromPath(r, "userID"))
	if userErr != nil {
		services.Error(w, r, services.BadRequest("invalid member id"))
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, spaceID)
	if err == nil {
		err = requireSpaceOwner(space)
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM collaboration_space_members
		WHERE space_id=$1 AND user_id=$2 AND role<>'owner'`, spaceID, userID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.BadRequest("member was not found; the space owner cannot be removed"))
		return
	}
	_, _ = h.DB.Exec(r.Context(), `UPDATE collaboration_spaces SET updated_at=now() WHERE id=$1`, spaceID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) LinkCollaborationTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	space, err := h.collaborationSpaceAccess(r, p, spaceID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var req struct {
		TaskID uuid.UUID `json:"task_id"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.beatTaskAccess(r, p, req.TaskID); err != nil {
		services.Error(w, r, err)
		return
	}
	_, err = h.DB.Exec(r.Context(), `INSERT INTO collaboration_space_tasks
		(workspace_id,org_id,space_id,task_id,linked_by)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(space_id,task_id) DO NOTHING`,
		space.WorkspaceID, space.OrgID, spaceID, req.TaskID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	_, _ = h.DB.Exec(r.Context(), `UPDATE collaboration_spaces SET updated_at=now() WHERE id=$1`, spaceID)
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "collaboration_space", spaceID, "task_linked", `{}`, `{"task_id":"`+req.TaskID.String()+`"}`)
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"space_id": spaceID, "task_id": req.TaskID}})
}

func (h *Handler) UnlinkCollaborationTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	spaceID, err := collaborationSpaceID(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	taskID, taskErr := uuid.Parse(services.IDFromPath(r, "taskID"))
	if taskErr != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	if _, err := h.collaborationSpaceAccess(r, p, spaceID); err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM collaboration_space_tasks WHERE space_id=$1 AND task_id=$2`, spaceID, taskID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("linked task not found"))
		return
	}
	_, _ = h.DB.Exec(r.Context(), `UPDATE collaboration_spaces SET updated_at=now() WHERE id=$1`, spaceID)
	w.WriteHeader(http.StatusNoContent)
}
