package delivery_test

import (
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestTheResultsReadUsesOneClassForEachConclusion(t *testing.T) {
	t.Parallel()
	classes := map[string]cievidence.ConclusionClass{
		"success":         cievidence.ClassPass,
		"failure":         cievidence.ClassFail,
		"timed_out":       cievidence.ClassFail,
		"startup_failure": cievidence.ClassFail,
		"action_required": cievidence.ClassFail,
		"stale":           cievidence.ClassFail,
		"neutral":         cievidence.ClassNoResult,
		"skipped":         cievidence.ClassNoResult,
		"cancelled":       cievidence.ClassCancelled,
		"pending":         cievidence.ClassNotCompleted,
		"waiting":         cievidence.ClassNotCompleted,
		"":                cievidence.ClassNotCompleted,
	}
	proves := map[cievidence.ConclusionClass]string{
		cievidence.ClassPass: model.CIStatePass,
		cievidence.ClassFail: model.CIStateFail,
	}

	for raw, class := range classes {
		proof := delivery.ProofOfCheckRun(raw)
		wantCase := ""
		switch class {
		case cievidence.ClassNoResult, cievidence.ClassCancelled:
			wantCase = raw
		case cievidence.ClassNotCompleted:
			wantCase = delivery.CICaseNotCompleted
		}
		if proof.Verdict != proves[class] || proof.Case != wantCase {
			t.Errorf("the results read takes a check run that concluded %q to prove %+v, want {Verdict:%q Case:%q} for its class %s",
				raw, proof, proves[class], wantCase, class)
		}
	}
}
