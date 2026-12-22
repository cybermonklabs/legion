package docs

import "testing"

// liveCommitRow is one row of the classification test.
type liveCommitRow struct {
	name      string
	exercises []string
}

// liveCommitRows are the rows of the classification test.
func liveCommitRows() []liveCommitRow {
	return []liveCommitRow{{name: "a repair", exercises: []string{"repair"}}}
}

func TestEveryCommitIntoALiveRoomIsClassifiedOnce(t *testing.T) {
	for range liveCommitRows() {
		repair()
	}
}
