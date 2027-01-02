package mergebotstore

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestBuildJobsToDeleteReadsTheJournalOfOpenBuildStagingsAlone: on a journal of 5,000 events of
// stagings whose cleanup is not open, the cleanup's read at each staging step (BuildJobsToDelete)
// reads the journal rows of the one open build staging, and not the repository's history, by
// PostgreSQL's own count of the rows each plan node of the journal read or removed.
//
// Its control runs the same read without the open stagings' bound, which reads every row of the
// repository, so a read that scans the history fails the test.
func TestBuildJobsToDeleteReadsTheJournalOfOpenBuildStagingsAlone(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := New(pool)
	g := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand, Tester: mergebot.TesterBuild}
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload)
		select $1, $2, 1, k, 'part-1', jsonb_build_object('Kind', k, 'Job', 'part-1', 'Name', 'part-1-x0001', 'UID', 'uid-1')
		from unnest(array['job_intent','job_created']) k`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload)
		select $1, gen_random_uuid(), 1, case when n % 2 = 0 then 'job_created' else 'pod_seen' end, 'part-'||n,
			jsonb_build_object('Job', 'part-'||n, 'Name', 'part-'||n||'-x', 'UID', 'uid-'||n)
		from generate_series(1,5000) n`, g.Repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_build_journal, merge_bot_stagings`); err != nil {
		t.Fatal(err)
	}
	read := func(where string) float64 {
		t.Helper()
		var plan []byte
		if err := pool.QueryRow(t.Context(), `explain (analyze, format json) select payload, recorded_at from merge_bot_build_journal `+where, g.Repo).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		var root []struct {
			Plan map[string]any `json:"Plan"`
		}
		if err := json.Unmarshal(plan, &root); err != nil || len(root) != 1 {
			t.Fatalf("the plan %s does not parse: %v", plan, err)
		}
		var rows float64
		var walk func(map[string]any)
		walk = func(node map[string]any) {
			if node["Relation Name"] == "merge_bot_build_journal" {
				loops, _ := node["Actual Loops"].(float64)
				for _, key := range []string{"Actual Rows", "Rows Removed by Filter", "Rows Removed by Index Recheck"} {
					n, _ := node[key].(float64)
					rows += n * loops
				}
			}
			children, _ := node["Plans"].([]any)
			for _, child := range children {
				if c, ok := child.(map[string]any); ok {
					walk(c)
				}
			}
		}
		walk(root[0].Plan)
		return rows
	}
	if all := read(`c where c.repo=$1 and c.staging is not null and ` + buildJobToDelete); all < 5000 {
		t.Fatalf("UNKNOWN: the control, which reads the repository's whole journal, counted %v rows; want at least 5000", all)
	}
	if open := read(buildJobsToDeleteWhere); open > 100 {
		t.Fatalf("the cleanup's read counted %v journal rows for an open staging of 2 events beside 5000 of history; want at most 100", open)
	}
}
