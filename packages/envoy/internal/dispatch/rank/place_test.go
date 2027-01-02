package rank

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"
)

type sortedRanks []string

func (l sortedRanks) first(ranks []string, holds func(string) bool) (string, error) {
	if at := slices.IndexFunc(ranks, holds); at >= 0 {
		return ranks[at], nil
	}
	return "", nil
}

func (l sortedRanks) Next(_ context.Context, after, before string) (string, error) {
	return l.first(l, func(rank string) bool { return rank > after && (before == "" || rank < before) })
}

func (l sortedRanks) Previous(_ context.Context, before string) (string, error) {
	descending := slices.Clone(l)
	slices.Reverse(descending)
	return l.first(descending, func(rank string) bool { return rank < before })
}

func (l sortedRanks) Last(context.Context) (string, error) {
	if len(l) == 0 {
		return "", nil
	}
	return l[len(l)-1], nil
}

func TestARunOfRanksStandsInOrderBesideTheBoundItStartsFrom(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	var list sortedRanks
	for range 300 {
		after, before, at := "", "", len(list)
		switch kind := random.IntN(4); {
		case len(list) == 0 || kind == 0:
		case kind == 1:
			at = random.IntN(len(list)) + 1
			after = list[at-1]
		case kind == 2:
			at = random.IntN(len(list))
			before = list[at]
		default:
			at = random.IntN(len(list)) + 1
			after = list[at-1]
			if last := at + random.IntN(len(list)-at+1); last < len(list) {
				before = list[last]
			}
		}
		made, err := PlaceRun(t.Context(), list, after, before, 1+random.IntN(3))
		if err != nil {
			t.Fatal(err)
		}
		list = slices.Insert(list, at, made...)
		for i := 1; i < len(list); i++ {
			if list[i-1] >= list[i] {
				t.Fatalf("the run %v placed after %q and before %q does not stand at %d in byte order: %q then %q", made, after, before, at, list[i-1], list[i])
			}
		}
	}
}

func TestARunPassesTheNextRankWhereNoneIsFreeBeforeIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		list  sortedRanks
		count int
		want  []string
	}{
		{sortedRanks{"a", "a", "a0"}, 2, []string{"a0U", "b"}},
		{sortedRanks{"a", "a", "a0", "a1"}, 2, []string{"a0U", "a0V"}},
		{sortedRanks{"a", "a", "a00", "a00U"}, 2, []string{"a0", "a00F"}},
		{sortedRanks{"a", "a", "a", "a00"}, 3, []string{"a0", "b", "c"}},
		{sortedRanks{"a", "a", "a", "a0"}, 3, []string{"a0U", "b", "c"}},
		{sortedRanks{"a", "a", "b"}, 2, []string{"aU", "aV"}},
	} {
		made, err := PlaceRun(t.Context(), row.list, "a", "", row.count)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(made, row.want) {
			t.Errorf("%d rows placed after \"a\" in %v: got %v, want %v", row.count, row.list, made, row.want)
		}
	}
}
