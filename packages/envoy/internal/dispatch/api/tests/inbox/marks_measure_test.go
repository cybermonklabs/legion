//go:build testhooks

package inbox_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func measureSeed(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range append([]string{`set local session_replication_role = replica`}, statements...) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func TestMeasureMarksBesideAPrivateProject(t *testing.T) {
	sent := &storetest.SentStatements{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	public, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	project := fmt.Sprintf(`case when n %% 2 = 0 then '%s' else '%s' end`, countsPrivateProject, countsPublicProject)
	issue := fmt.Sprintf(`case when n %% 2 = 0 then '%s' else '%s' end`, private, public)
	holders := ` from (select '` + seenReader + `' as login, n from generate_series(1, 10000) n union all
		select 'p' || p || '@example.com', n from generate_series(1, 100) p, generate_series(1, 1000) n) marks`
	measureSeed(t, rig.database,
		`insert into artifacts (id, slug, name, kind, created_by, project_key, subject_project) select md5('document ' || n)::uuid, 'd-' || n, 'd-' || n, 'doc', '{"kind":"user","id":"alice"}', `+project+`, `+project+` from generate_series(1, 10000) n`,
		`insert into asks (id, issue_key, author, question, project_key) select md5('ask ' || n)::uuid, `+issue+`, '{"kind":"user","id":"alice"}', 'Why?', `+project+` from generate_series(1, 10000) n`,
		`insert into user_issue_state (login, issue_key, project_key) select login, `+project+` || '-' || (n + 1000), `+project+holders,
		`insert into user_document_reads (login, artifact_id, version, project_key) select login, md5('document ' || n)::uuid, 1, `+project+holders,
		`insert into user_threads (login, thread_id, kind, project_key, read_through, subject_project) select login, md5('ask ' || n)::uuid, 'ask', `+project+`, now(), `+project+holders,
		`insert into user_ask_snooze (login, ask_id, snoozed_until, project_key) select login, md5('ask ' || n)::uuid, now(), `+project+holders)
	for _, table := range []string{"artifacts", "asks", "user_issue_state", "user_document_reads", "user_threads", "user_ask_snooze"} {
		if err := testdb.ExecSetupMaintenance(t.Context(), rig.database.Pool, `vacuum analyze `+table); err != nil {
			t.Fatal(err)
		}
	}
	measure := func(state string, sees []string) {
		for _, kind := range []string{"issue", "document", "thread", "ask"} {
			total := 0
			for _, page := range []string{"first", "last"} {
				offset := 0
				if page == "last" {
					offset = max(total-50, 0)
				}
				query := "/api/v2/me/marks?" + url.Values{"kind": {kind}, "limit": {"50"}, "offset": {fmt.Sprint(offset)}}.Encode()
				var took []time.Duration
				var before int
				for range 12 {
					before = sent.StatementCount()
					started := time.Now()
					answer := rig.send(t, http.MethodGet, query, nil)
					took = append(took, time.Since(started))
					if answer.Code != http.StatusOK {
						t.Fatalf("%s: %d %s", query, answer.Code, answer.Body.String())
					}
					total = apitest.DecodeBody[core.PageForTest[map[string]any]](t, answer).Total
				}
				slices.Sort(took)
				t.Logf("MEASURE|%s|%s|%s|total %d|median %.1f ms|best %.1f ms", state, kind, page, total, took[6].Seconds()*1000, took[0].Seconds()*1000)
				for _, statement := range sent.StatementsSince(before) {
					table := map[string]string{"issue": "user_issue_state", "document": "user_document_reads", "thread": "user_threads", "ask": "user_ask_snooze"}[kind]
					if !strings.Contains(statement.SQL, table) {
						continue
					}
					args := []any{seenReader}
					if strings.Contains(statement.SQL, "offset $3") {
						args = append(args, 50, offset)
					} else {
						args = append(args, nil)
					}
					if sees != nil {
						args = append(args, string(access.VisibilityArgument(model.Viewer{Open: true, Sees: sees, AnyPrivate: true, Person: seenReader})))
					}
					plan, _ := apitest.AnalyzePlan(t, rig.database, statement.SQL, args...)
					var nodes []string
					var walk func(node apitest.AnalyzedNode, depth int)
					walk = func(node apitest.AnalyzedNode, depth int) {
						nodes = append(nodes, fmt.Sprintf("%s%s rows %.0f x %.0f, removed %.0f", strings.Repeat(">", depth), node.Name(), node.Rows, node.Loops, node.RemovedByFilter))
						for _, child := range node.Plans {
							walk(child, depth+1)
						}
					}
					walk(plan, 0)
					t.Logf("PLAN|%s|%s|%s|sent %d rows|%s", state, kind, page, statement.Rows, strings.Join(nodes, "; "))
				}
			}
		}
	}
	measure("none private", nil)
	rig.makePrivate(t)
	measure("sees the private one", []string{countsPrivateProject, countsPublicProject})
	rig.revoke(t)
	measure("does not see it", []string{countsPublicProject})
}
