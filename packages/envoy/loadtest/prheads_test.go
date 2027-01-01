//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const prHeadsSourceIssues = 10

const prHeadsFixtureLargest = `case lower(h.repo) when 'acme/widgets' then 140 else 12 end`

const prHeadsPlaced = `select h.*, h.number > ` + prHeadsFixtureLargest + ` as replica,
	row_number() over (partition by lower(h.repo), h.number > ` + prHeadsFixtureLargest + ` order by h.number) as place
	from pull_request_heads h`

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

func TestTheHeadSeedRemapsCommitKeysWithoutReusingReadInputs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsFixture(t, tx, 2)
	for _, stmt := range []string{
		`update pull_request_heads set commit_keys_head = head_sha, commit_keys_base = base_ref,
			commit_keys = '{PRH-1,PRH-3,PRH-99,OTHER-1,PRH-1,PRH-5}', commit_trailer_keys = '{PRH-3,PRH-1}',
			commit_keys_version = 1, read_inputs_digest = repeat('a', 64) where repo = 'acme/widgets' and number = 101`,
		`update pull_request_heads set commit_keys_head = repeat('f', 40), commit_keys_base = 'old-main',
			commit_keys = '{}', commit_trailer_keys = null, commit_keys_version = 0, read_inputs_digest = ''
			where repo = 'acme/widgets' and number = 102`,
		`update issues set key = 'PRH-500', number = 500 where key = 'PRH-5'`,
		`update pull_request_heads set commit_keys_head = head_sha, commit_keys_base = base_ref,
			commit_keys = '{}', commit_trailer_keys = '{}', commit_keys_version = 1, read_inputs_digest = repeat('b', 64)
			where issue_key is null`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	before := map[string]string{}
	rows, err := tx.Query(ctx, `select h.repo || '#' || h.number, to_jsonb(h)::text from pull_request_heads h`)
	if err != nil {
		t.Fatal(err)
	}
	var ref, raw string
	if _, err := pgx.ForEachRow(rows, []any{&ref, &raw}, func() error {
		before[ref] = raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 2, sample)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if seeded.Written != 7 {
		t.Fatalf("the seed wrote %d replica heads, want 7", seeded.Written)
	}
	check := func() {
		t.Helper()
		var joined, current, stale, missing, noInputs, unattributed int
		if err := tx.QueryRow(ctx, `with placed as (`+prHeadsPlaced+`)
			select count(*),
				count(*) filter (where s.repo = 'acme/widgets' and s.number = 101 and r.commit_keys_head = r.head_sha
					and r.commit_keys_base = r.base_ref and r.commit_keys = '{PRH-11,PRH-13,PRH-99,OTHER-1,PRH-11,PRH-5}'
					and r.commit_trailer_keys = '{PRH-13,PRH-11}' and r.commit_keys_version = 1 and r.read_inputs_digest = ''),
				count(*) filter (where s.repo = 'acme/widgets' and s.number = 102 and r.commit_keys_head = repeat('f', 40)
					and r.commit_keys_head <> r.head_sha and r.commit_keys_base = 'old-main' and r.commit_keys_base <> r.base_ref
					and r.commit_keys = '{}' and r.commit_trailer_keys is null and r.commit_keys_version = 0 and r.read_inputs_digest = ''),
				count(*) filter (where s.repo = 'acme/gears' and r.commit_keys_head is null and r.commit_keys_base is null
					and r.commit_keys is null and r.commit_trailer_keys is null and r.commit_keys_version is null and r.read_inputs_digest is null),
				count(*) filter (where r.read_inputs_digest = ''),
				count(*) filter (where s.issue_key is null and r.issue_key is null and r.commit_keys_head = r.head_sha
					and r.commit_keys_base = r.base_ref and r.commit_keys = '{}' and r.commit_trailer_keys = '{}')
			from placed s join placed r on r.repo = s.repo and r.place = s.place and r.replica
			where not s.replica
		`).Scan(&joined, &current, &stale, &missing, &noInputs, &unattributed); err != nil {
			t.Fatal(err)
		}
		if joined != 7 || current != 1 || stale != 1 || missing != 3 || noInputs != 3 || unattributed != 1 {
			t.Errorf("replica heads: joined %d, current keys %d, stale keys %d, NULL inputs %d, no-input stamps %d, unattributed %d; want 7, 1, 1, 3, 3, 1",
				joined, current, stale, missing, noInputs, unattributed)
		}
		rows, err := tx.Query(ctx, `select h.repo || '#' || h.number, to_jsonb(h)::text from pull_request_heads h where h.number <= `+prHeadsFixtureLargest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pgx.ForEachRow(rows, []any{&ref, &raw}, func() error {
			if raw != before[ref] {
				t.Errorf("the seed changed source %s:\nbefore %s\nafter %s", ref, before[ref], raw)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check()
	again, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 2, sample)
	if err != nil || again.Written != 0 {
		t.Fatalf("a second seed wrote %d heads (%v), want none", again.Written, err)
	}
	check()
}

func TestTheHeadSeedKeepsEachReplicaOnItsSourcesBranchAndRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsFixture(t, tx, 2)
	for _, stmt := range []string{
		`update pull_request_heads set head_ref = 'PRH-4' where repo = 'acme/widgets' and number = 140`,
		`update pull_request_heads set head_ref = 'legion/PRH-2-p1' where repo = 'acme/widgets' and number = 102`,
		`insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
			select repo, number, head_sha, '', false from pull_request_heads where repo = 'acme/widgets' and number = 101`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	if seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 2, sample); err != nil || seeded.Written != 7 {
		t.Fatalf("the seed wrote %d replica heads (%v), want 7", seeded.Written, err)
	}
	want := map[string]struct {
		ref    string
		inRepo bool
	}{
		"acme/gears#7": {"branch-7", true}, "acme/gears#9": {"branch-9", true}, "acme/gears#12": {"branch-12", true},
		"acme/widgets#90": {"branch-90", true}, "acme/widgets#101": {"branch-101", false},
		"acme/widgets#102": {"legion/PRH-2-p1", true}, "acme/widgets#140": {"PRH-14", true},
	}
	rows, err := tx.Query(ctx, `with placed as (`+prHeadsPlaced+`)
		select s.repo || '#' || s.number, pull_request_head_in_repo(s.repo, s.number), r.repo || '#' || r.number, r.head_ref,
			pull_request_head_in_repo(r.repo, r.number)
		from placed s join placed r on r.repo = s.repo and r.place = s.place and r.replica
		where not s.replica`)
	if err != nil {
		t.Fatal(err)
	}
	var source, replica, ref string
	var sourceInRepo, replicaInRepo bool
	paired := 0
	if _, err := pgx.ForEachRow(rows, []any{&source, &sourceInRepo, &replica, &ref, &replicaInRepo}, func() error {
		paired++
		held, ok := want[source]
		if !ok || sourceInRepo != held.inRepo || ref != held.ref || replicaInRepo != held.inRepo {
			t.Errorf("source %s (in its repository: %v) has the replica %s on %q (in its repository: %v), want one on %q in its repository: %v",
				source, sourceInRepo, replica, ref, replicaInRepo, held.ref, held.inRepo)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if paired != len(want) {
		t.Errorf("%d source heads have a replica, want %d", paired, len(want))
	}
}

// TestTheHeadSeedNumbersARepositoryOnceForEachSpelling writes the clone heads of a seed in one
// repository that -seed-repos names in two spellings. Then it seeds three replicas of two pull
// requests of that repository, 5 written as Acme/Cogs and 7 as acme/cogs. The server holds one row
// for a pull request whatever the case of its repository, so no head takes a number of the other
// spelling.
func TestTheHeadSeedNumbersARepositoryOnceForEachSpelling(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsIssues(t, tx, 4)
	numbers := func(tx pgx.Tx) (held []int32) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select array_agg(number order by number) from pull_request_heads where lower(repo) = 'acme/cogs'`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}

	clones, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if written, err := writeSeedCloneHeads(ctx, clones, []copyProjectSpan{{Project: "PRH", Issues: 4}}, []string{"Acme/Cogs", "acme/cogs"}); err != nil || written != 4 {
		t.Fatalf("the seed's copy got %d clone heads (%v), want 4", written, err)
	}
	if got, want := numbers(clones), []int32{1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Errorf("the repository's clone heads are %v, want %v", got, want)
	}
	if err := clones.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title, url) values
		('Acme/Cogs', 5, repeat('5', 40), 'five', 'main', 'open', 'PRH-1', 'Five', 'https://github.com/Acme/Cogs/pull/5'),
		('acme/cogs', 7, repeat('7', 40), 'seven', 'main', 'open', 'PRH-2', 'Seven', 'https://github.com/acme/cogs/pull/7')`); err != nil {
		t.Fatal(err)
	}
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	if seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 4, sample); err != nil || seeded.Written != 6 {
		t.Fatalf("the seed wrote %d replica heads (%v), want 6", seeded.Written, err)
	}
	if got, want := numbers(tx), []int32{5, 7, 8, 9, 10, 11, 12, 13}; !slices.Equal(got, want) {
		t.Errorf("the repository's pull requests are %v, want %v", got, want)
	}
}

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
	var noInputs, commitInputs, bases int
	if err := tx.QueryRow(ctx, `
		select count(*) filter (where read_inputs_digest = ''),
			count(*) filter (where commit_keys_head is not null or commit_keys_base is not null or commit_keys is not null
				or commit_trailer_keys is not null or commit_keys_version is not null),
			count(*) filter (where base_sha <> '' and base_sha_head = head_sha and base_sha_ref = base_ref
				and base_sha_event_at is not distinct from event_at and not base_sha_unordered)
		from pull_request_heads`).Scan(&noInputs, &commitInputs, &bases); err != nil {
		t.Fatal(err)
	}
	if bases != prHeadsSourceIssues*multiple {
		t.Errorf("%d heads hold the base commit read at their own head, want all %d", bases, prHeadsSourceIssues*multiple)
	}
	if noInputs != prHeadsSourceIssues*multiple || commitInputs != 0 {
		t.Errorf("the seed holds %d no-input stamps and %d invented commit inputs, want %d stamps and no commit inputs", noInputs, commitInputs, prHeadsSourceIssues*multiple)
	}
	var unread, below int64
	if err := tx.QueryRow(ctx, `select count(*) from pull_request_heads where checked_at is null`).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, deliveryHeadsBelowTheRule).Scan(&below); err != nil {
		t.Fatal(err)
	}
	if unread != 0 || below != 0 {
		t.Errorf("the delivery reconcile owes %d unread clone heads and %d below this build's attribution rule, want none: each is a head a read attributed", unread, below)
	}
	if again, err := writeSeedCloneHeads(ctx, tx, spans, repos); err != nil || again != 0 {
		t.Errorf("clone heads on a copy that holds heads: wrote %d (%v), want 0", again, err)
	}
}

// Dispatch's merge window reads every open head of the copy from the GitHub fake, and each keeps the
// issue the copy holds for it, on the clone and on its replica: a head that lost it would leave that
// issue's checks and the subscribed pull requests.
func TestAHeadKeepsItsIssueWhenDispatchReadsItFromTheFake(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	const multiple = 2
	ctx := t.Context()
	repos := []string{"acme/widgets", "acme/gears"}
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsIssues(t, tx, multiple)
	if _, err := writeSeedCloneHeads(ctx, tx, []copyProjectSpan{{Project: "PRH", Issues: prHeadsSourceIssues}}, repos); err != nil {
		t.Fatal(err)
	}
	if _, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample); err != nil {
		t.Fatal(err)
	}
	if err := placeSeedIssues(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	heads, err := githubfake.ReadHeads(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	fake, err := githubfake.New(githubfake.Options{Repositories: repos, Latency: githubfake.LatencyNone, Heads: heads})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.prheads", PEM: pemText}, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	window := delivery.NewWindowReconcile(database.Pool, client, cievents.StoreReader{Queryer: database.Pool}, repos, slog.New(slog.DiscardHandler)).
		WithHeads(delivery.NewAttributor(), nil).WithEveryPullRequest(repos)
	if err := window.Pass(ctx); err != nil {
		t.Fatalf("the merge window's pass over the fake: %v", err)
	}
	var open, read int
	var lost []string
	if err := database.Pool.QueryRow(ctx, `select count(*), count(facts_at),
			coalesce(array_agg(repo || '#' || number || ' ' || title order by repo, number) filter (where issue_key is null), '{}')
		from pull_request_heads where state = 'open'`).Scan(&open, &read, &lost); err != nil {
		t.Fatal(err)
	}
	if open != 6*multiple || read != open {
		t.Fatalf("UNKNOWN: the window read %d of the %d open heads; want all %d", read, open, 6*multiple)
	}
	if len(lost) > 0 {
		t.Errorf("%d of %d open heads lost their issue to the fake's answer: %v", len(lost), open, lost)
	}
}

// A delivery of the sender or of the merges driver leaves the pull request it names the issue, the
// ids and the attribution rule that the copy holds for it, and Dispatch reads neither the pull
// request's commits for it nor, later, the pull request. Without the ids the row loses its own and
// owes a read; with the ids and a title that names no issue it loses its issue. The seed gives a
// clone its source's pull request id, by which its issue's copied reports find it, but an id of its
// own where a task binds the source: Dispatch finds a binding by the id, and it is the source's.
func TestADeliveryLeavesAPullRequestItsIssueAndItsIDs(t *testing.T) {
	t.Parallel()
	const repo, repositoryID = "acme/widgets", int64(4_111_222_333)
	const sources, unidentified = 9, 9
	bound := []int{7, 8}
	sourceID := func(number int) int64 { return 2_900_000_000 + int64(number) }
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := openBackgroundCopy(t)
	tx, err := c.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsIssues(t, tx, 2)
	for _, write := range []struct {
		statement string
		args      []any
	}{
		{`update issues set repo = $1 where project_key = 'PRH'`, []any{repo}},
		{`insert into project_repository_ids (project, repo, repository_id, recorded_at) values ('PRH', $1, $2, now() - interval '1 day')`, []any{repo, repositoryID}},
		{`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
				attribution_rule, read_inputs_digest, title, url, event_at, checked_at, facts_at, base_sha, base_sha_head, base_sha_ref, base_sha_event_at,
				pull_repository_id, pull_request_id)
			select $1::text, g, repeat(g::text, 40), 'branch-' || g, 'main', 'open', 'PRH-' || g,
				case when g = any($2::int[]) then 'task_binding' else 'title_body' end, true, $3::int, '', 'PRH-' || g || ': Pull request ' || g,
				'https://github.com/' || $1::text || '/pull/' || g, now() - interval '1 day', now(), now(),
				repeat('a', 40), repeat(g::text, 40), 'main', now() - interval '1 day',
				case when g <> $4::int then $5::bigint end, case when g <> $4::int then $6::bigint + g end
			from generate_series(1, $7::int) g`,
			[]any{repo, bound, delivery.AttributionRuleVersion, unidentified, repositoryID, sourceID(0), sources}},
		{`insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			select $1::text, g, 'PRH-' || g, 'produce' from unnest($2::int[]) g`, []any{repo, bound}},
	} {
		if _, err := tx.Exec(ctx, write.statement, write.args...); err != nil {
			t.Fatalf("%s: %v", write.statement, err)
		}
	}
	seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 2, sample)
	if err != nil || seeded.Written != sources {
		t.Fatalf("the seed wrote %d replica heads (%v), want %d", seeded.Written, err, sources)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	listed := map[int]prHead{}
	for _, h := range seeded.Heads {
		source := h.Number
		if h.Seeded {
			source -= sources
		}
		want := sourceID(source)
		switch {
		case source == unidentified:
			want = 0
		case h.Seeded && slices.Contains(bound, source):
			want = githubfake.PullRequestID(repo, h.Number)
		}
		if h.RepositoryID != repositoryID || h.PullRequestID != want {
			t.Errorf("the seed lists #%d of the source #%d with the ids %d and %d, want %d and %d", h.Number, source, h.RepositoryID, h.PullRequestID, repositoryID, want)
		}
		listed[h.Number] = h
	}
	heads, err := githubfake.ReadHeads(ctx, c.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range heads {
		if h.PullRequestID != listed[h.Number].PullRequestID {
			t.Errorf("the row of #%d holds the pull request id %d, and the seed lists %d", h.Number, h.PullRequestID, listed[h.Number].PullRequestID)
		}
	}
	replica := func(source int) int { return source + sources }
	shared := listed[replica(8)]
	shared.PullRequestID = sourceID(8)
	listed[shared.Number] = shared
	c.exec(t, `update pull_request_heads set pull_request_id = $2 where number = $1`, shared.Number, shared.PullRequestID)

	fake, err := githubfake.New(githubfake.Options{Repositories: []string{repo}, Latency: githubfake.LatencyNone, Heads: heads})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	_, pemText := githubtest.Key(t)
	app, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.prheads", PEM: pemText}, github.URL)
	if err != nil {
		t.Fatal(err)
	}
	callers, err := c.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	intakes, cancel := context.WithCancel(ctx)
	stop, err := delivery.StartIntakes(intakes, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) {
			return bus.Connect([]string{c.natsURL}, bus.WithName(name))
		},
		Pool:       c.database.Pool,
		Leases:     leases,
		GitHub:     app,
		Broker:     events.NewBroker(),
		Attributor: delivery.NewAttributor(),
	}, delivery.WithShortTestHolds(true))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitDeliveryIntakeIdle(t, c, 0)

	type outcome struct {
		Issue                       string
		RepositoryID, PullRequestID int64
		KeepsRule, ReadLater        bool
		CommitReads                 int
	}
	const commitsClass = "GET /repos/{owner}/{repo}/pulls/{number}/commits"
	commitReads := func() int {
		total := 0
		for _, n := range fake.Counts().Requests[commitsClass] {
			total += n
		}
		return total
	}
	readLater := func(number int) bool {
		t.Helper()
		stale, err := delivery.ListStalePullRequestHeads(ctx, c.database.Pool, delivery.PullRequestHeadBatch)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(stale, func(h delivery.PullRequestHead) bool { return h.Number == number })
	}
	asSent := func(map[string]string) {}
	withoutIDs := func(payload map[string]string) {
		delete(payload, "pull_repository_id")
		delete(payload, "pull_request_id")
	}
	oldTitle := func(payload map[string]string) { payload["title"] = "loadgen pull request" }
	for n, tc := range []struct {
		name   string
		number int
		merge  bool
		change func(payload map[string]string)
		want   outcome
	}{
		{"the sender's", 1, false, asSent, outcome{"PRH-1", repositoryID, sourceID(1), true, false, 0}},
		{"the sender's without the ids", 2, false, withoutIDs, outcome{"PRH-2", 0, 0, false, true, 1}},
		{"the sender's with the old title", 3, false, oldTitle, outcome{"", repositoryID, sourceID(3), false, false, 1}},
		{"the merges driver's", 4, true, asSent, outcome{"PRH-4", repositoryID, sourceID(4), true, false, 0}},
		{"the merges driver's without the ids", 5, true, withoutIDs, outcome{"PRH-5", 0, 0, false, true, 0}},
		{"the merges driver's with the old title", 6, true, oldTitle, outcome{"", repositoryID, sourceID(6), false, false, 1}},
		{"the sender's of the clone of a bound pull request", replica(7), false, asSent,
			outcome{"PRH-17", repositoryID, githubfake.PullRequestID(repo, replica(7)), true, false, 0}},
		{"the sender's of such a clone with its source's id", replica(8), false, asSent, outcome{"PRH-8", repositoryID, sourceID(8), true, false, 0}},
	} {
		if readLater(tc.number) {
			t.Fatalf("#%d is due a read before %s delivery", tc.number, tc.name)
		}
		var envelope contracts.Envelope
		if tc.merge {
			envelope = mergeEnvelopes(mergeOf{head: listed[tc.number], author: "alice", workflowPath: ".github/workflows/deploy.yml", at: time.Now(), n: n, run: 1})[0].envelope
		} else {
			draw := webhookDraw{event: "pull_request", action: "synchronize", head: listed[tc.number], at: time.Now(), run: 1, seq: int64(n)}
			sent, err := json.Marshal(webhookBodies[draw.event](draw))
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(sent, &body); err != nil {
				t.Fatal(err)
			}
			published := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: draw.event, Delivery: draw.guid(), Body: body, EventID: draw.guid(), TraceID: draw.guid()}, "@legion")
			if len(published) != 1 {
				t.Fatalf("the listener publishes %d envelopes of %s delivery, want 1", len(published), tc.name)
			}
			envelope = published[0]
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		tc.change(payload)
		changed, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		envelope.Payload = string(changed)
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		before := commitReads()
		ack, err := c.js.Publish(envelope.Topic, data)
		if err != nil {
			t.Fatal(err)
		}
		awaitDeliveryIntakeIdle(t, c, ack.Sequence)
		got := outcome{ReadLater: readLater(tc.number), CommitReads: commitReads() - before}
		if err := c.database.Pool.QueryRow(ctx, `select coalesce(issue_key, ''), coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0), attribution_rule = $2
			from pull_request_heads where number = $1 and event_at > now() - interval '1 hour'`, tc.number, delivery.AttributionRuleVersion).
			Scan(&got.Issue, &got.RepositoryID, &got.PullRequestID, &got.KeepsRule); err != nil {
			t.Fatalf("read #%d after %s delivery: %v", tc.number, tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s delivery left #%d %+v, want %+v", tc.name, tc.number, got, tc.want)
		}
	}
}

func TestTheHeadSeedAcceptsOlderSchemas(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []struct{ name, older string }{
		{"before read inputs", `alter table pull_request_heads drop column commit_keys_head, drop column commit_keys_base,
			drop column commit_keys, drop column commit_trailer_keys, drop column commit_keys_version, drop column read_inputs_digest`},
		{"before base commits", `drop trigger pull_request_heads_base_observation on pull_request_heads;
			alter table pull_request_heads drop column base_sha, drop column base_sha_head, drop column base_sha_ref,
				drop column base_sha_event_at, drop column base_sha_unordered`},
	} {
		t.Run(schema.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := tx.Exec(ctx, schema.older); err != nil {
				t.Fatal(err)
			}
			writePRHeadsIssues(t, tx, 2)
			written, err := writeSeedCloneHeads(ctx, tx, []copyProjectSpan{{Project: "PRH", Issues: prHeadsSourceIssues}}, []string{"acme/widgets"})
			if err != nil || written != prHeadsSourceIssues {
				t.Fatalf("clone heads: wrote %d (%v), want %d", written, err, prHeadsSourceIssues)
			}
			seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 2, sample)
			if err != nil || seeded.Written != prHeadsSourceIssues || len(seeded.Heads) != 2*prHeadsSourceIssues {
				t.Fatalf("replica heads: %+v (%v), want %d written and %d listed", seeded, err, prHeadsSourceIssues, 2*prHeadsSourceIssues)
			}
			again, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 2, sample)
			if err != nil || again.Written != 0 {
				t.Errorf("a second seed wrote %d heads (%v), want none", again.Written, err)
			}
		})
	}
}

// pr-heads names a wrong entry of -seed-repos by its place, not by its text.
func TestTheHeadSeedRefusesAWrongRepositoryByItsPlace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pg, record := filepath.Join(dir, "pg-url"), filepath.Join(dir, copyRecordFile)
	if err := os.WriteFile(pg, []byte("postgres://127.0.0.1:1/none"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeIndentedJSON(record, copyRecord{Schema: copySchema, Multiple: 2, ProjectSpans: []copyProjectSpan{{Project: "ROW", Issues: 2}}}); err != nil {
		t.Fatal(err)
	}
	err := runPRHeads([]string{"-pg-file", pg, "-copy", record, "-out", filepath.Join(dir, "seeded-heads.json"), "-seed-repos", "acme/widgets,plover"})
	if err == nil || !strings.Contains(err.Error(), "-seed-repos: entry 2 is not owner/name") || strings.Contains(err.Error(), "plover") {
		t.Errorf("-seed-repos with a second entry without an owner answered %v, want the entry's number alone", err)
	}
}
