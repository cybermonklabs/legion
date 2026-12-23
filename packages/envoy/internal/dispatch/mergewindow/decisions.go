package mergewindow

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// journalReadLimit bounds the undecided journal rows one pass reads of a repository; the
	// rows it leaves wait for the next pass, which their own inserts wake.
	journalReadLimit = 10_000
	// journalLife is how long a journal row is kept: the verdict-time checker reads a day's rows
	// on the days after it.
	journalLife = 30 * 24 * time.Hour
	// dispatchChangeLife is how long a Dispatch change waits for an evaluator's pass to journal
	// it (merge_window_dispatch_changes): a day, far past any outage of the passes that should
	// still journal it once they resume.
	dispatchChangeLife = 24 * time.Hour
)

// The verdicts the decision journal keeps of a pull request the window judged.
const (
	journalHeld   = "held"
	journalFree   = "free"
	journalUnread = "unread"
)

// decision is the verdict one pass decided of one pull request: its head, held, free or unread,
// the holders a held verdict names, and the mergeable reading the pass judged it at.
type decision struct {
	number                   int
	head, verdict, mergeable string
	holders                  []HeadRef
	peerReadUntil            time.Time
}

// boundPeerReads keeps the first deadline for a continuous peer-only gap at this
// head, even when other inputs change. Neither an expired deadline nor keeping a
// publication changes the current verdict or supplies a merge admission.
func boundPeerReads(ctx context.Context, lease *pgxpool.Conn, s Snapshot, e Evaluation, now time.Time) (time.Time, error) {
	if !slices.ContainsFunc(e.Heads, func(h HeadVerdict) bool {
		return slices.ContainsFunc(h.PullRequests, func(v PullRequestVerdict) bool { return v.peerReadOnly })
	}) {
		return time.Time{}, nil
	}
	rows, err := lease.Query(ctx, `select number, head, peer_read_until from merge_window_decisions
		where repo = $1 and verdict = 'unread' and peer_read_until is not null`, s.Repo)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	previous := map[HeadRef]time.Time{}
	for rows.Next() {
		var ref HeadRef
		var until time.Time
		if err := rows.Scan(&ref.Number, &ref.Head, &until); err != nil {
			return time.Time{}, err
		}
		previous[ref] = until
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, err
	}
	var wake time.Time
	for i := range e.Heads {
		h := &e.Heads[i]
		for j := range h.PullRequests {
			v := &h.PullRequests[j]
			if !v.peerReadOnly {
				continue
			}
			v.PeerReadUntil = previous[HeadRef{Number: v.Number, Head: h.Head}]
			if v.PeerReadUntil.IsZero() {
				v.PeerReadUntil = now.Add(GitHubReadBound)
			}
			if now.Before(v.PeerReadUntil) {
				wake = sooner(wake, v.PeerReadUntil)
			}
		}
	}
	return wake, nil
}

func keepPeerReadPublications(s Snapshot, e Evaluation, now time.Time) {
	// A passing GitHub check may itself be the repository's merge gate.
	if slices.Contains(s.RequiredChecks, checknames.MergeWindowCheck) ||
		slices.Contains(s.RequiredChecks, checknames.MergeOrderCheck) {
		return
	}
	for i := range e.Heads {
		h := &e.Heads[i]
		keep, pending := true, false
		for _, v := range h.PullRequests {
			if now.Before(v.PeerReadUntil) {
				pending = true
			} else {
				keep = keep && (v.Kind == Free || v.Kind == Queued)
			}
		}
		h.keepForPeerRead = keep && pending
	}
}

