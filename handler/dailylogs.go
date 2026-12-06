// Package handler — dailylogs.go: attendance check-in/check-out with client
// timezone, work-mode, geofence and immutable shift-policy evaluation.
package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"tracking/services"
)

// Handler bundles tracking service dependencies.
type Handler struct {
	DB   *services.Pool
	Blob *services.Blob
}

type checkInRequest struct {
	Lat         float64 `json:"lat"`
	Lng         float64 `json:"lng"`
	WorkMode    string  `json:"work_mode"`
	Description string  `json:"description"`
}

// geofence reads the organization's office boundary from settings.
func (h *Handler) geofence(r *http.Request, orgID uuid.UUID) (lat, lng, radius float64, ok bool, err error) {
	var settings map[string]any
	err = h.DB.QueryRow(r.Context(), `SELECT settings FROM organizations WHERE id = $1`, orgID).Scan(&settings)
	if err != nil {
		return 0, 0, 0, false, err
	}
	lat, lok := num(settings["office_lat"])
	lng, lngok := num(settings["office_lng"])
	radius, rok := num(settings["geofence_radius_m"])
	return lat, lng, radius, lok && lngok && rok && radius > 0, nil
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func isoWeekday(t time.Time) int {
	if t.Weekday() == time.Sunday {
		return 7
	}
	return int(t.Weekday())
}

func roundedHours(d time.Duration) float64 {
	return math.Round(d.Hours()*100) / 100
}

// CheckIn starts the user's day. The applicable client policy is snapshotted
// onto the record, so changing a shift later cannot rewrite attendance history.
func (h *Handler) CheckIn(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req checkInRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	mode := req.WorkMode
	if mode == "" {
		mode = "office"
	}
	if mode != "office" && mode != "wfh" && mode != "site_visit" && mode != "od" {
		services.Error(w, r, services.BadRequest("work_mode must be office|wfh|site_visit|od"))
		return
	}
	description := strings.TrimSpace(req.Description)
	if mode != "office" && description == "" {
		services.Error(w, r, services.BadRequest("a description is required for "+strings.ReplaceAll(mode, "_", " ")+" check-in"))
		return
	}
	cfg, err := h.attendancePolicy(r, p.OrgID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	now := time.Now()
	localNow := now.In(cfg.Location)
	day := localNow.Format("2006-01-02")
	scheduledStart, scheduledEnd, err := scheduledWindow(localNow, cfg.Shift, cfg.Location)
	if err != nil {
		services.Error(w, r, services.BadRequest("the assigned shift has an invalid time configuration"))
		return
	}
	lateMinutes := 0
	if graceEnd := scheduledStart.Add(time.Duration(cfg.Shift.GraceMinutes) * time.Minute); now.After(graceEnd) {
		lateMinutes = int(math.Ceil(now.Sub(graceEnd).Minutes()))
	}
	snapshot, _ := json.Marshal(cfg.Shift)
	isWorkingDay := cfg.WorkingDays[isoWeekday(localNow)]

	var distance *float64
	if mode == "office" {
		lat, lng, radius, configured, err := h.geofence(r, p.OrgID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if configured {
			d := haversineM(req.Lat, req.Lng, lat, lng)
			distance = &d
			if d > radius {
				services.Error(w, r, services.BadRequest(fmt.Sprintf("you are %.0f m from the office (allowed %.0f m) — check in as wfh or site_visit instead", d, radius)))
				return
			}
		}
	}

	approval := "none"
	checkType := "office"
	if cfg.Modes[mode] {
		approval = "pending_lead"
	}
	if mode == "wfh" {
		checkType = "home"
	} else if mode == "site_visit" || mode == "od" {
		checkType = "other"
	}

	var id uuid.UUID
	err = h.DB.QueryRow(r.Context(), `
		INSERT INTO daily_logs (org_id,user_id,day,work_mode,approval,work_description,
			check_in_at,check_in_lat,check_in_lng,check_in_type,check_in_distance_m,
			shift_key,scheduled_start_at,scheduled_end_at,late_minutes,policy_snapshot,is_working_day)
		VALUES ($1,$2,$3::date,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (user_id,day) DO NOTHING RETURNING id`,
		p.OrgID, p.UserID, day, mode, approval, nullIfEmpty(description), now, req.Lat, req.Lng, checkType, distance,
		cfg.Shift.Key, scheduledStart, scheduledEnd, lateMinutes, string(snapshot), isWorkingDay).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		services.Error(w, r, services.Conflict("already checked in today"))
		return
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	resp := map[string]any{
		"daily_log_id": id, "work_mode": mode, "approval": approval, "day": day,
		"shift_key": cfg.Shift.Key, "shift_label": cfg.Shift.Label,
		"scheduled_start_at": scheduledStart, "scheduled_end_at": scheduledEnd,
		"late_minutes": lateMinutes, "attendance_status": "open", "is_working_day": isWorkingDay,
	}
	if description != "" {
		resp["work_description"] = description
	}
	if distance != nil {
		resp["distance_from_office_m"] = *distance
	}
	if lateMinutes > 0 {
		resp["message"] = fmt.Sprintf("checked in %d minutes beyond the configured grace period", lateMinutes)
	}
	if approval == "pending_lead" {
		resp["message"] = "checked in — pending lead approval"
		var mgr *uuid.UUID
		var myName string
		if err := h.DB.QueryRow(r.Context(), `SELECT manager_id,name FROM users WHERE id=$1`, p.UserID).Scan(&mgr, &myName); err == nil && mgr != nil {
			h.notify(r, *mgr, "approval", fmt.Sprintf("%s checked in as %s — approval pending", myName, mode),
				fmt.Sprintf("Work mode: %s. Description: %s", mode, description), fmt.Sprintf("/attendance?approval=pending_lead&daily_log_id=%s", id))
		}
	}
	services.JSON(w, http.StatusCreated, resp)
}

// CheckOut ends the latest open day, supports overnight shifts, and calculates
// net hours, early exit and the policy-derived attendance outcome.
func (h *Handler) CheckOut(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Lat float64 `json:"lat"`
		Lng float64 `json:"lng"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	cfg, err := h.attendancePolicy(r, p.OrgID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var logID uuid.UUID
	var mode string
	var checkIn time.Time
	var shiftKey *string
	var scheduledStart, scheduledEnd *time.Time
	var snapshot json.RawMessage
	err = h.DB.QueryRow(r.Context(), `
		SELECT id,work_mode::text,check_in_at,shift_key,scheduled_start_at,scheduled_end_at,policy_snapshot
		FROM daily_logs WHERE org_id=$1 AND user_id=$2 AND check_out_at IS NULL
		ORDER BY check_in_at DESC LIMIT 1`, p.OrgID, p.UserID).
		Scan(&logID, &mode, &checkIn, &shiftKey, &scheduledStart, &scheduledEnd, &snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		services.Error(w, r, services.Conflict("no open daily log (check in first)"))
		return
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	shift := cfg.Shift
	if shiftKey != nil && len(snapshot) > 0 && string(snapshot) != "{}" {
		var stored shiftPolicy
		if json.Unmarshal(snapshot, &stored) == nil && stored.Key == *shiftKey {
			shift = stored
		}
	}
	if scheduledStart == nil || scheduledEnd == nil {
		start, end, err := scheduledWindow(checkIn, shift, cfg.Location)
		if err != nil {
			services.Error(w, r, services.BadRequest("the recorded shift has an invalid time configuration"))
			return
		}
		scheduledStart, scheduledEnd = &start, &end
	}
	if mode == "office" {
		lat, lng, radius, configured, err := h.geofence(r, p.OrgID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if configured {
			if d := haversineM(req.Lat, req.Lng, lat, lng); d > radius {
				services.Error(w, r, services.BadRequest(fmt.Sprintf("you are %.0f m from the office (allowed %.0f m) — return to the office boundary to check out", d, radius)))
				return
			}
		}
	}
	now := time.Now()
	if now.Before(checkIn) {
		services.Error(w, r, services.Conflict("check-out cannot precede check-in"))
		return
	}
	grossHours := roundedHours(now.Sub(checkIn))
	netHours := roundedHours(now.Sub(checkIn) - time.Duration(shift.BreakMinutes)*time.Minute)
	if netHours < 0 {
		netHours = 0
	}
	earlyExit := 0
	if scheduledEnd != nil && now.Before(*scheduledEnd) {
		earlyExit = int(math.Ceil(scheduledEnd.Sub(now).Minutes()))
	}
	attendanceStatus := "insufficient_hours"
	if netHours >= shift.MinFullDayHours {
		attendanceStatus = "present"
	} else if netHours >= shift.MinHalfDayHours && shift.MinHalfDayHours > 0 {
		attendanceStatus = "half_day"
	}
	checkType := "other"
	if mode == "office" {
		checkType = "office"
	} else if mode == "wfh" {
		checkType = "home"
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE daily_logs SET check_out_at=$3,check_out_lat=$4,check_out_lng=$5,check_out_type=$6,
			gross_hours=$7,net_hours=$8,early_exit_minutes=$9,attendance_status=$10
		WHERE id=$1 AND org_id=$2 AND check_out_at IS NULL`,
		logID, p.OrgID, now, req.Lat, req.Lng, checkType, grossHours, netHours, earlyExit, attendanceStatus)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("no open daily log (check in first)"))
		return
	}
	var visits int
	var totalKm, totalExp float64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT count(*),COALESCE(sum(km),0),COALESCE((SELECT sum(e.amount) FROM expenses e WHERE e.visit_id IN
			(SELECT id FROM visits WHERE daily_log_id=$1)),0)
		FROM visits WHERE daily_log_id=$1`, logID).Scan(&visits, &totalKm, &totalExp)
	_, _ = h.DB.Exec(r.Context(), `UPDATE daily_logs SET total_km=$2 WHERE id=$1`, logID, totalKm)
	services.JSON(w, http.StatusOK, map[string]any{
		"daily_log_id": logID, "visits": visits, "total_km": totalKm, "total_expenses": totalExp,
		"shift_key": shift.Key, "gross_hours": grossHours, "net_hours": netHours,
		"early_exit_minutes": earlyExit, "attendance_status": attendanceStatus,
	})
}

// Today returns the current daily log in the client's configured timezone.
func (h *Handler) Today(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	cfg, err := h.attendancePolicy(r, p.OrgID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	day := time.Now().In(cfg.Location).Format("2006-01-02")
	var id uuid.UUID
	var inAt, outAt *time.Time
	var mode, approval, attendanceStatus string
	var km float64
	var description, shiftKey *string
	var lateMinutes int
	var netHours *float64
	err = h.DB.QueryRow(r.Context(), `
		SELECT id,check_in_at,check_out_at,work_mode::text,approval::text,total_km,work_description,
		       shift_key,late_minutes,net_hours,attendance_status
		FROM daily_logs WHERE org_id=$1 AND user_id=$2 AND day=$3::date`, p.OrgID, p.UserID, day).
		Scan(&id, &inAt, &outAt, &mode, &approval, &km, &description, &shiftKey, &lateMinutes, &netHours, &attendanceStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		services.JSON(w, http.StatusOK, map[string]any{"checked_in": false, "day": day, "shift": cfg.Shift})
		return
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"checked_in": true, "daily_log_id": id, "day": day, "check_in_at": inAt,
		"check_out_at": outAt, "work_mode": mode, "approval": approval, "total_km": km,
		"work_description": description, "shift_key": shiftKey, "late_minutes": lateMinutes,
		"net_hours": netHours, "attendance_status": attendanceStatus, "shift": cfg.Shift,
	})
}
