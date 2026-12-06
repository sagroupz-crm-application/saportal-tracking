// Package handler — visits.go: visit lifecycle, GPS pings, approvals.
package handler

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"tracking/services"
)

type visitRequest struct {
	ProjectID          *uuid.UUID     `json:"project_id"`
	ClientID           *uuid.UUID     `json:"client_id"` // legacy mobile/project client
	CustomerOrgID      *uuid.UUID     `json:"customer_org_id"`
	CustomerLocationID *uuid.UUID     `json:"customer_location_id"`
	Mode               string         `json:"mode"` // direct | in_house | call | mail
	Purpose            *string        `json:"purpose"`
	Outcome            *string        `json:"outcome"`
	Drawbacks          *string        `json:"drawbacks"`
	Remarks            string         `json:"remarks"` // must state visit mode (FR-5.4)
	NextPlan           *string        `json:"next_plan"`
	NextPlanDate       *string        `json:"next_plan_date"`
	CustomFields       map[string]any `json:"custom_fields"`
}

func validMode(m string) bool {
	return m == "direct" || m == "in_house" || m == "call" || m == "mail"
}

// CreateVisit creates a visit under today's daily log (In-Transit for direct).
func (h *Handler) CreateVisit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req visitRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if !validMode(req.Mode) {
		services.Error(w, r, services.BadRequest("mode must be direct|in_house|call|mail"))
		return
	}
	if req.Mode == "direct" && req.ClientID == nil && req.ProjectID == nil && req.CustomerOrgID == nil {
		services.Error(w, r, services.BadRequest("direct visits need a customer location, client_id or project_id"))
		return
	}
	destination, err := h.resolveVisitDestination(r, p.OrgID, req)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var destinationName, destinationAddress *string
	var destinationLat, destinationLng *float64
	if destination != nil {
		destinationName, destinationAddress = &destination.Name, &destination.Address
		destinationLat, destinationLng = &destination.Lat, &destination.Lng
	}
	status := "planned"
	if req.Mode == "direct" {
		status = "in_transit"
	}
	var id, logID uuid.UUID
	err = h.DB.QueryRow(r.Context(), `
		INSERT INTO visits (org_id, daily_log_id, user_id, project_id, client_id, mode,
		                    purpose, outcome, drawbacks, remarks, next_plan, next_plan_date, status, custom_fields,
		                    customer_org_id, customer_location_id, destination_name, destination_address, destination_lat, destination_lng)
		SELECT $1, dl.id, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, COALESCE($13,'{}'::jsonb),
		       $14, $15, $16, $17, $18, $19
		FROM daily_logs dl
		WHERE dl.user_id = $2 AND dl.day = CURRENT_DATE AND dl.check_out_at IS NULL
		RETURNING id, daily_log_id`,
		p.OrgID, p.UserID, req.ProjectID, req.ClientID, req.Mode,
		req.Purpose, req.Outcome, req.Drawbacks, req.Remarks, req.NextPlan,
		req.NextPlanDate, status, req.CustomFields, req.CustomerOrgID, req.CustomerLocationID,
		destinationName, destinationAddress, destinationLat, destinationLng).Scan(&id, &logID)
	if errors.Is(err, pgx.ErrNoRows) {
		services.Error(w, r, services.Conflict("check in first to log a visit"))
		return
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "status": status})
}