// decisionsOf is the decision of each pull request e judged of s, in number order. A hold or an
// unread fact is the decision a held or not judged verdict says; a pull request that gives way is
// unread too, since the window could not judge it; every other verdict holds nothing, so it is
// free.
func decisionsOf(s Snapshot, e Evaluation) []decision {
	heads := make(map[int]PullRequest, len(s.PullRequests))
	for _, p := range s.PullRequests {
		heads[p.Number] = p
	}
	var decisions []decision
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			p, ok := heads[v.Number]
			if !ok || v.Kind == MergeGroup {
				continue
			}
			d := decision{number: v.Number, head: p.Head, verdict: journalFree, mergeable: p.Mergeable,
				holders: []HeadRef{}, peerReadUntil: v.PeerReadUntil}
			switch v.Kind {
			case Held:
				d.verdict = journalHeld
				for _, holder := range v.Holders {
					if !slices.ContainsFunc(d.holders, func(r HeadRef) bool { return r.Number == holder.Number }) {
						d.holders = append(d.holders, HeadRef{Number: holder.Number, Head: heads[holder.Number].Head})
					}
				}
			case NotJudged, GivesWay:
				d.verdict = journalUnread
			}
			decisions = append(decisions, d)
		}
	}
	slices.SortFunc(decisions, func(a, b decision) int { return a.number - b.number })
	return decisions
}

