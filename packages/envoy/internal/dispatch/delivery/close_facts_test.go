package delivery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closeFactsMerged    = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	closeFactsMerge     = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	closeFactsOpen      = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	closeFactsLoose     = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	closeFactsClosed    = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	closeFactsNowhere   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	closeFactsLanding   = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	closeFactsLanded    = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	closeFactsToolsHead = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
	closeFactsToolsMrg  = "cacacacacacacacacacacacacacacacacacacaca"
	closeFactsGadget    = "cbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcb"
	closeFactsGadgetMrg = "cccccccccccccccccccccccccccccccccccccccc"
	closeFactsHeldHead  = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	closeFactsHeldMrg   = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	closeFactsStageMrg  = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	closeFactsApart     = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	closeFactsApartMrg  = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	closeFactsPromoted  = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	closeFactsNextHead  = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	closeFactsNextMrg   = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
	closeFactsPastHead  = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
	closeFactsPastMrg   = "dadadadadadadadadadadadadadadadadadadada"
	closeFactsResult    = "dbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdb"
	closeFactsBranch    = "integration/work"
	closeFactsToolsURL  = "https://github.com/acme/tools/pull/5"
	closeFactsGadgetURL = "https://github.com/acme/gadgets/pull/7"
)

func closeFactsRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, head, headRef, base, state, issue, merge string, complete bool) {
	t.Helper()
	var credited *string
	if issue != "" {
		credited = &issue
	}
	var mergedAt *time.Time
	if state == "merged" {
		at := time.Date(2026, 11, 20, 12, number, 0, 0, time.UTC)
		mergedAt = &at
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete,
			merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, now(), now())
	`, repo, number, head, headRef, base, state, credited, complete, merge, mergedAt, AttributionRuleVersion); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
}

func describeCloseHeads(heads []AttributedHead) []string {
	described := make([]string, len(heads))
	for index, head := range heads {
		described[index] = fmt.Sprintf("%s#%d %s ref=%s base=%s merge=%s open=%t inRepo=%t linked=%s pull=%s rule=%d rank=%d whole=%s asks=%d checked=%s event=%s merged=%s cut=%t",
			head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.MergeCommitSHA, head.Open, head.InRepo,
			head.LinkedRepo, head.PullRepo, head.AttributionRule, head.MergeRank, head.CIReadWholeSHA, head.CIReadWholeAsks,
			describeFoldTime(head.CheckedAt), describeFoldTime(head.EventAt), describeFoldTime(head.MergedAt), head.ListCut)
	}
	return described
}

func describeCloseMerges(pulls []MergedPullRequest) []string {
	described := make([]string, len(pulls))
	for index, pull := range pulls {
		landed, known := pull.LandedMerge()
		described[index] = fmt.Sprintf("%s#%d base=%s head=%s merge=%s rule=%d merged=%s cut=%d landed=%t:%s#%d@%s head=%s rule=%d merged=%s cut=%d",
			pull.Repo, pull.Number, pull.BaseRef, pull.HeadSHA, pull.MergeCommitSHA, pull.AttributionRule, describeFoldTime(pull.MergedAt), pull.CutCredit,
			known, landed.Repo, landed.Number, landed.MergeCommitSHA, landed.HeadSHA, landed.AttributionRule, describeFoldTime(landed.MergedAt), landed.CutCredit)
	}
	return described
}

func describeCloseLandings(sets []CloseMergeFacts) []string {
	described := make([]string, len(sets))
	for index, set := range sets {
		numbers := make([]string, len(set.Pulls))
		for at, pull := range set.Pulls {
			numbers[at] = fmt.Sprintf("#%d", pull.Number)
		}
		described[index] = fmt.Sprintf("%s %s [%s]", strings.ToLower(set.Repo), set.Branch, strings.Join(numbers, " "))
	}
	slices.Sort(described)
	return described
}

func describeCloseHold(repo, commit, merge, answer string) string {
	return fmt.Sprintf("%s %s holds %s: %s", strings.ToLower(repo), commit, merge, answer)
}

func describeCloseHolds(holds []CloseHoldFact) []string {
	described := make([]string, len(holds))
	for index, fact := range holds {
		answer := "absent"
		if fact.Holds != nil {
			answer = strconv.FormatBool(*fact.Holds)
		}
		described[index] = describeCloseHold(fact.Repo, fact.Commit, fact.Merge, answer)
	}
	slices.Sort(described)
	return described
}

func describeCloseContainment(facts []CloseContainmentFact) []string {
	described := make([]string, len(facts))
	for index, fact := range facts {
		merges := slices.Sorted(slices.Values(fact.Merges))
		edges := make([]string, len(fact.Edges))
		for at, edge := range fact.Edges {
			edges[at] = edge[0] + ">" + edge[1]
		}
		slices.Sort(edges)
		described[index] = fmt.Sprintf("%s [%s] [%s]", strings.ToLower(fact.Repo), strings.Join(merges, " "), strings.Join(edges, " "))
	}
	slices.Sort(described)
	return described
}

func closeFactsMatchOneKeyReads(t *testing.T, ctx context.Context, q store.Queryer, issue, view string, facts CloseFacts, queries CloseFactQueries) {
	t.Helper()
	attributor := NewAttributor()
	repo, err := refs.IssueRepository(ctx, q, issue)
	if err != nil {
		t.Fatalf("%s: resolve %s's repository: %v", view, issue, err)
	}
	if facts.RepoTooDeep || (repo == nil) != (facts.Repo == nil) || repo != nil && *repo != *facts.Repo {
		t.Errorf("%s: the snapshot's repository = %v (too deep %t), want %v", view, facts.Repo, facts.RepoTooDeep, repo)
	}
	heads, err := attributor.HeadsAttributedTo(ctx, q, issue, HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatalf("%s: HeadsAttributedTo: %v", view, err)
	}
	if got, want := describeCloseHeads(facts.Heads), describeCloseHeads(heads); !slices.Equal(got, want) {
		t.Errorf("%s: the snapshot's heads\n\t%s\nwant HeadsAttributedTo's\n\t%s", view, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
	for _, key := range queries.Heads {
		stored, unattributed, err := HeadStoredAt(ctx, q, key.Repo, key.Commit, issue, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: HeadStoredAt(%s, %s): %v", view, key.Repo, key.Commit, err)
		}
		at := slices.IndexFunc(facts.Predicates, func(fact CloseHeadFact) bool {
			return strings.EqualFold(fact.Repo, key.Repo) && fact.Commit == key.Commit
		})
		if at < 0 || facts.Predicates[at].Stored != stored || facts.Predicates[at].Unattributed != (len(unattributed) > 0) {
			t.Errorf("%s: the snapshot's predicate at %s@%s = %+v (found %t), want HeadStoredAt's stored %t, unattributed %+v",
				view, key.Repo, key.Commit, facts.Predicates, at >= 0, stored, unattributed)
		}
	}
	merges, err := attributor.MergeOfIssue(ctx, q, issue, HeadAnswers{})
	if err != nil {
		t.Fatalf("%s: MergeOfIssue: %v", view, err)
	}
	if got, want := describeCloseMerges(facts.Merges), describeCloseMerges(merges); !slices.Equal(got, want) {
		t.Errorf("%s: the snapshot's own merges %v, want MergeOfIssue's %v", view, got, want)
	}
	links, err := attributor.LinkedPullRequests(ctx, q, issue)
	if err != nil {
		t.Fatalf("%s: LinkedPullRequests: %v", view, err)
	}
	var mergedLinks []string
	for _, link := range links {
		if slices.Contains(mergedLinks, link.Repo) {
			continue
		}
		linked, err := attributor.MergeIn(ctx, q, issue, link.Repo, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: MergeIn(%s): %v", view, link.Repo, err)
		}
		if len(linked) == 0 {
			continue
		}
		mergedLinks = append(mergedLinks, link.Repo)
		at := slices.IndexFunc(facts.Linked, func(entry CloseMergeFacts) bool { return strings.EqualFold(entry.Repo, link.Repo) })
		if at < 0 {
			t.Errorf("%s: the snapshot holds no linked merges of %s, want MergeIn's %v", view, link.Repo, describeCloseMerges(linked))
			continue
		}
		if got, want := describeCloseMerges(facts.Linked[at].Pulls), describeCloseMerges(linked); !slices.Equal(got, want) {
			t.Errorf("%s: the snapshot's linked merges of %s %v, want MergeIn's %v", view, link.Repo, got, want)
		}
	}
	var snapshotLinks []string
	for _, entry := range facts.Linked {
		snapshotLinks = append(snapshotLinks, entry.Repo)
	}
	if !slices.Equal(snapshotLinks, mergedLinks) {
		t.Errorf("%s: the snapshot's linked repositories %v, want those LinkedPullRequests names with a merge, in its order: %v", view, snapshotLinks, mergedLinks)
	}
	for _, key := range queries.Landings {
		landed, err := LandingOf(ctx, q, key.Repo, key.Branch, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: LandingOf(%s, %s): %v", view, key.Repo, key.Branch, err)
		}
		at := slices.IndexFunc(facts.Landings, func(entry CloseMergeFacts) bool {
			return strings.EqualFold(entry.Repo, key.Repo) && entry.Branch == key.Branch
		})
		if at < 0 {
			t.Errorf("%s: the snapshot holds no landings of %s %s", view, key.Repo, key.Branch)
			continue
		}
		if got, want := describeCloseMerges(facts.Landings[at].Pulls), describeCloseMerges(landed); !slices.Equal(got, want) {
			t.Errorf("%s: the snapshot's landings of %s %s %v, want LandingOf's %v", view, key.Repo, key.Branch, got, want)
		}
		if key.Merge == "" {
			continue
		}
		for _, landing := range landed {
			got, looked := closeFactHold(facts, key.Repo, landing.HeadSHA, key.Merge)
			if landing.HeadSHA == key.Merge {
				if looked {
					t.Errorf("%s: the snapshot looked up whether %s's landing head %s holds itself, which a decision answers without asking",
						view, key.Branch, landing.HeadSHA)
				}
				continue
			}
			want, err := StoredCommitHold(ctx, q, key.Repo, landing.HeadSHA, key.Merge)
			if err != nil {
				t.Fatalf("%s: StoredCommitHold: %v", view, err)
			}
			if !looked || got != want {
				t.Errorf("%s: the snapshot looked up whether %s's landing head %s holds %s: %t, answering %s; want it looked up, answering the stored %s",
					view, key.Branch, landing.HeadSHA, key.Merge, looked, got, want)
			}
		}
	}
	for _, key := range queries.Merged {
		pull, found, err := MergedPullRequestOf(ctx, q, key.Repo, key.Number, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: MergedPullRequestOf(%s#%d): %v", view, key.Repo, key.Number, err)
		}
		at := slices.IndexFunc(facts.Merged, func(merged MergedPullRequest) bool {
			return strings.EqualFold(merged.Repo, key.Repo) && merged.Number == key.Number
		})
		switch {
		case (at >= 0) != found:
			t.Errorf("%s: the snapshot holds %s#%d merged: %t, want MergedPullRequestOf's %t", view, key.Repo, key.Number, at >= 0, found)
		case found && !slices.Equal(describeCloseMerges(facts.Merged[at:at+1]), describeCloseMerges([]MergedPullRequest{pull})):
			t.Errorf("%s: the snapshot's %s#%d %v, want MergedPullRequestOf's %v", view, key.Repo, key.Number,
				describeCloseMerges(facts.Merged[at:at+1]), describeCloseMerges([]MergedPullRequest{pull}))
		}
	}
	now := time.Now()
	for _, key := range queries.Branches {
		row, found, err := readBranchCommit(ctx, q, key.Repo, key.Branch, key.Commit)
		if err != nil {
			t.Fatalf("%s: readBranchCommit: %v", view, err)
		}
		want := effectiveStoredBranchAnswer(row, found, now)
		at := slices.IndexFunc(facts.Branches, func(fact CloseBranchFact) bool {
			return strings.EqualFold(fact.Repo, key.Repo) && fact.Branch == key.Branch && fact.Commit == key.Commit
		})
		if at < 0 || facts.Branches[at].Answer(now) != want {
			t.Errorf("%s: the snapshot's membership of %s on %s found %t, want the stored answer %s", view, key.Commit, key.Branch, at >= 0, want)
		}
	}
	for _, key := range queries.Holds {
		want, err := StoredCommitHold(ctx, q, key.Repo, key.Commit, key.Merge)
		if err != nil {
			t.Fatalf("%s: StoredCommitHold: %v", view, err)
		}
		if got, looked := closeFactHold(facts, key.Repo, key.Commit, key.Merge); !looked || got != want {
			t.Errorf("%s: the snapshot looked up whether %s holds %s: %t, answering %s; want it looked up, answering the stored %s",
				view, key.Commit, key.Merge, looked, got, want)
		}
	}
	for _, fact := range facts.Containment {
		pulls := make([]MergedPullRequest, len(fact.Merges))
		for index, merge := range fact.Merges {
			pulls[index] = MergedPullRequest{Repo: fact.Repo, Number: index + 1, MergeCommitSHA: merge}
		}
		live, err := WithoutContainedMerges(ctx, q, fact.Repo, slices.Clone(pulls))
		if err != nil {
			t.Fatalf("%s: WithoutContainedMerges(%s): %v", view, fact.Repo, err)
		}
		captured, unread := WithoutContainedMergesIn(slices.Clone(pulls), []ContainmentIndex{fact.Index()}, func(string, string) (bool, bool) {
			return false, false
		})
		if len(unread) > 0 || !slices.Equal(describeCloseMerges(captured), describeCloseMerges(live)) {
			t.Errorf("%s: the snapshot's containment of %s keeps %v (unread %v), want WithoutContainedMerges' %v",
				view, fact.Repo, describeCloseMerges(captured), unread, describeCloseMerges(live))
		}
	}
}

func closeFactHold(facts CloseFacts, repo, commit, merge string) (HoldAnswer, bool) {
	at := slices.IndexFunc(facts.Holds, func(fact CloseHoldFact) bool {
		return strings.EqualFold(fact.Repo, repo) && fact.Commit == commit && fact.Merge == merge
	})
	if at < 0 {
		return HoldUnknown, false
	}
	answer, _ := facts.Holds[at].Answer()
	return answer, true
}

func readCloseFacts(ctx context.Context, q store.Queryer, issue string, queries CloseFactQueries) (CloseSnapshot, error) {
	statement, args := CloseFactsStatement(issue, queries)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
	}
	defer rows.Close()
	var read []CloseFactsRow
	for rows.Next() {
		var row CloseFactsRow
		if err := rows.Scan(row.ScanTargets()...); err != nil {
			return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
	}
	return CloseSnapshotOf(read), nil
}

func TestCloseFactsAnswerEachKeyAsItsOneKeyReadDoes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 81)
	closeFactsRow(t, ctx, pool, deliveryRepo, 10, closeFactsMerged, "legion/"+issue, "main", "merged", issue, closeFactsMerge, true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 11, closeFactsOpen, "legion/"+issue+"-b", "main", "open", issue, "", true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 12, closeFactsLoose, "legion/other", "main", "open", "", "", false)
	closeFactsRow(t, ctx, pool, deliveryRepo, 13, closeFactsClosed, "legion/closed", "main", "closed", "", "", false)
	closeFactsRow(t, ctx, pool, "acme/tools", 5, closeFactsToolsHead, "legion/tools", "main", "merged", "", closeFactsToolsMrg, true)
	closeFactsRow(t, ctx, pool, gadgetsRepo, 7, closeFactsGadget, "legion/gadgets", "main", "merged", "", closeFactsGadgetMrg, true)
	if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_whole_sha = head_sha, ci_read_whole_asks = 7
		where repo = $1 and number = 11`, deliveryRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_source = 'commit_message', commit_list_read = state || '_cut'
		where repo = $1 and number in (10, 11)`, deliveryRepo); err != nil {
		t.Fatal(err)
	}
	for _, landing := range []struct {
		number                    int
		head, branch, base, merge string
	}{
		{20, closeFactsLanding, closeFactsBranch, "main", closeFactsLanded},
		{21, closeFactsHeldHead, closeFactsBranch, "stage/held", closeFactsHeldMrg},
		{22, closeFactsMerge, closeFactsBranch, "stage/equal", closeFactsStageMrg},
		{23, closeFactsApart, closeFactsBranch, "stage/apart", closeFactsApartMrg},
		{30, closeFactsStageMrg, "stage/equal", "promote/empty", closeFactsPromoted},
		{40, closeFactsNextHead, "stage/held", "release/next", closeFactsNextMrg},
		{50, closeFactsPastHead, "release/next", "release/past", closeFactsPastMrg},
	} {
		closeFactsRow(t, ctx, pool, deliveryRepo, landing.number, landing.head, landing.branch, landing.base, "merged", "", landing.merge, true)
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, closeFactsToolsURL); err != nil {
		t.Fatalf("link %s to %s: %v", issue, closeFactsToolsURL, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at) values (lower($1), 'main', $2, true, now())
	`, deliveryRepo, closeFactsLoose); err != nil {
		t.Fatalf("store a branch answer: %v", err)
	}
	for _, hold := range []struct {
		commit, merge string
		holds         bool
	}{
		{closeFactsLanding, closeFactsMerge, true}, {closeFactsOpen, closeFactsMerge, false}, {closeFactsApart, closeFactsMerge, false},
		{closeFactsNextHead, closeFactsHeldMrg, true}, {closeFactsPastHead, closeFactsNextMrg, true}, {closeFactsResult, closeFactsLanded, true},
		{closeFactsLanded, closeFactsMerge, true}, {closeFactsHeldMrg, closeFactsMerge, false},
	} {
		if _, err := pool.Exec(ctx, `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
		`, deliveryRepo, hold.commit, hold.merge, hold.holds); err != nil {
			t.Fatalf("store an ancestry answer: %v", err)
		}
	}
	links := []string{closeFactsToolsURL, closeFactsGadgetURL}
	queries := CloseFactQueries{
		Heads: []CloseHeadQuery{
			{Repo: deliveryRepo, Commit: closeFactsLoose}, {Repo: "Acme/Widgets", Commit: closeFactsClosed},
			{Repo: deliveryRepo, Commit: closeFactsOpen}, {Repo: deliveryRepo, Commit: closeFactsNowhere},
		},
		Branches: []CloseBranchQuery{
			{Repo: "Acme/Widgets", Branch: "main", Commit: closeFactsLoose}, {Repo: deliveryRepo, Branch: "main", Commit: closeFactsNowhere},
		},
		Landings: []CloseLandingQuery{{Repo: deliveryRepo, Branch: closeFactsBranch, Merge: closeFactsMerge}},
		Merged:   []CloseMergedQuery{{Repo: deliveryRepo, Number: 10}, {Repo: "Acme/Tools", Number: 5}, {Repo: deliveryRepo, Number: 11}},
		Holds: []CloseHoldQuery{
			{Repo: deliveryRepo, Commit: closeFactsOpen, Merge: closeFactsMerge}, {Repo: deliveryRepo, Commit: closeFactsNowhere, Merge: closeFactsMerge},
		},
		Held:    []CloseHoldQuery{{Repo: deliveryRepo, Commit: closeFactsHeldHead, Merge: closeFactsMerge}},
		Commits: []string{closeFactsResult},
		Depth:   3,
		Edit:    &CloseBasisEdit{Links: &links},
	}

	snapshot, err := readCloseFacts(ctx, pool, issue, queries)
	if err != nil {
		t.Fatalf("the close facts: %v", err)
	}
	if !snapshot.Found || snapshot.Proposed == nil {
		t.Fatalf("the close facts found the issue %t and read a proposed view %t, want both", snapshot.Found, snapshot.Proposed != nil)
	}
	read, looked := describeCloseLandings(snapshot.Stored.Landings), describeCloseHolds(snapshot.Stored.Holds)
	var wantSets, wantPairs []string
	for _, row := range []struct {
		name         string
		sets, unread []string
		pairs        [][4]string
	}{
		{name: "the queried landing set with every landing and the queried pairs", sets: []string{"acme/widgets integration/work [#23 #22 #21 #20]"},
			pairs: [][4]string{{deliveryRepo, closeFactsOpen, closeFactsMerge, "false"}, {deliveryRepo, closeFactsNowhere, closeFactsMerge, "absent"}}},
		{name: "a stored edge to an empty branch", sets: []string{"acme/widgets main []"},
			pairs: [][4]string{{deliveryRepo, closeFactsLanding, closeFactsMerge, "true"}}},
		{name: "a held edge", sets: []string{"acme/widgets stage/held [#40]"},
			pairs: [][4]string{{deliveryRepo, closeFactsHeldHead, closeFactsMerge, "absent"}}},
		{name: "an equal-head edge to a populated branch", sets: []string{"acme/widgets stage/equal [#30]"}},
		{name: "an equal-head edge to an empty branch", sets: []string{"acme/widgets promote/empty []"}},
		{name: "a stored edge from a walked set", sets: []string{"acme/widgets release/next [#50]"},
			pairs: [][4]string{{deliveryRepo, closeFactsNextHead, closeFactsHeldMrg, "true"}}},
		{name: "no edge past Depth", unread: []string{"release/past"},
			pairs: [][4]string{{deliveryRepo, closeFactsPastHead, closeFactsNextMrg, "true"}}},
		{name: "no edge from a landing whose head does not hold", unread: []string{"stage/apart"},
			pairs: [][4]string{{deliveryRepo, closeFactsApart, closeFactsMerge, "false"}}},
		{name: "a result commit against each candidate merge", pairs: [][4]string{
			{deliveryRepo, closeFactsResult, closeFactsMerge, "absent"}, {"acme/tools", closeFactsResult, closeFactsToolsMrg, "absent"},
			{deliveryRepo, closeFactsResult, closeFactsLanded, "true"}, {deliveryRepo, closeFactsResult, closeFactsHeldMrg, "absent"},
			{deliveryRepo, closeFactsResult, closeFactsStageMrg, "absent"}, {deliveryRepo, closeFactsResult, closeFactsApartMrg, "absent"},
			{deliveryRepo, closeFactsResult, closeFactsPromoted, "absent"}, {deliveryRepo, closeFactsResult, closeFactsNextMrg, "absent"},
			{deliveryRepo, closeFactsResult, closeFactsPastMrg, "absent"},
		}},
	} {
		pairs := make([]string, len(row.pairs))
		for index, pair := range row.pairs {
			pairs[index] = describeCloseHold(pair[0], pair[1], pair[2], pair[3])
		}
		wantSets, wantPairs = append(wantSets, row.sets...), append(wantPairs, pairs...)
		t.Run(row.name, func(t *testing.T) {
			for _, set := range row.sets {
				if !slices.Contains(read, set) {
					t.Errorf("the snapshot reads no landing set %s; it reads\n\t%s", set, strings.Join(read, "\n\t"))
				}
			}
			for _, branch := range row.unread {
				if slices.ContainsFunc(read, func(set string) bool { return strings.HasPrefix(set, deliveryRepo+" "+branch+" [") }) {
					t.Errorf("the snapshot reads the landing set of %s; it reads\n\t%s", branch, strings.Join(read, "\n\t"))
				}
			}
			for _, pair := range pairs {
				if !slices.Contains(looked, pair) {
					t.Errorf("the snapshot answers no %s; it answers\n\t%s", pair, strings.Join(looked, "\n\t"))
				}
			}
		})
	}
	t.Run("no other landing set or pair", func(t *testing.T) {
		slices.Sort(wantSets)
		slices.Sort(wantPairs)
		if !slices.Equal(read, wantSets) {
			t.Errorf("the snapshot reads the landing sets\n\t%s\nwant\n\t%s", strings.Join(read, "\n\t"), strings.Join(wantSets, "\n\t"))
		}
		if !slices.Equal(looked, wantPairs) {
			t.Errorf("the snapshot answers\n\t%s\nwant\n\t%s", strings.Join(looked, "\n\t"), strings.Join(wantPairs, "\n\t"))
		}
	})
	t.Run("the containment between each repository's candidate merges", func(t *testing.T) {
		merges := []string{closeFactsMerge, closeFactsLanded, closeFactsHeldMrg, closeFactsStageMrg, closeFactsApartMrg,
			closeFactsPromoted, closeFactsNextMrg, closeFactsPastMrg}
		slices.Sort(merges)
		want := []string{
			"acme/tools [" + closeFactsToolsMrg + "] []",
			strings.ToLower(deliveryRepo) + " [" + strings.Join(merges, " ") + "] [" + closeFactsLanded + ">" + closeFactsMerge + "]",
		}
		slices.Sort(want)
		if got := describeCloseContainment(snapshot.Stored.Containment); !slices.Equal(got, want) {
			t.Errorf("the snapshot's containment\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
		}
	})
	closeFactsMatchOneKeyReads(t, ctx, pool, issue, "the stored view", snapshot.Stored, queries)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, closeFactsGadgetURL); err != nil {
		t.Fatalf("store the proposed link: %v", err)
	}
	closeFactsMatchOneKeyReads(t, ctx, tx, issue, "the proposed view", *snapshot.Proposed, queries)
}

