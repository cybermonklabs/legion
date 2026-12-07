package outbox

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The envelope of the delivery-rank cutover's project.updated names the rule that changed in its
// human-readable summary; the envelope of a project.updated any other writer appends, a person or
// another of Dispatch's system actors, does not.
func TestTheCutoversProjectUpdateNamesTheRuleInItsSummary(t *testing.T) {
	t.Parallel()
	project := "ACME"
	for _, row := range []struct {
		actor model.Actor
		names bool
	}{
		{deliveryrank.CutoverActor, true},
		{model.Actor{Kind: "user", ID: "alice"}, false},
		{model.Actor{Kind: "system", ID: "parent-status-rule"}, false},
	} {
		item, err := envelope(model.Event{
			ID: 7, ProjectKey: &project, Project: project, Type: "project.updated", Actor: row.actor,
			Payload: map[string]any{"key": project, "name": "Acme"},
		}, "")
		if err != nil {
			t.Fatalf("the envelope of %s's project.updated: %v", row.actor.ID, err)
		}
		if named := strings.Contains(item.PayloadSummary, deliveryrank.CutoverSummary); named != row.names {
			t.Errorf("the summary of %s:%s's project.updated is %q; naming the rule is %t, want %t",
				row.actor.Kind, row.actor.ID, item.PayloadSummary, named, row.names)
		}
		if err := item.Validate(); err != nil {
			t.Errorf("the envelope of %s's project.updated does not validate: %v", row.actor.ID, err)
		}
	}
}
