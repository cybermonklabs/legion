package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestPendingHalfPagesAdvancePastRetainedOpenWork(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	g := group(t, p, "acme/widgets", day)
	original := g.Members
	g.Members = g.Members[2:]
	record(t, s, g)
	makeSplit := func(members []mergebot.Member, base string) mergebot.Staging {
		st := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: base, Members: members}
		if ok, err := s.StartStaging(t.Context(), st, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if ok, err := s.EndStaging(t.Context(), g.Repo, st.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{members[0].Number}, {members[1].Number}}, mergebot.ModeLand); err != nil || !ok {
			t.Fatal(ok, err)
		}
		return st
	}
	for n := range 9 {
		makeSplit(original[:2], string(rune('a'+n)))
	}
	newer := makeSplit([]mergebot.Member{original[2], {Number: 10, Head: "head-10"}}, "newer")
	var now time.Time
	if err := p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	for _, member := range original[:2] {
		if err := delivery.UpsertPullRequestHead(t.Context(), p, nil, delivery.PullRequestHead{Repo: g.Repo, Number: member.Number, HeadSHA: member.Head, HeadRef: "work", BaseRef: "main", State: "open", CheckedAt: &now}); err != nil {
			t.Fatal(err)
		}
	}
	found := false
	for range 5 {
		split, half, ok, err := s.NextHalf(t.Context(), g.Repo, nil)
		if err != nil && err != mergebot.ErrStagingHalfSelectionBudget {
			t.Fatal(err)
		}
		if ok {
			if split.ID != newer.ID || len(half) != 1 || half[0] != 9 {
				t.Fatalf("wrong paginated work selected: %s %v", split.ID, half)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatal("retained open halves starved the later eligible page")
	}
	var consumed int
	if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings where cardinality(consumed_halves)>0`).Scan(&consumed); err != nil || consumed != 0 {
		t.Fatalf("unchanged open work was retired to make progress: %d %v", consumed, err)
	}
}
