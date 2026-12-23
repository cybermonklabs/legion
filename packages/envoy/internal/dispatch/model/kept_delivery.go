package model

import "github.com/sjawhar/envoy/internal/contracts"

// keptDeliveryExpiredText is the error an attempt of Dispatch's delivery of a post to a role's
// first holder is settled failed with when the copy the listener kept of it ended with no session
// taking it (KeptDeliveryExpiredError): the copy's hour ended, its key met a terminal key conflict
// (it names another role's withdrawn forward), or the role's live holder does not take its
// delivery mode.
const keptDeliveryExpiredText = "The Envoy listener kept this message for the role, and no session took it before the listener dropped it."

// KeptDeliveryExpiredError is the error an attempt of Dispatch's delivery of a post is settled
// failed with when the copy the listener kept of it for the role ended with no session taking it:
// forwardUnconfirmed is the listener's word, in its expiry notice (bus.KeptCopyExpiry), that the
// copy's forward may have reached the role's holder. Both the outbox, which settles the attempts
// the notice names (internal/dispatch/outbox, settleKeptDelivery), and the relay's settle, which
// settles an attempt whose send reported after the notice was read (internal/dispatch/api,
// settleRelayIntent, through keptDeliveryExpired), word the failure by it, so one sentence is
// declared once for each case.
//
// A copy whose forward the listener began and never confirmed, which the stream may hold, so the
// role's holder may already have the message, is settled with contracts.KeptForwardUnconfirmedCause.
// It is the CAUSE only: the dashboard gives it the receipt timeout's possible-second-delivery
// wording (POSSIBLY_DELIVERED_CAUSES), keyed on this exact string, so both sides read one literal.
func KeptDeliveryExpiredError(forwardUnconfirmed bool) string {
	if forwardUnconfirmed {
		return contracts.KeptForwardUnconfirmedCause
	}
	return keptDeliveryExpiredText
}
