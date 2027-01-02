package mergebotstore

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestBuildJobsToDeleteReadsTheJournalOfOpenBuildStagingsAlone: beside 50 build stagings of the
// repository whose cleanup is closed, each with 100 journal events, the cleanup's read at each staging
// step (BuildJobsToDelete) lists the one Job that an open staging's ended run left, and reads the
// journal rows of that staging alone, by PostgreSQL's own count of the rows each plan node of the
// journal read or removed.
//
// Its control runs the same read without the mark of a closed cleanup (build_jobs_cleaned_at), which
// reads the closed stagings' journal too, so a read that passes over the mark fails the test.
func TestBuildJobsToDeleteReadsTheJournalOfOpenBuildStagingsAlone(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := New(pool)
	g := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand, Tester: mergebot.TesterBuild}
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingBuild(t.Context(), g.Repo, g.ID, "sha", "tree", []string{"sha"}); !ok || err != nil {
		t.Fatalf("RecordStagingBuild = %v, %v", ok, err)
	}
	ref := mergebot.StagingRefPrefix(mergebot.TesterBuild) + g.ID.String() + "/1"
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: ref, Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("IntendPush = %v, %v", ok, err)
	}
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
		t.Fatalf("MarkPushSent = %v, %v", ok, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload)
		select $1, $2, 1, k, 'part-1', jsonb_build_object('Repo', $1::text, 'Staging', $2::uuid, 'Push', 1, 'Kind', k, 'Job', 'part-1', 'Name', 'part-1-x0001', 'UID', 'uid-1')
		from unnest(array['job_intent','job_created']) k`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_stagings set verdict='stalled', ended_at=now() where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,tester,started_mode,verdict,ended_at,build_jobs_cleaned_at)
		select repo, gen_random_uuid(), group_id, base_sha, members, commits, tester, started_mode, 'stalled', now(), now()
		from merge_bot_stagings, generate_series(1,50) where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload)
		select h.repo, h.id, 1, case when n % 2 = 0 then 'job_created' else 'pod_seen' end, 'part-'||n,
			jsonb_build_object('Job', 'part-'||n, 'Name', 'part-'||n||'-x', 'UID', 'uid-'||n)
		from merge_bot_stagings h, generate_series(1,100) n where h.repo=$1 and h.id<>$2`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_build_journal, merge_bot_stagings`); err != nil {
		t.Fatal(err)
	}
	listed, err := s.BuildJobsToDelete(t.Context(), g.Repo)
	if err != nil || len(listed) != 1 || listed[0].Staging != g.ID || listed[0].Kind != mergebot.BuildJobCreated || listed[0].Name != "part-1-x0001" {
		t.Fatalf("BuildJobsToDelete = %+v, %v; want the open staging's one Job, part-1-x0001", listed, err)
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
	unmarked := `c where c.repo=$1 and (c.repo, c.staging) in (select g.repo, g.id from merge_bot_stagings g where g.repo=$1 and g.tester='build')
 and ` + buildJobToDelete + `
 order by c.id`
	if all := read(unmarked); all < 5000 {
		t.Fatalf("UNKNOWN: the control, which reads the journal of the closed build stagings too, counted %v rows; want at least 5000", all)
	}
	if open := read(buildJobsToDeleteWhere); open < 1 || open > 100 {
		t.Fatalf("the cleanup's read counted %v journal rows for an open staging of 2 events beside 5000 of closed stagings; want from 1 to 100", open)
	}
}
