package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const targetRepository = "acme/widgets"

const heldTargetsAndSource = `coalesce((to_jsonb(held) -> 'target_project_keys')::text, 'no target_project_keys')
	|| ' from ' || jsonb_build_array(to_jsonb(held)->'project_key', to_jsonb(held)->'owner', to_jsonb(held)->'parties')::text`

func requireTargetsAlone(t *testing.T, ctx context.Context, pool *store.Pool, what, table, where, want string, args ...any) {
	t.Helper()
	var held string
	if err := pool.QueryRow(ctx, `select `+heldTargetsAndSource+` from `+table+` held where `+where, args...).Scan(&held); err != nil {
		t.Fatalf("read the protection of %s: %v", what, err)
	}
	if want += " from [null, null, null]"; held != want {
		t.Errorf("%s holds the targets %s, want %s", what, held, want)
	}
}

func seedIssueOf(t *testing.T, ctx context.Context, pool *store.Pool, project string) string {
	t.Helper()
	seedProject(t, ctx, pool, project)
	seedIssue(t, ctx, pool, project+"-1", project, 1)
	return project + "-1"
}

func attributePullRequest(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) string {
	t.Helper()
	head := fmt.Sprintf("%040x", number)
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: targetRepository, Number: number, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: "title_body", AttributionReason: issue + " mentioned in the title", AttributionComplete: true,
		Title: issue + ": the work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", targetRepository, number),
	}); err != nil {
		t.Fatalf("attribute pull request %d to %s: %v", number, issue, err)
	}
	return head
}

