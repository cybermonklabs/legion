package cievents

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Reader reads Dispatch's CI record of one head (Read): the one read of CI evidence the results
// routes, the check states settler and the merge bot gate make.
type Reader interface {
	Read(ctx context.Context, repo, sha string) (Head, error)
}

// StoreReader is the Reader of the record in a database.
type StoreReader struct {
	Queryer store.Queryer
}

// Read is the record of repo at sha in r's database (Read).
func (r StoreReader) Read(ctx context.Context, repo, sha string) (Head, error) {
	return Read(ctx, r.Queryer, repo, sha)
}

// SelectionInput is what INFRA-7388's selection (cichecks.Select) reads of h: each run the record
// holds, with its App, suite, start, end, status, conclusion and URL, and, for each check-run name,
// the gap that touches it (Head.Touched), worded. A head the record holds no row of touches every
// name, so missing evidence reads unread, never absent. The caller sets the CI checks map, whether
// the head is an open pull request's current head, and the words that name the head.
func SelectionInput(h Head) cichecks.Head {
	input := cichecks.Head{Runs: make([]cichecks.Run, 0, len(h.Runs))}
	for _, run := range h.Runs {
		input.Runs = append(input.Runs, cichecks.Run{
			ID: run.ID, Name: run.Name, AppID: run.AppID, AppSlug: run.AppSlug, SuiteID: run.CheckSuiteID,
			Status: string(run.Status), Conclusion: string(run.Conclusion), StartedAt: run.StartedAt,
			CompletedAt: run.CompletedAt, URL: run.URL,
		})
	}
	if !h.Known {
		input.Unread = func(string) (string, bool) {
			return "the record holds no row of the head, since no GitHub delivery, repair or backfill answer of its CI has reached Dispatch", true
		}
		return input
	}
	input.Unread = func(name string) (string, bool) {
		gap, touched := h.Touched(name)
		if !touched {
			return "", false
		}
		return gap.words(), true
	}
	return input
}

// words says what g lacks, as a detail names it.
func (g Gap) words() string {
	suite := "a check suite the record does not know"
	if g.SuiteID != 0 {
		suite = fmt.Sprintf("check suite %d", g.SuiteID)
	}
	switch g.Reason {
	case GapUnresolved:
		return fmt.Sprintf("two completed states of a run of %s differ, and no read of GitHub has settled them", suite)
	case GapBodyOmitted:
		return fmt.Sprintf("the CI lane carried a delivery of a run of %s without its body, and no read of GitHub has filled it", suite)
	case GapGone:
		return fmt.Sprintf("GitHub answered 404 or 410 to a read of a run of %s", suite)
	}
	return fmt.Sprintf("the record holds a gap of %s (%s)", suite, g.Reason)
}
