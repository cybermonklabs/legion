package rank

import "context"

// List is one ordered list of ranks, as the store that holds it reads it for a row that takes a new
// place: each rank of the list but that row's own, compared byte by byte (Postgres' collation "C").
// Next is the lowest rank above after, and below before unless before is "". Previous is the highest
// rank below before, and Last the highest of all. Each answers "" where the list holds no such rank.
type List interface {
	Next(ctx context.Context, after, before string) (string, error)
	Previous(ctx context.Context, before string) (string, error)
	Last(ctx context.Context) (string, error)
}

// Place makes a rank for a row of list that sorts after after and before before ("" for either is
// unbounded, and "" for both is the end of the list). It makes it beside the bound that it starts
// from, so no row of the list stands between the two: after where the caller names it, else before.
// The caller holds the lock of the list's ranks from before this read until its transaction ends, so
// two writes that hold that lock never make one rank. Where no key fits between the bound and its
// neighbour (Fits), it answers what Between answers.
func Place(ctx context.Context, list List, after, before string) (string, error) {
	ranks, err := PlaceRun(ctx, list, after, before, 1)
	if err != nil {
		return "", err
	}
	return ranks[0], nil
}

// PlaceRun is Place for count rows that stand one after the other, in the order of the answer. They
// take each key that is free below the next rank before a row passes that rank: where the next rank
// is the bound followed by '0's, a key that Between makes can leave free keys below it. A row after
// the first for which no key fits below the next rank takes the first free place above that rank.
func PlaceRun(ctx context.Context, list List, after, before string, count int) ([]string, error) {
	var err error
	switch {
	case after != "":
		var next string
		if next, err = list.Next(ctx, after, before); next != "" {
			before = next
		}
	case before != "":
		after, err = list.Previous(ctx, before)
	default:
		after, err = list.Last(ctx)
	}
	if err != nil {
		return nil, err
	}
	ranks := make([]string, count)
	for i := range ranks {
		for i > 0 && !Fits(after, before) {
			after = max(after, before)
			if before, err = list.Next(ctx, after, ""); err != nil {
				return nil, err
			}
		}
		if count > 1 && zerosAfter(after, before) > 1 {
			after += "0"
		} else {
			after = Between(after, before)
		}
		ranks[i] = after
	}
	return ranks, nil
}
