package inbox_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTimeOfThreadMarks(t *testing.T) {
	const held, limit = 167_000, 50
	sent := &storetest.SentStatements{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	project := fmt.Sprintf(`case when n %% 2 = 0 then '%s' else '%s' end`, countsPrivateProject, countsPublicProject)
	storetest.SeedWithoutTriggers(t, rig.database, fmt.Sprintf(`insert into user_threads (login, thread_id, kind, project_key, read_through, subject_project)
		select login, md5('ask ' || n)::uuid, 'ask', %[1]s, now(), %[1]s
		from (select '%[2]s' as login, n from generate_series(1, %[3]d) n
			union all select 'person ' || p, n from generate_series(1, 3) p, generate_series(1, 10000) n) marks`, project, seenReader, held))
	apitest.VacuumUntilAllVisible(t, rig.database, "user_threads")
	measure := func(when string, seen int) {
		t.Helper()
		for _, query := range []string{
			fmt.Sprintf("kind=thread&limit=%d", limit), fmt.Sprintf("kind=thread&limit=%d&offset=%d", limit, seen-limit),
			fmt.Sprintf("limit=%d", limit), fmt.Sprintf("limit=%d&offset=%d", limit, seen-limit),
		} {
			times := make([]time.Duration, 0, 10)
			for range 10 {
				start := time.Now()
				page, total := marksListed(t, rig.handler, seenReader, query)
				times = append(times, time.Since(start))
				if len(page) != limit || total != seen {
					t.Errorf("%s, %s: %d marks of %d, want %d of %d", when, query, len(page), total, limit, seen)
				}
			}
			first := times[0]
			slices.Sort(times)
			t.Logf("TIMES %s | %s | median %s | slowest %s | first %s", when, query, (times[4]+times[5])/2, times[9], first)
			if times[9] < 300*time.Millisecond {
				continue
			}
			before := sent.StatementCount()
			marksListed(t, rig.handler, seenReader, query)
			for _, statement := range sent.StatementsSince(before) {
				if strings.Contains(statement.SQL, "user_threads") {
					_, raw := apitest.AnalyzeSent(t, rig.database, statement)
					t.Logf("PLAN %s | %s | %s", when, query, raw)
				}
			}
		}
	}
	measure("no private project", held)
	rig.makePrivate(t)
	measure("member of the private project", held)
	rig.revoke(t)
	measure("outside the private project", held/2)
}
