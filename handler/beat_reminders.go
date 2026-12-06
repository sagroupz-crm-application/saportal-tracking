package handler

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// RunBeatReminderWorker dispatches due task and scheduled-visit reminders. A
// single UPDATE claim makes reminder_sent_at the idempotency marker.
func (h *Handler) RunBeatReminderWorker(ctx context.Context) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	h.DispatchBeatReminders(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.DispatchBeatReminders(ctx)
		}
	}
}

func (h *Handler) DispatchBeatReminders(ctx context.Context) {
	type dueTask struct {
		id, orgID uuid.UUID
		title     string
	}
	rows, err := h.DB.Query(ctx, `WITH due AS (SELECT id FROM beat_tasks
		WHERE reminder_at IS NOT NULL AND reminder_at<=now() AND reminder_sent_at IS NULL
		  AND status NOT IN ('done','cancelled') FOR UPDATE SKIP LOCKED LIMIT 50)
		UPDATE beat_tasks t SET reminder_sent_at=now(),updated_at=now() FROM due
		WHERE t.id=due.id RETURNING t.id,t.org_id,t.title`)
	if err != nil {
		slog.Error("beat task reminder discovery failed", "err", err)
	} else {
		items := []dueTask{}
		for rows.Next() {
			var item dueTask
			if rows.Scan(&item.id, &item.orgID, &item.title) == nil {
				items = append(items, item)
			}
		}
		rows.Close()
		for _, item := range items {
			users, queryErr := h.DB.Query(ctx, `SELECT user_id FROM beat_task_assignees WHERE task_id=$1`, item.id)
			if queryErr != nil {
				continue
			}
			for users.Next() {
				var uid uuid.UUID
				if users.Scan(&uid) == nil {
					_, _ = h.DB.Exec(ctx, `INSERT INTO notifications(org_id,user_id,kind,title,body,link)
				VALUES($1,$2,'reminder',$3,$4,$5)`, item.orgID, uid, "Task reminder: "+item.title, "The scheduled reminder time has arrived.", "/beat-plans?task="+item.id.String())
				}
			}
			users.Close()
		}
	}
	type dueVisit struct {
		id, orgID, userID uuid.UUID
		client            string
		startAt           time.Time
	}
	visitRows, err := h.DB.Query(ctx, `WITH due AS (SELECT i.id FROM beat_plan_items i JOIN beat_plans bp ON bp.id=i.plan_id
		WHERE i.reminder_at IS NOT NULL AND i.reminder_at<=now() AND i.reminder_sent_at IS NULL
		  AND bp.status NOT IN ('rejected') FOR UPDATE SKIP LOCKED LIMIT 50)
		UPDATE beat_plan_items i SET reminder_sent_at=now() FROM due
		WHERE i.id=due.id RETURNING i.id,(SELECT bp.org_id FROM beat_plans bp JOIN beat_plan_items x ON x.plan_id=bp.id WHERE x.id=i.id),
		(SELECT bp.user_id FROM beat_plans bp JOIN beat_plan_items x ON x.plan_id=bp.id WHERE x.id=i.id),
		(SELECT c.name FROM clients c WHERE c.id=i.client_id),i.start_at`)
	if err != nil {
		slog.Error("beat visit reminder discovery failed", "err", err)
		return
	}
	visits := []dueVisit{}
	for visitRows.Next() {
		var item dueVisit
		var start *time.Time
		if visitRows.Scan(&item.id, &item.orgID, &item.userID, &item.client, &start) == nil && start != nil {
			item.startAt = *start
			visits = append(visits, item)
		}
	}
	visitRows.Close()
	for _, item := range visits {
		_, _ = h.DB.Exec(ctx, `INSERT INTO notifications(org_id,user_id,kind,title,body,link)
		VALUES($1,$2,'reminder',$3,$4,'/beat-plans')`, item.orgID, item.userID, "Beat visit: "+item.client, "Scheduled at "+item.startAt.Format("02 Jan 2006 15:04 MST"))
	}
}