// undecided is the ids of repo's journal rows no pass has decided, oldest first. classify reads
// them before the snapshot, so each row it reads was committed before that read began, with the
// facts of its event.
func (e *Evaluator) undecided(ctx context.Context, lease *pgxpool.Conn, repo string) ([]int64, error) {
	rows, err := lease.Query(ctx, `select id from merge_window_events where repo = $1 and decided_at is null order by id limit $2`, repo, journalReadLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// decide records decisions, judged of input at now, as repo's decisions, and fills the journal
// rows ids with them: each row's verdict is that of its pull request, "" where the pass judged no
// such pull request, and changed says it differs from the pull request's decision before, where no
// decision and no verdict count as free. A decision that stands as recorded is not written again.
// One transaction holds it all, so a pass whose input did not change fills from what this wrote
// (fillDecided). PruneJournal deletes old rows.
func (e *Evaluator) decide(ctx context.Context, lease *pgxpool.Conn, repo, input string, decisions []decision, ids []int64, now time.Time, judgement int64) error {
	numbers := make([]int32, len(decisions))
	heads, verdicts, holders, mergeables := make([]string, len(decisions)), make([]string, len(decisions)), make([]string, len(decisions)), make([]string, len(decisions))
	peerReadUntil := make([]*time.Time, len(decisions))
	for i, d := range decisions {
		encoded, err := json.Marshal(d.holders)
		if err != nil {
			return err
		}
		numbers[i], heads[i], verdicts[i], holders[i], mergeables[i] = int32(d.number), d.head, d.verdict, string(encoded), d.mergeable
		if !d.peerReadUntil.IsZero() {
			peerReadUntil[i] = &d.peerReadUntil
		}
	}
	tx, err := lease.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `with d as (select * from unnest($2::int[], $3::text[], $4::text[], $5::text[], $8::timestamptz[])
				as d (number, verdict, holders, mergeable, peer_read_until))
			update merge_window_events e set decided_at = $6, verdict = coalesce(d.verdict, ''),
				changed = coalesce(nullif(d.verdict, ''), 'free') <> coalesce(p.verdict, 'free'),
				holders = coalesce(d.holders::jsonb, '[]'::jsonb), mergeable = coalesce(d.mergeable, ''), peer_read_until = d.peer_read_until
			from merge_window_events x
			left join d on d.number = x.number
			left join merge_window_decisions p on p.repo = x.repo and p.number = x.number
			where e.id = x.id and x.repo = $1 and x.id = any($7::bigint[]) and x.decided_at is null`,
			repo, numbers, verdicts, holders, mergeables, now, ids, peerReadUntil); err != nil {
			return err
		}
	}
	// A source event can belong to a different pull request than the changed verdict.
	if _, err := tx.Exec(ctx, `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable, peer_read_until)
		select $1, d.number, d.head, 'peer_read_decision', 'dispatch', $9, $8, $8,
			d.verdict, true, d.holders::jsonb, d.mergeable, d.until
		from unnest($2::int[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[])
			as d (number,head,verdict,holders,mergeable,until)
		left join merge_window_decisions p on p.repo=$1 and p.number=d.number
		left join merge_window_decision_inputs prior on prior.repo=$1
		where (p.peer_read_until is not null or d.until is not null)
			and ((p.head,p.verdict,p.peer_read_until) is distinct from (d.head,d.verdict,d.until)
				or coalesce(p.peer_read_until > prior.decided_at,false) is distinct from coalesce(d.until > $8,false))
			and not exists (select 1 from merge_window_events x
				where x.repo=$1 and x.id=any($10::bigint[]) and x.number=d.number and x.head=d.head)
		on conflict do nothing`, repo, numbers, heads, verdicts, holders, mergeables, peerReadUntil, now, input, ids); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from merge_window_decisions where repo = $1 and not (number = any($2::int[]))`, repo, numbers); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_decisions (repo, number, head, verdict, holders, mergeable, peer_read_until)
		select $1, d.number, d.head, d.verdict, d.holders::jsonb, d.mergeable, d.peer_read_until
		from unnest($2::int[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[]) as d (number, head, verdict, holders, mergeable, peer_read_until)
		on conflict (repo, number) do update set head = excluded.head, verdict = excluded.verdict, holders = excluded.holders,
			mergeable = excluded.mergeable, peer_read_until = excluded.peer_read_until
		where (merge_window_decisions.head, merge_window_decisions.verdict, merge_window_decisions.holders, merge_window_decisions.mergeable, merge_window_decisions.peer_read_until)
			is distinct from (excluded.head, excluded.verdict, excluded.holders, excluded.mergeable, excluded.peer_read_until)`,
		repo, numbers, heads, verdicts, holders, mergeables, peerReadUntil); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_decision_inputs (repo, input, decided_at, judgement) values ($1, $2, $3, $4)
		on conflict (repo) do update set input = excluded.input, decided_at = excluded.decided_at, judgement = excluded.judgement`,
		repo, input, now, judgement); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// fillDecided fills the journal rows ids of repo at now from the decisions the last judged pass
// recorded, which classify found are of the input this pass read: the input did not change, so
// those verdicts stand, and no row's verdict changed.
func (e *Evaluator) fillDecided(ctx context.Context, lease *pgxpool.Conn, repo string, ids []int64, now time.Time) error {
	_, err := lease.Exec(ctx, `update merge_window_events e set decided_at = $3, verdict = coalesce(d.verdict, ''), changed = false,
			holders = coalesce(d.holders, '[]'::jsonb), mergeable = coalesce(d.mergeable, ''), peer_read_until = d.peer_read_until
		from merge_window_events x
		left join merge_window_decisions d on d.repo = x.repo and d.number = x.number
		where e.id = x.id and x.repo = $1 and x.id = any($2::bigint[]) and x.decided_at is null`, repo, ids, now)
	return err
}

// RunJournalPrune runs PruneJournal at once and then every PassInterval until ctx ends. Every
// process runs it, whether or not its window runs: two processes delete the same rows, so no lease
// orders them, and a process whose evaluator does not run still bounds the tables.
func RunJournalPrune(ctx context.Context, pool *store.Pool, log *slog.Logger) {
	ticker := time.NewTicker(PassInterval)
	defer ticker.Stop()
	for {
		if err := PruneJournal(ctx, pool, time.Now()); err != nil && ctx.Err() == nil {
			log.Warn("dispatch: merge window: prune the decision journal", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// PruneJournal deletes, as of now, the journal rows of every repository whose event is older than
// journalLife, decided or not, so a repository the window stopped reading, and a row no pass
// decided, are not kept for ever; each Dispatch change no evaluator journalled within
// dispatchChangeLife, which a Dispatch whose window stopped running would otherwise keep; and each
// write of the held label older than labelWriteLife that does not count (countedLabelWrite), or
// that a later counted write of its pull request followed, so the last counted write of each pull
// request stays (removeOwnLabels reads it).
func PruneJournal(ctx context.Context, pool *store.Pool, now time.Time) error {
	if _, err := pool.Exec(ctx, `delete from merge_window_events where event_at < $1`, now.Add(-journalLife)); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `delete from merge_window_dispatch_changes where changed_at < $1`, now.Add(-dispatchChangeLife)); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, `delete from merge_window_label_writes w where w.written_at < $1 and (not `+countedLabelWrite("w")+`
		or exists (select from merge_window_label_writes l where l.repo = w.repo and l.number = w.number and l.id > w.id and `+countedLabelWrite("l")+`))`,
		now.Add(-labelWriteLife))
	return err
}
