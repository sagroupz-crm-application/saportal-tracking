package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"tracking/services"
)

var beatTaskStatuses = map[string]bool{"todo": true, "in_progress": true, "blocked": true, "done": true, "cancelled": true}
var beatTaskPriorities = map[string]bool{"low": true, "normal": true, "high": true, "urgent": true}
var beatTaskRecurrences = map[string]bool{"none": true, "daily": true, "weekly": true, "monthly": true}

type beatTaskRequest struct {
	Title            string      `json:"title"`
	Description      string      `json:"description"`
	ClientID         *uuid.UUID  `json:"client_id"`
	ProjectID        *uuid.UUID  `json:"project_id"`
	PlanItemID       *uuid.UUID  `json:"plan_item_id"`
	Status           string      `json:"status"`
	Priority         string      `json:"priority"`
	Labels           []string    `json:"labels"`
	AssigneeIDs      []uuid.UUID `json:"assignee_ids"`
	StartAt          *time.Time  `json:"start_at"`
	DueAt            *time.Time  `json:"due_at"`
	EstimatedMinutes int         `json:"estimated_minutes"`
	ReminderAt       *time.Time  `json:"reminder_at"`
	Recurrence       string      `json:"recurrence"`
	Checklist        []string    `json:"checklist"`
}

type beatTaskDTO struct {
	ID               uuid.UUID       `json:"id"`
	OrgID            uuid.UUID       `json:"org_id"`
	PlanItemID       *uuid.UUID      `json:"plan_item_id"`
	ClientID         *uuid.UUID      `json:"client_id"`
	ClientName       *string         `json:"client_name"`
	ProjectID        *uuid.UUID      `json:"project_id"`
	ProjectName      *string         `json:"project_name"`
	Title            string          `json:"title"`
	Description      *string         `json:"description"`
	Status           string          `json:"status"`
	Priority         string          `json:"priority"`
	Labels           json.RawMessage `json:"labels"`
	StartAt          *time.Time      `json:"start_at"`
	DueAt            *time.Time      `json:"due_at"`
	EstimatedMinutes int             `json:"estimated_minutes"`
	ActualHours      float64         `json:"actual_hours"`
	ReminderAt       *time.Time      `json:"reminder_at"`
	Recurrence       string          `json:"recurrence"`
	CreatedBy        *uuid.UUID      `json:"created_by"`
	CreatorName      string          `json:"creator_name"`
	CompletedAt      *time.Time      `json:"completed_at"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	Assignees        json.RawMessage `json:"assignees"`
	ChecklistTotal   int             `json:"checklist_total"`
	ChecklistDone    int             `json:"checklist_done"`
	CommentCount     int             `json:"comment_count"`
	AttachmentCount  int             `json:"attachment_count"`
	CanManage        bool            `json:"can_manage"`
}

const beatTaskSelect = `
SELECT t.id,t.org_id,t.plan_item_id,t.client_id,c.name,t.project_id,pr.name,
       t.title,t.description,t.status,t.priority,to_json(t.labels),t.start_at,t.due_at,
       t.estimated_minutes,COALESCE((SELECT sum(ts.hours) FROM timesheets ts
         WHERE ts.beat_task_id=t.id AND ts.status<>'rejected'),0),
       t.reminder_at,t.recurrence,t.created_by,COALESCE(creator.name,''),t.completed_at,
       t.created_at,t.updated_at,
       COALESCE((SELECT json_agg(json_build_object('user_id',a.user_id,'name',u.name,
         'assigned_by',a.assigned_by,'assigned_at',a.assigned_at) ORDER BY u.name)
         FROM beat_task_assignees a JOIN users u ON u.id=a.user_id WHERE a.task_id=t.id),'[]'::json),
       (SELECT count(*) FROM beat_task_checklist ci WHERE ci.task_id=t.id),
       (SELECT count(*) FROM beat_task_checklist ci WHERE ci.task_id=t.id AND ci.completed_at IS NOT NULL),
       (SELECT count(*) FROM beat_task_comments bc WHERE bc.task_id=t.id),
       (SELECT count(*) FROM beat_task_attachments ba WHERE ba.task_id=t.id)
FROM beat_tasks t
LEFT JOIN clients c ON c.id=t.client_id
LEFT JOIN projects pr ON pr.id=t.project_id
LEFT JOIN users creator ON creator.id=t.created_by`

func scanBeatTask(scan func(...any) error, canManage bool) (beatTaskDTO, error) {
	var t beatTaskDTO
	err := scan(&t.ID, &t.OrgID, &t.PlanItemID, &t.ClientID, &t.ClientName, &t.ProjectID,
		&t.ProjectName, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Labels,
		&t.StartAt, &t.DueAt, &t.EstimatedMinutes, &t.ActualHours, &t.ReminderAt,
		&t.Recurrence, &t.CreatedBy, &t.CreatorName, &t.CompletedAt, &t.CreatedAt,
		&t.UpdatedAt, &t.Assignees, &t.ChecklistTotal, &t.ChecklistDone, &t.CommentCount,
		&t.AttachmentCount)
	t.CanManage = canManage
	return t, err
}

func normalizeBeatTaskRequest(req *beatTaskRequest) error {
	req.Title = strings.TrimSpace(req.Title)
	req.Description = strings.TrimSpace(req.Description)
	if req.Status == "" {
		req.Status = "todo"
	}
	if req.Priority == "" {
		req.Priority = "normal"
	}
	if req.Recurrence == "" {
		req.Recurrence = "none"
	}
	if req.Title == "" || len(req.Title) > 240 {
		return services.BadRequest("title is required and must be at most 240 characters")
	}
	if !beatTaskStatuses[req.Status] {
		return services.BadRequest("invalid task status")
	}
	if !beatTaskPriorities[req.Priority] {
		return services.BadRequest("invalid task priority")
	}
	if !beatTaskRecurrences[req.Recurrence] {
		return services.BadRequest("invalid recurrence")
	}
	if req.StartAt != nil && req.DueAt != nil && req.DueAt.Before(*req.StartAt) {
		return services.BadRequest("due time must be at or after the start time")
	}
	if req.EstimatedMinutes < 0 || req.EstimatedMinutes > 100000 {
		return services.BadRequest("estimated minutes must be between 0 and 100000")
	}
	seen := map[string]bool{}
	labels := []string{}
	for _, label := range req.Labels {
		label = strings.TrimSpace(label)
		key := strings.ToLower(label)
		if label != "" && len(label) <= 40 && !seen[key] {
			seen[key] = true
			labels = append(labels, label)
		}
	}
	if len(labels) > 12 {
		return services.BadRequest("a task can have at most 12 labels")
	}
	req.Labels = labels
	unique := []uuid.UUID{}
	users := map[uuid.UUID]bool{}
	for _, id := range req.AssigneeIDs {
		if id != uuid.Nil && !users[id] {
			users[id] = true
			unique = append(unique, id)
		}
	}
	req.AssigneeIDs = unique
	return nil
}

func (h *Handler) validateBeatTaskRefs(r *http.Request, p services.Principal, req beatTaskRequest) error {
	if req.ClientID != nil {
		var ok bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM clients c JOIN organizations o ON o.id=c.org_id
			WHERE c.id=$1 AND o.workspace_id=client_workspace_id($2))`, *req.ClientID, p.OrgID).Scan(&ok); err != nil || !ok {
			return services.BadRequest("customer must belong to this workspace")
		}
	}
	if req.ProjectID != nil {
		var ok bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM projects pr JOIN organizations o ON o.id=pr.org_id
			WHERE pr.id=$1 AND o.workspace_id=client_workspace_id($2))`, *req.ProjectID, p.OrgID).Scan(&ok); err != nil || !ok {
			return services.BadRequest("project must belong to this workspace")
		}
	}
	if req.PlanItemID != nil {
		var ok bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM beat_plan_items i JOIN beat_plans bp ON bp.id=i.plan_id
			WHERE i.id=$1 AND org_in_subtree(i.org_id,$2))`, *req.PlanItemID, p.OrgID).Scan(&ok); err != nil || !ok {
			return services.BadRequest("beat plan item was not found")
		}
	}
	if len(req.AssigneeIDs) > 0 {
		var count int
		if err := h.DB.QueryRow(r.Context(), `SELECT count(*) FROM users
			WHERE id=ANY($1) AND workspace_id=client_workspace_id($2) AND is_active`, req.AssigneeIDs, p.OrgID).Scan(&count); err != nil {
			return err
		}
		if count != len(req.AssigneeIDs) {
			return services.BadRequest("one or more assignees are not active workspace users")
		}
	}
	return nil
}