func TestATupleOfASessionWithNoNodeFollowsTheSession(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name     string
		complete bool
		source   string
	}{
		{"production history is unknown", false, `[null, "session:nodeless-holder", []]`},
		{"history is complete before first use", true, `[null, "session:nodeless-holder", ["person:carol"]]`},
	} {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := store.OpenLatestMigratedTestStore(t).Pool
			seedProject(t, ctx, pool, "HOLDER")
			execSQL(t, ctx, pool, "clear the session history fixture cutoff", `delete from public.session_history_complete`)
			var recorded int
			if err := pool.QueryRow(ctx, `select count(*) from public.session_history_complete`).Scan(&recorded); err != nil || recorded != 0 {
				t.Fatalf("the cleared history gate holds %d cutoffs, want none: %v", recorded, err)
			}
			if history.complete {
				execSQL(t, ctx, pool, "record complete history before the session's first use",
					`insert into public.session_history_complete (complete_from) values ('-infinity')`)
			}
			const session, role = "nodeless-holder", "release-keeper"
			if _, err := store.RecordSessionUse(ctx, pool, store.SessionUse{Session: session, Person: "carol"}); err != nil {
				t.Fatal(err)
			}
			var complete bool
			if err := pool.QueryRow(ctx, `select exists (
				select from public.session_history_complete h join public.agent_sessions s on s.first_at >= h.complete_from
				where s.id = $1 and s.person = 'carol' and not s.seen_before
			)`, session).Scan(&complete); err != nil || complete != history.complete {
				t.Fatalf("the session's recorded first use has complete history=%t, want %t: %v", complete, history.complete, err)
			}

			at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
			outbox := model.Actor{Kind: "system", ID: "dispatch-outbox"}
			carol := model.Actor{Kind: "user", ID: "carol", Act: &model.ActorAct{Session: session}}
			nodes, tuples, named := graphstore.AuthorFacts(graphstore.KindComment, uuid.NewString(), carol, at, 1)
			if !named {
				t.Fatal("a comment by carol through the session names no author")
			}
			nodes, claims := graphstore.RoleFacts(nodes, nil, role, outbox, at, 2)
			claims = append(claims, graphstore.Claim{
				FromKind: graphstore.KindSession, FromID: session, Kind: graphstore.TuplePartOf,
				ToKind: graphstore.KindRole, ToID: role, At: at, Who: outbox, SourceEvent: 2,
			})
			arms, params, err := graphstore.WriteArms(ctx, 1, nodes, tuples, claims)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, "with "+arms+" select 1", params...); err != nil {
				t.Fatalf("write the session's tuples: %v", err)
			}

			requireSource := func(source string) {
				t.Helper()
				var sessionNodes int
				if err := pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = 'session'`).Scan(&sessionNodes); err != nil || sessionNodes != 0 {
					t.Fatalf("the session has %d nodes, want none: %v", sessionNodes, err)
				}
				rows, err := pool.Query(ctx, `
					select kind || ' ' || jsonb_build_array(project_key, owner, parties)::text
					from graph_tuples where from_kind = 'session' and from_id = $1 order by kind
				`, session)
				if err != nil {
					t.Fatal(err)
				}
				held, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				if want := []string{"alias_of " + source, "part_of " + source}; !slices.Equal(held, want) {
					t.Errorf("the session's tuples hold the sources %q, want %q", held, want)
				}
			}
			requireSource(history.source)

			settled, err := store.RecordSessionUse(ctx, pool, store.SessionUse{Session: session, Project: "HOLDER", Projects: []string{"HOLDER"}, Broker: true})
			if err != nil || !settled {
				t.Fatalf("place the session in its project: settled=%t: %v", settled, err)
			}
			requireSource(`["HOLDER", null, null]`)
		})
	}
}

func TestAFactsChangeIsHeldToItsIssueAndItsRecordedProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	issue := seedIssueOf(t, ctx, pool, "HOME")
	seedProject(t, ctx, pool, "FILER")
	at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	if _, err := legionfacts.WriteProject(ctx, pool, legionfacts.ProjectWrite{Project: "HOME", Whole: true, Rows: []legionfacts.Row{{
		Project: "HOME", Issue: issue, ClosedFacts: metrics.ClosedFacts{IssueFacts: metrics.IssueFacts{OpenedAt: at}},
	}}}); err != nil {
		t.Fatalf("write the issue's facts: %v", err)
	}
	for _, project := range []string{"FILER", "HOME"} {
		if err := legionfacts.WriteFilings(ctx, pool, legionfacts.FilingsWrite{Project: project, Filings: []legionfacts.Filing{{
			Project:     project,
			IssueFiling: metrics.IssueFiling{FiledIssue: metrics.FiledIssue{Key: issue, At: at, Filer: "implementer", Class: metrics.ClassOutOfTree}},
		}}}); err != nil {
			t.Fatalf("write the filing of a session of %s: %v", project, err)
		}
	}
	if _, err := delivery.DrainPending(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
		Repo: targetRepository, Number: 7, Title: issue + ": the work", URL: "https://github.com/acme/widgets/pull/7", Author: "alice", IssueKey: &issue,
		Attribution: &delivery.AttributionInputs{
			TitleOnlyKeys: attributiontext.Keys(issue + ": the work"),
			TitleKeys:     attributiontext.Keys(issue + ": the work"),
			CommitKeys:    attributiontext.Keys("Complete commit without an issue key"), HeadRepo: new(targetRepository),
		},
	}); err != nil {
		t.Fatal(err)
	}

	rows, err := pool.Query(ctx, `select concat_ws(' ', held.kind, held.repo, held.ref, `+heldTargetsAndSource+`) from delivery_changes held order by held.seq`)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{
		`issue_facts HOME HOME-1 ["HOME"] from [null, null, null]`,
		`issue_filings FILER HOME-1 ["FILER", "HOME"] from [null, null, null]`,
		`issue_filings FILER HOME-1 ["FILER", "HOME"] from [null, null, null]`,
		`issue_filings HOME HOME-1 ["HOME"] from [null, null, null]`,
		`pull_request acme/widgets 7 ["HOME"] from [null, null, null]`,
	}; !slices.Equal(held, want) {
		t.Errorf("the logged changes hold\n%q\nwant\n%q", held, want)
	}
}

func TestATreeCheckIsHeldToThePullRequestOfItsOwnNumber(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	attributePullRequest(t, ctx, pool, 7, seedIssueOf(t, ctx, pool, "MEMBER"))
	attributePullRequest(t, ctx, pool, 8, seedIssueOf(t, ctx, pool, "OWN"))
	const member = `[{"number":7,"head":"tested-head","position":1}]`
	for _, check := range []struct {
		name, kind string
		members    any
		number     int
		want       string
	}{
		{"a tested head that has since moved", "head", nil, 8, `["OWN"]`},
		{"a merge group with a number of its own", "merge_group", member, 8, `["MEMBER", "OWN"]`},
		{"a merge group with no number of its own", "merge_group", member, 0, `["MEMBER"]`},
	} {
		id := uuid.New()
		execSQL(t, ctx, pool, "store "+check.name, `
			insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state, number)
			values ($1, $2::uuid, $3, $2::text, '', 'base', $4::jsonb, 'post_intended', $5)
		`, targetRepository, id.String(), check.kind, check.members, check.number)
		requireTargetsAlone(t, ctx, pool, check.name, "merge_bot_tree_checks", "id = $1", check.want, id)
	}
}

func TestADepartureStaysHeldToTheIssueItSaved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	saved, current := seedIssueOf(t, ctx, pool, "SAVED"), seedIssueOf(t, ctx, pool, "CURRENT")
	head := attributePullRequest(t, ctx, pool, 9, saved)
	bot := mergebotstore.New(pool)
	staging := mergebot.Staging{
		Repo: targetRepository, ID: uuid.Must(uuid.NewV7()), Group: uuid.New(), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 9, Head: head}},
	}
	if started, err := bot.StartStaging(ctx, staging, nil); err != nil || !started {
		t.Fatalf("start the staging: started=%t: %v", started, err)
	}
	if err := bot.RecordLandingDeparture(ctx, mergebot.StagingLeft{
		Repo: targetRepository, Staging: staging.ID, Number: 9, Head: head, IssueKey: saved, Reason: mergebot.LeftConflict,
	}); err != nil {
		t.Fatal(err)
	}
	requireTargetsAlone(t, ctx, pool, "the departure as it was saved", "merge_bot_staging_left", "staging = $1", `["SAVED"]`, staging.ID)

	attributePullRequest(t, ctx, pool, 9, current)
	requireTargetsAlone(t, ctx, pool, "the departure after its pull request moved", "merge_bot_staging_left", "staging = $1", `["CURRENT", "SAVED"]`, staging.ID)
}

func TestAPullRequestClaimIsHeldToTheIssueItsBodyNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	linked, claimed := seedIssueOf(t, ctx, pool, "LINKED"), seedIssueOf(t, ctx, pool, "CLAIMED")
	attributePullRequest(t, ctx, pool, 10, linked)
	for _, read := range []struct{ name, key, want string }{
		{"a claim of another issue than the linked one", claimed, `["CLAIMED", "LINKED"]`},
		{"a claim whose body no longer names an issue", "", `["LINKED"]`},
	} {
		execSQL(t, ctx, pool, "store "+read.name, `
			insert into merge_bot_pull_request_claims as claim (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
			select h.repo, h.number, h.head_sha, h.event_at, $3, true from pull_request_heads h where h.repo = $1 and h.number = $2
			on conflict (repo, number) do update set body_issue_key = excluded.body_issue_key
		`, targetRepository, 10, read.key)
		requireTargetsAlone(t, ctx, pool, read.name, "merge_bot_pull_request_claims", "repo = $1 and number = 10", read.want, targetRepository)
	}
}
