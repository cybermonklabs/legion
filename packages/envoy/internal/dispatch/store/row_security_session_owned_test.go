//go:build testhooks

package store

import "testing"

// TestATableWhoseRowsCanBelongToASessionSaysSo holds the answer to each way in which a row gets or misses such an owner.
func TestATableWhoseRowsCanBelongToASessionSaysSo(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		want bool
		why  string
	}{
		"agent_sessions":    {true, "a session is its own owner"},
		"artifacts":         {true, "a file in a conversation is the session's"},
		"artifact_versions": {true, "a version is the session's of its file"},
		"messages":          {true, "an agent writes messages, and a reply takes the owner of another message"},
		"events":            {true, "an agent causes events"},
		"embeddings":        {true, "a window takes the owner of its message"},
		"comments":          {true, "an agent answers in a conversation, whose posts have no issue and no document"},
		"definitions":       {true, "it takes an owner from artifacts, by the list alone: only documents with a project stand there"},
		"going_runs":        {false, "a run is its person's"},
		"commit_holds":      {false, "the deployment owns it"},
	} {
		if got := RowSecurityClasses.OwnedBySession(name); got != row.want {
			t.Errorf("%s can belong to a session: %t, want %t: %s", name, got, row.want, row.why)
		}
	}
}
