//go:build testhooks

package dpopreplay

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const patientSpendTimeout = 20 * time.Second

// NewPatientDPoPProofsForTest is NewDPoPProofs for a test that is not about the spend's bound: a slow
// machine takes longer than that bound over a spend, and the request would answer 503.
func NewPatientDPoPProofsForTest(pool *store.Pool) *DPoPProofs {
	return &DPoPProofs{pool: pool, spendTimeout: patientSpendTimeout}
}
