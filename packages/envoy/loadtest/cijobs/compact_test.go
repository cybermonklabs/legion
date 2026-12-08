package cijobs

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestTheCheckpointDiscardsRunCursorsAfterTheirLastRead(t *testing.T) {
	t.Parallel()
	const runs = 138000
	repo := RepoState{Repository: Repository{Name: "owner-a/repo-0001"}, Stage: "approvals"}
	for i := range runs {
		repo.Runs = append(repo.Runs, RunState{ID: int64(i + 1), Attempt: 1, JobsDone: true, Attempts: []AttemptState{{Number: 1, JobsRead: true}}, JobPages: []uint64{uint64(i + 1)}})
	}
	repo.Runs = append(repo.Runs, RunState{ID: runs + 1, Omitted: true}, RunState{ID: runs + 2, JobsDone: true, ApprovalEvidence: true})
	for i := range 100000 {
		sha := fmt.Sprintf("%040d", i)
		repo.Heads = append(repo.Heads, sha)
		repo.Roots = append(repo.Roots, sha)
		repo.Visited = append(repo.Visited, sha)
	}
	s := State{Phase: "A", Repositories: []RepoState{repo}}
	s.prepare()
	if len(s.Repositories[0].Runs) != 2 || s.Repositories[0].SettledRuns != runs {
		t.Fatalf("completed cursors retained: runs=%d settled=%d", len(s.Repositories[0].Runs), s.Repositories[0].SettledRuns)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > int(MaxPartBytes) {
		t.Fatalf("checkpoint for the scale control is %d bytes, above the artifact bound", len(raw))
	}
}
