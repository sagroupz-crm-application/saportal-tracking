// Package handler — beat.go: weekly beat plans (planned customer visits).
// A field user plans Mon–Sun customer visits; leads/managers approve.
// Completion is automatic: an item counts done when an approved visit to
// the same client exists on the planned day.
package handler

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"tracking/services"
)

type beatItemReq struct {
	ClientID   uuid.UUID  `json:"client_id"`
	Day        string     `json:"day"` // retained for week grouping and legacy clients
	Note       string     `json:"note"`
	Seq        int        `json:"seq"`
	StartAt    *time.Time `json:"start_at"`
	EndAt      *time.Time `json:"end_at"`
	ReminderAt *time.Time `json:"reminder_at"`
}

type beatPlanRow struct {
	id         uuid.UUID
	userID     uuid.UUID
	userName   string
	weekStart  time.Time
	status     string
	approvedBy *string
	approvedAt *time.Time
	remarks    *string
	totalItems int
	doneItems  int
}

// nextMonday returns the Monday on/after d (d unchanged if already Monday).
func mondayOf(d time.Time) time.Time {
	// Sunday=0 → shift to next Monday; others shift back.
	wd := int(d.Weekday())
	if wd == 0 {
		return d.AddDate(0, 0, 1)
	}
	return d.AddDate(0, 0, -(wd - 1))
}

// UpsertPlan creates or replaces the caller's draft beat plan for a week.
// POST /api/v1/beat-plans { week_start, items: [{client_id, day, note, seq}] }
// Submitted/approved/rejected plans are locked; re-create is rejected.
func (h *Handler) UpsertPlan(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		WeekStart string        `json:"week_start"`
		Items     []beatItemReq `json:"items"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	ws, err := time.Parse("2006-01-02", req.WeekStart)
	if err != nil {
		services.Error(w, r, services.BadRequest("week_start must be YYYY-MM-DD"))
		return
	}
	ws = mondayOf(ws)
	we := ws.AddDate(0, 0, 6)

	// validate items up front: clients must exist and days inside the week
	for i, it := range req.Items {
		var clientID uuid.UUID
		if err := h.DB.QueryRow(r.Context(),
			`SELECT c.id FROM clients c
			 JOIN organizations co ON co.id=c.org_id
			 WHERE c.id=$1 AND co.workspace_id=client_workspace_id($2)`,
			it.ClientID, p.OrgID,
		).Scan(&clientID); err != nil {
			services.Error(w, r, services.BadRequest("items["+itoa(i)+"]: unknown client"))
			return
		}
		d, err := time.Parse("2006-01-02", it.Day)
		if err != nil {
			services.Error(w, r, services.BadRequest("items["+itoa(i)+"]: day must be YYYY-MM-DD"))
			return
		}
		if d.Before(ws) || d.After(we) {
			services.Error(w, r, services.BadRequest("items["+itoa(i)+"]: day outside planned week"))
			return
		}
		if (it.StartAt == nil) != (it.EndAt == nil) {
			services.Error(w, r, services.BadRequest("items["+itoa(i)+"]: both start_at and end_at are required for a timed visit"))
			return
		}
		if it.StartAt != nil && !it.EndAt.After(*it.StartAt) {
			services.Error(w, r, services.BadRequest("items["+itoa(i)+"]: end time must be after start time"))
			return
		}
		if it.ReminderAt != nil && it.StartAt == nil {
			services.Error(w, r, services.BadRequest("items["+itoa(i)+"]: a reminder requires a scheduled start time"))
			return
		}
	}

	var planID uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		var status string
		err := tx.QueryRow(r.Context(),
			`SELECT id, status::text FROM beat_plans WHERE user_id = $1 AND week_start = $2`,
			p.UserID, ws).Scan(&planID, &status)
		if err == nil && status != "draft" && status != "rejected" {
			return services.Conflict("plan already " + status + " and cannot be edited")
		}
		if err != nil {
			// no plan yet — insert
			err = tx.QueryRow(r.Context(),
				`INSERT INTO beat_plans (org_id, user_id, week_start) VALUES ($1, $2, $3)
				 RETURNING id`, p.OrgID, p.UserID, ws).Scan(&planID)
			if err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(r.Context(),
				`UPDATE beat_plans SET status='draft',approved_by=NULL,approved_at=NULL,remarks=NULL,updated_at=now() WHERE id=$1`, planID); err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(),
				`DELETE FROM beat_plan_items WHERE plan_id = $1`, planID); err != nil {
				return err
			}
		}
		for _, it := range req.Items {
			if _, err := tx.Exec(r.Context(),
				`INSERT INTO beat_plan_items (org_id, plan_id, client_id, day, note, seq, start_at, end_at, reminder_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				p.OrgID, planID, it.ClientID, it.Day, it.Note, it.Seq, it.StartAt, it.EndAt, it.ReminderAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{"id": planID, "week_start": ws, "items": len(req.Items)},
	})
}

