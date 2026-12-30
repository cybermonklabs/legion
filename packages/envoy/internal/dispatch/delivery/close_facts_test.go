package delivery

import (
	"context"
	"fmt"
	"slices"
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
	closeFactsBranch    = "integration/work"
	closeFactsToolsURL  = "https://github.com/acme/tools/pull/5"
	closeFactsGadgetURL = "https://github.com/acme/gadgets/pull/7"
)

func closeFactsRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, head, headRef, state, issue, merge string, complete bool) {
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
		values ($1, $2, $3, $4, 'main', $5, $6, $7, $8, $9, $10, now(), now())
	`, repo, number, head, headRef, state, credited, complete, merge, mergedAt, AttributionRuleVersion); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
}

func describeCloseHeads(heads []AttributedHead) []string {
	described := make([]string, len(heads))
	for index, head := range heads {
		described[index] = fmt.Sprintf("%s#%d %s ref=%s base=%s merge=%s open=%t inRepo=%t linked=%s pull=%s rule=%d rank=%d whole=%s checked=%s event=%s merged=%s",
			head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.MergeCommitSHA, head.Open, head.InRepo,
			head.LinkedRepo, head.PullRepo, head.AttributionRule, head.MergeRank, head.CIReadWholeSHA,
			describeFoldTime(head.CheckedAt), describeFoldTime(head.EventAt), describeFoldTime(head.MergedAt))
	}
	return described
}

func describeCloseMerges(pulls []MergedPullRequest) []string {
	described := make([]string, len(pulls))
	for index, pull := range pulls {
		described[index] = fmt.Sprintf("%s#%d base=%s head=%s merge=%s rule=%d merged=%s",
			pull.Repo, pull.Number, pull.BaseRef, pull.HeadSHA, pull.MergeCommitSHA, pull.AttributionRule, describeFoldTime(pull.MergedAt))
	}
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
	heads, err := attributor.HeadsAttributedTo(ctx, q, issue, HeadAnswers{}, nil)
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
		if at < 0 || facts.Predicates[at].Stored != stored || facts.Predicates[at].Unattributed != unattributed {
			t.Errorf("%s: the snapshot's predicate at %s@%s = %+v (found %t), want HeadStoredAt's stored %t, unattributed %t",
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
			want, err := storedCommitHold(ctx, q, key.Repo, landing.HeadSHA, key.Merge)
			if err != nil {
				t.Fatalf("%s: storedCommitHold: %v", view, err)
			}
			if got := closeFactHold(facts, key.Repo, landing.HeadSHA, key.Merge); got != want {
				t.Errorf("%s: the snapshot says %s's landing head %s %s %s, want the stored answer %s", view, key.Branch, landing.HeadSHA, got, key.Merge, want)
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
		want, err := storedCommitHold(ctx, q, key.Repo, key.Commit, key.Merge)
		if err != nil {
			t.Fatalf("%s: storedCommitHold: %v", view, err)
		}
		if got := closeFactHold(facts, key.Repo, key.Commit, key.Merge); got != want {
			t.Errorf("%s: the snapshot says %s %s %s, want the stored answer %s", view, key.Commit, got, key.Merge, want)
		}
	}
}

func closeFactHold(facts CloseFacts, repo, commit, merge string) HoldAnswer {
	at := slices.IndexFunc(facts.Holds, func(fact CloseHoldFact) bool {
		return strings.EqualFold(fact.Repo, repo) && fact.Commit == commit && fact.Merge == merge
	})
	if at < 0 {
		return HoldUnknown
	}
	answer, _ := facts.Holds[at].Answer()
	return answer
}

// If this test fails because it is brittle, delete it.
func TestReadCloseFactsAnswersEachKeyAsItsOneKeyReadDoes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 81)
	closeFactsRow(t, ctx, pool, deliveryRepo, 10, closeFactsMerged, "legion/"+issue, "merged", issue, closeFactsMerge, true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 11, closeFactsOpen, "legion/"+issue+"-b", "open", issue, "", true)
	closeFactsRow(t, ctx, pool, deliveryRepo, 12, closeFactsLoose, "legion/other", "open", "", "", false)
	closeFactsRow(t, ctx, pool, deliveryRepo, 13, closeFactsClosed, "legion/closed", "closed", "", "", false)
	closeFactsRow(t, ctx, pool, deliveryRepo, 20, closeFactsLanding, closeFactsBranch, "merged", "", closeFactsLanded, true)
	closeFactsRow(t, ctx, pool, "acme/tools", 5, closeFactsToolsHead, "legion/tools", "merged", "", closeFactsToolsMrg, true)
	closeFactsRow(t, ctx, pool, gadgetsRepo, 7, closeFactsGadget, "legion/gadgets", "merged", "", closeFactsGadgetMrg, true)
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, closeFactsToolsURL); err != nil {
		t.Fatalf("link %s to %s: %v", issue, closeFactsToolsURL, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at) values (lower($1), 'main', $2, true, now())
	`, deliveryRepo, closeFactsLoose); err != nil {
		t.Fatalf("store a branch answer: %v", err)
	}
	for _, hold := range []struct {
		commit string
		holds  bool
	}{{closeFactsLanding, true}, {closeFactsOpen, false}} {
		if _, err := pool.Exec(ctx, `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
		`, deliveryRepo, hold.commit, closeFactsMerge, hold.holds); err != nil {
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
		Edit: &CloseBasisEdit{Links: &links},
	}

	snapshot, err := ReadCloseFacts(ctx, pool, issue, queries, HeadAnswers{})
	if err != nil {
		t.Fatalf("ReadCloseFacts: %v", err)
	}
	if !snapshot.Found || snapshot.Proposed == nil {
		t.Fatalf("ReadCloseFacts found the issue %t and read a proposed view %t, want both", snapshot.Found, snapshot.Proposed != nil)
	}
	if !slices.ContainsFunc(snapshot.Stored.Holds, func(fact CloseHoldFact) bool { return fact.Commit == closeFactsLanding }) {
		t.Fatalf("the snapshot holds %v, want the ancestry of the landing's head the landing key asks", snapshot.Stored.Holds)
	}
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
