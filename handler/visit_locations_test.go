package handler

import (
	"math"
	"testing"
)

func floatPointer(value float64) *float64 { return &value }

func TestHaversineKm(t *testing.T) {
	if got := haversineKm(13.0827, 80.2707, 13.0827, 80.2707); got != 0 {
		t.Fatalf("same point distance=%v, want 0", got)
	}
	// Chennai to Madurai, a known long-distance reference rather than a stub.
	got := haversineKm(13.0827, 80.2707, 9.9252, 78.1198)
	if got < 410 || got > 430 {
		t.Fatalf("Chennai to Madurai distance=%v km, want approximately 421 km", got)
	}
}

func TestRemainingDistanceKm(t *testing.T) {
	currentLat, currentLng := 13.0827, 80.2707
	destinationLat, destinationLng := 13.0067, 80.2206
	remaining := remainingDistanceKm(&currentLat, &currentLng, &destinationLat, &destinationLng)
	if remaining == nil || *remaining < 9.4 || *remaining > 10.2 {
		t.Fatalf("remaining distance=%v, want approximately 9.8 km", remaining)
	}
	if got := remainingDistanceKm(nil, &currentLng, &destinationLat, &destinationLng); got != nil {
		t.Fatalf("missing current point returned %v, want nil", got)
	}
	invalid := math.NaN()
	if got := remainingDistanceKm(&invalid, &currentLng, &destinationLat, &destinationLng); got != nil {
		t.Fatalf("invalid current point returned %v, want nil", got)
	}
	zeroLat, zeroLng := 0.0, 0.0
	if got := remainingDistanceKm(&zeroLat, &zeroLng, &destinationLat, &destinationLng); got != nil {
		t.Fatalf("0,0 placeholder returned %v, want nil", got)
	}
}

func TestValidPingCoordinate(t *testing.T) {
	valid := [][2]float64{{13.0827, 80.2707}, {-90, -180}, {90, 180}}
	for _, point := range valid {
		if !validPingCoordinate(point[0], point[1]) {
			t.Fatalf("valid coordinate %v was rejected", point)
		}
	}
	invalid := [][2]float64{{0, 0}, {91, 0}, {0, -181}, {math.NaN(), 80}, {13, math.Inf(1)}}
	for _, point := range invalid {
		if validPingCoordinate(point[0], point[1]) {
			t.Fatalf("invalid coordinate %v was accepted", point)
		}
	}
}