// ListPlans returns beat plans with per-item completion.
// GET /api/v1/beat-plans?week_start=&user_id=
// Field staff see only their own; leads/managers see the subtree.
func (h *Handler) ListPlans(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	scopeOwn := p.Role.IsFieldStaff()
	rows, err := h.DB.Query(r.Context(), `
		SELECT bp.id, bp.user_id, u.name, bp.week_start, bp.status::text,
		       ap.name, bp.approved_at, bp.remarks,
		       (SELECT count(*) FROM beat_plan_items i WHERE i.plan_id = bp.id),
		       (SELECT count(*) FROM beat_plan_items i
		          WHERE i.plan_id = bp.id
		            AND EXISTS (SELECT 1 FROM visits v
		                          JOIN daily_logs dl ON dl.id = v.daily_log_id
		                         WHERE v.client_id = i.client_id
		                           AND v.user_id = bp.user_id
		                           AND v.status::text = 'approved'
		                           AND dl.day = i.day))
		FROM beat_plans bp
		JOIN users u ON u.id = bp.user_id
		LEFT JOIN users ap ON ap.id = bp.approved_by
		WHERE org_in_subtree(bp.org_id, $1)
		  AND (NOT $2 OR bp.user_id = $3)
		  AND ($4::text = '' OR bp.week_start = $4::date)
		  AND ($5::text = '' OR bp.user_id = NULLIF($5,'')::uuid)
		ORDER BY bp.week_start DESC, u.name LIMIT $6 OFFSET $7`,
		p.OrgID, scopeOwn, p.UserID, q.Get("week_start"), q.Get("user_id"),
		pg.Limit, pg.Offset)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	var ids []uuid.UUID
	var metas []map[string]any
	for rows.Next() {
		var b beatPlanRow
		if err := rows.Scan(&b.id, &b.userID, &b.userName, &b.weekStart, &b.status,
			&b.approvedBy, &b.approvedAt, &b.remarks, &b.totalItems, &b.doneItems); err != nil {
			services.Error(w, r, err)
			return
		}
		ids = append(ids, b.id)
		metas = append(metas, map[string]any{
			"id": b.id, "user_id": b.userID, "user_name": b.userName,
			"week_start": b.weekStart, "status": b.status,
			"approved_by": b.approvedBy, "approved_at": b.approvedAt,
			"remarks": b.remarks, "total_items": b.totalItems,
			"done_items": b.doneItems,
		})
	}
	items, err := h.loadItems(r, ids)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for i := range metas {
		metas[i]["items"] = items[metas[i]["id"].(uuid.UUID)]
		out = append(out, metas[i])
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// loadItems fetches items for the given plans, with per-item done flags.
func (h *Handler) loadItems(r *http.Request, planIDs []uuid.UUID) (map[uuid.UUID][]map[string]any, error) {
	out := map[uuid.UUID][]map[string]any{}
	if len(planIDs) == 0 {
		return out, nil
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT i.plan_id, i.id, i.client_id, c.name, i.day, i.note, i.seq,
		       i.start_at, i.end_at, i.reminder_at,
		       EXISTS (SELECT 1 FROM visits v
		                 JOIN daily_logs dl ON dl.id = v.daily_log_id
		                WHERE v.client_id = i.client_id
		                  AND v.user_id = (SELECT user_id FROM beat_plans WHERE id = i.plan_id)
		                  AND v.status::text = 'approved'
		                  AND dl.day = i.day) AS done
		FROM beat_plan_items i
		JOIN clients c ON c.id = i.client_id
		WHERE i.plan_id = ANY($1)
		ORDER BY i.day, i.start_at NULLS LAST, i.seq, c.name`, planIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pid, id, cid uuid.UUID
		var name string
		var day time.Time
		var note *string
		var seq int
		var startAt, endAt, reminderAt *time.Time
		var done bool
		if err := rows.Scan(&pid, &id, &cid, &name, &day, &note, &seq, &startAt, &endAt, &reminderAt, &done); err != nil {
			return nil, err
		}
		plannedMinutes := 0
		if startAt != nil && endAt != nil {
			plannedMinutes = int(endAt.Sub(*startAt).Minutes())
		}
		out[pid] = append(out[pid], map[string]any{
			"id": id, "client_id": cid, "client_name": name,
			"day": day, "note": note, "seq": seq, "done": done,
			"start_at": startAt, "end_at": endAt, "reminder_at": reminderAt,
			"planned_minutes": plannedMinutes,
		})
	}
	return out, rows.Err()
}

// SubmitPlan moves a draft plan to submitted (waiting on lead approval).
func (h *Handler) SubmitPlan(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid id"))
		return
	}
	res, err := h.DB.Exec(r.Context(),
		`UPDATE beat_plans SET status = 'submitted', updated_at = now()
		 WHERE id = $1 AND user_id = $2 AND status = 'draft'`, id, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if res.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("plan not found or not in draft"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "status": "submitted"}})
}

// PendingPlans lists submitted plans awaiting approval (lead/manager view).
func (h *Handler) PendingPlans(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT bp.id, bp.user_id, u.name, bp.week_start, bp.status::text,
		       ap.name, bp.approved_at, bp.remarks,
		       (SELECT count(*) FROM beat_plan_items i WHERE i.plan_id = bp.id),
		       (SELECT count(*) FROM beat_plan_items i
		          WHERE i.plan_id = bp.id
		            AND EXISTS (SELECT 1 FROM visits v
		                          JOIN daily_logs dl ON dl.id = v.daily_log_id
		                         WHERE v.client_id = i.client_id
		                           AND v.user_id = bp.user_id
		                           AND v.status::text = 'approved'
		                           AND dl.day = i.day))
		FROM beat_plans bp
		JOIN users u ON u.id = bp.user_id
		LEFT JOIN users ap ON ap.id = bp.approved_by
		WHERE org_in_subtree(bp.org_id, $1) AND bp.status = 'submitted'
		ORDER BY bp.week_start DESC, u.name`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	var ids []uuid.UUID
	var metas []map[string]any
	for rows.Next() {
		var b beatPlanRow
		if err := rows.Scan(&b.id, &b.userID, &b.userName, &b.weekStart, &b.status,
			&b.approvedBy, &b.approvedAt, &b.remarks, &b.totalItems, &b.doneItems); err != nil {
			services.Error(w, r, err)
			return
		}
		ids = append(ids, b.id)
		metas = append(metas, map[string]any{
			"id": b.id, "user_id": b.userID, "user_name": b.userName,
			"week_start": b.weekStart, "status": b.status,
			"approved_by": b.approvedBy, "approved_at": b.approvedAt,
			"remarks": b.remarks, "total_items": b.totalItems,
			"done_items": b.doneItems,
		})
	}
	items, err := h.loadItems(r, ids)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for i := range metas {
		metas[i]["items"] = items[metas[i]["id"].(uuid.UUID)]
		out = append(out, metas[i])
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// DecidePlan approves or rejects a submitted plan.
func (h *Handler) DecidePlan(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid id"))
		return
	}
	var req struct {
		Action  string  `json:"action"` // approve | reject
		Remarks *string `json:"remarks"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Action != "approve" && req.Action != "reject" {
		services.Error(w, r, services.BadRequest("action must be approve|reject"))
		return
	}
	next := "approved"
	if req.Action == "reject" {
		next = "rejected"
	}
	res, err := h.DB.Exec(r.Context(),
		`UPDATE beat_plans SET status = $1, approved_by = $2, approved_at = now(),
		        remarks = $3, updated_at = now()
		 WHERE id = $4 AND status = 'submitted'`,
		next, p.UserID, req.Remarks, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if res.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("plan not found or not submitted"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "beat_plan", id,
		next, `{"from":"submitted"}`, `{"to":"`+next+`"}`)
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "status": next}})
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	buf := [8]byte{}
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		n--
		buf[n] = '-'
	}
	return string(buf[n:])
}
