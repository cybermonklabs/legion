package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// prHeadsSourceIssues is the clone's issue count of the fixture project; its replicas follow
// them, replica r of PRH-n being PRH-(n + r*10).
const prHeadsSourceIssues = 10

// writePRHeadsIssues writes project PRH as a copy at multiple holds it: the clone's ten issues and
// each replica's ten.
func writePRHeadsIssues(t *testing.T, tx pgx.Tx, multiple int) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, next_number, default_assignee) values ('PRH', 'Heads fixture', ` + strconv.Itoa(prHeadsSourceIssues*multiple+1) + `, 'alice')`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	rk := ""
	for n := 1; n <= prHeadsSourceIssues*multiple; n++ {
		rk = rank.Between(rk, "")
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'PRH', $2, $3, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $4)`,
			"PRH-"+strconv.Itoa(n), n, "Heads issue "+strconv.Itoa(n), rk); err != nil {
			t.Fatalf("insert PRH-%d: %v", n, err)
		}
	}
}

// writePRHeadsFixture writes writePRHeadsIssues' project and the heads the copy keeps once (its
// global rule), each attributed to a clone issue: PRH-1 an open head, PRH-2 a merged and a closed
// one, PRH-3 a closed one, PRH-4 an open and a merged one, PRH-5 to PRH-10 none, and one merged head
// attributed to no issue. One head carries attribution_complete false, a column only some builds
// hold.
func writePRHeadsFixture(t *testing.T, tx pgx.Tx, multiple int) {
	t.Helper()
	ctx := context.Background()
	writePRHeadsIssues(t, tx, multiple)
	for _, h := range []struct {
		repo   string
		number int
		state  string
		issue  any
	}{
		{"acme/widgets", 101, "open", "PRH-1"},
		{"acme/widgets", 102, "merged", "PRH-2"},
		{"acme/gears", 7, "closed", "PRH-2"},
		{"acme/gears", 9, "closed", "PRH-3"},
		{"acme/widgets", 140, "open", "PRH-4"},
		{"acme/gears", 12, "merged", "PRH-4"},
		{"acme/widgets", 90, "merged", nil},
	} {
		if _, err := tx.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
			values ($1::text, $2::int, md5($1::text || $2::int::text) || 'abcdef01', 'branch-' || $2::int::text, 'main', $3, $4, 'body', 'Pull ' || $2::int::text,
				'https://github.com/' || $1::text || '/pull/' || $2::int::text)`,
			h.repo, h.number, h.state, h.issue); err != nil {
			t.Fatalf("insert head %s#%d: %v", h.repo, h.number, err)
		}
	}
	if _, err := tx.Exec(ctx, `update pull_request_heads set attribution_complete = false where repo = 'acme/gears' and number = 12`); err != nil {
		t.Fatalf("mark a head's attribution incomplete: %v", err)
	}
}

// prHeadShares are the shares R10 keeps: of the project's issues, those with an open or merged
// head; and of every head, the open, closed and merged ones.
type prHeadShares struct {
	issuesWithOpenOrMerged, issues int
	byState                        map[string]int
	heads                          int
}

func readPRHeadShares(t *testing.T, tx pgx.Tx) prHeadShares {
	t.Helper()
	ctx := context.Background()
	s := prHeadShares{byState: map[string]int{}}
	if err := tx.QueryRow(ctx, `
		select (select count(*) from issues where project_key = 'PRH'),
		       (select count(distinct issue_key) from pull_request_heads where state in ('open', 'merged') and issue_key is not null)`,
	).Scan(&s.issues, &s.issuesWithOpenOrMerged); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select state, count(*) from pull_request_heads group by state`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			t.Fatal(err)
		}
		s.byState[state] = n
		s.heads += n
	}
	return s
}

