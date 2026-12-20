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

// The reasons a Gap gives (plan D5). This build's record holds check runs alone; the suites' gaps
// come with their tables (W2-E2).
const (
	// GapUnresolved: two completed states of the run differ and no read answer has settled them.
	GapUnresolved = "unresolved"
	// GapBodyOmitted: the lane carried a delivery of the run as a marker, its body left out, and no
	// read answer since has read the run.
	GapBodyOmitted = "body_omitted"
	// GapGone: GitHub answered 404 or 410 to a read of the run itself.
	GapGone = "gone"
)

// Gap is one entry of Head.Missing: what keeps the names it touches from reading as passed.
// SuiteID is the check suite it is of (0 where unknown); Name the check-run name it touches, ""
// where its names are not known; Reason one of the Gap reasons.
type Gap struct {
	SuiteID int64
	Name    string
	Reason  string
}

// Head is the CI record of one head (lower(repo), sha): every run the record holds a state of,
// ordered by check-run id; Facts, the record's further facts of each of those runs by check-run id;
// Known, whether the record holds any row of the head; Missing, its gaps; and Generation, the
// stream sequence of the newest stream position among its rows, epoch first.
type Head struct {
	Runs       []cievidence.CheckRun
	Facts      map[int64]RunFacts
	Known      bool
	Missing    []Gap
	Generation uint64
}

// RunFacts are a run's facts the record keeps beside its cievidence state: GitHub's external_id
// ("" where none was sent), which a writer finds a run it created by when the create's response was
// lost, and the hex digest of the run's whole output (contracts.CheckRunOutputDigest), "" where the
// record does not know it, which a writer compares to tell whether a run's output changed without
// reading GitHub. An empty digest equals no other, an empty one included.
type RunFacts struct {
	ExternalID   string
	OutputDigest string
}

// Whole reports whether no gap touches any name of the head.
func (h Head) Whole() bool { return len(h.Missing) == 0 }

// Touched is the first gap that touches the check-run name name, and whether one does. A gap of a
// name touches that name; a gap whose names are not known touches every name of its suite and
// every name the record does not hold at the head, or every name where its suite is unknown.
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

// holds reports whether the head holds a run named name, of suite suiteID (any suite for 0).
func (h Head) holds(name string, suiteID int64) bool {
	return slices.ContainsFunc(h.Runs, func(run cievidence.CheckRun) bool {
		return run.Name == name && (suiteID == 0 || run.CheckSuiteID == suiteID)
	})
}

// headRows reads every row of a head (plan D4) in two arms, each read through an index of its own:
// the rows under repo's spelling, without case (ci_check_runs_head), and the rows under another
// spelling whose repository id a row of repo's spelling names (ci_check_runs_repository_head), so
// a renamed repository's rows stay one head. The id is read in the first index's order, so the
// first row of the spelling that names one answers it.
const headRows = `select ` + runColumns + ` from ci_check_runs where lower(repo) = lower($1) and head_sha = $2
	union all
	select ` + runColumns + ` from ci_check_runs where head_sha = $2 and lower(repo) <> lower($1) and repository_id = (
		select repository_id from ci_check_runs where lower(repo) = lower($1) and repository_id <> 0
		order by lower(repo), head_sha limit 1)
	order by check_run_id`

// Read is the CI record of repo (owner/name) at the commit sha. Missing names each run the
// record holds unresolved, stored from a marker with no read since (body omitted), or gone: a run
// of known name touches its own name; a gone run touches every name of its suite; a run the record
// knows no name or suite of touches every name.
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
			if head.Facts == nil {
				head.Facts = map[int64]RunFacts{}
			}
			head.Facts[r.ID] = RunFacts{ExternalID: r.ExternalID, OutputDigest: r.OutputDigest}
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

// goneGaps are the gaps of r, a gone run: one for each name of its suite the head holds, or one
// touching every name where the record knows no name or suite of it.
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

// RecordParkedRead records a repair answer the intake parked as a read of the object it names, so it
// counts as a read for the repair's wait (plan D6, D7): the object's read_at (the answer's read
// time, or publishedAt where it names none), read_status 0 and read_phase, where this build holds
// the kind's table (check_run alone in this build) and the record holds the object. A newer read
// already recorded stays. It writes nothing for a replay, which reads nothing, for a kind whose table
// this build lacks, or for an object the record does not hold (a stub row records such a read from
// W2-E4 on).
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
