package mergebot

import "slices"

// runCauseOf fills only cause-derived fields and returns the typed decision too,
// so a caller need not cast the stored string or recompute Cause.Verdict.
// Each caller owns run identity, group identity and its clock; neither input is mutated.
func runCauseOf(record RunCause, cause Cause) (RunCause, CauseVerdict) {
	verdict, named := cause.Verdict()
	record.Verdict = string(verdict)
	record.Named = named
	record.Tests = nil
	record.Cancelled = cause.Cancelled
	record.BaseRuns = cause.BaseRuns
	if cause.Unknown != "" {
		record.Verdict = "unknown"
		record.Named = nil
	}
	for _, target := range cause.Targets {
		record.Tests = append(record.Tests, target.Label)
		if record.Verdict == string(CauseSplits) {
			record.Named = append(record.Named, target.Members...)
		}
	}
	slices.Sort(record.Named)
	record.Named = slices.Compact(record.Named)
	slices.Sort(record.Tests)
	record.Tests = slices.Compact(record.Tests)
	return record, verdict
}
