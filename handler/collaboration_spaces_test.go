package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNormalizeCollaborationSpaceRequest(t *testing.T) {
	owner := uuid.New()
	member := uuid.New()
	req := collaborationSpaceRequest{
		Name: "  Customer launch  ", Purpose: "  Coordinate delivery and decisions  ",
		MemberIDs: []uuid.UUID{owner, member, member, uuid.Nil},
	}
	if err := normalizeCollaborationSpaceRequest(&req, owner); err != nil {
		t.Fatal(err)
	}
	if req.Name != "Customer launch" || req.Purpose != "Coordinate delivery and decisions" {
		t.Fatalf("unexpected normalized request: %+v", req)
	}
	if len(req.MemberIDs) != 1 || req.MemberIDs[0] != member {
		t.Fatalf("owner, duplicate and zero IDs must be removed: %+v", req.MemberIDs)
	}
}

func TestCollaborationSpaceValidation(t *testing.T) {
	for _, req := range []collaborationSpaceRequest{
		{Name: " "},
		{Name: strings.Repeat("x", 161)},
		{Name: "Valid", Purpose: strings.Repeat("x", 2001)},
	} {
		if err := normalizeCollaborationSpaceRequest(&req, uuid.New()); err == nil {
			t.Fatalf("expected request to be rejected: %+v", req)
		}
	}
}

func TestCollaborationSpaceID(t *testing.T) {
	id := uuid.New()
	req := httptest.NewRequest("GET", "/api/v1/collaboration-spaces/"+id.String(), nil)
	req.SetPathValue("id", id.String())
	got, err := collaborationSpaceID(req)
	if err != nil || got != id {
		t.Fatalf("got %s, %v; want %s", got, err, id)
	}
	for _, raw := range []string{"invalid", uuid.Nil.String()} {
		req.SetPathValue("id", raw)
		if got, err := collaborationSpaceID(req); err == nil || got != uuid.Nil {
			t.Fatalf("invalid ID %q was accepted", raw)
		}
	}
}
