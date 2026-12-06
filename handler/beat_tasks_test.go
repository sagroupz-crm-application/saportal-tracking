package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestBeatTaskCustomerFilter(t *testing.T) {
	t.Run("accepts a customer UUID", func(t *testing.T) {
		want := uuid.New()
		req := httptest.NewRequest("GET", "/api/v1/beat-tasks?customer_org_id="+want.String(), nil)
		got, err := beatTaskCustomerFilter(req)
		if err != nil || got != want.String() {
			t.Fatalf("got %q, %v; want %q", got, err, want.String())
		}
	})
	t.Run("allows an omitted filter", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/beat-tasks", nil)
		got, err := beatTaskCustomerFilter(req)
		if err != nil || got != "" {
			t.Fatalf("got %q, %v; want empty filter", got, err)
		}
	})
	for _, raw := range []string{"not-a-uuid", uuid.Nil.String()} {
		t.Run("rejects "+raw, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/v1/beat-tasks?customer_org_id="+raw, nil)
			if got, err := beatTaskCustomerFilter(req); err == nil || got != "" {
				t.Fatalf("got %q, %v; want validation error", got, err)
			}
		})
	}
}
