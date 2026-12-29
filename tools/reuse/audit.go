package reuse

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
)

// SamplePolicy says how much of a run's reuse to run anyway, so a wrong reuse is found without
// waiting for the next full run. Fraction is the share of reused decisions to sample, from 0 for
// none to 1 for every one; Seed makes one run's choice its own.
type SamplePolicy struct {
	Fraction float64
	Seed     string
}

// Valid reports a fraction outside [0,1], which a caller that refuses rather than clamps checks.
func (p SamplePolicy) Valid() error {
	if math.IsNaN(p.Fraction) || p.Fraction < 0 || p.Fraction > 1 {
		return errors.New("sample fraction is outside [0,1]")
	}
	return nil
}

// Sample returns the reused decisions to run anyway. The choice is deterministic in the seed and
// each record's identity, so the same seed over the same decisions chooses the same ones and
// another seed generally chooses others. A decision that runs anyway is never chosen. A fraction
// below 0 or not a number samples nothing and one above 1 samples every reuse.
func Sample(decisions []Decision, p SamplePolicy) []Decision {
	fraction := p.Fraction
	switch {
	case math.IsNaN(fraction) || fraction < 0:
		fraction = 0
	case fraction > 1:
		fraction = 1
	}
	sampled := []Decision{}
	for _, decision := range decisions {
		if !decision.Reuse || decision.Record == nil {
			continue
		}
		if share(p.Seed, decision.Record.ID) < fraction {
			sampled = append(sampled, decision)
		}
	}
	return sampled
}

func share(seed string, id RecordID) float64 {
	h := sha256.New()
	writePart(h, seed)
	writePart(h, string(id))
	return digestShare(h.Sum(nil))
}

func digestShare(sum []byte) float64 {
	return float64(binary.BigEndian.Uint64(sum[:8])>>11) / (1 << 53)
}
