package store

import (
	"context"
	"fmt"
)

// EventDeliveryRelation names the relation of q's database that holds each event's delivery values under the names of
// the event's own columns: the view event_delivery, or events itself in the schema of a release from before that view.
func EventDeliveryRelation(ctx context.Context, q Queryer) (string, error) {
	var view bool
	if err := q.QueryRow(ctx, `select to_regclass('public.event_delivery') is not null`).Scan(&view); err != nil {
		return "", fmt.Errorf("look for the view event_delivery: %w", err)
	}
	if view {
		return "event_delivery", nil
	}
	return "events", nil
}
