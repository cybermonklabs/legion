//go:build testhooks

package workflow_test

import (
	"maps"
	"testing"

	"github.com/google/uuid"
)

func TestAnEndFromADaemonReleaseBeforeOperatorRetryEndsTheWaitWithNoReason(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	id := uuid.NewString()
	answeredTaskWait(t, "declare the wait", rig.declare(t, id, ""))
	ended := answeredTaskWait(t, "end the wait as a daemon before operator_retry ends it at a retry", rig.end(t, id, ""))
	if _, reason := ended["end_reason"]; reason || ended["ended_at"] == nil || ended["current"] != false {
		t.Fatalf("the end with no end_reason is answered %v, want the wait ended with no reason", ended)
	}
	if got := rig.stored(t, id); !maps.Equal(got, ended) {
		t.Fatalf("the workflow shows the wait as %v, want the end %v", got, ended)
	}
	again := answeredTaskWait(t, "repeat the end as a later daemon does at a retry", rig.end(t, id, `,"end_reason":"operator_retry"`))
	if !maps.Equal(again, ended) || !maps.Equal(rig.stored(t, id), ended) {
		t.Fatalf("a later operator_retry end changed the wait from %v to %v", ended, again)
	}
}
