package model

import "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

const keptDeliveryExpiredText = "The Envoy listener kept this message for the role, and no session took it before the listener dropped it."

func KeptDeliveryExpiredError(forwardUnconfirmed bool) string {
	if forwardUnconfirmed {
		return contracts.KeptForwardUnconfirmedCause
	}
	return keptDeliveryExpiredText
}
