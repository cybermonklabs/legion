//go:build testhooks

package issues_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var measureWords = strings.Fields(`the run passed every check at this head and its tests cover each refusal of the route the change moves the read of the issue to one
snapshot so a reader that asks twice gets the same order a person can open the report from the page and see why the work went back the reviewer asked for two
changes in the migration which now runs before the server starts the command prints the key of each child and stops at the first error no caller reads the old
member any more and the daemon keeps its own copy until the next release the page shows the answer while the write waits for its turn the queue holds at most
ten rows per project because a longer one delayed the merge train yesterday three tests failed on a busy machine and passed alone they wait for a clock`)

func measureSummary(random *rand.Rand, size int) string {
	var text strings.Builder
	for text.Len() < size {
		text.WriteString(measureWords[random.IntN(len(measureWords))])
		text.WriteByte(' ')
	}
	return text.String()[:size]
}

func TestMeasureTheSummaryOfEachRun(t *testing.T) {
	rig := newRunsRig(t, testserver.NewRouteTour(t))
	rig.SetPlan(t, apitest.GraphTask("default"))
	ctx, pool, issue := context.Background(), rig.Database.Pool, rig.Issue.Key
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := strings.Split(issue, "-")[0]
	seed := func(runs int) {
		exec(`insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select $1, gen_random_uuid(), 'default/default', 'default', gen_random_uuid(), $2, '', 0, '{"id": "default", "role": "implementer", "type": "implementation"}',
				now() - interval '40 days' + n * interval '10 minutes'
			from generate_series((select count(*) from workflow_task_attempts where issue_key = $1) + 1, $3::int) n`, issue, project, runs)
		exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at, agent_key, execution_model, placement)
			select issue_key, id, 1, id::text, 'task', 0, 1, id::text, gen_random_uuid(), started_at + interval '9 minutes', 'legion-core-core-1-implementer',
				'anthropic/claude-opus-5-6', jsonb_build_object('repository', 'acme/widgets', 'pull_request', 42, 'revision', repeat('a', 40)) from workflow_task_attempts a
			where issue_key = $1 and not exists (select 1 from workflow_run_launches l where l.issue_key = a.issue_key and l.run_id = a.id)`, issue)
		exec(`with reports as (
				insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, rating, rating_reason)
				select gen_random_uuid(), issue_key, run_id, 1, 'x', $2, md5(run_id::text) || '01234567', '{}', $2, null, null from workflow_run_launches l
				where issue_key = $1 and not exists (select 1 from workflow_run_reports r where r.issue_key = l.issue_key and r.run_id = l.run_id)
				returning id, run_id
			)
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select $1, (select coalesce(max(seq), 0) from events where issue_key = $1) + row_number() over (), $3,
				'{"kind": "user", "id": "alice"}', jsonb_build_object('receipt', id::text, 'run', run_id::text), false, now()
			from reports`, issue, string(report.TaskPass), report.Event)
	}
	random := rand.New(rand.NewPCG(1, 2))
	for _, runs := range []int{141, 4417} {
		seed(runs)
		exec("analyze")
		for _, size := range []int{0, 300, 600, 1200} {
			var ids []uuid.UUID
			rows, err := pool.Query(ctx, `select id from workflow_run_reports where issue_key = $1`, issue)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id uuid.UUID
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			summaries := make([]string, len(ids))
			for index := range summaries {
				summaries[index] = measureSummary(random, size)
			}
			exec(`update workflow_run_reports r set summary = given.text from unnest($1::uuid[], $2::text[]) given(id, text) where r.id = given.id`, ids, summaries)
			for name, path := range map[string]string{"runs": "/api/v2/issues/" + issue + "/runs", "steps of /api/v1": "/api/v1/issues/" + issue + "/steps"} {
				var took []time.Duration
				var body []byte
				for range 9 {
					began := time.Now()
					response := apitest.WantStatus(t, "read", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
					took = append(took, time.Since(began))
					body = response.Body.Bytes()
				}
				slices.Sort(took)
				var packed bytes.Buffer
				zip := gzip.NewWriter(&packed)
				if _, err := zip.Write(body); err != nil {
					t.Fatal(err)
				}
				if err := zip.Close(); err != nil {
					t.Fatal(err)
				}
				if !json.Valid(body) {
					t.Fatal("the answer is no JSON")
				}
				t.Logf("MEASURE runs=%d summary=%d read=%q bytes=%d gzip=%d median=%s least=%s most=%s", runs, size, name, len(body), packed.Len(), took[4], took[0], took[8])
			}
		}
	}
}
