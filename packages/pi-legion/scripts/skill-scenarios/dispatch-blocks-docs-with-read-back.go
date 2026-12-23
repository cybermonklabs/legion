package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	read, err := batch.readBack(written)
	outcome.Written = read
	return outcome, err
}

// SkillScenariosWritten is what the edit route answers as `written` for outcome, its Written, and
// true: this commit's route answers that member.
func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
