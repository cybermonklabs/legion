package writingcheck

import "github.com/sjawhar/envoy/internal/dispatch/writingcheck/reader"

// The bundle fixes the enabled structure rules. The measurement used 600 drawn
// agent writes (seed 3231, manifest sha256
// a8a58b9cb8bbc5cd0228c83ead18cba27dd16035757b086f480c9795fb61f7a0).
// It kept measured rules at or below a 5% refusal share. This check records
// findings and refuses no write. The key-pointer rule was added separately.

// EnabledRules is the structure rules the bundle enforces, by id: the rules the measurement kept,
// which together refused 0.0% of the drawn writes, and key-pointer, which it did not measure.
var EnabledRules = []string{"phrasal-verb", "nominalization", "dangling-conjunction", "key-pointer"}

// RuleMeasurement is one rule the measurement turned off: its id, the share of the drawn writes
// it refused, and why it is off.
type RuleMeasurement struct {
	ID          string
	PooledShare float64
	Reason      string
}

// MeasuredOff is every rule package rules carries that the measurement turned off.
var MeasuredOff = []RuleMeasurement{
	{ID: "semicolon", PooledShare: 0.622, Reason: "refuses 62.2% of a drawn sample of 600 agent writes; the ceiling for one rule is 5%"},
	{ID: "long-sentence", PooledShare: 0.791, Reason: "refuses 79.1% of a drawn sample of 600 agent writes; the ceiling for one rule is 5%"},
}

// DetectorRule is the rule id of the detector's findings.
const DetectorRule = "vacuous-verb-phrase"

// ReaderNoEffort is whether the reader sends no reasoning_effort at all: a Foundry chat
// deployment refuses the value `none` (measured on grok-4.7), so the reader sends none.
const ReaderNoEffort = true

// CandidateCap is the most candidates one reader call reads.
const CandidateCap = reader.CandidateCap

// BundleModelID is the model id the bundle was measured with, set when the bundle is frozen. A
// reader built with it treats a reply from any other model as a mismatch; while it is empty no
// model is pinned.
const BundleModelID = ""