func TestTheSnapshotWalksALandingExactlyWhereLandingHoldsAnswersHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 82)
	rows := []struct {
		head, merge  string
		stored, want HoldAnswer
		asks         bool
	}{
		{"apart", "set", Holds, Holds, true},
		{"apart", "set", DoesNotHold, DoesNotHold, true},
		{"apart", "set", HoldUnknown, HoldUnknown, true},
		{"equal", "set", Holds, Holds, false},
		{"equal", "set", DoesNotHold, Holds, false},
		{"equal", "set", HoldUnknown, Holds, false},
		{"apart", "empty", Holds, HoldUnknown, false},
		{"apart", "empty", DoesNotHold, HoldUnknown, false},
		{"apart", "empty", HoldUnknown, HoldUnknown, false},
		{"equal", "empty", Holds, HoldUnknown, false},
		{"equal", "empty", DoesNotHold, HoldUnknown, false},
		{"equal", "empty", HoldUnknown, HoldUnknown, false},
	}
	queries := CloseFactQueries{Depth: 2}
	repos, heads, merges := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for index, row := range rows {
		repos[index], heads[index] = fmt.Sprintf("acme/case-%d", index), fmt.Sprintf("e1%038x", index)
		if row.merge == "set" {
			merges[index] = fmt.Sprintf("e2%038x", index)
		}
		if row.head == "equal" {
			heads[index] = merges[index]
		}
		closeFactsRow(t, ctx, pool, repos[index], 100+index, heads[index], "case", "next", "merged", "", fmt.Sprintf("e3%038x", index), true)
		if row.stored != HoldUnknown {
			if _, err := pool.Exec(ctx, `
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
			`, repos[index], heads[index], merges[index], row.stored == Holds); err != nil {
				t.Fatalf("store an ancestry answer: %v", err)
			}
		}
		queries.Landings = append(queries.Landings, CloseLandingQuery{Repo: repos[index], Branch: "case", Merge: merges[index]})
	}

	snapshot, err := readCloseFacts(ctx, pool, issue, queries)
	if err != nil {
		t.Fatalf("the close facts: %v", err)
	}
	read := describeCloseLandings(snapshot.Stored.Landings)
	for index, row := range rows {
		t.Run(fmt.Sprintf("head %s, merge %s, stored %s", row.head, row.merge, row.stored), func(t *testing.T) {
			asked := false
			got := LandingHolds(heads[index], merges[index], func() HoldAnswer {
				asked = true
				return row.stored
			})
			if got != row.want || asked != row.asks {
				t.Errorf("LandingHolds answers %s, asking its lookup %t; want %s, asking %t", got, asked, row.want, row.asks)
			}
			if walked := slices.Contains(read, repos[index]+" next []"); walked != (got == Holds) {
				t.Errorf("the snapshot walks the landing to next: %t, want it walked exactly where LandingHolds answers holds, and it answers %s; the snapshot reads\n\t%s",
					walked, got, strings.Join(read, "\n\t"))
			}
			if _, looked := closeFactHold(snapshot.Stored, repos[index], heads[index], merges[index]); looked != asked {
				t.Errorf("the snapshot looks up whether the landing's head holds its merge: %t, want it looked up exactly where LandingHolds asks its lookup (%t)", looked, asked)
			}
		})
	}
}

