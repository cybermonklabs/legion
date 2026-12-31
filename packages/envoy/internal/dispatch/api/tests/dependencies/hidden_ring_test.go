//go:build testhooks

package dependencies_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Bob makes A wait for B while Carol makes C wait for D. B has a child that waits for C, and D has one
// that waits for A, so the second write closes a ring, through a child that its writer does not see. The
// two writes share no issue and no project that both writers see: only the locks of the dependency graph
// put one after the other, and only a walk that reads hidden issues finds the ring.
func TestTwoWritersStoreNoRingThroughIssuesThatTheyDoNotSee(t *testing.T) {
	t.Parallel()
	for _, world := range []struct {
		name                              string
		first, second, childOfB, childOfD string
		owners                            map[string]string
	}{
		{"both see only the public projects", "PUB", "OPEN", "PRIV", "KEPT", map[string]string{"PRIV": "alice", "KEPT": "alice"}},
		{"each sees only the project they own", "BOBS", "CARS", "CARS", "BOBS", map[string]string{"BOBS": "bob", "CARS": "carol"}},
	} {
		t.Run(world.name, func(t *testing.T) {
			t.Parallel()
			const rounds = 6
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			for _, project := range []string{"OPEN", "KEPT", "BOBS", "CARS"} {
				apitest.SeedExec(t, database, "seed "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
			}
			apitest.SeedPeople(t, database, "carol")
			apitest.SeedExec(t, database, "make carol a full member", `update people set member_kind = 'full' where email = 'carol'`)
			rings := make([]map[string]string, rounds)
			for round := range rings {
				ring := map[string]string{}
				rings[round] = ring
				for n, issue := range [][3]string{
					{"a", world.first}, {"b", world.first}, {"c", world.second}, {"d", world.second},
					{"child of b", world.childOfB, "b"}, {"child of d", world.childOfD, "d"},
				} {
					ring[issue[0]] = fmt.Sprintf("%s-%d", issue[1], 6*round+n+1)
					apitest.SeedIssueWriteRow(t, database, ring[issue[0]], ring[issue[2]], "triage", fmt.Sprintf("U%03d%d", round, n), nil)
				}
				apitest.SeedExec(t, database, "seed the children's blockers", `
					insert into issue_links (issue_key, target_key, kind) values ($1, $2, 'blocked_by'), ($3, $4, 'blocked_by')`,
					ring["child of b"], ring["c"], ring["child of d"], ring["a"])
			}
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			for project, owner := range world.owners {
				apitest.MakeProjectPrivateTo(t, database, api.ServerDepsForTest(mounted.Served).Events, project, owner)
			}
			for _, read := range []struct {
				person, issue string
				status        int
			}{{"bob", "a", http.StatusOK}, {"bob", "child of b", http.StatusNotFound}, {"carol", "c", http.StatusOK}, {"carol", "child of d", http.StatusNotFound}} {
				answer := testserver.IssueWriteRequest(t, mounted, read.person, http.MethodGet, "/api/v2/issues/"+rings[0][read.issue], nil)
				apitest.RequireTaken(t, read.person+" reads "+read.issue, answer, read.status)
			}

			for round, ring := range rings {
				start, answers := make(chan struct{}), make(chan *httptest.ResponseRecorder, 2)
				for _, write := range [][3]string{{"bob", "a", "b"}, {"carol", "c", "d"}} {
					request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/issues/"+ring[write[1]], map[string]any{"needs": []string{ring[write[2]]}}, "", ""), write[0])
					go func() {
						<-start
						answers <- mounted.Serve(t, request)
					}()
				}
				close(start)
				taken := 0
				for range 2 {
					answer := <-answers
					if answer.Code == http.StatusOK {
						taken++
						continue
					}
					if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusConflict || code != "ISSUE_CYCLE" {
						t.Errorf("round %d: a write answered %d %.300s, want 200 or 409 ISSUE_CYCLE", round, answer.Code, answer.Body.String())
					}
				}
				if taken != 1 {
					t.Errorf("round %d: %d of the two writes were taken, want one", round, taken)
				}
			}
		})
	}
}
