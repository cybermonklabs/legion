package specgraph

import "testing"

func TestTheNamesOfOneAgentAreOneAuthor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fault   string
		tests   []string
		another bool
	}{
		{"alice", []string{"alice "}, false},
		{" alice", []string{"alice"}, false},
		{"alice", []string{"bob", "\talice\n"}, false},
		{"Alice", []string{"alice"}, false},
		{"ALICE", []string{"bob", "alice"}, false},
		{"alice  smith", []string{"alice smith"}, false},
		{"alice", []string{"bob"}, true},           // control: two agents
		{"alice", []string{"alicia", "bob"}, true}, // control: a name that only starts like another
		{" ", []string{"bob"}, false},              // control: a fault of nobody's
		{"alice", []string{" "}, false},            // control: a test of nobody's
	} {
		if got := byAnotherAgent(Result{FaultAuthor: row.fault, TestAuthors: row.tests}); got != row.another {
			t.Errorf("the fault by %q and the test by %q: byAnotherAgent gives %t, want %t", row.fault, row.tests, got, row.another)
		}
	}
}
