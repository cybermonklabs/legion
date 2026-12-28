package mergebot_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestStagingOwnJobTimeoutCannotTakeOutsideCancelRecovery(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"timeout_only", "timeout_sibling"} {
		t.Run(kind, func(t *testing.T) {
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			setupEvidence(t, r, "unused", kind, false)
			r.step(t)
			st := r.first(t)
			if st.Verdict != mergebot.StagingSplits || len(st.Pushes) != 1 || len(st.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
				t.Fatalf("an annotated job timeout was erased as outside cancellation: %+v", st)
			}
		})
	}
}

func TestStagingUnreadableTimeoutAnnotationsKeepTheSafeOutsideCancelPath(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	setupEvidence(t, r, "unused", "timeout_unread", false)
	r.step(t)
	st := r.first(t)
	if st.Verdict != "" || len(st.Pushes) != 2 || st.Pushes[1].Reason != mergebot.PushOutsideCancel || st.Cancels["slow test"] != 1 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("unreadable timeout evidence removed a member or stopped recovery: %+v", st)
	}
	if !strings.Contains(r.logs.String(), "outside cancellation") {
		t.Fatalf("the unreadable annotation fallback was not logged: %s", r.logs.String())
	}
}

func TestStagingObservedTimeoutSurvivesAnAnnotationReadFailure(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	setupEvidence(t, r, "unused", "timeout_annotation_lost", false)
	r.step(t)
	st := r.first(t)
	if st.Verdict != mergebot.StagingSplits || len(st.Pushes) != 1 || len(st.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a later annotation refusal erased the observed timeout: %+v", st)
	}
	if !strings.Contains(r.logs.String(), "unreadable job annotations") {
		t.Fatalf("the attribution read did not exercise its annotation refusal: %s", r.logs.String())
	}
}
