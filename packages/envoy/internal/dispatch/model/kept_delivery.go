package model

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// KeptDeliveryFailure is the error an attempt of Dispatch's delivery of a post to role is settled
// failed with when the copy the listener deferred of it for the role ended with no session taking
// it. Both the outbox, which settles the attempts the listener's expiry notice names
// (internal/dispatch/outbox, settleKeptDelivery), and the API, which settles an attempt whose send
// reported after the notice was read (internal/dispatch/api, keptDeliveryEnded), word the failure
// here, so one sentence is declared once for each cause.
//
// role is the role's token, which the sentence names by its address (`role:<token>`).
// forwardUnconfirmed is the notice's word that the copy's forward may have reached the role's
// holder: such an attempt is settled with a failure naming the role and ending with
// contracts.KeptForwardUnconfirmedCause, whatever the cause, since the dashboard gives a cause
// ending in it the receipt timeout's possible-second-delivery wording (POSSIBLY_DELIVERED_CAUSES).
// cause is the notice's (bus.KeptCopyExpiry.Cause), and mode the delivery mode the role's holder
// does not advertise, for a delivery mode cause: the notice's, or the attempt's own where the
// notice names none. An empty cause, from a listener of an earlier release or a record from before
// the cause was kept, and a cause this build does not know, read as the end of the copy's hour.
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
	}
	return "The listener deferred the message for one hour, and no live session was the holder of " + address +
		" in that time."
}