// fakeCheckRuns is the total_count fake answers a read of the check runs of the head at sha of
// repository, as the server reads it.
func fakeCheckRuns(t *testing.T, fake *githubfake.Fake, repository, sha string) int {
	t.Helper()
	answer := httptest.NewRecorder()
	fake.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/repos/"+repository+"/commits/"+sha+"/check-runs?filter=all&per_page=1", nil))
	if answer.Code != http.StatusOK {
		t.Fatalf("the fake answered the check runs of %s at %s %d: %s", repository, sha, answer.Code, answer.Body)
	}
	var page struct {
		TotalCount *int `json:"total_count"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil || page.TotalCount == nil {
		t.Fatalf("the fake's check runs of %s at %s: %s (%v), want a total_count", repository, sha, answer.Body, err)
	}
	return *page.TotalCount
}

// The seed of heads writes, for each replica issue of the copy, the heads its clone issue holds,
// in the same states, so the copy keeps the clone's share of issues with an open or merged head and
// of open, closed and merged heads, at multiple 1 and at multiple 10. Each new head is a number past
// its repository's largest at the sha githubfake.HeadSHA gives, every other column as its source
// holds it; each head lists the check runs a fake of the same sample answers a read of them; no head
// is written twice, and a second seed writes nothing.
func TestTheHeadSeedKeepsProductionsSharesAtTheMultiple(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	for _, multiple := range []int{1, 10} {
		t.Run("multiple "+strconv.Itoa(multiple), func(t *testing.T) {
			fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets", "acme/gears"}, Latency: githubfake.LatencyNone, Sample: sample})
			if err != nil {
				t.Fatal(err)
			}
			database := storetest.Open(t)
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			writePRHeadsFixture(t, tx, multiple)

			seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
			if err != nil {
				t.Fatalf("seed: %v", err)
			}
			got := readPRHeadShares(t, tx)
			// The clone: 3 of 10 issues with an open or merged head; 2 open, 2 closed and 3 merged
			// heads of 7. The copy holds each of them times the multiple.
			if got.issues != 10*multiple || got.issuesWithOpenOrMerged != 3*multiple {
				t.Errorf("%d of %d issues hold an open or merged head, want %d of %d", got.issuesWithOpenOrMerged, got.issues, 3*multiple, 10*multiple)
			}
			if got.heads != 7*multiple || got.byState["open"] != 2*multiple || got.byState["closed"] != 2*multiple || got.byState["merged"] != 3*multiple {
				t.Errorf("heads by state %v of %d, want open %d, closed %d, merged %d of %d", got.byState, got.heads, 2*multiple, 2*multiple, 3*multiple, 7*multiple)
			}
			wrote := 0
			for _, h := range seeded.Heads {
				if answered := fakeCheckRuns(t, fake, h.Repo, h.SHA); h.CheckRuns != answered {
					t.Errorf("head %s#%d lists %d check runs, and the fake answers %d", h.Repo, h.Number, h.CheckRuns, answered)
				}
				if !h.Seeded {
					continue
				}
				wrote++
				if h.SHA != githubfake.HeadSHA(h.Repo, h.Number) {
					t.Errorf("seeded head %s#%d is at %s, want githubfake.HeadSHA's %s", h.Repo, h.Number, h.SHA, githubfake.HeadSHA(h.Repo, h.Number))
				}
				if (h.Repo == "acme/widgets" && h.Number <= 140) || (h.Repo == "acme/gears" && h.Number <= 12) {
					t.Errorf("seeded head %s#%d is not past its repository's largest number", h.Repo, h.Number)
				}
			}
			if wrote != 7*(multiple-1) || seeded.Written != wrote || len(seeded.Heads) != 7*multiple {
				t.Errorf("the seed wrote %d heads (it says %d) of %d listed, want %d of %d", wrote, seeded.Written, len(seeded.Heads), 7*(multiple-1), 7*multiple)
			}
			var incomplete, doubled int
			if err := tx.QueryRow(ctx, `
				select (select count(*) from pull_request_heads where not attribution_complete),
				       (select count(*) from (select lower(repo), head_sha from pull_request_heads group by 1, 2 having count(*) > 1) d)`,
			).Scan(&incomplete, &doubled); err != nil {
				t.Fatal(err)
			}
			if incomplete != multiple || doubled != 0 {
				t.Errorf("%d heads carry attribution_complete false (want %d, the source's in each replica) and %d heads are written twice", incomplete, multiple, doubled)
			}

			again, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
			if err != nil {
				t.Fatalf("second seed: %v", err)
			}
			if again.Written != 0 || len(again.Heads) != 7*multiple || readPRHeadShares(t, tx).heads != 7*multiple {
				t.Errorf("a second seed wrote %d and lists %d heads, want 0 written and the same %d", again.Written, len(again.Heads), 7*multiple)
			}
		})
	}
}

// A seed holds no pull request head, since no GitHub intake ran on it, so the copy of a seed gets
// its clone heads before the replica seed: one for each clone issue, in the named repositories in
// turn, six of each ten open, three merged and one closed, at no githubfake.HeadSHA, which would
// mark the copy seeded already. The replica seed then holds them at the multiple, and a copy that
// already holds heads gets none. A copy with no head at all lists [] rather than null.
func TestASeedsCopyGetsItsCloneHeadsBeforeTheReplicaSeed(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	const multiple = 2
	repos := []string{"acme/widgets", "acme/gears"}
	spans := []copyProjectSpan{{Project: "PRH", Issues: prHeadsSourceIssues}}
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsIssues(t, tx, multiple)

	empty, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
	if err != nil {
		t.Fatalf("seed of a copy with no head: %v", err)
	}
	if b, err := json.Marshal(empty); err != nil || !strings.Contains(string(b), `"heads":[]`) {
		t.Errorf("a copy with no head lists %s (%v), want heads []", b, err)
	}
	if _, err := writeSeedCloneHeads(ctx, tx, spans, nil); err == nil {
		t.Error("a seed's copy with no -seed-repos got clone heads, want a refusal naming -seed-repos")
	}

	clone, err := writeSeedCloneHeads(ctx, tx, spans, repos)
	if err != nil {
		t.Fatalf("clone heads: %v", err)
	}
	if clone != prHeadsSourceIssues {
		t.Errorf("wrote %d clone heads, want one for each of the %d clone issues", clone, prHeadsSourceIssues)
	}
	rows, err := tx.Query(ctx, `select issue_key, repo, number, head_sha, state from pull_request_heads order by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	type cloneHead struct {
		issue, repo, sha, state string
		number                  int
	}
	heads, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cloneHead, error) {
		var h cloneHead
		return h, r.Scan(&h.issue, &h.repo, &h.number, &h.sha, &h.state)
	})
	if err != nil {
		t.Fatal(err)
	}
	byIssue := map[string]cloneHead{}
	byRepo := map[string]int{}
	byState := map[string]int{}
	for _, h := range heads {
		byIssue[h.issue] = h
		byRepo[h.repo]++
		byState[h.state]++
		if h.sha == githubfake.HeadSHA(h.repo, h.number) {
			t.Errorf("clone head %s#%d is at githubfake.HeadSHA, which marks a replica head", h.repo, h.number)
		}
	}
	if len(byIssue) != prHeadsSourceIssues || byIssue["PRH-11"] != (cloneHead{}) {
		t.Errorf("clone heads are on %d issues (PRH-11's: %+v), want one on each of PRH-1 to PRH-10 and none on a replica issue", len(byIssue), byIssue["PRH-11"])
	}
	if byRepo["acme/widgets"] != 5 || byRepo["acme/gears"] != 5 || byIssue["PRH-1"].repo != "acme/widgets" || byIssue["PRH-2"].repo != "acme/gears" {
		t.Errorf("clone heads by repository %v (PRH-1 in %s, PRH-2 in %s), want 5 each, in turn from acme/widgets", byRepo, byIssue["PRH-1"].repo, byIssue["PRH-2"].repo)
	}
	if byState["open"] != 6 || byState["merged"] != 3 || byState["closed"] != 1 || byIssue["PRH-10"].state != "closed" || byIssue["PRH-7"].state != "merged" {
		t.Errorf("clone heads by state %v (PRH-7 %s, PRH-10 %s), want 6 open, 3 merged (PRH-7 to PRH-9) and 1 closed (PRH-10)", byState, byIssue["PRH-7"].state, byIssue["PRH-10"].state)
	}

	seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
	if err != nil {
		t.Fatalf("replica seed: %v", err)
	}
	if seeded.Written != prHeadsSourceIssues || len(seeded.Heads) != prHeadsSourceIssues*multiple {
		t.Errorf("the replica seed wrote %d and lists %d heads, want %d and %d", seeded.Written, len(seeded.Heads), prHeadsSourceIssues, prHeadsSourceIssues*multiple)
	}
	if got := readPRHeadShares(t, tx); got.issuesWithOpenOrMerged != 9*multiple {
		t.Errorf("%d issues hold an open or merged head, want %d", got.issuesWithOpenOrMerged, 9*multiple)
	}
	if again, err := writeSeedCloneHeads(ctx, tx, spans, repos); err != nil || again != 0 {
		t.Errorf("clone heads on a copy that holds heads: wrote %d (%v), want 0", again, err)
	}
}

