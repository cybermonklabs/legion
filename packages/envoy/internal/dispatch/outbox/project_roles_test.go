package outbox

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRoleDestinationsUseTheirOwnProjectAndKeepTheirClaimLane(t *testing.T) {
	t.Parallel()
	for index, tc := range []struct{ role, topic string }{
		{"legion-priv-x-planner", "notifications.role.PRIV.legion-priv-x-planner"},
		{"lead-reviewer", "notifications.role._.lead-reviewer"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			event := rig.routedEvent(t, fmt.Sprintf("TT-%d", index+1), tc.role, model.Actor{Kind: "user", ID: "alice"})
			holding(t, rig.deps()).scan(testwait.Context(t), unfenced{})
			row := readEventRow(t, rig.database, event.ID)
			if row.publishedAt == nil || !slices.Contains(row.destinations, tc.topic) {
				t.Fatalf("recorded destinations = %v, published=%v; want %s", row.destinations, row.publishedAt, tc.topic)
			}
			copies := keptCopies(t, rig.client, tc.role)
			if len(copies) != 1 || copies[0].Topic != tc.topic {
				t.Fatalf("claim lane copies = %+v, want one envelope with topic %s", copies, tc.topic)
			}
			stored, err := rig.client.NextStoredKeptRole(testwait.Context(t), tc.role, 1)
			wantID := fmt.Sprintf("dispatch-%d:notifications.envoy.kept.role.%s", event.ID, tc.role)
			if err != nil || stored.MsgID != wantID {
				t.Fatalf("claim lane publication id = %q (%v), want %q", stored.MsgID, err, wantID)
			}
			key := "notifications.role." + tc.role
			if got := destinationKey(tc.topic); got != key {
				t.Fatalf("ordering key = %q, want claim identity %q", got, key)
			}
		})
	}
}

func TestAFallbackRouteNamesTheRolesOwnProject(t *testing.T) {
	t.Parallel()
	for route, want := range map[string]string{
		"role:legion-priv-x-planner": "notifications.role.PRIV.legion-priv-x-planner",
		"role:lead-reviewer":         "notifications.role._.lead-reviewer",
		"session:session-one":        "notifications.agent.session-one",
	} {
		if got := routeTopic(route); got != want {
			t.Errorf("fallback destination of %s = %q, want %q", route, got, want)
		}
	}
}

func TestIntentKeysRetainOldFormIdentities(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		intent model.DeliveryIntent
		holder string
		want   string
	}{
		{model.DeliveryIntent{Target: "session:session-one", Addressee: "session-one"}, "", "notifications.agent.session-one"},
		{model.DeliveryIntent{Target: "role:legion-priv-x-planner"}, "session-holder", "notifications.agent.session-holder"},
		{model.DeliveryIntent{Target: "role:legion-priv-x-planner"}, "", "notifications.role.legion-priv-x-planner"},
		{model.DeliveryIntent{Target: "role:lead-reviewer"}, "", "notifications.role.lead-reviewer"},
	} {
		if got := intentKey(tc.intent, tc.holder); got != tc.want {
			t.Errorf("intent %s, holder %q: key %q, want %q", tc.intent.Target, tc.holder, got, tc.want)
		}
	}
	for _, tc := range []struct{ topic, want string }{
		{contracts.RoleSubject("PRIV", "lead-reviewer"), "notifications.role.PRIV.lead-reviewer"},
		{contracts.RoleSubject("_", "lead-reviewer"), "notifications.role.lead-reviewer"},
	} {
		if got := destinationKey(tc.topic); got != tc.want {
			t.Errorf("destination %s: key %q, want %q", tc.topic, got, tc.want)
		}
	}
}
