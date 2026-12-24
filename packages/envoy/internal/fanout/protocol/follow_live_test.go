//go:build natslive

// Fan-out's follow matcher runs packages/contracts/fixtures/github-named-only-follow.json, the table
// the listener's subject index and the client's follow filter run, so a native session takes the
// GitHub CI copies and Event Streams events the listener path hands it and no other.

package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Each row of the shared CI follow table, through the live path's follows and through Takes of a
// known, registered follow state that follows the row's topic: the subject is held exactly when the
// row says the topic follows it, and its state is never unknown.
func TestFanoutsFollowMatcherRunsTheGithubCIFollowTable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "github-named-only-follow.json"))
	if err != nil {
		t.Fatalf("read the shared CI follow table: %v", err)
	}
	var table struct {
		Cases []struct {
			Topic   string `json:"topic"`
			Subject string `json:"subject"`
			Follows bool   `json:"follows"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatalf("decode the shared CI follow table: %v", err)
	}
	if len(table.Cases) == 0 {
		t.Fatal("the shared CI follow table holds no case, so this proves nothing")
	}
	for _, row := range table.Cases {
		if got := follows([]string{row.Topic}, row.Subject); got != row.Follows {
			t.Errorf("follows of %s on %s = %t, want %t", row.Topic, row.Subject, got, row.Follows)
		}
		state := FollowState{Known: true, Registered: true, Followed: []string{"t1"}, Texts: map[string]string{"t1": row.Topic}}
		if copied, unknown := state.Takes(row.Subject); copied != row.Follows || unknown {
			t.Errorf("Takes of %s by a state that follows %s = copied %t, unknown %t; want copied %t, unknown false", row.Subject, row.Topic, copied, unknown, row.Follows)
		}
	}
}
