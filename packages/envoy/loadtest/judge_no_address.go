package main

import (
	"fmt"
	"strings"
)

// Dispatch writes the path of an unmatched request with its names masked, so its user agent alone says whose it is.
const noAddressOnPurposeAgent = "loadtest-no-address"

const (
	measureLoadNoAddressOnPurpose = "load.no_address_on_purpose"
	measureLoadWithoutRoute       = "load.addresses_without_a_route"
)

type noAddressReading struct {
	OnPurpose  int64  `json:"on_purpose"`
	Others     int64  `json:"others"`
	Replayed   int64  `json:"replayed"`
	Unmeasured string `json:"unmeasured,omitempty"`
}

func (r *noAddressReading) add(line requestLine) {
	if line.Route != unmatchedRoute {
		return
	}
	switch agent, _, _ := strings.Cut(line.UserAgent, "/"); agent {
	case noAddressOnPurposeAgent:
		r.OnPurpose++
	case mixReplayAgent:
		r.Others++
		r.Replayed++
	default:
		r.Others++
	}
}

func (in judgeInput) noAddressMeasures() []measure {
	r := in.NoAddress
	why := judgeInputFile + " does not hold the requests that no route matched (no_address)"
	if r != nil {
		why = r.Unmeasured
	}
	if why != "" {
		return []measure{unmeasuredDiagnostic(measureLoadNoAddressOnPurpose, unitCount, why), unmeasuredDiagnostic(measureLoadWithoutRoute, unitCount, why)}
	}
	onPurpose := diagnostic(measureLoadNoAddressOnPurpose, float64(r.OnPurpose), unitCount)
	onPurpose.Reason = fmt.Sprintf("requests of the user agent %s, which a program beside the load sends in place of those that production's server finds no route for, %.4g a second", noAddressOnPurposeAgent,
		float64(r.OnPurpose)/in.Load.WindowSeconds)
	others := atMostMeasure(measureLoadWithoutRoute, float64(r.Others), 0, unitCount)
	others.Reason = "each other request of the window whose line in the Dispatch pods' logs names the route " + unmatchedRoute + ", from any client"
	if r.Others > 0 {
		others.Reason += fmt.Sprintf("; the load program sent %d of them, and an address that the server no longer has is one", r.Replayed)
	}
	return []measure{onPurpose, others}
}
