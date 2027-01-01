package mergebotstore_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestStackConversionsAnswersTheRecordedChainsOfABottomLayerInTheirOrder(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	layer := func(number int, head string) mergebot.Member { return mergebot.Member{Number: number, Head: head} }
	conversions := func(repo string, bottom mergebot.Member) [][]mergebot.Member {
		t.Helper()
		chains, err := s.StackConversions(ctx, repo, bottom)
		if err != nil {
			t.Fatalf("read the stacks of %s whose bottom is %v: %v", repo, bottom, err)
		}
		return chains
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from merge_bot_stack_conversions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if chains := conversions("acme/widgets", layer(1, "a")); len(chains) != 0 {
		t.Fatalf("before any record the stacks of 1@a are %v, want none", chains)
	}
	tall := []mergebot.Member{layer(1, "a"), layer(2, "b"), layer(3, "c")}
	short := []mergebot.Member{layer(1, "a"), layer(2, "b")}
	moved := []mergebot.Member{layer(1, "x"), layer(2, "b")}
	elsewhere := []mergebot.Member{layer(5, "a"), layer(6, "b")}
	for _, record := range []struct {
		repo  string
		chain []mergebot.Member
	}{
		{"Acme/Widgets", tall},
		{"acme/widgets", short},
		{"acme/widgets", moved},
		{"ACME/WIDGETS", elsewhere},
		{"acme/gadgets", short},
	} {
		if err := s.RecordStackConversion(ctx, record.repo, record.chain); err != nil {
			t.Fatalf("record %v in %s: %v", record.chain, record.repo, err)
		}
	}

	ranked := layer(1, "a")
	ranked.Rank, ranked.Lower = mergewindow.DeliveryRank{Known: true, HasIssue: true}, 7
	for _, read := range []struct {
		name   string
		repo   string
		bottom mergebot.Member
		want   [][]mergebot.Member
	}{
		{"1@a", "Acme/Widgets", layer(1, "a"), [][]mergebot.Member{tall, short}},
		{"1@a with a rank and a lower layer", "acme/widgets", ranked, [][]mergebot.Member{tall, short}},
		{"1@x", "acme/widgets", layer(1, "x"), [][]mergebot.Member{moved}},
		{"2@b, a layer above the bottom", "acme/widgets", layer(2, "b"), nil},
		{"5@x, a number at another head", "acme/widgets", layer(5, "x"), nil},
		{"1@a in another repository", "ACME/gadgets", layer(1, "a"), [][]mergebot.Member{short}},
		{"1@a in a repository with no record", "acme/other", layer(1, "a"), nil},
	} {
		got := conversions(read.repo, read.bottom)
		if len(got) == 0 && len(read.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, read.want) {
			t.Errorf("the stacks of %s in %s are %s, want %s", read.name, read.repo, chainsText(got), chainsText(read.want))
		}
	}

	if err := s.RecordStackConversion(ctx, "acme/widgets", tall); err != nil {
		t.Fatalf("record %v again: %v", tall, err)
	}
	if n := rows(); n != 5 {
		t.Errorf("after a repeat record the table holds %d rows, want 5", n)
	}
	if got, want := conversions("acme/widgets", layer(1, "a")), [][]mergebot.Member{tall, short}; !reflect.DeepEqual(got, want) {
		t.Errorf("after a repeat record the stacks of 1@a are %s, want %s", chainsText(got), chainsText(want))
	}
	var stored []string
	if err := pool.QueryRow(ctx, `select array_agg(distinct repo order by repo) from merge_bot_stack_conversions`).Scan(&stored); err != nil ||
		!reflect.DeepEqual(stored, []string{"acme/gadgets", "acme/widgets"}) {
		t.Errorf("the stored repositories are %q, %v; want them in lower case", stored, err)
	}
}

func chainsText(chains [][]mergebot.Member) string {
	texts := make([]string, len(chains))
	for i, chain := range chains {
		layers := make([]string, len(chain))
		for j, m := range chain {
			layers[j] = fmt.Sprintf("%d@%s", m.Number, m.Head)
		}
		texts[i] = "[" + strings.Join(layers, " ") + "]"
	}
	return "[" + strings.Join(texts, " ") + "]"
}