func insertBeatTaskActivity(r *http.Request, tx services.Querier, orgID uuid.UUID, actor uuid.UUID, taskID uuid.UUID, action, details string) error {
	_, err := tx.Exec(r.Context(), `INSERT INTO beat_task_activity(org_id,task_id,actor_id,action,details)
		VALUES($1,$2,$3,$4,COALESCE(NULLIF($5,''),'{}')::jsonb)`, orgID, taskID, actor, action, details)
	return err
}

func (h *Handler) CreateBeatTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req beatTaskRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeBeatTaskRequest(&req); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req.AssigneeIDs) == 0 {
		req.AssigneeIDs = []uuid.UUID{p.UserID}
	}
	if p.Role.IsFieldStaff() && (len(req.AssigneeIDs) != 1 || req.AssigneeIDs[0] != p.UserID) {
		services.Error(w, r, services.Forbidden("field staff can assign tasks only to themselves"))
		return
	}
	if err := h.validateBeatTaskRefs(r, p, req); err != nil {
		services.Error(w, r, err)
		return
	}
	var id uuid.UUID
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO beat_tasks(org_id,plan_item_id,client_id,project_id,title,description,
			status,priority,labels,start_at,due_at,estimated_minutes,reminder_at,recurrence,created_by,updated_by,completed_at)
			VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,$9,$10,$11,$12,$13,$14,$15,$15,
			 CASE WHEN $7='done' THEN now() ELSE NULL END) RETURNING id`, p.OrgID, req.PlanItemID,
			req.ClientID, req.ProjectID, req.Title, req.Description, req.Status, req.Priority, req.Labels,
			req.StartAt, req.DueAt, req.EstimatedMinutes, req.ReminderAt, req.Recurrence, p.UserID).Scan(&id); err != nil {
			return err
		}
		for _, uid := range req.AssigneeIDs {
			if _, err := tx.Exec(r.Context(), `INSERT INTO beat_task_assignees(org_id,task_id,user_id,assigned_by)
				VALUES($1,$2,$3,$4)`, p.OrgID, id, uid, p.UserID); err != nil {
				return err
			}
		}
		for i, title := range req.Checklist {
			if strings.TrimSpace(title) == "" {
				continue
			}
			if _, err := tx.Exec(r.Context(), `INSERT INTO beat_task_checklist(org_id,task_id,title,position)
				VALUES($1,$2,$3,$4)`, p.OrgID, id, strings.TrimSpace(title), i); err != nil {
				return err
			}
		}
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "created", `{"status":"`+req.Status+`"}`)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for _, uid := range req.AssigneeIDs {
		if uid != p.UserID {
			h.notify(r, uid, "follow_up", "Task assigned: "+req.Title, "Assigned by "+p.Email, "/beat-plans?task="+id.String())
		}
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "beat_task", id, "created", `{}`, `{"title":"`+req.Title+`"}`)
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": id}})
}

func beatTaskCustomerFilter(r *http.Request) (string, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("customer_org_id"))
	if raw == "" {
		return "", nil
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return "", services.BadRequest("customer_org_id must be a valid non-zero UUID")
	}
	return id.String(), nil
}

func (h *Handler) ListBeatTasks(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	q := r.URL.Query()
	customerOrgID, err := beatTaskCustomerFilter(r)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	own := p.Role.IsFieldStaff()
	rows, err := h.DB.Query(r.Context(), beatTaskSelect+`
		WHERE org_in_subtree(t.org_id,$1)
		  AND (NOT $2 OR t.created_by=$3
		       OR EXISTS(SELECT 1 FROM beat_task_assignees own WHERE own.task_id=t.id AND own.user_id=$3)
		       OR EXISTS(SELECT 1 FROM collaboration_space_tasks cst
		         JOIN collaboration_space_members csm ON csm.space_id=cst.space_id
		         WHERE cst.task_id=t.id AND csm.user_id=$3 AND cst.workspace_id=client_workspace_id($1)))
		  AND ($4='' OR t.status=$4)
		  AND ($5='' OR t.priority=$5)
		  AND ($6='' OR EXISTS(SELECT 1 FROM beat_task_assignees af WHERE af.task_id=t.id AND af.user_id=$6::uuid))
		  AND ($7='' OR t.client_id=$7::uuid)
		  AND ($8='' OR t.project_id=$8::uuid)
		  AND ($9='' OR t.title ILIKE '%'||$9||'%' OR t.description ILIKE '%'||$9||'%' OR array_to_string(t.labels,' ') ILIKE '%'||$9||'%')
		  AND ($10='' OR COALESCE(t.start_at,t.due_at)::date>=$10::date)
		  AND ($11='' OR COALESCE(t.due_at,t.start_at)::date<=$11::date)
		  AND ($12='' OR ($12='mine' AND EXISTS(SELECT 1 FROM beat_task_assignees mine WHERE mine.task_id=t.id AND mine.user_id=$3))
		               OR ($12='created' AND t.created_by=$3))
		  AND ($13='' OR (t.project_id IS NOT NULL AND pr.customer_org_id=$13::uuid))
		ORDER BY CASE WHEN t.status='done' THEN 1 ELSE 0 END,
		         CASE t.priority WHEN 'urgent' THEN 1 WHEN 'high' THEN 2 WHEN 'normal' THEN 3 ELSE 4 END,
		         COALESCE(t.due_at,t.start_at,t.created_at) LIMIT 500`,
		p.OrgID, own, p.UserID, q.Get("status"), q.Get("priority"), q.Get("assignee_id"),
		q.Get("client_id"), q.Get("project_id"), q.Get("q"), q.Get("from"), q.Get("to"), q.Get("view"), customerOrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []beatTaskDTO{}
	for rows.Next() {
		t, err := scanBeatTask(rows.Scan, !p.Role.IsFieldStaff())
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if p.Role.IsFieldStaff() {
			t.CanManage = t.CreatedBy != nil && *t.CreatedBy == p.UserID
		}
		out = append(out, t)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) beatTaskAccess(r *http.Request, p services.Principal, id uuid.UUID) (bool, error) {
	var createdBy *uuid.UUID
	var assigned, shared bool
	err := h.DB.QueryRow(r.Context(), `SELECT t.created_by,
		EXISTS(SELECT 1 FROM beat_task_assignees a WHERE a.task_id=t.id AND a.user_id=$3),
		EXISTS(SELECT 1 FROM collaboration_space_tasks cst
		  JOIN collaboration_space_members csm ON csm.space_id=cst.space_id
		  WHERE cst.task_id=t.id AND csm.user_id=$3 AND cst.workspace_id=client_workspace_id($2))
		FROM beat_tasks t WHERE t.id=$1 AND org_in_subtree(t.org_id,$2)`, id, p.OrgID, p.UserID).Scan(&createdBy, &assigned, &shared)
	if err != nil {
		return false, services.NotFound("task not found")
	}
	if p.Role.IsFieldStaff() && !assigned && !shared && (createdBy == nil || *createdBy != p.UserID) {
		return false, services.Forbidden("task is not assigned or shared with you")
	}
	return !p.Role.IsFieldStaff() || (createdBy != nil && *createdBy == p.UserID), nil
}

func (h *Handler) GetBeatTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	canManage, err := h.beatTaskAccess(r, p, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	t, err := scanBeatTask(h.DB.QueryRow(r.Context(), beatTaskSelect+` WHERE t.id=$1`, id).Scan, canManage)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var out = map[string]any{"task": t}
	for key, query := range map[string]string{
		"checklist": `SELECT ci.id::text,ci.title,ci.position,ci.completed_at,ci.completed_by::text,u.name,ci.created_at
			FROM beat_task_checklist ci LEFT JOIN users u ON u.id=ci.completed_by WHERE ci.task_id=$1 ORDER BY ci.position,ci.created_at`,
		"comments": `SELECT c.id::text,c.author_id::text,u.name,c.body,to_json(c.mentioned) mentioned,c.created_at,c.updated_at,
			COALESCE((SELECT json_agg(json_build_object('reaction',br.reaction,'user_id',br.user_id,'name',ru.name))
				FROM beat_task_reactions br JOIN users ru ON ru.id=br.user_id WHERE br.comment_id=c.id),'[]'::json) reactions
			FROM beat_task_comments c LEFT JOIN users u ON u.id=c.author_id WHERE c.task_id=$1 ORDER BY c.created_at`,
		"attachments": `SELECT a.id::text,a.filename,a.content_type,a.size_bytes,a.external_url,a.uploaded_by::text,u.name,a.created_at
			FROM beat_task_attachments a LEFT JOIN users u ON u.id=a.uploaded_by WHERE a.task_id=$1 ORDER BY a.created_at DESC`,
		"activity": `SELECT a.id,a.actor_id::text,u.name,a.action,a.details,a.created_at FROM beat_task_activity a
			LEFT JOIN users u ON u.id=a.actor_id WHERE a.task_id=$1 ORDER BY a.created_at DESC LIMIT 100`,
	} {
		rows, queryErr := h.DB.Query(r.Context(), query, id)
		if queryErr != nil {
			services.Error(w, r, queryErr)
			return
		}
		values, scanErr := rowsToMaps(rows)
		rows.Close()
		if scanErr != nil {
			services.Error(w, r, scanErr)
			return
		}
		out[key] = values
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func rowsToMaps(rows services.Rows) ([]map[string]any, error) {
	cols := rows.FieldDescriptions()
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			m[c.Name] = values[i]
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (h *Handler) UpdateBeatTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	canManage, err := h.beatTaskAccess(r, p, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !canManage {
		services.Error(w, r, services.Forbidden("only the creator or a manager can edit task details"))
		return
	}
	var req beatTaskRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeBeatTaskRequest(&req); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req.AssigneeIDs) == 0 {
		services.Error(w, r, services.BadRequest("at least one assignee is required"))
		return
	}
	if err := h.validateBeatTaskRefs(r, p, req); err != nil {
		services.Error(w, r, err)
		return
	}
	var previous []uuid.UUID
	rows, err := h.DB.Query(r.Context(), `SELECT user_id FROM beat_task_assignees WHERE task_id=$1`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for rows.Next() {
		var uid uuid.UUID
		if rows.Scan(&uid) == nil {
			previous = append(previous, uid)
		}
	}
	rows.Close()
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if _, err := tx.Exec(r.Context(), `UPDATE beat_tasks SET plan_item_id=$3,client_id=$4,project_id=$5,title=$6,
			description=NULLIF($7,''),status=$8,priority=$9,labels=$10,start_at=$11,due_at=$12,estimated_minutes=$13,
			reminder_at=$14,reminder_sent_at=NULL,recurrence=$15,updated_by=$2,updated_at=now(),
			completed_at=CASE WHEN $8='done' AND status<>'done' THEN now() WHEN $8<>'done' THEN NULL ELSE completed_at END
			WHERE id=$1`, id, p.UserID, req.PlanItemID, req.ClientID, req.ProjectID, req.Title, req.Description,
			req.Status, req.Priority, req.Labels, req.StartAt, req.DueAt, req.EstimatedMinutes, req.ReminderAt, req.Recurrence); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM beat_task_assignees WHERE task_id=$1`, id); err != nil {
			return err
		}
		for _, uid := range req.AssigneeIDs {
			if _, err := tx.Exec(r.Context(), `INSERT INTO beat_task_assignees
			(org_id,task_id,user_id,assigned_by) VALUES($1,$2,$3,$4)`, p.OrgID, id, uid, p.UserID); err != nil {
				return err
			}
		}
		return insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "updated", `{"status":"`+req.Status+`","priority":"`+req.Priority+`"}`)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	old := map[uuid.UUID]bool{}
	for _, uid := range previous {
		old[uid] = true
	}
	for _, uid := range req.AssigneeIDs {
		if !old[uid] && uid != p.UserID {
			h.notify(r, uid, "follow_up", "Task assigned: "+req.Title, "Assigned by "+p.Email, "/beat-plans?task="+id.String())
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "updated": true}})
}

