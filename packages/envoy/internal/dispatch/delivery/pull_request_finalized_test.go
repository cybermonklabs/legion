package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const finalizedMerge = "9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b"

func finalizedPayloads(t *testing.T, ctx context.Context, pool *store.Pool, issue string) []model.PullRequestFinalizedEventPayload {
	t.Helper()
	rows, err := pool.Query(ctx, `select payload from events where issue_key = $1 and type = $2 order by id`, issue, FinalizedEventType)
	if err != nil {
		t.Fatalf("read the finalized events of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []model.PullRequestFinalizedEventPayload
	for rows.Next() {
		var raw []byte
		var payload model.PullRequestFinalizedEventPayload
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan a finalized event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode a finalized event of %s: %v", issue, err)
		}
		found = append(found, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the finalized events of %s: %v", issue, err)
	}
	return found
}

// A forecast reads the stored rows as if the finished pull requests were already written. It replaces a row only under the
// stored name and number, and a pull request without a row stays without one. A replaced row stays without its base, which
// each step between pull requests compares.
func TestAForecastReadsTheStoredRowsWithWhatChanges(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	before, after := seedHeadIssue(t, ctx, pool, 61), seedHeadIssue(t, ctx, pool, 62)
	claimMarkExec(t, pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, merged_at,
			issue_key, attribution_complete, attribution_source, attribution_rule, pull_repository_id, pull_request_id)
		select 'acme/widgets', number, md5('head ' || number), 'work', 'main', state, merge, merged, $1, state = 'merged', 'branch', 3, 7, 100 + number
		from (values (1, 'open', '', null::timestamptz), (2, 'merged', md5('head 1'), now()), (3, 'open', '', null)) stored(number, state, merge, merged)`, before)
	changed := []map[string]any{}
	for _, pull := range []struct {
		repository string
		number     int
	}{{"acme/widgets", 1}, {"Acme/Widgets", 3}, {"acme/widgets", 9}} {
		changed = append(changed, map[string]any{"issue": after, "repository": pull.repository, "number": pull.number,
			"head": finalizedMerge, "merge": finalizedMerge, "base": "release", "state": "merged"})
	}
	read := func(heads string) []string {
		t.Helper()
		rows, err := pool.Query(ctx, finalizedChanges+heads+`
			select to_jsonb(seen)::text from (select repo, number, base_ref, head_sha, state, merge_commit_sha, issue_key, merged_at,
				attribution_rule, pull_repository_id, pull_request_id, attribution_complete from heads where base_ref is not null) seen order by repo, number`, changed)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	want := read(`, heads as (
		select (jsonb_populate_record(h, case when c.number is null then '{}'::jsonb else jsonb_build_object(
			'issue_key', c.issue, 'head_sha', c.head, 'merge_commit_sha', c.merge, 'state', c.state,
			'base_ref', c.base, 'attribution_complete', true) end)).*
		from pull_request_heads h left join changed c on c.repository = h.repo and c.number = h.number)`)
	if got := read(predictedHeads); !slices.Equal(got, want) {
		t.Errorf("the forecast reads\n%s\nwant each stored row with its changes:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if replaced := slices.DeleteFunc(slices.Clone(want), func(row string) bool { return !strings.Contains(row, after) }); len(want) != 3 || len(replaced) != 1 {
		t.Errorf("%d rows, of which %d changed, want 3 and the one that is stored under that name:\n%s", len(want), len(replaced), strings.Join(want, "\n"))
	}
}

func seedDefaultBranch(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now()) on conflict (repo) do nothing
	`); err != nil {
		t.Fatalf("seed the default branch of acme/widgets: %v", err)
	}
}

func blockEachMergedIssue(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	waiting := seedHeadIssue(t, ctx, pool, 94)
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key)
		select $1, 'blocked_by', key from issues where project_key = $2`, waiting, storetest.MergeSourcesProject); err != nil {
		t.Fatalf("make %s wait for each merged issue: %v", waiting, err)
	}
}

func finalizedEventsOfStoredPulls(t *testing.T, ctx context.Context, tx pgx.Tx) map[int]model.Event {
	t.Helper()
	var repos []string
	var numbers []int
	if err := tx.QueryRow(ctx, `select array_agg(repo order by number), array_agg(number order by number) from pull_request_heads`).Scan(&repos, &numbers); err != nil {
		t.Fatalf("read the stored pull requests: %v", err)
	}
	finalized, err := finalizedEvents(ctx, tx, repos, numbers)
	if err != nil {
		t.Fatal(err)
	}
	found := map[int]model.Event{}
	for _, event := range finalized {
		pull, err := model.PullRequestFinalized.Payload(event)
		if err != nil {
			t.Fatal(err)
		}
		found[pull.Number] = event
	}
	return found
}

func TestAMergeDeliversTheBlockersWhosePullRequestsMergedThroughIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	sources := storetest.SeedMergeSources(t, pool)
	blockEachMergedIssue(t, ctx, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	finalized := finalizedEventsOfStoredPulls(t, ctx, tx)
	check := func(reader string, predicted bool) {
		t.Helper()
		delivered := map[int][]string{}
		for number, event := range finalized {
			blockers, err := joinedFinalizationBlockers(ctx, tx, []model.Event{event}, predicted)
			if err != nil {
				t.Fatalf("%s for #%d: %v", reader, number, err)
			}
			if len(blockers) > 0 {
				delivered[number] = blockers
			}
		}
		sources.Require(t, reader, delivered)
	}
	check("the blocker read", false)
	check("the forecast", true)
	if _, err := tx.Exec(ctx, `drop index if exists pull_request_heads_merged_repository_merge_commit`); err != nil {
		t.Fatal(err)
	}
	check("the blocker read while its index is owed", false)

	if _, err := tx.Exec(ctx, `delete from issue_links where target_key = 'MERGE-303'`); err != nil {
		t.Fatal(err)
	}
	together := []model.Event{finalized[storetest.MergeSourcesChain], finalized[201]}
	blockers, err := joinedFinalizationBlockers(ctx, tx, together, false)
	if want := []string{"MERGE-202", "MERGE-302", "MERGE-304"}; err != nil || !slices.Equal(blockers, want) {
		t.Errorf("two merges recorded together, with no issue waiting for MERGE-303, deliver the blockers %v, want %v: %v", blockers, want, err)
	}
}

// Two merges that arrive in one write, one through the other, are forecast from their new states: each row that the walk
// starts from, steps to or answers can be one that the write changes.
func TestAForecastNamesTheBlockersThatTheWrittenMergesDeliver(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	storetest.SeedMergeSources(t, pool)
	blockEachMergedIssue(t, ctx, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	stored := finalizedEventsOfStoredPulls(t, ctx, tx)
	arriving := []model.Event{stored[storetest.MergeSourcesChain], stored[302]}
	written, err := joinedFinalizationBlockers(ctx, tx, arriving, false)
	if want := []string{"MERGE-302", "MERGE-303", "MERGE-304"}; err != nil || !slices.Equal(written, want) {
		t.Fatalf("the written merges deliver the blockers %v, want %v: %v", written, want, err)
	}
	if _, err := tx.Exec(ctx, `update pull_request_heads set state = 'open', head_sha = 'before-' || number, merge_commit_sha = ''
		where number in ($1, 302)`, storetest.MergeSourcesChain); err != nil {
		t.Fatal(err)
	}
	if before, err := joinedFinalizationBlockers(ctx, tx, arriving, false); err != nil || len(before) != 0 {
		t.Fatalf("before the write the stored rows deliver the blockers %v, want none: %v", before, err)
	}
	if forecast, err := joinedFinalizationBlockers(ctx, tx, arriving, true); err != nil || !slices.Equal(forecast, written) {
		t.Errorf("before the write the forecast names the blockers %v, want the %v that the written merges deliver: %v", forecast, written, err)
	}
}

func TestAPullRequestFinalizedEventIsAppendedOnceForEachFinalStateOfAnAttributedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDefaultBranch(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 80)
	broker := events.NewBroker()
	write := func(what string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	open := attributedHeadRow(180, &issue, sourceBranch)
	write("open the pull request", open)
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 0 {
		t.Fatalf("an open pull request appended %+v, want nothing", found)
	}
	merged := open
	merged.State, merged.MergeCommitSHA = "merged", finalizedMerge
	write("merge the pull request", merged)
	want := model.PullRequestFinalizedEventPayload{Repository: "acme/widgets", Number: 180, Head: open.HeadSHA, Merge: finalizedMerge,
		State: "merged", Base: "main", Protected: true}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0] != want {
		t.Fatalf("the merge appended %+v, want one %+v", found, want)
	}
	write("write the merged pull request again", merged)
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 {
		t.Fatalf("a repeated merged write left %d finalized events, want 1", len(found))
	}

	closed := attributedHeadRow(181, &issue, sourceBranch)
	write("open the second pull request", closed)
	closed.State = "closed"
	write("close the second pull request", closed)
	write("close the second pull request again", closed)
	found := finalizedPayloads(t, ctx, pool, issue)
	wantClosed := model.PullRequestFinalizedEventPayload{Repository: "acme/widgets", Number: 181, Head: closed.HeadSHA, State: "closed", Base: "main"}
	if len(found) != 2 || found[1] != wantClosed {
		t.Fatalf("the close left %+v, want the merge's event and one %+v", found, wantClosed)
	}
}

func TestAPullRequestFinalizedEventReachesAnIssueThatAttributesAMergedRowLate(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDefaultBranch(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 82)
	broker := events.NewBroker()

	unattributed := attributedHeadRow(182, nil, sourceNone)
	unattributed.State, unattributed.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, unattributed); err != nil {
		t.Fatalf("merge a pull request no issue holds: %v", err)
	}
	var stray int
	if err := pool.QueryRow(ctx, `select count(*) from events where type = $1`, FinalizedEventType).Scan(&stray); err != nil || stray != 0 {
		t.Fatalf("a merge no issue holds appended %d finalized events (%v), want none", stray, err)
	}
	late := attributedHeadRow(182, &issue, sourceBranch)
	late.State, late.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, late); err != nil {
		t.Fatalf("attribute the merged pull request: %v", err)
	}
	first := finalizedPayloads(t, ctx, pool, issue)
	if len(first) != 1 || first[0].Number != 182 || first[0].State != "merged" || !first[0].Protected {
		t.Fatalf("the first late attribution left %+v, want one protected merge of #182", first)
	}
	if err := UpsertPullRequestHead(ctx, pool, broker, late); err != nil {
		t.Fatalf("write the attributed merge again: %v", err)
	}
	if again := finalizedPayloads(t, ctx, pool, issue); len(again) != 1 || again[0] != first[0] {
		t.Fatalf("repeating the attribution left %+v, want exactly the original event %+v", again, first[0])
	}
}

func TestAPullRequestFinalizedEventIsNotProtectedForAMergeIntoAnotherBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, base, merge string
		recorded          bool
	}{
		{"a merge into another branch", "release/1", finalizedMerge, true},
		{"a merge into the default branch with no merge commit", "main", "", true},
		{"a merge into a repository with no default-branch record", "main", finalizedMerge, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if row.recorded {
				seedDefaultBranch(t, ctx, pool)
			}
			issue := seedHeadIssue(t, ctx, pool, 83)
			head := attributedHeadRow(183, &issue, sourceBranch)
			head.BaseRef, head.State, head.MergeCommitSHA = row.base, "merged", row.merge
			if err := UpsertPullRequestHead(ctx, pool, events.NewBroker(), head); err != nil {
				t.Fatalf("merge into %s: %v", row.base, err)
			}
			found := finalizedPayloads(t, ctx, pool, issue)
			if len(found) != 1 || found[0].Protected || found[0].Base != row.base || found[0].Merge != row.merge ||
				!strings.EqualFold(found[0].Repository, "acme/widgets") {
				t.Fatalf("%s appended %+v, want one unprotected merge into %s", row.name, found, row.base)
			}
		})
	}
}

func TestAPullRequestFinalizedEventNamesOnlyTheJoinedPullRequestAsProtected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order []int
	}{
		{"GitHub merge order", []int{0, 1, 2}},
		{"an input is recorded while the joined pull request is open", []int{1, 0, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDefaultBranch(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 84)
			broker := events.NewBroker()
			pulls := []PullRequestHead{
				attributedHeadRow(1360, &issue, sourceBranch),
				attributedHeadRow(1358, &issue, sourceBranch),
				attributedHeadRow(1359, &issue, sourceBranch),
			}
			pulls[1].HeadSHA, pulls[2].HeadSHA = strings.Repeat("a1", 20), strings.Repeat("b2", 20)
			pulls[1].Repo = "Acme/Widgets"
			joined := pulls[0]
			mergeAt := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
			openedAt := mergeAt.Add(-time.Hour)
			joined.EventAt = &openedAt
			if err := UpsertPullRequestHead(ctx, pool, broker, joined); err != nil {
				t.Fatalf("open the joined pull request: %v", err)
			}
			for offset := range pulls {
				mergedAt := mergeAt.Add(time.Duration(offset) * time.Second)
				pulls[offset].State, pulls[offset].EventAt, pulls[offset].MergedAt = "merged", &mergedAt, &mergedAt
				pulls[offset].MergeCommitSHA = joined.HeadSHA
			}
			pulls[0].MergeCommitSHA = finalizedMerge
			for _, index := range tc.order {
				pull := pulls[index]
				if err := UpsertPullRequestHead(ctx, pool, broker, pull); err != nil {
					t.Fatalf("record the merge of #%d: %v", pull.Number, err)
				}
			}
			found := finalizedPayloads(t, ctx, pool, issue)
			if len(found) != len(pulls) {
				t.Fatalf("finalized events = %+v, want three", found)
			}
			for position, index := range tc.order {
				pull := pulls[index]
				want := model.PullRequestFinalizedEventPayload{Repository: pull.Repo, Number: pull.Number,
					Head: pull.HeadSHA, Merge: pull.MergeCommitSHA, State: "merged", Base: "main", Protected: index == 0}
				if found[position] != want {
					t.Errorf("finalized #%d = %+v, want %+v", pull.Number, found[position], want)
				}
			}
		})
	}
}

func TestAPullRequestFinalizedEventStaysProtectedAtTheHeadOfAReleasePullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDefaultBranch(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 85)
	broker := events.NewBroker()

	promotion := attributedHeadRow(185, nil, sourceNone)
	promotion.HeadSHA, promotion.HeadRef, promotion.BaseRef = finalizedMerge, "main", "release/1"
	if err := UpsertPullRequestHead(ctx, pool, broker, promotion); err != nil {
		t.Fatalf("record the open release pull request: %v", err)
	}
	merged := attributedHeadRow(184, &issue, sourceBranch)
	merged.State, merged.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, merged); err != nil {
		t.Fatalf("record the merge into main: %v", err)
	}

	want := model.PullRequestFinalizedEventPayload{Repository: merged.Repo, Number: merged.Number,
		Head: merged.HeadSHA, Merge: finalizedMerge, State: "merged", Base: "main", Protected: true}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0] != want {
		t.Fatalf("finalized events with an open release pull request at the merge commit = %+v, want one %+v", found, want)
	}
}

func TestAPullRequestFinalizedEventStaysProtectedWithAMatchingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownHead bool
	}{
		{name: "own head", ownHead: true},
		{name: "another repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDefaultBranch(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 86)
			broker := events.NewBroker()

			merged := attributedHeadRow(186, &issue, sourceBranch)
			merged.State, merged.MergeCommitSHA = "merged", finalizedMerge
			if tc.ownHead {
				merged.MergeCommitSHA = merged.HeadSHA
			} else {
				mirror := attributedHeadRow(187, nil, sourceNone)
				mirror.Repo, mirror.HeadSHA = "acme/tools", merged.MergeCommitSHA
				mirror.PullRepositoryID, mirror.PullRequestID = testRepositoryID(mirror.Repo), testPullRequestID(mirror.Repo, mirror.Number)
				if err := UpsertPullRequestHead(ctx, pool, broker, mirror); err != nil {
					t.Fatalf("record the matching pull request in another repository: %v", err)
				}
			}
			if err := UpsertPullRequestHead(ctx, pool, broker, merged); err != nil {
				t.Fatalf("record the merge into main: %v", err)
			}

			want := model.PullRequestFinalizedEventPayload{Repository: merged.Repo, Number: merged.Number,
				Head: merged.HeadSHA, Merge: merged.MergeCommitSHA, State: "merged", Base: "main", Protected: true}
			if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0] != want {
				t.Fatalf("finalized events with a matching head = %+v, want one %+v", found, want)
			}
		})
	}
}

func TestAPullRequestFinalizedEventReachesTheIssueAStoredPassMovesAMergedRowTo(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2190
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.bystander)
	if found := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(found) != 0 {
		t.Fatalf("before the move %s holds %+v, want no finalized event", m.issues.own, found)
	}

	m.link(m.issues.own, firstSourceURL(number))
	m.stored()
	m.credited(number, "the link added and the stored pass", m.issues.own)
	found := finalizedPayloads(t, m.ctx, m.pool, m.issues.own)
	if len(found) != 1 || found[0].Number != number || found[0].State != "merged" || !strings.EqualFold(found[0].Repository, "acme/gadgets") {
		t.Fatalf("the stored pass left %s %+v, want one merged #%d of acme/gadgets", m.issues.own, found, number)
	}
	m.stored()
	m.heads()
	if again := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(again) != 1 {
		t.Fatalf("a second stored pass and a head pass left %s %d finalized events, want 1", m.issues.own, len(again))
	}
	if bystander := finalizedPayloads(t, m.ctx, m.pool, m.issues.bystander); len(bystander) != 1 {
		t.Fatalf("%s, which held the merge first, holds %d finalized events, want its 1", m.issues.bystander, len(bystander))
	}
}
