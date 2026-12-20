package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
// ordered by check-run id; Known, whether the record holds any row of the head; Missing, its gaps;
// and Generation, the stream sequence of the newest stream position among its rows, epoch first.
type Head struct {
	Runs       []cievidence.CheckRun
	Known      bool
	Missing    []Gap
	Generation uint64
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
const headRows = `select ` + runSelect + ` from ci_check_runs where lower(repo) = lower($1) and head_sha = $2
	union all
	select ` + runSelect + ` from ci_check_runs where head_sha = $2 and lower(repo) <> lower($1) and repository_id = (
		select repository_id from ci_check_runs where lower(repo) = lower($1) and repository_id <> 0
		order by lower(repo), head_sha limit 1)
	order by check_run_id`

// Read is the CI record of repo (owner/name) at the commit sha. Missing names each run the
// record holds unresolved, stored from a marker with no read since (body omitted), or gone: a run
// of known name touches its own name; a gone run touches every name of its suite; a run the record
// knows no name or suite of touches every name. A stub row is no run of the head: a gone stub
// touches the names of the suite its workflow job names, and every name where none does.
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
		if r.Stub {
			if r.Gone {
				gone = append(gone, *r)
			}
			continue
		}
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
		if r.Stub {
			gap, err := stubGoneGap(ctx, q, r.ID)
			if err != nil {
				return Head{}, fmt.Errorf("cievents: read the record of %s@%s: %w", repo, sha, err)
			}
			head.Missing = append(head.Missing, gap)
			continue
		}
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

// stubGoneGap is the gap of a gone stub of run id: its suite is the one the workflow run of its
// workflow job (job id = check-run id) names, so the gap touches that suite's names and every name
// the head does not hold; with no such job it touches every name.
func stubGoneGap(ctx context.Context, q store.Queryer, id int64) (Gap, error) {
	var suite int64
	err := q.QueryRow(ctx, `select w.check_suite_id from ci_workflow_jobs j
		join ci_workflow_runs w on w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub
		where j.job_id = $1`, id).Scan(&suite)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Gap{}, fmt.Errorf("read the suite of gone check run %d: %w", id, err)
	}
	return Gap{SuiteID: suite, Reason: GapGone}, nil
}

// RecordParkedRead records a repair answer the intake parked, msg, as a read of the object it
// names, so it counts as a read for the repair's wait (plan D6, D7): the object's read_at (the
// answer's read time, or the message's publish time where it names none), read_status 0 and
// read_phase, on its row, or on a stub where the record lacks it, whose position and claim are the
// message's. A newer read already recorded stays. It writes nothing for a replay, which reads
// nothing, or for a kind whose table this build lacks (check_run alone).
func RecordParkedRead(ctx context.Context, tx pgx.Tx, msg Message) error {
	r := msg.Repair
	if r == nil || !r.IsRead() || r.Kind != contracts.GithubCheckRun || r.ObjectID <= 0 {
		return nil
	}
	readAt := r.ReadAt
	if readAt.IsZero() {
		readAt = msg.PublishedAt
	}
	if _, err := tx.Exec(ctx, `insert into ci_check_runs (check_run_id, repo, head_sha, stub, first_stored_at,
			last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
		on conflict (check_run_id) do update set read_at = excluded.read_at, read_status = 0, read_phase = excluded.read_phase
		where ci_check_runs.read_at is null or ci_check_runs.read_at <= excluded.read_at`,
		r.ObjectID, clean(r.Repo), clean(r.HeadSHA), msg.PublishedAt, readAt, nullText(clean(r.Phase)),
		int64(msg.StreamSeq), msg.StreamEpoch, clean(msg.ID)); err != nil {
		return fmt.Errorf("cievents: record the parked read of check run %d: %w", r.ObjectID, err)
	}
	return nil
}
