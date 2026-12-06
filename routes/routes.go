// Package routes — routes.go: tracking service endpoint registrations.
package routes

import (
	"net/http"

	"tracking/handler"
	"tracking/services"
)

// New builds the HTTP mux with all tracking routes wired.
func New(h *handler.Handler, jwtm *services.Manager) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", Health("tracking"))
	mux.HandleFunc("GET /openapi.yaml", OpenAPI)

	authed := func(next http.Handler) http.Handler {
		attendance := RequireFeature(h.DB, "attendance", "/api/v1/daily-logs", "/api/v1/attendance")
		fieldTracking := RequireFeature(h.DB, "field_tracking", "/api/v1/visits", "/api/v1/beat-plans", "/api/v1/beat-tasks", "/api/v1/collaboration-spaces")
		return Authn(jwtm)(attendance(fieldTracking(next)))
	}
	approvers := RequireRole(services.RoleManager, services.RoleLead)
	leadTier := RequireRole(services.RoleManager, services.RoleLead)
	hrTier := RequireRole(services.RoleHRAdmin, services.RoleSuperAdmin)

	mux.Handle("POST /api/v1/daily-logs/check-in", authed(http.HandlerFunc(h.CheckIn)))
	mux.Handle("POST /api/v1/daily-logs/check-out", authed(http.HandlerFunc(h.CheckOut)))
	mux.Handle("GET /api/v1/daily-logs/today", authed(http.HandlerFunc(h.Today)))
	mux.Handle("GET /api/v1/attendance", authed(http.HandlerFunc(h.ListAttendance)))
	mux.Handle("GET /api/v1/attendance/pending", authed(http.HandlerFunc(h.PendingApprovals)))
	mux.Handle("POST /api/v1/daily-logs/{id}/lead-decision", authed(leadTier(http.HandlerFunc(h.LeadDecision))))
	mux.Handle("POST /api/v1/daily-logs/{id}/hr-decision", authed(hrTier(http.HandlerFunc(h.HRDecision))))

	mux.Handle("POST /api/v1/visits", authed(http.HandlerFunc(h.CreateVisit)))
	mux.Handle("GET /api/v1/visits", authed(http.HandlerFunc(h.ListVisits)))
	mux.Handle("GET /api/v1/visits/{id}", authed(http.HandlerFunc(h.GetVisit)))
	mux.Handle("POST /api/v1/visits/{id}/arrive", authed(http.HandlerFunc(h.Arrive)))
	mux.Handle("POST /api/v1/visits/{id}/pings", authed(http.HandlerFunc(h.AddPings)))
	mux.Handle("PATCH /api/v1/visits/{id}/complete", authed(http.HandlerFunc(h.CompleteVisit)))
	mux.Handle("POST /api/v1/visits/{id}/approve", authed(approvers(http.HandlerFunc(h.DecideVisit(true)))))
	mux.Handle("POST /api/v1/visits/{id}/reject", authed(approvers(http.HandlerFunc(h.DecideVisit(false)))))
	mux.Handle("POST /api/v1/visits/{id}/comments", authed(http.HandlerFunc(h.AddComment)))
	mux.Handle("GET /api/v1/visits/{id}/comments", authed(http.HandlerFunc(h.ListComments)))

	mux.Handle("POST /api/v1/beat-plans", authed(http.HandlerFunc(h.UpsertPlan)))
	mux.Handle("GET /api/v1/beat-plans", authed(http.HandlerFunc(h.ListPlans)))
	mux.Handle("GET /api/v1/beat-plans/pending", authed(leadTier(http.HandlerFunc(h.PendingPlans))))
	mux.Handle("POST /api/v1/beat-plans/{id}/submit", authed(http.HandlerFunc(h.SubmitPlan)))
	mux.Handle("POST /api/v1/beat-plans/{id}/decision", authed(leadTier(http.HandlerFunc(h.DecidePlan))))

	mux.Handle("POST /api/v1/beat-tasks", authed(http.HandlerFunc(h.CreateBeatTask)))
	mux.Handle("GET /api/v1/beat-tasks", authed(http.HandlerFunc(h.ListBeatTasks)))
	mux.Handle("GET /api/v1/beat-tasks/{id}", authed(http.HandlerFunc(h.GetBeatTask)))
	mux.Handle("PATCH /api/v1/beat-tasks/{id}", authed(http.HandlerFunc(h.UpdateBeatTask)))
	mux.Handle("DELETE /api/v1/beat-tasks/{id}", authed(http.HandlerFunc(h.DeleteBeatTask)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/status", authed(http.HandlerFunc(h.UpdateBeatTaskStatus)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/checklist", authed(http.HandlerFunc(h.AddBeatChecklistItem)))
	mux.Handle("PATCH /api/v1/beat-tasks/{id}/checklist/{itemID}", authed(http.HandlerFunc(h.UpdateBeatChecklistItem)))
	mux.Handle("DELETE /api/v1/beat-tasks/{id}/checklist/{itemID}", authed(http.HandlerFunc(h.DeleteBeatChecklistItem)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/comments", authed(http.HandlerFunc(h.AddBeatTaskComment)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/reactions", authed(http.HandlerFunc(h.ToggleBeatReaction)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/nudge", authed(http.HandlerFunc(h.NudgeBeatTask)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/attachments/link", authed(http.HandlerFunc(h.AddBeatExternalAttachment)))
	mux.Handle("POST /api/v1/beat-tasks/{id}/attachments/upload", authed(http.HandlerFunc(h.SignBeatAttachmentUpload)))
	mux.Handle("GET /api/v1/beat-tasks/{id}/attachments/{attachmentID}", authed(http.HandlerFunc(h.GetBeatAttachment)))

	mux.Handle("GET /api/v1/collaboration-spaces", authed(http.HandlerFunc(h.ListCollaborationSpaces)))
	mux.Handle("POST /api/v1/collaboration-spaces", authed(http.HandlerFunc(h.CreateCollaborationSpace)))
	mux.Handle("GET /api/v1/collaboration-spaces/{id}", authed(http.HandlerFunc(h.GetCollaborationSpace)))
	mux.Handle("PATCH /api/v1/collaboration-spaces/{id}", authed(http.HandlerFunc(h.UpdateCollaborationSpace)))
	mux.Handle("DELETE /api/v1/collaboration-spaces/{id}", authed(http.HandlerFunc(h.DeleteCollaborationSpace)))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/status", authed(http.HandlerFunc(h.UpdateCollaborationSpaceStatus)))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/restore", authed(http.HandlerFunc(h.RestoreCollaborationSpace)))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/members", authed(h.RequireMutableCollaborationSpace(http.HandlerFunc(h.AddCollaborationMember))))
	mux.Handle("DELETE /api/v1/collaboration-spaces/{id}/members/{userID}", authed(h.RequireMutableCollaborationSpace(http.HandlerFunc(h.RemoveCollaborationMember))))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/tasks", authed(h.RequireMutableCollaborationSpace(http.HandlerFunc(h.LinkCollaborationTask))))
	mux.Handle("DELETE /api/v1/collaboration-spaces/{id}/tasks/{taskID}", authed(h.RequireMutableCollaborationSpace(http.HandlerFunc(h.UnlinkCollaborationTask))))
	mux.Handle("GET /api/v1/collaboration-spaces/{id}/notes", authed(http.HandlerFunc(h.ListCollaborationNotes)))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/notes", authed(http.HandlerFunc(h.CreateCollaborationNote)))
	mux.Handle("GET /api/v1/collaboration-spaces/{id}/notes/{noteID}", authed(http.HandlerFunc(h.GetCollaborationNote)))
	mux.Handle("PATCH /api/v1/collaboration-spaces/{id}/notes/{noteID}", authed(http.HandlerFunc(h.UpdateCollaborationNote)))
	mux.Handle("DELETE /api/v1/collaboration-spaces/{id}/notes/{noteID}", authed(http.HandlerFunc(h.DeleteCollaborationNote)))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/notes/{noteID}/status", authed(http.HandlerFunc(h.UpdateCollaborationNoteStatus)))
	mux.Handle("POST /api/v1/collaboration-spaces/{id}/notes/{noteID}/restore", authed(http.HandlerFunc(h.RestoreCollaborationNote)))
	mux.Handle("GET /api/v1/collaboration-spaces/{id}/notes/{noteID}/versions", authed(http.HandlerFunc(h.ListCollaborationNoteVersions)))

	return Chain(mux, Logger, CORS, ClientIP)
}