func (h *Handler) UpdateBeatTaskStatus(w http.ResponseWriter, r *http.Request) {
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
		Status string `json:"status"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if !beatTaskStatuses[req.Status] {
		services.Error(w, r, services.BadRequest("invalid status"))
		return
	}
	var recurrence string
	var startAt, dueAt, completedAt *time.Time
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `UPDATE beat_tasks SET status=$2,updated_by=$3,updated_at=now(),
			completed_at=CASE WHEN $2='done' AND status<>'done' THEN now() WHEN $2<>'done' THEN NULL ELSE completed_at END
			WHERE id=$1 RETURNING recurrence,start_at,due_at,completed_at`, id, req.Status, p.UserID).Scan(&recurrence, &startAt, &dueAt, &completedAt); err != nil {
			return err
		}
		if err := insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "status_changed", `{"status":"`+req.Status+`"}`); err != nil {
			return err
		}
		if req.Status == "done" && recurrence != "none" {
			var nextID uuid.UUID
			var nextCreated bool
			if err := tx.QueryRow(r.Context(), `WITH created AS (
				INSERT INTO beat_tasks(org_id,plan_item_id,client_id,project_id,title,description,
					status,priority,labels,start_at,due_at,estimated_minutes,recurrence,recurrence_parent_id,created_by,updated_by)
				SELECT org_id,plan_item_id,client_id,project_id,title,description,'todo',priority,labels,
				 CASE WHEN start_at IS NULL THEN NULL WHEN recurrence='daily' THEN start_at+interval '1 day'
				      WHEN recurrence='weekly' THEN start_at+interval '7 days' ELSE start_at+interval '1 month' END,
				 CASE WHEN due_at IS NULL THEN NULL WHEN recurrence='daily' THEN due_at+interval '1 day'
				      WHEN recurrence='weekly' THEN due_at+interval '7 days' ELSE due_at+interval '1 month' END,
				 estimated_minutes,recurrence,id,$2,$2 FROM beat_tasks WHERE id=$1
				 AND NOT EXISTS(SELECT 1 FROM beat_tasks child WHERE child.recurrence_parent_id=$1) RETURNING id
			), existing AS (
				SELECT id FROM beat_tasks WHERE recurrence_parent_id=$1
			)
			SELECT id,true FROM created UNION ALL SELECT id,false FROM existing LIMIT 1`, id, p.UserID).Scan(&nextID, &nextCreated); err != nil {
				return err
			}
			if nextCreated {
				if _, err := tx.Exec(r.Context(), `INSERT INTO beat_task_assignees(org_id,task_id,user_id,assigned_by)
					SELECT $2,$3,user_id,$4 FROM beat_task_assignees WHERE task_id=$1`, id, p.OrgID, nextID, p.UserID); err != nil {
					return err
				}
				if _, err := tx.Exec(r.Context(), `INSERT INTO beat_task_checklist(org_id,task_id,title,position)
					SELECT $2,$3,title,position FROM beat_task_checklist WHERE task_id=$1`, id, p.OrgID, nextID); err != nil {
					return err
				}
				if err := insertBeatTaskActivity(r, tx, p.OrgID, p.UserID, id, "next_occurrence_created", `{"task_id":"`+nextID.String()+`"}`); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "status": req.Status, "completed_at": completedAt}})
}

func (h *Handler) DeleteBeatTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task id"))
		return
	}
	canManage, err := h.beatTaskAccess(r, p, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !canManage {
		services.Error(w, r, services.Forbidden("only the creator or a manager can delete a task"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM beat_tasks WHERE id=$1`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("task not found"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
