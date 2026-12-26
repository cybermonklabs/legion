package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/oplimit"
)

var _ = oplimit.Declare(
	oplimit.Count("deliverystore.AttributionCandidateBound", deliverystore.AttributionCandidateBound, "Maximum number of ranked issue candidates that pull request attribution reads for repository resolution."),
	oplimit.Duration("intakeHoldTTL", intakeHoldTTL, "Length of a delivery intake's hold after it takes or renews the hold, measured by the database clock. If the holder dies, a standby can take the hold on its next try after the lease expires."),
	oplimit.Duration("intakeHoldRenew", intakeHoldRenew, "Interval between renewals of a delivery intake's hold. The holder checks at the same interval that the durable consumer still delivers to it."),
	oplimit.Duration("durableBindInterval", durableBindInterval, "Interval between attempts by a standby delivery intake to take the hold for its durable consumer and then take over that consumer."),
)
