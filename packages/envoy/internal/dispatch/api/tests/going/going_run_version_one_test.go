//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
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
			if refused := err != nil || read.Unread != "" || read.Status != http.StatusOK; refused != tc.refused {
				t.Errorf("a call of GET %s is refused: %t, want %t (%d %q %v): %s", tc.path, refused, tc.refused, read.Status, read.Unread, err, read.Body)
			}
			// A saved read: a run saves an answer of GET /api/v2/issues, and a server before saved it as
			// a read of the path. A block drawn from the saved read reads it again.
			saved := w.Claimed(t, w.Bob, "how many issues are open")
			read, err = saved.Get(t.Context(), "Read the issues", "/api/v2/issues")
			if err != nil || read.Status != http.StatusOK {
				t.Fatalf("read /api/v2/issues to save it: %d %q %v", read.Status, read.Unread, err)
			}
			moved, err := w.Db.Pool.Exec(t.Context(), `update going_run_steps set body = replace(body::text, '/api/v2/issues', $2)::jsonb
				where run_id = $1::uuid and kind = $3 and step = $4`, saved.RunField.ID, tc.path, agentwire.StepTool, read.Step)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("save the read as a read of %s: %d rows, %v", tc.path, moved.RowsAffected(), err)
			}
			drawn, refusal := going.AgentListenerCallForTest(saved.Listener, t.Context(), agentwire.CallRequest{Run: saved.RunField.ID, LeaseToken: saved.RunField.LeaseToken,
				Kind: agentwire.KindBlock, Block: json.RawMessage(fmt.Sprintf(`{"kind":"metric","title":"Issues","steps":[{"step":%d,"call":1,"rows":"items"}],"chain":[{"op":"count"}],"field":"count"}`, read.Step))})
			if refused := refusal != nil || drawn.Status != http.StatusOK; refused != tc.refused {
				t.Errorf("a block drawn from a saved read of GET %s is refused: %t, want %t (%d %v): %s", tc.path, refused, tc.refused, drawn.Status, refusal, drawn.Body)
			}
			if why := fmt.Sprint(refusal); tc.refused && !strings.Contains(why, "no currently supported read source") {
				t.Errorf("a block drawn from a saved read of GET %s is refused for %q, want because the read is no source this server supports", tc.path, why)
			}
		})
	}
}
