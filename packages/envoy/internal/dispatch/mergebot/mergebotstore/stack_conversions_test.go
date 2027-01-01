package mergebotstore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestAStackConversionIsRecordedForExactlyItsChain(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	chain := []mergebot.Member{{Number: 7, Head: "head-7"}, {Number: 8, Head: "head-8"}, {Number: 9, Head: "head-9"}}
	recorded := func(repo string, chain []mergebot.Member) bool {
		t.Helper()
		found, err := s.StackConversionRecorded(ctx, repo, chain)
		if err != nil {
			t.Fatalf("read whether %s records %v: %v", repo, chain, err)
		}
		return found
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from merge_bot_stack_conversions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if recorded(repo, chain) {
		t.Fatalf("%v reads recorded before any record", chain)
	}
	if err := s.RecordStackConversion(ctx, "Acme/Widgets", chain); err != nil {
		t.Fatalf("record %v: %v", chain, err)
	}
	if !recorded(repo, chain) {
		t.Fatalf("%v reads not recorded after its record", chain)
	}
	if !recorded("ACME/WIDGETS", chain) {
		t.Errorf("%v reads not recorded under another case of its repository", chain)
	}
	ranked := slices.Clone(chain)
	for i := range ranked {
		ranked[i].Rank, ranked[i].Lower = mergewindow.DeliveryRank{Known: true, HasIssue: true}, 100+i
	}
	if !recorded(repo, ranked) {
		t.Errorf("%v reads not recorded with other ranks and lower layers", ranked)
	}

	otherHead := slices.Clone(chain)
	otherHead[1].Head = "head-8-rebased"
	for _, other := range []struct {
		name  string
		repo  string
		chain []mergebot.Member
	}{
		{"the same numbers at one other head", repo, otherHead},
		{"another order", repo, []mergebot.Member{chain[1], chain[0], chain[2]}},
		{"a prefix", repo, chain[:2]},
		{"a longer chain", repo, append(slices.Clone(chain), mergebot.Member{Number: 10, Head: "head-10"})},
		{"the heads under other numbers", repo, []mergebot.Member{{Number: 17, Head: "head-7"}, {Number: 18, Head: "head-8"}, {Number: 19, Head: "head-9"}}},
		{"no layer", repo, nil},
		{"another repository", "acme/gadgets", chain},
	} {
		if recorded(other.repo, other.chain) {
			t.Errorf("%s, %v in %s, reads recorded", other.name, other.chain, other.repo)
		}
	}

	for _, again := range []string{repo, "ACME/widgets"} {
		if err := s.RecordStackConversion(ctx, again, ranked); err != nil {
			t.Fatalf("record %v again in %s: %v", chain, again, err)
		}
	}
	if n := rows(); n != 1 {
		t.Fatalf("after three records of one chain the table holds %d rows, want 1", n)
	}
	if err := s.RecordStackConversion(ctx, repo, otherHead); err != nil {
		t.Fatalf("record %v: %v", otherHead, err)
	}
	if n := rows(); n != 2 || !recorded(repo, otherHead) || !recorded(repo, chain) {
		t.Fatalf("after a record of %v the table holds %d rows, and both chains read recorded = %t, %t; want 2 rows and both",
			otherHead, n, recorded(repo, otherHead), recorded(repo, chain))
	}
	var stored string
	if err := pool.QueryRow(ctx, `select repo from merge_bot_stack_conversions limit 1`).Scan(&stored); err != nil || stored != repo {
		t.Fatalf("the stored repository is %q, %v; want %q", stored, err, repo)
	}
}
