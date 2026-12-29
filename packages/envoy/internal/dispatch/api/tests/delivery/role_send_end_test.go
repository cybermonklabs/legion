//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAPostThatTheRoleServiceEndedSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer rolesend.Answer
		want   string
	}{
		{"refused", rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"},
			"Dispatch did not deliver POST to the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"Envoy already holds another message under its id (`key_taken`). " +
				"To deliver it, find the session that should hold this role, and send it the work again."},
		{"stored, and no read was recorded", rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"},
			"No read of POST by the role `ROLE` was recorded. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no session confirmed it in time (`expired`). " + rolesend.MayHaveArrivedAdvice},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				rig.sender.tell(row.answer)
				requireRelayed(t, rig.server, post.ID)
				intent := intentOfPost(t, rig.database, post.ID)
				if intent.SettledAt == nil || intent.FirstTriedAt == nil {
					t.Fatalf("the intent is %+v, want it tried and ended", intent)
				}
				const minute = "2006-01-02 15:04 UTC"
				want := rig.issue + ": " + strings.NewReplacer(
					"POST", "the "+kind+" dispatch://"+rig.issue+"/"+kind+"/"+post.ID, "ROLE", servedRole,
					"FIRST", intent.FirstTriedAt.UTC().Format(minute), "STOPPED", intent.SettledAt.UTC().Format(minute),
				).Replace(row.want)
				if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 || comments[0] != want {
					t.Errorf("the undelivered comments are\n%q, want one\n%q", comments, want)
				}
			})
		}
	}
}
