//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestTheToolRefusesAReadOfVersionOneAsACallAndAsASavedRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path    string
		refused bool
	}{
		{path: "/api/v1/issues", refused: true},
		// The control: the same read of version 2 is answered, as a call and as a saved read.
		{path: "/api/v2/issues"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
			call := w.Claimed(t, w.Bob, "which issues are open")
			read, err := call.Get(t.Context(), "Read the issues", tc.path)
			if err != nil {
				t.Fatalf("read %s: %v", tc.path, err)
			}
			if refused := read.Unread != "" || read.Status != http.StatusOK; refused != tc.refused {
				t.Errorf("a call of GET %s is refused: %t, want %t (%d %q): %s", tc.path, refused, tc.refused, read.Status, read.Unread, read.Body)
			}
			// A saved read: a run saves an answer of GET /api/v2/issues, and a server before saved it as
			// a read of the path. A new agent that picks the run up again reads each saved read again.
			saved := w.Claimed(t, w.Bob, "which issues are open now")
			if read, err := saved.Get(t.Context(), "Read the issues", "/api/v2/issues"); err != nil || read.Status != http.StatusOK {
				t.Fatalf("read /api/v2/issues to save it: %d %q %v", read.Status, read.Unread, err)
			}
			moved, err := w.Db.Pool.Exec(t.Context(), `update going_run_steps set body = replace(body::text, '/api/v2/issues', $2)::jsonb
				where run_id = $1::uuid and kind = $3`, saved.RunField.ID, tc.path, agentwire.StepTool)
			if err != nil || moved.RowsAffected() == 0 {
				t.Fatalf("save the read as a read of %s: %d rows, %v", tc.path, moved.RowsAffected(), err)
			}
			w.ExpireLease(t, saved.RunField.ID)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, listener := testserver.AgentOf(w.Server, ctx)
			claim, refusal := core.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "the agent after a lost one"})
			if refusal != nil {
				t.Fatalf("claim the run again: %v", refusal)
			}
			picked := claim.Run != nil && claim.Run.ID == saved.RunField.ID
			if picked == tc.refused {
				t.Errorf("a new agent picks up the run whose saved read is GET %s: %t, want %t", tc.path, picked, !tc.refused)
			}
			if !tc.refused {
				return
			}
			if ends := barRunEnds(t, w.Bob, saved.RunField.ID); !strings.HasPrefix(ends, "failed") {
				t.Errorf("the run whose saved read is GET %s ends %q, want failed", tc.path, ends)
			}
		})
	}
}
