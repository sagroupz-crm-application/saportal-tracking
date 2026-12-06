// Package handler — attendance.go: attendance listing, pending queues and
// the two-tier (lead → hr) approval for wfh / site_visit days.
package handler

import (
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"

	"tracking/services"
)

// haversineM returns the great-circle distance in metres between two points.
func haversineM(lat1, lng1, lat2, lng2 float64) float64 {
	const R = 6371000.0
	toRad := func(d float64) float64 { return d * math.Pi / 180 }
	dLat := toRad(lat2 - lat1)
	dLng := toRad(lng2 - lng1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(toRad(lat1))*math.Cos(toRad(lat2))*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * R * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

type attendanceRow struct {
	id, userID                    uuid.UUID
	userName                      string
	day                           time.Time
	mode, status                  string
	inAt, outAt                   *time.Time
	distance                      *float64
	km                            float64
	remarks                       *string
	description                   *string
	inLat, inLng                  *float64
	outLat, outLng                *float64
	leadName, hrName              *string
	shiftKey                      *string
	scheduledStart, scheduledEnd  *time.Time
	lateMinutes, earlyExitMinutes int
	grossHours, netHours          *float64
	attendanceStatus              string
	isWorkingDay                  bool
}

func scanAttendance(rows interface {
	Next() bool
	Scan(...any) error
}) ([]attendanceRow, error) {
	out := []attendanceRow{}
	for rows.Next() {
		var a attendanceRow
		if err := rows.Scan(&a.id, &a.userID, &a.userName, &a.day, &a.mode, &a.status,
			&a.inAt, &a.outAt, &a.distance, &a.km, &a.remarks,
			&a.description, &a.inLat, &a.inLng, &a.outLat, &a.outLng,
			&a.leadName, &a.hrName, &a.shiftKey, &a.scheduledStart, &a.scheduledEnd,
			&a.lateMinutes, &a.earlyExitMinutes, &a.grossHours, &a.netHours,
			&a.attendanceStatus, &a.isWorkingDay); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func attendanceJSON(a attendanceRow) map[string]any {
	return map[string]any{
		"id": a.id, "user_id": a.userID, "user_name": a.userName, "day": a.day,
		"work_mode": a.mode, "approval": a.status, "check_in_at": a.inAt,
		"check_out_at": a.outAt, "distance_from_office_m": a.distance,
		"total_km": a.km, "approval_remarks": a.remarks,
		"work_description": a.description,
		"check_in_lat":     a.inLat, "check_in_lng": a.inLng,
		"check_out_lat": a.outLat, "check_out_lng": a.outLng,
		"lead_approver": a.leadName, "hr_approver": a.hrName,
		"shift_key": a.shiftKey, "scheduled_start_at": a.scheduledStart,
		"scheduled_end_at": a.scheduledEnd, "late_minutes": a.lateMinutes,
		"early_exit_minutes": a.earlyExitMinutes, "gross_hours": a.grossHours,
		"net_hours": a.netHours, "attendance_status": a.attendanceStatus,
		"is_working_day": a.isWorkingDay,
	}
}

const attendanceSelect = `
	SELECT dl.id, dl.user_id, u.name, dl.day, dl.work_mode::text, dl.approval::text,
	       dl.check_in_at, dl.check_out_at, dl.check_in_distance_m, dl.total_km, dl.approval_remarks,
	       dl.work_description, dl.check_in_lat, dl.check_in_lng, dl.check_out_lat, dl.check_out_lng,
	       l.name, h.name, dl.shift_key, dl.scheduled_start_at, dl.scheduled_end_at,
	       dl.late_minutes, dl.early_exit_minutes, dl.gross_hours, dl.net_hours,
	       dl.attendance_status, dl.is_working_day
	FROM daily_logs dl
	JOIN users u ON u.id = dl.user_id
	LEFT JOIN users l ON l.id = dl.lead_by
	LEFT JOIN users h ON h.id = dl.hr_by`

// ListAttendance returns attendance rows. Marketing users see their own;
// managers and above see their organization subtree. Filters: from, to,
// user_id, work_mode, approval.
func (h *Handler) ListAttendance(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	scopeOwn := p.Role.IsFieldStaff()
	rows, err := h.DB.Query(r.Context(), attendanceSelect+`
		WHERE org_in_subtree(dl.org_id, $1)
		  AND (NOT $2 OR dl.user_id = $3)
		  AND ($4::text = '' OR dl.day >= $4::date)
		  AND ($5::text = '' OR dl.day <= $5::date)
		  AND ($6::text = '' OR dl.work_mode::text = $6)
		  AND ($7::text = '' OR dl.approval::text = $7)
		  AND ($8::text = '' OR dl.user_id = NULLIF($8,'')::uuid)
		ORDER BY dl.day DESC, u.name LIMIT $9 OFFSET $10`,
		p.OrgID, scopeOwn, p.UserID, q.Get("from"), q.Get("to"),
		q.Get("work_mode"), q.Get("approval"), q.Get("user_id"), pg.Limit, pg.Offset)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	list, err := scanAttendance(rows)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	out := []map[string]any{}
	for _, a := range list {
		out = append(out, attendanceJSON(a))
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// PendingApprovals lists the attendance records waiting on the caller:
// managers/leads see pending_lead, hr/super admin see pending_hr.
func (h *Handler) PendingApprovals(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	stage := "pending_hr"
	if p.Role == services.RoleManager || p.Role == services.RoleLead {
		stage = "pending_lead"
	}
	rows, err := h.DB.Query(r.Context(), attendanceSelect+`
		WHERE org_in_subtree(dl.org_id, $1) AND dl.approval = $2::attendance_approval
		ORDER BY dl.day DESC, u.name`,
		p.OrgID, stage)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	list, err := scanAttendance(rows)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	out := []map[string]any{}
	for _, a := range list {
		out = append(out, attendanceJSON(a))
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out, "stage": stage})
}

// LeadDecision: pending_lead → pending_hr (approve) or rejected.
func (h *Handler) LeadDecision(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, "pending_lead", "lead")
}

// HRDecision: pending_hr → approved or rejected.
func (h *Handler) HRDecision(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, "pending_hr", "hr")
}

func (h *Handler) decide(w http.ResponseWriter, r *http.Request, stage, tier string) {
	p, _ := services.FromContext(r.Context())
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
	next := "rejected"
	if req.Action == "approve" {
		if tier == "lead" {
			next = "pending_hr"
		} else {
			next = "approved"
		}
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE daily_logs SET approval = $3::attendance_approval,
		       `+tier+`_by = $4, `+tier+`_at = now(), approval_remarks = $5
		WHERE id = $1 AND approval = $6::attendance_approval
		  AND org_in_subtree(org_id, $2) AND user_id <> $4`,
		services.IDFromPath(r, "id"), p.OrgID, next, p.UserID, req.Remarks, stage)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("record not pending your approval (or it is your own)"))
		return
	}
	if rid, err := uuid.Parse(services.IDFromPath(r, "id")); err == nil {
		h.DB.Audit(r.Context(), p.OrgID, p.UserID, "attendance", rid,
			tier+"_"+req.Action, `{"from":"`+stage+`"}`, `{"to":"`+next+`"}`)
		// Notify the employee about the decision (in-app + email).
		var owner uuid.UUID
		var mode, day string
		if err := h.DB.QueryRow(r.Context(),
			`SELECT user_id, work_mode::text, to_char(day, 'DD Mon YYYY') FROM daily_logs WHERE id = $1`, rid).
			Scan(&owner, &mode, &day); err == nil {
			title := fmt.Sprintf("Attendance %s: %s", map[bool]string{true: "approved", false: "moved to " + next}[next == "approved"], day)
			if next == "rejected" {
				title = fmt.Sprintf("Attendance rejected: %s (%s)", day, mode)
			}
			if req.Remarks != nil && *req.Remarks != "" {
				title += " — " + *req.Remarks
			}
			h.notify(r, owner, "attendance_approval", title,
				fmt.Sprintf("Work mode %s · decided by %s (%s tier)", mode, p.Email, tier), "/attendance")
			if next == "pending_hr" {
				_, _ = h.DB.Exec(r.Context(), `INSERT INTO notifications(org_id,user_id,kind,title,body,link)
					SELECT $1,u.id,'approval',$3,$4,$5 FROM users u
					WHERE u.is_active AND org_in_subtree(u.org_id,$1) AND u.id<>$2 AND u.role IN ('hr_admin','super_admin')`,
					p.OrgID, owner, "Attendance HR approval: "+day,
					fmt.Sprintf("%s attendance (%s) was approved by the lead and awaits HR review", mode, day),
					fmt.Sprintf("/attendance?approval=pending_hr&daily_log_id=%s", rid))
			}
		}
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": next})
}
