//go:build testhooks

package asks_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDirectPersonLoginAcceptsOnlyUsersActingForThemselves(t *testing.T) {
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
			if got := core.DirectPersonLoginForTest(row.actor); got != row.want {
				t.Errorf("directPersonLogin = %q, want %q", got, row.want)
			}
		})
	}
}
