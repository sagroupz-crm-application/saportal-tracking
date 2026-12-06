package handler

import (
	"errors"
	"math"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"tracking/services"
)

type visitDestination struct {
	CustomerOrgID      uuid.UUID
	CustomerLocationID uuid.UUID
	Name               string
	Address            string
	Lat                float64
	Lng                float64
}

// resolveVisitDestination verifies the canonical customer, active location and
// workspace as one unit. The returned values are copied into the visit so later
// customer-location edits cannot rewrite historical activity.
func (h *Handler) resolveVisitDestination(r *http.Request, orgID uuid.UUID, req visitRequest) (*visitDestination, error) {
	if req.CustomerOrgID == nil && req.CustomerLocationID == nil {
		return nil, nil
	}
	if req.CustomerOrgID == nil || req.CustomerLocationID == nil {
		return nil, services.BadRequest("customer_org_id and customer_location_id must be provided together")
	}
	var destination visitDestination
	err := h.DB.QueryRow(r.Context(), `SELECT cl.customer_org_id,cl.id,cl.name,cl.address,cl.lat,cl.lng
		FROM customer_locations cl
		JOIN organizations co ON co.id=cl.customer_org_id AND co.kind='customer' AND co.status='active'
		WHERE cl.id=$1 AND cl.customer_org_id=$2 AND cl.workspace_id=client_workspace_id($3)
		  AND cl.is_active`, *req.CustomerLocationID, *req.CustomerOrgID, orgID).
		Scan(&destination.CustomerOrgID, &destination.CustomerLocationID, &destination.Name,
			&destination.Address, &destination.Lat, &destination.Lng)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, services.BadRequest("selected customer location is unavailable; choose an active location")
	}
	if err != nil {
		return nil, err
	}
	return &destination, nil
}

func validPingCoordinate(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) && lat >= -90 && lat <= 90 &&
		!math.IsNaN(lng) && !math.IsInf(lng, 0) && lng >= -180 && lng <= 180 &&
		!(lat == 0 && lng == 0)
}

// remainingDistanceKm is explicitly straight-line GPS distance, not road
// routing distance. A nil destination or current point produces nil.
func remainingDistanceKm(currentLat, currentLng, destinationLat, destinationLng *float64) *float64 {
	if currentLat == nil || currentLng == nil || destinationLat == nil || destinationLng == nil {
		return nil
	}
	if !validPingCoordinate(*currentLat, *currentLng) || !validPingCoordinate(*destinationLat, *destinationLng) {
		return nil
	}
	km := math.Round(haversineKm(*currentLat, *currentLng, *destinationLat, *destinationLng)*100) / 100
	return &km
}

func (h *Handler) visitRemainingDistance(r *http.Request, visitID string) *float64 {
	var currentLat, currentLng, destinationLat, destinationLng *float64
	err := h.DB.QueryRow(r.Context(), `SELECT latest.lat,latest.lng,v.destination_lat,v.destination_lng
		FROM visits v
		LEFT JOIN LATERAL (
			SELECT lat,lng FROM visit_gps_pings WHERE visit_id=v.id ORDER BY pinged_at DESC,id DESC LIMIT 1
		) latest ON true
		WHERE v.id=$1`, visitID).Scan(&currentLat, &currentLng, &destinationLat, &destinationLng)
	if err != nil {
		return nil
	}
	return remainingDistanceKm(currentLat, currentLng, destinationLat, destinationLng)
}
