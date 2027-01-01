package threads

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestDirectLoginAcceptsOnlyUsersActingForThemselves(t *testing.T) {
	t.Parallel()
	person := model.Actor{Kind: "user", ID: "Alice"}
	for _, row := range []struct {
		name  string
		actor model.Actor
		want  string
	}{
		{"person", person, "alice"},
		{"session", model.Actor{Kind: "session", ID: "s1"}, ""},
		{"system", model.Actor{Kind: "system", ID: "dispatch"}, ""},
		{"agent acting for a person", model.Actor{Kind: "user", ID: person.ID, Act: &model.ActorAct{}}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := DirectLogin(row.actor); got != row.want {
				t.Errorf("DirectLogin = %q, want %q", got, row.want)
			}
		})
	}
}
