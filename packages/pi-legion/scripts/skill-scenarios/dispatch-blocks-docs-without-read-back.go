package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(_ editBatch, outcome EditOutcome, _ pmdoc.ValidDocument) (EditOutcome, error) {
	return outcome, nil
}

// SkillScenariosWritten answers false: this commit's edit route answers no `written` member.
func SkillScenariosWritten(EditOutcome) (string, bool) {
	return "", false
}
