package outbox

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IntentRelay relays one delivery intent (model.DeliveryIntent): it sends the intent's post to its
// addressee through the Envoy listener and settles the intent and its attempt row on the answer.
// fence is the outbox's lock of its publisher hold, which the relay's settle transaction calls
// before it writes, so a process that lost the hold settles nothing. The outbox calls it through
// Deps.Intents; cmd/dispatch passes the API server's relay (api.Background.RelayIntent).
type IntentRelay interface {
	Relay(ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error) (model.IntentOutcome, error)
}

// IntentRelayFunc is a function that is an IntentRelay: its Relay calls it.
type IntentRelayFunc func(ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error) (model.IntentOutcome, error)

// Relay calls f.
func (f IntentRelayFunc) Relay(
	ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	return f(ctx, intent, fence)
}
