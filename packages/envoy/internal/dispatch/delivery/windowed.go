package delivery

import (
	"fmt"
	"time"
)

const minimumListingWindow = time.Second

const githubResultCap = 1000

func wholeWindowLimit(since, until time.Time, maxResults int) int {
	if canHalveWindow(since, until) {
		return min(maxResults, githubResultCap)
	}
	return githubResultCap
}

func canHalveWindow(since, until time.Time) bool {
	return until.Sub(since) >= 2*minimumListingWindow
}

func walkWindowed[T any](
	since, until time.Time,
	scope string,
	maxResults int,
	newFetcher func(since, until time.Time) func() ([]T, int, error),
	visit func(leafUntil time.Time, items []T) error,
) error {
	fetch := newFetcher(since, until)
	first, total, err := fetch()
	if err != nil {
		return fmt.Errorf("%s in [%s, %s]: %w", scope, formatWindowBound(since), formatWindowBound(until), err)
	}

	if total > maxResults && canHalveWindow(since, until) {
		mid := since.Add(until.Sub(since) / 2)
		if err := walkWindowed(since, mid, scope, maxResults, newFetcher, visit); err != nil {
			return err
		}
		return walkWindowed(mid.Add(minimumListingWindow), until, scope, maxResults, newFetcher, visit)
	}
	if total > githubResultCap {
		return fmt.Errorf("%s: %d results in the window [%s, %s], which cannot be narrowed further",
			scope, total, formatWindowBound(since), formatWindowBound(until))
	}

	results := first
	for len(results) < total {
		items, _, err := fetch()
		if err != nil {
			return fmt.Errorf("%s in [%s, %s]: %w", scope, formatWindowBound(since), formatWindowBound(until), err)
		}
		if len(items) == 0 {
			break
		}
		results = append(results, items...)
	}
	return visit(until, results)
}

func formatWindowBound(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
