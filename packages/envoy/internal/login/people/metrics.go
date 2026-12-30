package people

import "github.com/sjawhar/envoy/internal/metrics"

// Cause is why a round with Dispatch failed.
type Cause string

// Causes.
const (
	Locked          Cause = "locked"
	Unavailable     Cause = "unavailable"
	NoAnswer        Cause = "no_answer"
	BadAnswer       Cause = "bad_answer"
	IdentityRefused Cause = "identity_refused"
	Database        Cause = "database"
	CutsNotBegun    Cause = "cuts_not_begun"
)

func (c Cause) Error() string { return string(c) }

// Metrics counts nothing.
type Metrics struct{}

// NewMetrics registers nothing.
func NewMetrics(*metrics.Registry) *Metrics { return &Metrics{} }
