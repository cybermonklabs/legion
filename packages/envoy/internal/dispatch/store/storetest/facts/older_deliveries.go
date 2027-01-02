package facts

import "context"

// DeliveryStateOnlyVersion is the migration that refuses a database where an event has no row of event_delivery_state.
const DeliveryStateOnlyVersion = 20270101185000

// CopyDeliveryState gives each event that has no row of event_delivery_state one with the event's own eight values, as
// the release before DeliveryStateOnlyVersion does while it serves. database's schema is the one before that version.
func CopyDeliveryState(ctx context.Context, database itemExecer) error {
	_, err := database.Exec(ctx, `
		insert into event_delivery_state (id, published_at, attempt_count, next_attempt_at, published_destinations,
			publish_error, refused_destinations, owed_keys, owed_seq)
		select id, published_at, attempt_count, next_attempt_at, published_destinations,
			publish_error, refused_destinations, owed_keys, owed_seq from events
		on conflict (id) do nothing`)
	return err
}
