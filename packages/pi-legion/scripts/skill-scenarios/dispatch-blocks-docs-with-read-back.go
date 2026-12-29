package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	read, err := batch.readBack(written)
	outcome.Written = read
	return outcome, err
}

func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
