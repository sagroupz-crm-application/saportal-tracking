package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"tracking/services"
)

type shiftPolicy struct {
	Key             string  `json:"key"`
	Label           string  `json:"label"`
	Start           string  `json:"start"`
	End             string  `json:"end"`
	GraceMinutes    int     `json:"grace_minutes"`
	BreakMinutes    int     `json:"break_minutes"`
	MinFullDayHours float64 `json:"min_full_day_hours"`
	MinHalfDayHours float64 `json:"min_half_day_hours"`
}

type workWeekPolicy struct {
	WorkingDays []int  `json:"working_days"`
	Timezone    string `json:"timezone"`
}

type attendanceModePolicy struct {
	Key           string `json:"key"`
	NeedsApproval bool   `json:"needs_approval"`
}

type attendancePolicy struct {
	Shift       shiftPolicy
	Location    *time.Location
	WorkingDays map[int]bool
	Modes       map[string]bool
}

var defaultShift = shiftPolicy{
	Key: "general", Label: "General", Start: "09:00", End: "18:00",
	GraceMinutes: 15, BreakMinutes: 60, MinFullDayHours: 8, MinHalfDayHours: 4,
}

func defaultAttendancePolicy() attendancePolicy {
	return attendancePolicy{
		Shift: defaultShift, Location: time.FixedZone("Asia/Kolkata", 5*60*60+30*60),
		WorkingDays: map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true},
		Modes:       map[string]bool{"office": false, "wfh": true, "site_visit": true, "od": true},
	}
}

// attendancePolicy resolves the user's assigned shift, workspace timezone and
// work-mode approval switches. Missing configuration retains legacy defaults.
func (h *Handler) attendancePolicy(r *http.Request, orgID, userID uuid.UUID) (attendancePolicy, error) {
	cfg := defaultAttendancePolicy()
	var shiftsRaw, weekRaw, modesRaw, workspaceZone, assigned *string
	err := h.DB.QueryRow(r.Context(), `
		SELECT (SELECT value::text FROM org_settings WHERE org_id=$1 AND key='shifts'),
		       (SELECT value::text FROM org_settings WHERE org_id=$1 AND key='work_week'),
		       (SELECT value::text FROM org_settings WHERE org_id=$1 AND key='attendance_modes'),
		       cw.settings->>'timezone', u.shift_key
		FROM users u JOIN organizations o ON o.id=u.org_id
		JOIN client_workspaces cw ON cw.id=o.workspace_id
		WHERE u.id=$2 AND u.org_id=$1`, orgID, userID).
		Scan(&shiftsRaw, &weekRaw, &modesRaw, &workspaceZone, &assigned)
	if err != nil {
		return cfg, err
	}
	zone := "Asia/Kolkata"
	if workspaceZone != nil && strings.TrimSpace(*workspaceZone) != "" {
		zone = *workspaceZone
	}
	if weekRaw != nil {
		var week workWeekPolicy
		if json.Unmarshal([]byte(*weekRaw), &week) == nil {
			if week.Timezone != "" {
				zone = week.Timezone
			}
			if len(week.WorkingDays) > 0 {
				cfg.WorkingDays = map[int]bool{}
				for _, day := range week.WorkingDays {
					if day >= 1 && day <= 7 {
						cfg.WorkingDays[day] = true
					}
				}
			}
		}
	}
	if loc, err := time.LoadLocation(zone); err == nil {
		cfg.Location = loc
	}
	if modesRaw != nil {
		var modes []attendanceModePolicy
		if json.Unmarshal([]byte(*modesRaw), &modes) == nil {
			for _, mode := range modes {
				if mode.Key != "" {
					cfg.Modes[mode.Key] = mode.NeedsApproval
				}
			}
		}
	}
	if shiftsRaw != nil {
		var shifts []shiftPolicy
		if json.Unmarshal([]byte(*shiftsRaw), &shifts) == nil {
			selected := shiftPolicy{}
			for _, shift := range shifts {
				if assigned != nil && shift.Key == *assigned {
					selected = shift
					break
				}
				if selected.Key == "" {
					selected = shift
				}
			}
			if selected.Key != "" {
				cfg.Shift = selected
			}
		}
	}
	if cfg.Shift.GraceMinutes < 0 {
		cfg.Shift.GraceMinutes = 0
	}
	if cfg.Shift.BreakMinutes < 0 {
		cfg.Shift.BreakMinutes = 0
	}
	if cfg.Shift.MinFullDayHours <= 0 {
		cfg.Shift.MinFullDayHours = defaultShift.MinFullDayHours
	}
	if cfg.Shift.MinHalfDayHours < 0 || cfg.Shift.MinHalfDayHours > cfg.Shift.MinFullDayHours {
		cfg.Shift.MinHalfDayHours = 0
	}
	return cfg, nil
}

func parseClock(value string) (hour, minute int, err error) {
	parsed, err := time.Parse("15:04", value)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid shift time %q", value)
	}
	return parsed.Hour(), parsed.Minute(), nil
}

func scheduledWindow(day time.Time, shift shiftPolicy, loc *time.Location) (time.Time, time.Time, error) {
	startHour, startMinute, err := parseClock(shift.Start)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	endHour, endMinute, err := parseClock(shift.End)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	localDay := day.In(loc)
	start := time.Date(localDay.Year(), localDay.Month(), localDay.Day(), startHour, startMinute, 0, 0, loc)
	end := time.Date(localDay.Year(), localDay.Month(), localDay.Day(), endHour, endMinute, 0, 0, loc)
	if !end.After(start) {
		end = end.Add(24 * time.Hour) // overnight shift
	}
	return start, end, nil
}

func validateShift(shift shiftPolicy) error {
	if strings.TrimSpace(shift.Key) == "" || strings.TrimSpace(shift.Label) == "" {
		return services.BadRequest("each shift requires a unique key and label")
	}
	if _, _, err := parseClock(shift.Start); err != nil {
		return services.BadRequest("shift start must use HH:MM")
	}
	if _, _, err := parseClock(shift.End); err != nil {
		return services.BadRequest("shift end must use HH:MM")
	}
	if shift.GraceMinutes < 0 || shift.BreakMinutes < 0 || shift.MinFullDayHours <= 0 || shift.MinHalfDayHours < 0 || shift.MinHalfDayHours > shift.MinFullDayHours {
		return services.BadRequest("shift grace/break cannot be negative and half-day hours must not exceed full-day hours")
	}
	return nil
}
