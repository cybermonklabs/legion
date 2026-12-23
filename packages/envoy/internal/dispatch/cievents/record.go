package cievents

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	GapUnresolved  = "unresolved"
	GapBodyOmitted = "body_omitted"
	GapGone        = "gone"
)

type Gap struct {
	SuiteID int64
	Name    string
	Reason  string
}

type Head struct {
	Runs       []cievidence.CheckRun
	Known      bool
	Missing    []Gap
	Generation uint64
}

func (h Head) Whole() bool { return len(h.Missing) == 0 }

func (h Head) Touched(name string) (Gap, bool) {
	for _, gap := range h.Missing {
		switch {
		case gap.Name != "":
			if gap.Name == name {
				return gap, true
			}
		case gap.SuiteID == 0 || !h.holds(name, 0) || h.holds(name, gap.SuiteID):
			return gap, true
		}
	}
	return Gap{}, false
}

func (h Head) holds(name string, suiteID int64) bool {
	return slices.ContainsFunc(h.Runs, func(run cievidence.CheckRun) bool {
		return run.Name == name && (suiteID == 0 || run.CheckSuiteID == suiteID)
	})
}

const headRows = `select ` + runColumns + ` from ci_check_runs where lower(repo) = lower($1) and head_sha = $2
	union all
	select ` + runColumns + ` from ci_check_runs where head_sha = $2 and lower(repo) <> lower($1) and repository_id = (
		select repository_id from ci_check_runs where lower(repo) = lower($1) and repository_id <> 0
		order by lower(repo), head_sha limit 1)
	order by check_run_id`

func Read(ctx context.Context, q store.Queryer, repo, sha string) (Head, error) {
	rows, err := q.Query(ctx, headRows, repo, sha)
	if err != nil {
		return Head{}, fmt.Errorf("cievents: read the record of %s@%s: %w", repo, sha, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runRow, error) {
		var r runRow
		return r, row.Scan(r.scanTargets()...)
	})
	if err != nil {
		return Head{}, fmt.Errorf("cievents: read the record of %s@%s: %w", repo, sha, err)
	}
	var head Head
	var newestEpoch, newestSeq int64
	var gone []runRow
	for i := range held {
		r := &held[i]
		head.Known = true
		if !positionAfter(newestEpoch, newestSeq, r.StreamEpoch, r.StreamSeq) {
			newestEpoch, newestSeq = r.StreamEpoch, r.StreamSeq
		}
		named := r.Status != ""
		if named {
			head.Runs = append(head.Runs, r.checkRun())
		}
		if r.Unresolved {
			head.Missing = append(head.Missing, Gap{SuiteID: r.CheckSuiteID, Name: r.Name, Reason: GapUnresolved})
		}
		if r.BodyOmitted {
			gap := Gap{Reason: GapBodyOmitted}
			if named {
				gap.SuiteID, gap.Name = r.CheckSuiteID, r.Name
			}
			head.Missing = append(head.Missing, gap)
		}
		if r.Gone {
			gone = append(gone, *r)
		}
	}
	for _, r := range gone {
		head.Missing = append(head.Missing, head.goneGaps(r)...)
	}
	head.Generation = uint64(newestSeq)
	return head, nil
}

func (h Head) goneGaps(r runRow) []Gap {
	if r.Status == "" || r.CheckSuiteID == 0 {
		return []Gap{{Reason: GapGone}}
	}
	var names []string
	for _, run := range h.Runs {
		if run.CheckSuiteID == r.CheckSuiteID && !slices.Contains(names, run.Name) {
			names = append(names, run.Name)
		}
	}
	gaps := make([]Gap, 0, len(names))
	for _, name := range names {
		gaps = append(gaps, Gap{SuiteID: r.CheckSuiteID, Name: name, Reason: GapGone})
	}
	return gaps
}

func RecordParkedRead(ctx context.Context, tx pgx.Tx, r *contracts.CIRepair, publishedAt time.Time) error {
	if r == nil || !r.IsRead() || r.Kind != contracts.GithubCheckRun || r.ObjectID <= 0 {
		return nil
	}
	readAt := r.ReadAt
	if readAt.IsZero() {
		readAt = publishedAt
	}
	if _, err := tx.Exec(ctx, `update ci_check_runs set read_at = $2, read_status = 0, read_phase = $3
		where check_run_id = $1 and (read_at is null or read_at <= $2)`,
		r.ObjectID, readAt, nullText(clean(r.Phase))); err != nil {
		return fmt.Errorf("cievents: record the parked read of check run %d: %w", r.ObjectID, err)
	}
	return nil
}