// A copy holds no delivery settings where its source holds none, as a seed and production do, so
// loadgen pr-heads -delivery-settings, for a run that publishes merges, gives it settings:
// theorem-labs/agent-infra as the deploy repository, which a seed's -seed-repos must name so that
// the merges driver finds open heads of it, its deploy workflow, production job and pull requests'
// checks, and the authors of its merges of the mix's named day, written as pr-heads, by which the
// driver tells them from the copy's own. A seed's -seed-repos without that repository is refused
// before anything is written, a run without the flag gives no settings, and a copy that holds
// settings keeps them.
func TestPRHeadsGivesACopyWithNoDeliverySettingsThoseOfARepositoryItsHeadsAreIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writePRHeadsIssues(t, tx, 2)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pg := writeSecretFile(t, dir, "pg-url", []byte(isolatedTestDatabaseURL(t, ctx, database)))
	out := filepath.Join(dir, "seeded-heads.json")
	prHeads := func(source, repos string, flags ...string) error {
		t.Helper()
		rec := &copyRecord{Schema: copySchema, Multiple: 2, ProjectSpans: []copyProjectSpan{{Project: "PRH", Issues: prHeadsSourceIssues}}, Source: copySource{Kind: source}}
		if err := writeCopyRecordFile(dir, rec); err != nil {
			t.Fatal(err)
		}
		return runPRHeads(append([]string{"-pg-file", pg, "-copy", filepath.Join(dir, copyRecordFile), "-out", out, "-seed-repos", repos}, flags...))
	}
	held := func() int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pull_request_heads`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	noSettings := func(what string) {
		t.Helper()
		if settings, err := delivery.GetSettings(ctx, database.Pool); !errors.Is(err, delivery.ErrNoSettings) {
			t.Errorf("%s left the copy the delivery settings %+v (%v), want none", what, settings, err)
		}
	}
	want := delivery.DeliverySettings{DeployRepo: "theorem-labs/agent-infra", DeployWorkflowPath: ".github/workflows/envoy.yaml",
		ProductionJobNames: []string{"dispatch"}, PRChecksWorkflowPath: ".github/workflows/pull-request.yaml",
		PopulationAuthors: []string{"legion-implementer[bot]", "sjawhar-agent[bot]", "theorem-labs-main-push[bot]", "legion-reviewer[bot]"}}
	given := func(what string) delivery.DeliverySettings {
		t.Helper()
		settings, err := delivery.GetSettings(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s gave the copy no delivery settings: %v", what, err)
		}
		if settings.DeployRepo != want.DeployRepo || settings.DeployWorkflowPath != want.DeployWorkflowPath || settings.PRChecksWorkflowPath != want.PRChecksWorkflowPath ||
			!slices.Equal(settings.ProductionJobNames, want.ProductionJobNames) || !slices.Equal(settings.PopulationAuthors, want.PopulationAuthors) {
			t.Errorf("%s gave the copy the delivery settings %+v, want %+v", what, settings, want)
		}
		if settings.UpdatedBy.Kind != "system" || settings.UpdatedBy.ID != "loadgen-pr-heads" {
			t.Errorf("%s wrote the delivery settings as %+v, want system loadgen-pr-heads, by which the merges driver tells them given", what, settings.UpdatedBy)
		}
		return settings
	}
	const repos = "cybermonklabs/legion,theorem-labs/agent-infra"

	if err := prHeads(copySourceSeed, "cybermonklabs/legion,acme/widgets", "-delivery-settings"); err == nil || !strings.Contains(err.Error(), "theorem-labs/agent-infra") {
		t.Errorf("pr-heads -delivery-settings on a seed's copy whose -seed-repos names no theorem-labs/agent-infra answered %v, want a refusal naming it", err)
	}
	if n := held(); n != 0 {
		t.Errorf("the refused pr-heads wrote %d heads, want none", n)
	}
	noSettings("the refused pr-heads")

	if err := prHeads(copySourceSeed, repos); err != nil {
		t.Fatalf("pr-heads on a seed's copy: %v", err)
	}
	noSettings("pr-heads with no -delivery-settings")
	if err := prHeads(copySourceSeed, repos, "-delivery-settings"); err != nil {
		t.Fatalf("pr-heads -delivery-settings on a seed's copy: %v", err)
	}
	settings := given("pr-heads -delivery-settings on a seed's copy")
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var seeded seededHeads
	if err := json.Unmarshal(b, &seeded); err != nil {
		t.Fatal(err)
	}
	if open := openHeadsOf(seeded.Heads, settings.DeployRepo); len(open) == 0 {
		t.Errorf("seeded-heads.json lists no open head of %s, the deploy repository: %+v", settings.DeployRepo, seeded.Heads)
	}

	if _, err := database.Pool.Exec(ctx, `delete from delivery_settings`); err != nil {
		t.Fatal(err)
	}
	if err := prHeads(copySourceDump, repos, "-delivery-settings"); err != nil {
		t.Fatalf("pr-heads -delivery-settings on a copy of production: %v", err)
	}
	given("pr-heads -delivery-settings on a copy of production that holds none")

	kept := delivery.DeliverySettings{DeployRepo: "cybermonklabs/legion", DeployWorkflowPath: ".github/workflows/release.yaml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/ci.yaml", PopulationAuthors: []string{"alice"}}
	if _, err := delivery.PutSettings(ctx, database.Pool, kept, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := prHeads(copySourceDump, repos, "-delivery-settings"); err != nil {
		t.Fatalf("pr-heads -delivery-settings on a copy that holds delivery settings: %v", err)
	}
	if settings, err := delivery.GetSettings(ctx, database.Pool); err != nil || settings.DeployRepo != kept.DeployRepo || !slices.Equal(settings.PopulationAuthors, kept.PopulationAuthors) {
		t.Errorf("pr-heads -delivery-settings on a copy that holds delivery settings left %+v (%v), want the settings it held, %+v", settings, err, kept)
	}
}
