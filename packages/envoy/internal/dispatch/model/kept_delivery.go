package model

import (
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolelease"
)

// The components that defer an attempt for a role that no live session holds, as the attempt's
// deferred_by records them (comment_deliveries and message_deliveries): the listener, or Envoy's
// role service, which keeps the posts for a role where DISPATCH_ROLE_DELIVERY=service. An attempt
// that was not deferred, or that was deferred before Dispatch recorded the component, records none.
const (
	DeferredByListener    = "listener"
	DeferredByRoleService = "role_service"
)

// RoleServiceKeepFor is how long Envoy's role service keeps a message for a role's next holder:
// its mailbox's age limit (rolelease.CopyAge).
const RoleServiceKeepFor = rolelease.CopyAge

// KeptDeliveryFailureBy is KeptDeliveryFailure in the words of the component that deferred the
// message, deferredBy (DeferredByListener or DeferredByRoleService). The role service keeps a
// message for RoleServiceKeepFor, and its notice of the copy's end names no keep time, so its
// error names that time whatever keptFor says. Any other deferredBy, empty among them, reads as
// the listener's.
func KeptDeliveryFailureBy(deferredBy, role string, keptFor time.Duration, forwardUnconfirmed bool, cause, mode string) string {
	if deferredBy == DeferredByRoleService {
		return keptDeliveryFailure("The role service", role, RoleServiceKeepFor, forwardUnconfirmed, cause, mode)
	}
	return KeptDeliveryFailure(role, keptFor, forwardUnconfirmed, cause, mode)
}

// KeptDeliveryFailure is the error of an attempt whose copy the listener deferred for role ended
// with no session taking it. keptFor is how long the listener kept the copy: the keep time its
// expiry notice names (bus.ParseKeepFor of bus.KeptCopyExpiry.KeepFor), or the listener's default
// window for a notice that names none. Zero is a keep time Dispatch does not know: a notice names
// one no read takes, or an end was recorded before Dispatch recorded keep times
// (store.ReadKeptDeliveryExpiry). The error then names no keep time. The error of a forward not
// confirmed, and of each other cause, names none either. A cause this does not know, such as
// store.KeptDeliveryUnknown, reads as the end of the copy's keep time, as rolesend.TellKeptEnd
// reads it.
func KeptDeliveryFailure(role string, keptFor time.Duration, forwardUnconfirmed bool, cause, mode string) string {
	return keptDeliveryFailure("The listener", role, keptFor, forwardUnconfirmed, cause, mode)
}

func keptDeliveryFailure(component, role string, keptFor time.Duration, forwardUnconfirmed bool, cause, mode string) string {
	address := "role:" + role
	if forwardUnconfirmed {
		return component + " deferred the message, and its forward to the holder of " + address +
			" was not confirmed. " + contracts.KeptForwardUnconfirmedCause
	}
	switch cause {
	case listenerwire.KeptExpiryCauseDeliveryMode:
		return component + " deferred the message, and the session that is now the holder of " + address +
			" does not advertise the delivery mode " + mode + "."
	case listenerwire.KeptExpiryCauseKeyConflict:
		return component + " deferred the message, and did not forward it to the holder of " + address +
			": the Envoy hub already stores a message for another role under its id."
	case listenerwire.KeptExpiryCauseTooLarge:
		return component + " deferred the message, and did not forward it to the holder of " + address +
			": with the header that names where it was first published, the message is too large for the message bus."
	case listenerwire.ReasonRecipientRefused:
		return component + " deferred the message, and the session that was the holder of " + address +
			" could not take it (`" + listenerwire.ReasonRecipientRefused + "`)."
	}
	words, known := keptForWords(keptFor)
	if !known {
		return component + " deferred the message. No live session was the holder of " + address +
			" before the message expired."
	}
	return component + " deferred the message for " + words + ", and no live session was the holder of " + address +
		" in that time."
}

// keptForWords spells a keep time as KeptDeliveryFailure names it: a whole number of hours in hours
// ("one hour", "two hours"), any other whole number of minutes in minutes ("90 minutes"). It
// answers false for a keep time that is no positive whole number of minutes, which it does not
// round.
func keptForWords(keptFor time.Duration) (string, bool) {
	switch {
	case keptFor <= 0 || keptFor%time.Minute != 0:
		return "", false
	case keptFor%time.Hour == 0:
		return countInWords(int(keptFor/time.Hour), "hour"), true
	}
	return countInWords(int(keptFor/time.Minute), "minute"), true
}

// countInWords spells a count of unit as core.CountInWords in internal/dispatch/api/core does, which
// imports this package: in words up to thirteen, in digits above.
func countInWords(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	words := [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen"}
	if n >= 0 && n < len(words) {
		return words[n] + " " + unit
	}
	return strconv.Itoa(n) + " " + unit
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
// found by it, whatever its error says. The update names the attempt's row d, since the settle reads
// the row as it was before the update under another name.
const KeptExpiryMoveSQL = `kept_expiry_envelope_id = d.envelope_id, envelope_id = null`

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
