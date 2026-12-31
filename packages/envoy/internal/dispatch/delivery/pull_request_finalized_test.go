package delivery

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func seedDefaultBranch(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now()) on conflict (repo) do nothing
	`); err != nil {
		t.Fatalf("seed the default branch of acme/widgets: %v", err)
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

func TestAHeadEvidenceWriteStoresTheMergeAndLeavesTheIssueAtItsRevision(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDefaultBranch(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 87)
	broker := events.NewBroker()
	open, readAt := attributedHeadRow(187, &issue, sourceBranch), time.Now()
	open.CheckedAt = &readAt
	if err := UpsertPullRequestHead(ctx, pool, broker, open); err != nil {
		t.Fatalf("seed the head at the same credit: %v", err)
	}
	revision := func() (lastSeq, appended int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			select i.last_seq, (select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1
		`, issue).Scan(&lastSeq, &appended); err != nil {
			t.Fatalf("read the revision of %s: %v", issue, err)
		}
		return lastSeq, appended
	}
	beforeSeq, beforeEvents := revision()
	merged := open
	merged.State, merged.MergeCommitSHA = "merged", finalizedMerge

	if written, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{merged}}, []string{issue}); err != nil || written != 1 {
		t.Fatalf("store the merge as evidence = %d, %v; want 1 row written", written, err)
	}
	var commit string
	var credited *string
	if err := pool.QueryRow(ctx, `select coalesce(merge_commit_sha, ''), issue_key from pull_request_heads where repo = $1 and number = 187`,
		merged.Repo).Scan(&commit, &credited); err != nil || commit != finalizedMerge || credited == nil || *credited != issue {
		t.Fatalf("the evidence write stored merge %q credited to %v (%v), want %s credited to %s", commit, credited, err, finalizedMerge, issue)
	}
	if seq, appended := revision(); seq != beforeSeq || appended != beforeEvents {
		t.Fatalf("the evidence write moved %s from revision %d with %d events to %d with %d, want it unchanged", issue, beforeSeq, beforeEvents, seq, appended)
	}

	readAgain := func() CommitPulls {
		t.Helper()
		began, err := unreadMarksMade(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		head := merged
		head.unreadMarks = began
		return CommitPulls{Heads: []PullRequestHead{head}}
	}
	readState := func() (checked bool, marks int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select checked_at is not null, unread_marks from pull_request_heads where repo = $1 and number = 187`,
			merged.Repo).Scan(&checked, &marks); err != nil {
			t.Fatalf("read whether #187 is checked: %v", err)
		}
		return checked, marks
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 1 || stale[0].Repo != merged.Repo || stale[0].Number != merged.Number {
		t.Fatalf("the reconcile lists %+v after the evidence write, want #187, whose finalized event is owed", stale)
	}
	if written, err := StoreHeadEvidence(ctx, pool, broker, readAgain(), []string{issue}); err != nil || written != 1 {
		t.Fatalf("store the merge as evidence again = %d, %v; want 1 row written", written, err)
	}
	if checked, _ := readState(); checked {
		t.Fatal("a second evidence write stamped #187 as checked while its finalized event is owed")
	}

	if _, err := StoreCommitPulls(ctx, pool, events.NewBroker(), readAgain()); err != nil {
		t.Fatalf("write the merged head again with a broker: %v", err)
	}
	want := model.PullRequestFinalizedEventPayload{Repository: merged.Repo, Number: merged.Number, Head: merged.HeadSHA, Merge: finalizedMerge,
		State: "merged", Base: "main", Protected: true}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0] != want {
		t.Fatalf("the next write that records events appended %+v, want the one %+v the evidence write left owed", found, want)
	}
	checked, marks := readState()
	if !checked {
		t.Fatal("the write that recorded the finalized event left #187 unread")
	}
	if written, err := StoreHeadEvidence(ctx, pool, broker, readAgain(), []string{issue}); err != nil || written != 1 {
		t.Fatalf("store the finalized merge as evidence = %d, %v; want 1 row written", written, err)
	}
	if again, after := readState(); !again || after != marks {
		t.Fatalf("an evidence write of a finalized merge left #187 checked %t at mark %d, want it checked at mark %d", again, after, marks)
	}

	refused := attributedHeadRow(188, &issue, sourceBranch)
	if written, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{refused}, stamped: true}, []string{issue}); err != nil || written != 0 {
		t.Fatalf("store a refused read as evidence = %d, %v; want nothing written", written, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = $1 and number = 188`, refused.Repo).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the refused read left %d rows of #188 (%v), want none", rows, err)
	}
}

func TestAHeadEvidenceWriteCountsNoRowWhoseGuardRejectedItsAnswer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 88)
	newer, older := time.Now(), time.Now().Add(-time.Hour)
	head := attributedHeadRow(189, &issue, sourceBranch)
	head.State, head.EventAt = "merged", &newer
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store the newer merged row without its merge commit: %v", err)
	}
	head.EventAt, head.MergeCommitSHA, head.MergedAt = &older, finalizedMerge, &older
	stale := CommitPulls{Heads: []PullRequestHead{head}}
	if written, err := StoreHeadEvidence(ctx, pool, events.NewBroker(), stale, []string{issue}); err != nil || written != 0 {
		t.Fatalf("store the older answer as evidence = %d, %v; want no row counted: the guard keeps the newer row", written, err)
	}
	var merge string
	var seeded int
	if err := pool.QueryRow(ctx, `
		select coalesce((select merge_commit_sha from pull_request_heads where repo = $1 and number = 189), ''),
			(select count(*) from branch_commits where sha = $2)
	`, head.Repo, finalizedMerge).Scan(&merge, &seeded); err != nil || merge != "" || seeded != 0 {
		t.Fatalf("the rejected evidence write left merge %q and %d branch answers of it (%v), want the newer row's empty merge and none", merge, seeded, err)
	}
	if accepted, err := StoreAcceptedCommitPulls(ctx, pool, nil, stale); err != nil || accepted != 0 {
		t.Fatalf("the accepted count of a writer's store of the older answer = %d, %v; want 0", accepted, err)
	}
	if written, err := StoreCommitPulls(ctx, pool, nil, stale); err != nil || written != 1 {
		t.Fatalf("the write count of a writer's store of the older answer = %d, %v; want its one write", written, err)
	}
}