// ListVisits filters by date range, mode, status (scope by role).
func (h *Handler) ListVisits(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	scopeOwn := p.Role.IsFieldStaff()
	rows, err := h.DB.Query(r.Context(), `
		SELECT v.id, v.user_id, u.name, v.project_id, v.client_id, pr.name, c.name,
		       v.customer_org_id, co.name, v.customer_location_id, v.mode::text, v.purpose,
		       v.outcome, v.km, v.status::text, v.created_at, v.next_plan_date, v.custom_fields,
		       v.destination_name, v.destination_address, v.destination_lat, v.destination_lng,
		       latest.lat, latest.lng
		FROM visits v
		JOIN users u ON u.id = v.user_id
		LEFT JOIN projects pr ON pr.id = v.project_id
		LEFT JOIN clients c ON c.id = v.client_id
		LEFT JOIN organizations co ON co.id = v.customer_org_id
		LEFT JOIN LATERAL (
			SELECT lat,lng FROM visit_gps_pings WHERE visit_id=v.id ORDER BY pinged_at DESC,id DESC LIMIT 1
		) latest ON true
		WHERE org_in_subtree(v.org_id, $1)
		  AND (NOT $2 OR v.user_id = $3)
		  AND ($4::text = '' OR v.mode::text = $4)
		  AND ($5::text = '' OR v.status::text = $5)
		  AND ($6::text = '' OR v.created_at::date >= $6::date)
		  AND ($7::text = '' OR v.created_at::date <= $7::date)
		ORDER BY v.created_at DESC LIMIT $8 OFFSET $9`,
		p.OrgID, scopeOwn, p.UserID, q.Get("mode"), q.Get("status"),
		q.Get("from"), q.Get("to"), pg.Limit, pg.Offset)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, uid uuid.UUID
		var uname, mode, status string
		var purpose, outcome, projectName, clientName, customerName *string
		var projID, clientID, customerOrgID, customerLocationID *uuid.UUID
		var km float64
		var createdAt time.Time
		var nextDate *time.Time
		var customFields map[string]any
		var destinationName, destinationAddress *string
		var destinationLat, destinationLng, currentLat, currentLng *float64
		if err := rows.Scan(&id, &uid, &uname, &projID, &clientID, &projectName, &clientName,
			&customerOrgID, &customerName, &customerLocationID, &mode, &purpose,
			&outcome, &km, &status, &createdAt, &nextDate, &customFields,
			&destinationName, &destinationAddress, &destinationLat, &destinationLng,
			&currentLat, &currentLng); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "user_id": uid, "user_name": uname,
			"project_id": projID, "project_name": projectName, "client_id": clientID, "client_name": clientName,
			"customer_org_id": customerOrgID, "customer_name": customerName,
			"customer_location_id": customerLocationID, "mode": mode, "purpose": purpose,
			"outcome": outcome, "km": km, "status": status, "created_at": createdAt,
			"next_plan_date": nextDate, "custom_fields": customFields,
			"destination_name": destinationName, "destination_address": destinationAddress,
			"destination_lat": destinationLat, "destination_lng": destinationLng,
			"remaining_km": remainingDistanceKm(currentLat, currentLng, destinationLat, destinationLng)})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// GetVisit returns one visit with its GPS trail and immutable destination.
func (h *Handler) GetVisit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var (
		uid                                            uuid.UUID
		mode, status                                   string
		purpose, outcome, drawbacks, remarks, nextPlan *string
		projID, clientID, customerOrgID, locationID    *uuid.UUID
		km                                             float64
		flagged                                        bool
		arrivedAt, completedAt                         *time.Time
		createdAt                                      time.Time
		customFields                                   map[string]any
		destinationName, destinationAddress            *string
		destinationLat, destinationLng                 *float64
	)
	err := h.DB.QueryRow(r.Context(), `
		SELECT user_id, mode::text, status::text, purpose, outcome, drawbacks, remarks,
		       next_plan, project_id, client_id, customer_org_id, customer_location_id,
		       destination_name, destination_address, destination_lat, destination_lng,
		       km, km_flagged, arrived_at, completed_at, created_at, custom_fields
		FROM visits WHERE id = $1 AND org_in_subtree(visits.org_id, $2)`, id, p.OrgID).
		Scan(&uid, &mode, &status, &purpose, &outcome, &drawbacks, &remarks,
			&nextPlan, &projID, &clientID, &customerOrgID, &locationID,
			&destinationName, &destinationAddress, &destinationLat, &destinationLng,
			&km, &flagged, &arrivedAt, &completedAt, &createdAt, &customFields)
	if errors.Is(err, pgx.ErrNoRows) {
		services.Error(w, r, services.NotFound("visit not found"))
		return
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if p.Role.IsFieldStaff() && uid != p.UserID {
		services.Error(w, r, services.Forbidden("not your visit"))
		return
	}
	trail := []map[string]any{}
	prows, err := h.DB.Query(r.Context(), `
		SELECT lat, lng, accuracy_m, pinged_at FROM visit_gps_pings
		WHERE visit_id = $1 ORDER BY pinged_at`, id)
	if err == nil {
		defer prows.Close()
		for prows.Next() {
			var lat, lng float64
			var acc *float32
			var at time.Time
			if err := prows.Scan(&lat, &lng, &acc, &at); err == nil {
				trail = append(trail, map[string]any{"lat": lat, "lng": lng, "accuracy_m": acc, "at": at})
			}
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"id": id, "user_id": uid, "mode": mode, "status": status, "purpose": purpose,
		"outcome": outcome, "drawbacks": drawbacks, "remarks": remarks, "next_plan": nextPlan,
		"project_id": projID, "client_id": clientID, "customer_org_id": customerOrgID,
		"customer_location_id": locationID, "destination_name": destinationName,
		"destination_address": destinationAddress, "destination_lat": destinationLat,
		"destination_lng": destinationLng, "remaining_km": h.visitRemainingDistance(r, id),
		"km": km, "km_flagged": flagged, "arrived_at": arrivedAt, "completed_at": completedAt,
		"created_at": createdAt, "gps_trail": trail, "custom_fields": customFields,
	})
}

