//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestEachOrderOfTheV2IssueListSendsItsOwnStatementsAlone(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := newContinuationRig(t, database, "")
	apitest.CreateTestProject(t, rig.handler, "COUNT")
	for _, title := range []string{"One", "Two", "Three"} {
		apitest.CreateIssue(t, rig.handler, map[string]any{"project": "COUNT", "title": title, "force": true}, "alice")
	}
	for sort, want := range map[string]int{"status": 0, "-status": 0, "rank": 0, "created": 0, "closed_at": 0} {
		for _, limit := range []int{1, 250} {
			target := fmt.Sprintf("/api/v2/issues?project=COUNT&sort=%s&limit=%d", sort, limit)
			rig.get(t, "alice", target)
			answer := rig.get(t, "alice", target)
			if answer.resp.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, answer.resp.Code, answer.resp.Body.String())
			}
			if sent, snapshots := len(answer.statements), countMatching(answer.statements, isBeginStatement); sent != want || snapshots != 1 {
				t.Errorf("GET %s sent %d statements in %d transactions, want %d in one", target, sent, snapshots, want)
			}
		}
	}
}
