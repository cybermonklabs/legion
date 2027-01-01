//go:build testhooks

package legion

import (
	"slices"
	"testing"
)

func TestABatchIsAboutTheProjectOfEveryIssueItNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, events string
		want         []string
	}{
		{"a change of one issue", `{"kind":"change","issue":"LEGION-1","changes":[{"field":"phase","new":"testing"}]}`, []string{"LEGION"}},
		{"changes of two projects' issues", `{"kind":"change","issue":"VAULT-1","changes":[]},{"kind":"change","issue":"LEGION-1","changes":[]}`, []string{"LEGION", "VAULT"}},
		{"a tree that left another project's root", `{"kind":"change","issue":"LEGION-1","changes":[{"field":"tree","old":"VAULT-1","new":"LEGION-1"}]}`, []string{"LEGION", "VAULT"}},
		{"a wait for an ask", `{"kind":"change","issue":"LEGION-1","changes":[{"field":"waitingOn","new":{"kind":"ask","ask":"5a660655-04ad-4ce0-8a9b-93dd03c412b7"}}]}`, []string{"LEGION"}},
		{"a field of a later daemon that names an issue", `{"kind":"change","issue":"LEGION-1","changes":[{"field":"successor","new":{"key":"VAULT-1"}}]}`, []string{"LEGION", "VAULT"}},
		{"a member of a later daemon that names an issue", `{"kind":"change","issue":"LEGION-1","changes":[],"causes":{"VAULT-1":"merged"}}`, []string{"LEGION", "VAULT"}},
		{"an admission block that names no issue", `{"kind":"admission","admission":{"cap":3}}`, []string{"LEGION"}},
		{"a boot", `{"kind":"boot","settings":{"note":"SHA-256"},"schemaVersion":7}`, []string{"LEGION"}},
		{"an issue key that names no project", `{"kind":"change","issue":"legion-1","changes":[]}`, nil},
		{"an event of a later daemon", `{"kind":"change","issue":"LEGION-1","changes":[]},{"kind":"retired"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events, err := decodeEvents([]byte("[" + tc.events + "]"))
			if err != nil {
				t.Fatal(err)
			}
			if got := eventProjects("LEGION", events, nil); !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Errorf("the batch is about %q, want %q", got, tc.want)
			}
		})
	}
}