func TestTheSnapshotFollowsAMergeThroughItsJoinerAsLandedMergeDoes(t *testing.T) {
	t.Parallel()
	const (
		ownHead      = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		ownMerge     = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
		joinerMerge  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		walked       = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
		landingMerge = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
		stageMerge   = "e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6"
		mainMerge    = "e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7"
		result       = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
	)
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 83)
	closeFactsRow(t, ctx, pool, deliveryRepo, 30, ownHead, "legion/"+issue, "main", "merged", issue, ownMerge, true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 31, ownMerge, "legion/joiner", "main", "merged", "", joinerMerge, true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 32, walked, "legion/walk", "stage", "merged", "", landingMerge, true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 33, landingMerge, "legion/stage-joiner", "stage", "merged", "", stageMerge, true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 34, stageMerge, "stage", "main", "merged", "", mainMerge, true)
	queries := CloseFactQueries{
		Landings: []CloseLandingQuery{{Repo: deliveryRepo, Branch: "legion/walk", Merge: walked}},
		Merged:   []CloseMergedQuery{{Repo: deliveryRepo, Number: 30}, {Repo: deliveryRepo, Number: 32}},
		Commits:  []string{result},
		Depth:    3,
	}

	snapshot, err := readCloseFacts(ctx, pool, issue, queries)
	if err != nil {
		t.Fatalf("the close facts: %v", err)
	}
	closeFactsMatchOneKeyReads(t, ctx, pool, issue, "the stored view", snapshot.Stored, queries)
	if own := snapshot.Stored.Merges; len(own) != 1 {
		t.Fatalf("the snapshot's own merges %v, want #30", describeCloseMerges(own))
	} else if landed, known := own[0].LandedMerge(); !known || landed.Number != 31 || landed.MergeCommitSHA != joinerMerge {
		t.Errorf("the snapshot's own merge lands as %+v (known %t), want #31's merge %s", landed, known, joinerMerge)
	}
	read := describeCloseLandings(snapshot.Stored.Landings)
	for _, set := range []string{deliveryRepo + " legion/walk [#32]", deliveryRepo + " stage [#34]", deliveryRepo + " main []"} {
		if !slices.Contains(read, set) {
			t.Errorf("the snapshot reads no landing set %s; it reads\n\t%s", set, strings.Join(read, "\n\t"))
		}
	}
	for _, pair := range []struct {
		commit, merge string
		looked        bool
	}{
		{result, joinerMerge, true}, {result, ownMerge, false}, {stageMerge, landingMerge, false},
	} {
		if _, looked := closeFactHold(snapshot.Stored, deliveryRepo, pair.commit, pair.merge); looked != pair.looked {
			t.Errorf("the snapshot looks up whether %s holds %s: %t, want %t", pair.commit, pair.merge, looked, pair.looked)
		}
	}
}
