package docs

import "github.com/cybermonklabs/legion/dispatch/internal/pmdoc"

func skillScenariosReadBack(_ editBatch, outcome EditOutcome, _ pmdoc.ValidDocument) (EditOutcome, error) {
	return outcome, nil
}

func SkillScenariosWritten(EditOutcome) (string, bool) {
	return "", false
}
