package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testNoteDocument(text string) json.RawMessage {
	return json.RawMessage(`{"type":"doc","content":[{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Launch brief"}]},{"type":"paragraph","content":[{"type":"text","text":"` + text + `"}]}]}`)
}

func TestNormalizeCollaborationNoteRequest(t *testing.T) {
	req := collaborationNoteRequest{Title: "  Customer launch notes  ", Content: testNoteDocument("Confirm the rollout checklist."), ExpectedVersion: 2}
	if err := normalizeCollaborationNoteRequest(&req, true); err != nil {
		t.Fatal(err)
	}
	if req.Title != "Customer launch notes" || req.ContentText != "Launch brief Confirm the rollout checklist." {
		t.Fatalf("unexpected normalized note: %+v", req)
	}
}

func TestCollaborationNoteValidation(t *testing.T) {
	oversized := json.RawMessage(`{"type":"doc","content":[],"padding":"` + strings.Repeat("x", maxCollaborationNoteDocumentBytes) + `"}`)
	for _, req := range []collaborationNoteRequest{
		{Title: "", Content: testNoteDocument("Text")},
		{Title: strings.Repeat("x", 201), Content: testNoteDocument("Text")},
		{Title: "Valid", Content: json.RawMessage(`{"type":"paragraph"}`)},
		{Title: "Valid", Content: json.RawMessage(`{"type":"doc","content":[{"type":"paragraph"}]}`)},
		{Title: "Valid", Content: json.RawMessage(`not-json`)},
		{Title: "Valid", Content: oversized},
		{Title: "Valid", Content: testNoteDocument("Text"), ExpectedVersion: 0},
	} {
		if err := normalizeCollaborationNoteRequest(&req, true); err == nil {
			t.Fatalf("expected invalid note to be rejected: %+v", req)
		}
	}
}

func TestCollaborationNoteViewAndStatus(t *testing.T) {
	for _, value := range []string{"", "all", "active", "inactive", "deleted"} {
		if _, err := normalizeCollaborationNoteView(value); err != nil {
			t.Fatalf("valid view %q rejected: %v", value, err)
		}
	}
	if _, err := normalizeCollaborationNoteView("archived"); err == nil {
		t.Fatal("invalid note view accepted")
	}
	for _, value := range []string{"active", "inactive"} {
		if got, err := normalizeCollaborationStatus(value); err != nil || got != value {
			t.Fatalf("valid status %q rejected: %v", value, err)
		}
	}
	if _, err := normalizeCollaborationStatus("deleted"); err == nil {
		t.Fatal("soft deletion must not be represented as a status")
	}
}

func TestCollaborationNotePermissions(t *testing.T) {
	author := uuid.New()
	other := uuid.New()
	note := collaborationNoteDTO{CreatedBy: &author}
	if err := requireCollaborationNoteManager(collaborationSpaceDTO{MyRole: "member"}, note, author); err != nil {
		t.Fatalf("author should manage own note: %v", err)
	}
	if err := requireCollaborationNoteManager(collaborationSpaceDTO{MyRole: "owner"}, note, other); err != nil {
		t.Fatalf("space owner should moderate notes: %v", err)
	}
	if err := requireCollaborationNoteManager(collaborationSpaceDTO{MyRole: "member"}, note, other); err == nil {
		t.Fatal("another member must not manage the author's note")
	}
}

func TestCollaborationSpaceMutationLifecycle(t *testing.T) {
	if err := requireMutableCollaborationSpace(collaborationSpaceDTO{IsActive: true, Status: "active"}); err != nil {
		t.Fatalf("active space rejected: %v", err)
	}
	for _, space := range []collaborationSpaceDTO{
		{IsActive: true, Status: "inactive"},
		{IsActive: false, Status: "inactive"},
	} {
		if err := requireMutableCollaborationSpace(space); err == nil {
			t.Fatalf("inactive or deleted space accepted for mutation: %+v", space)
		}
	}
}
