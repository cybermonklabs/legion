package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

func TestCopyJudgeUsesItsOwnPoolGuardMark(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	release := poolguard.Hold(ctx)
	defer release()
	deps := Deps{WriterJudge: func(ctx context.Context, _ model.Actor, _, _ *string) func(model.Route) (bool, error) {
		return func(model.Route) (bool, error) {
			err := poolguard.Check(ctx)
			return err == nil, err
		}
	}}
	reach := newCopyReach(ctx, deps, model.Event{ID: 1}, true)
	if allowed, err := reach.allows("notifications.agent.worker=one", "publish follower route to"); !allowed || err != nil {
		t.Fatalf("judgment while the scan holds a connection: allowed=%t, error=%v", allowed, err)
	}
}

func TestCopyJudgeRefusesSubjectsThatDoNotNameOneDestination(t *testing.T) {
	t.Parallel()
	deps := Deps{WriterJudge: func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
		return func(route model.Route) (bool, error) {
			t.Errorf("passed a malformed destination to the judge: %v", route)
			return true, nil
		}
	}}
	reach := newCopyReach(t.Context(), deps, model.Event{}, true)
	for _, subject := range []string{"notifications.agent.", "notifications.agent.TT.worker", "notifications.agent.*", "notifications.agent.>", "notifications.agent.two words", "notifications.role.*"} {
		if allowed, err := reach.allows(subject, "publish copy to"); allowed || err != nil {
			t.Errorf("subject %q: allowed=%t, error=%v; want refusal without error", subject, allowed, err)
		}
	}
}

func TestCopyJudgeUsesTheProjectQualifiedRoleClaim(t *testing.T) {
	t.Parallel()
	deps := Deps{WriterJudge: func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
		return func(route model.Route) (bool, error) {
			return route == (model.Route{Kind: "role", ID: "TEST.lead-reviewer"}), nil
		}
	}}
	reach := newCopyReach(t.Context(), deps, model.Event{}, true)
	for _, tc := range []struct {
		subject string
		allowed bool
	}{
		{"notifications.role.TEST.lead-reviewer", true},
		{"notifications.role.PRIV.lead-reviewer", false},
	} {
		if got, err := reach.allows(tc.subject, "publish copy to"); got != tc.allowed || err != nil {
			t.Errorf("subject %q: allowed=%t, error=%v; want %t", tc.subject, got, err, tc.allowed)
		}
	}
}
