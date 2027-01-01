package model

// PriorityEventPayload is `priority.updated`: one write of one priority committed, through POST
// /api/v2/priorities, PATCH /priorities/{id} under /api/v1 or /api/v2, or DELETE
// /api/v2/priorities/{id} (api/issues/priorities.go). It names the priority and which of the three writes it was, and
// carries nothing else: a reader refetches its priorities reads on every write, and on a delete
// also the work under that priority, the work under none and every issue read or listing whose rows
// advance it (packages/dispatch/web/src/api/event-refresh.ts). It names no owner, since a priority
// belongs to no project, so the outbox publishes it nowhere and it never notifies (events.Quiet).
type PriorityEventPayload struct {
	ID     string `json:"id"`
	Change string `json:"change"`
}

// PriorityUpdatedEventType is the type of the event of one change of a priority.
const PriorityUpdatedEventType = "priority.updated"

// PriorityUpdated binds priority.updated writers and readers to its payload type.
var PriorityUpdated = declareEventPayload[PriorityEventPayload](PriorityUpdatedEventType)
