package writingcheck

import "github.com/sjawhar/envoy/internal/dispatch/writingcheck/reader"

// The structure-rule measurement used 600 drawn agent writes (seed 3231, manifest sha256
// a8a58b9cb8bbc5cd0228c83ead18cba27dd16035757b086f480c9795fb61f7a0).
// A measured rule is enabled only when it matched at most 5% of those writes.
// This check records findings and refuses no write.

// EnabledRules lists the structure rules the check records findings for: the measured rules,
// which together matched 0.0% of the drawn writes, and the unmeasured key-pointer rule.
var EnabledRules = []string{"phrasal-verb", "nominalization", "dangling-conjunction", "key-pointer"}

// RuleMeasurement gives an omitted rule's share of matching writes in the sample and the reason
// that share excludes it from the check.
type RuleMeasurement struct {
	ID          string
	PooledShare float64
	Reason      string
}

// MeasuredOff lists each rule of package rules that the check leaves out, because its measured
// share is over the ceiling.
var MeasuredOff = []RuleMeasurement{
	{ID: "semicolon", PooledShare: 0.622, Reason: "matches 62.2% of a drawn sample of 600 agent writes, above the 5% ceiling for enabling a measured rule"},
	{ID: "long-sentence", PooledShare: 0.791, Reason: "matches 79.1% of a drawn sample of 600 agent writes, above the 5% ceiling for enabling a measured rule"},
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