// Arrive marks arrival at the client site (geofence/manual from the app).
func (h *Handler) Arrive(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE visits SET status = 'arrived', arrived_at = now()
		WHERE id = $1 AND org_in_subtree(visits.org_id, $2) AND user_id = $3 AND status = 'in_transit'`,
		services.IDFromPath(r, "id"), p.OrgID, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("visit is not in transit"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "arrived"})
}

type ping struct {
	Lat      float64   `json:"lat"`
	Lng      float64   `json:"lng"`
	Accuracy *float32  `json:"accuracy_m"`
	PingedAt time.Time `json:"pinged_at"`
}

// AddPings ingests a batch of GPS pings and recomputes trail km (haversine).
func (h *Handler) AddPings(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	visitID := services.IDFromPath(r, "id")
	var req struct {
		Pings []ping `json:"pings"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req.Pings) == 0 || len(req.Pings) > 500 {
		services.Error(w, r, services.BadRequest("pings must contain 1..500 entries"))
		return
	}
	for _, point := range req.Pings {
		if !validPingCoordinate(point.Lat, point.Lng) {
			services.Error(w, r, services.BadRequest("each ping needs valid latitude and longitude"))
			return
		}
		if point.Accuracy != nil && (math.IsNaN(float64(*point.Accuracy)) || *point.Accuracy < 0) {
			services.Error(w, r, services.BadRequest("accuracy_m must be zero or greater"))
			return
		}
	}
	var ok bool
	if err := h.DB.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM visits WHERE id = $1 AND org_in_subtree(visits.org_id, $2) AND user_id = $3
		               AND status IN ('in_transit','arrived'))`,
		visitID, p.OrgID, p.UserID).Scan(&ok); err != nil || !ok {
		services.Error(w, r, services.NotFound("visit not found or not tracking"))
		return
	}
	inserted := 0
	for _, pg := range req.Pings {
		if pg.PingedAt.IsZero() {
			pg.PingedAt = time.Now()
		}
		if _, err := h.DB.Exec(r.Context(), `
			INSERT INTO visit_gps_pings (org_id, visit_id, lat, lng, accuracy_m, pinged_at)
			VALUES ($1,$2,$3,$4,$5,$6)`,
			p.OrgID, visitID, pg.Lat, pg.Lng, pg.Accuracy, pg.PingedAt); err == nil {
			inserted++
		}
	}
	km := h.trailKm(r, visitID)
	_, _ = h.DB.Exec(r.Context(), `UPDATE visits SET km = $2 WHERE id = $1`, visitID, km)
	services.JSON(w, http.StatusOK, map[string]any{"inserted": inserted, "km": km,
		"remaining_km": h.visitRemainingDistance(r, visitID), "remaining_distance_type": "straight_line"})
}

// trailKm sums haversine distance over the ordered ping trail.
func (h *Handler) trailKm(r *http.Request, visitID string) float64 {
	rows, err := h.DB.Query(r.Context(),
		`SELECT lat, lng FROM visit_gps_pings WHERE visit_id = $1 ORDER BY pinged_at`, visitID)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var prevLat, prevLng float64
	var total float64
	first := true
	for rows.Next() {
		var lat, lng float64
		if err := rows.Scan(&lat, &lng); err != nil {
			continue
		}
		if !first {
			total += haversineKm(prevLat, prevLng, lat, lng)
		}
		prevLat, prevLng, first = lat, lng, false
	}
	return math.Round(total*100) / 100
}

func haversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	const R = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180
	dLon := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*math.Pi/180)*math.Cos(lat2*math.Pi/180)*
			math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * R * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

// CompleteVisit finishes a visit -> Pending Approval.
func (h *Handler) CompleteVisit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req visitRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	// Q4: call/mail/in-house visits claim zero km.
	var zeroKm string
	if req.Mode == "call" || req.Mode == "mail" || req.Mode == "in_house" {
		zeroKm = `, km = 0`
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE visits SET
		  purpose = COALESCE($4, purpose), outcome = COALESCE($5, outcome),
		  drawbacks = COALESCE($6, drawbacks), remarks = COALESCE(NULLIF($7,''), remarks),
		  next_plan = COALESCE($8, next_plan), next_plan_date = COALESCE($9, next_plan_date),
		  custom_fields = COALESCE($10, custom_fields),
		  status = 'pending_approval', completed_at = now(), updated_at = now()`+zeroKm+`
		WHERE id = $1 AND org_in_subtree(visits.org_id, $2) AND user_id = $3 AND status IN ('arrived','planned','in_transit')`,
		services.IDFromPath(r, "id"), p.OrgID, p.UserID, req.Purpose, req.Outcome,
		req.Drawbacks, req.Remarks, req.NextPlan, req.NextPlanDate, req.CustomFields)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("visit cannot be completed in its current state"))
		return
	}
	var managerID *uuid.UUID
	var employeeName string
	if err := h.DB.QueryRow(r.Context(), `SELECT manager_id,name FROM users WHERE id=$1`, p.UserID).Scan(&managerID, &employeeName); err == nil && managerID != nil && *managerID != p.UserID {
		h.notify(r, *managerID, "approval", "Visit approval requested",
			fmt.Sprintf("%s completed a visit and awaits your review", employeeName), "/visits/"+services.IDFromPath(r, "id"))
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "pending_approval"})
}

