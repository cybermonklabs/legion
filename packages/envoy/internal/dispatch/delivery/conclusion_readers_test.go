package delivery_test

import (
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheIntakeAndTheResultsReadUseOneClassForEachConclusion holds each conclusion GitHub
// documents, and no conclusion, to one class in every reader: what the intake stores for a run and
// a job, and what the results read takes a concluded check run to prove.
func TestTheIntakeAndTheResultsReadUseOneClassForEachConclusion(t *testing.T) {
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
	// What each stored column's check constraint accepts.
	runStores := map[string]bool{"success": true, "failure": true, "cancelled": true}
	jobStores := map[string]bool{"success": true, "failure": true, "cancelled": true, "skipped": true, "timed_out": true}
	proves := map[cievidence.ConclusionClass]string{
		cievidence.ClassPass: model.CIStatePass,
		cievidence.ClassFail: model.CIStateFail,
	}

	for raw, class := range classes {
		run := delivery.MapRunConclusion(raw)
		switch {
		case runStores[raw] && (run == nil || string(*run) != raw || cievidence.Conclusion(string(*run)).Class() != class):
			t.Errorf("the intake stores the run conclusion %q as %v, want %q of class %s", raw, run, raw, class)
		case !runStores[raw] && run != nil:
			t.Errorf("the intake stores the run conclusion %q as %q, which delivery_runs does not accept", raw, *run)
		}
		if fromReconcile := delivery.MapRunConclusionPtr(&raw); (fromReconcile == nil) != (run == nil) || (run != nil && *fromReconcile != *run) {
			t.Errorf("the reconcile stores the run conclusion %q as %v, and the intake as %v", raw, fromReconcile, run)
		}
		job := delivery.MapJobConclusion(&raw)
		switch {
		case jobStores[raw] && (job == nil || string(*job) != raw || cievidence.Conclusion(string(*job)).Class() != class):
			t.Errorf("the intake stores the job conclusion %q as %v, want %q of class %s", raw, job, raw, class)
		case !jobStores[raw] && job != nil:
			t.Errorf("the intake stores the job conclusion %q as %q, which delivery_run_jobs does not accept", raw, *job)
		}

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
