package model

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

func KeptDeliveryFailure(role string, forwardUnconfirmed bool, cause, mode string) string {
	address := "role:" + role
	if forwardUnconfirmed {
		return "The listener deferred the message, and its forward to the holder of " + address +
			" was not confirmed. " + contracts.KeptForwardUnconfirmedCause
	}
	switch cause {
	case listenerwire.KeptExpiryCauseDeliveryMode:
		return "The listener deferred the message, and the session that is now the holder of " + address +
			" does not advertise the delivery mode " + mode + "."
	case listenerwire.KeptExpiryCauseKeyConflict:
		return "The listener deferred the message, and did not forward it to the holder of " + address +
			": the Envoy hub already stores a message for another role under its id."
	case listenerwire.KeptExpiryCauseTooLarge:
		return "The listener deferred the message, and did not forward it to the holder of " + address +
			": with the header that names where it was first published, the message is too large for the message bus."
	}
	return "The listener deferred the message for one hour, and no live session was the holder of " + address +
		" in that time."
}

// KeptExpiryMoveSQL is the assignments by which a copy's expiry settles an attempt it carried
// failed (settleKeptDelivery in internal/dispatch/outbox): the copy's envelope moves from
// envelope_id to kept_expiry_envelope_id. A failed attempt that carries an envelope reads as one
// its session answered with an error, which the dashboard offers no Retry for (rowAnsweredWithError
// in packages/dispatch/web/src/features/conversation/delivery.ts), so the envelope leaves
// envelope_id. kept_expiry_envelope_id keeps it, so a confirmed forward of that same copy finds
// the attempt again (KeptForwardSettlesSQL). Only a copy's expiry writes that column: here, and
// in the API's settle of an attempt whose copy's end the outbox read first (keptDeliveryEnded in
// internal/dispatch/api), which leaves the row the same. So no failure of another cause is
// found by it, whatever its error says.
const KeptExpiryMoveSQL = `kept_expiry_envelope_id = envelope_id, envelope_id = null`

// KeptForwardSettlesSQL is true of an attempt that a confirmed forward of the copy whose envelope
// param names settles sent (settleKeptForward in internal/dispatch/outbox): one queued under that
// envelope, or one that copy's expiry failed (KeptExpiryMoveSQL), which holds no envelope and
// keeps that one in kept_expiry_envelope_id. The session has the message, so the forward settles
// the attempt sent whichever of the two notices the outbox read first. The caller adds the guards
// on the attempt's session and reply: comment_deliveries and message_deliveries spell an attempt
// that names no session differently.
func KeptForwardSettlesSQL(param string) string {
	return `((state = 'queued' and envelope_id = ` + param + `)` +
		` or (state = 'failed' and envelope_id is null and kept_expiry_envelope_id = ` + param + `))`
}