// DecideVisit approves/rejects a visit log (Lead or Manager, Q6: either).
func (h *Handler) DecideVisit(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := services.FromContext(r.Context())
		var req struct {
			Remarks *string `json:"remarks"`
		}
		if err := services.Decode(r, &req); err != nil {
			services.Error(w, r, err)
			return
		}
		newStatus := "approved"
		if !approve {
			newStatus = "rejected"
		}
		var ownerID uuid.UUID
		err := h.DB.QueryRow(r.Context(), `
			UPDATE visits SET status = $3::visit_status, approved_by = $4, approved_at = now(),
			      approval_remarks = $5, updated_at = now()
			WHERE id = $1 AND org_in_subtree(visits.org_id, $2) AND status = 'pending_approval'
			RETURNING user_id`,
			services.IDFromPath(r, "id"), p.OrgID, newStatus, p.UserID, req.Remarks).Scan(&ownerID)
		if errors.Is(err, pgx.ErrNoRows) {
			services.Error(w, r, services.Conflict("visit is not pending approval"))
			return
		}
		if err != nil {
			services.Error(w, r, err)
			return
		}
		h.notify(r, ownerID, "visit_decision", "Visit "+newStatus,
			"Your visit log was "+newStatus, "/visits/"+services.IDFromPath(r, "id"))
		if vid, err := uuid.Parse(services.IDFromPath(r, "id")); err == nil {
			h.DB.Audit(r.Context(), p.OrgID, p.UserID, "visit", vid,
				newStatus, `{"from":"pending_approval"}`, `{"to":"`+newStatus+`"}`)
		}
		services.JSON(w, http.StatusOK, map[string]string{"status": newStatus})
	}
}

// notify writes an in-app notification (email/push handled by notification svc).
func (h *Handler) notify(r *http.Request, userID uuid.UUID, kind, title, body, link string) {
	p, _ := services.FromContext(r.Context())
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications (org_id, user_id, kind, title, body, link)
		VALUES ($1,$2,$3,$4,$5,$6)`, p.OrgID, userID, kind, title, body, link)
}
