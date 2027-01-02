package mergewindow

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	journalReadLimit   = 10_000
	journalLife        = 30 * 24 * time.Hour
	dispatchChangeLife = 24 * time.Hour
)

const (
	journalHeld             = "held"
	journalFree             = "free"
	journalUnread           = "unread"
	journalNotAdmitted      = "none"
	journalRepositoryUnread = "repository_unread"
)

var journalAdmissionKinds = map[VerdictKind]string{
	Free: "free", Queued: "queued", ConflictsWithBase: "conflicts_with_base", MergeGroup: "merge_group", Held: "held",
	NotJudged: "not_judged", GivesWay: "gives_way", WaitsForCap: "waits_for_cap", WaitsForLayer: "waits_for_layer",
}

type decision struct {
	JournalDecision
	number        int
	holders       []HeadRef
	peerReadUntil time.Time
}

func journalAdmission(s Snapshot, e Evaluation, number int, head string) string {
	i := slices.IndexFunc(e.Admissions, func(a Admission) bool { return a.Number == number && a.Head == head })
	switch {
	case i < 0 && (s.Unread != "" || s.Bot != nil && s.Bot.Unread != ""):
		return journalRepositoryUnread
	case i < 0:
		return journalNotAdmitted
	}
	if name, ok := journalAdmissionKinds[e.Admissions[i].Kind]; ok {
		return name
	}
	return "kind_" + strconv.Itoa(int(e.Admissions[i].Kind))
}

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
	owed := owedReads(s)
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
			// A read owed past its bound has been missing since it was owed, as the check counts
			// it (missingSince), so the label gives way with the check.
			for _, fact := range v.Unread {
				if at, ok := owed[fact]; ok {
					v.PeerReadUntil = sooner(v.PeerReadUntil, at.Add(GitHubReadBound))
				}
			}
			if now.Before(v.PeerReadUntil) {
				wake = sooner(wake, v.PeerReadUntil)
			}
		}
	}
	return wake, nil
}

// owedReads is, by its fact (owedReadFact), the moment each read a pull request owes past
// GitHubReadBound was owed from.
func owedReads(s Snapshot) map[string]time.Time {
	owed := map[string]time.Time{}
	for _, p := range s.PullRequests {
		if p.ReadOwedSince != nil {
			owed[p.owedReadFact()] = *p.ReadOwedSince
		}
	}
	return owed
}

type missingFacts struct {
	JudgedAt time.Time            `json:"judged_at"`
	Since    map[string]time.Time `json:"since"`
	Heads    map[string]time.Time `json:"heads,omitempty"`
}

func (e *Evaluator) waitForFacts(ctx context.Context, lease *pgxpool.Conn, m *member, s Snapshot, v Evaluation, now time.Time) time.Time {
	var stored missingFacts
	err := lease.QueryRow(ctx, `select coalesce(missing_facts, '{}') from merge_window_passes where repo = $1`, m.repo).Scan(&stored)
	prior, priorHeads := stored.Since, stored.Heads
	if now.Sub(stored.JudgedAt) > 2*GitHubReadBound {
		prior, priorHeads = nil, nil
	}
	missing, waiting := missingSince(s, v, prior, now), waitingSince(s, v, priorHeads, now)
	if err == nil && len(stored.Since)+len(stored.Heads)+len(missing)+len(waiting) > 0 {
		_, err = lease.Exec(ctx, `update merge_window_passes set missing_facts = $2 where repo = $1`, m.repo, missingFacts{JudgedAt: now, Since: missing, Heads: waiting})
	}
	wait := cmp.Or(e.FactWait, GitHubReadBound)
	wake := v.waitForFacts(missing, now, wait)
	wake = sooner(wake, v.boundHeadWaits(waiting, now, wait))
	if err != nil {
		m.log.Error("dispatch: merge window: keep the times facts are missing from", "error", err)
		wake = sooner(wake, now.Add(time.Minute))
	}
	return wake
}

func missingSince(s Snapshot, v Evaluation, prior map[string]time.Time, now time.Time) map[string]time.Time {
	missing := map[string]time.Time{}
	var lacked []string
	if s.Unread != "" {
		lacked = append(lacked, s.Unread)
	}
	if s.Bot != nil && s.Bot.Unread != "" {
		lacked = append(lacked, s.Bot.Unread)
	}
	if len(lacked) > 0 {
		maps.Copy(missing, prior)
	}
	if !s.GiveWay {
		for _, h := range v.Heads {
			for _, p := range h.PullRequests {
				lacked = append(lacked, p.unreadFacts()...)
			}
		}
	}
	owed := owedReads(s)
	for _, fact := range lacked {
		since, known := prior[fact]
		if !known {
			since = now
		}
		if at, ok := owed[fact]; ok && at.Before(since) {
			since = at
		}
		missing[fact] = since
	}
	return missing
}

func waitingSince(s Snapshot, v Evaluation, prior map[string]time.Time, now time.Time) map[string]time.Time {
	waiting := map[string]time.Time{}
	if s.Unread != "" || s.Bot != nil && s.Bot.Unread != "" {
		maps.Copy(waiting, prior)
	}
	if s.GiveWay {
		return waiting
	}
	for _, h := range v.Heads {
		if len(h.onlyLacks()) == 0 {
			continue
		}
		since, known := prior[h.Head]
		if !known {
			since = now
		}
		waiting[h.Head] = since
	}
	return waiting
}

func (v Evaluation) waitForFacts(missing map[string]time.Time, now time.Time, wait time.Duration) time.Time {
	var wake time.Time
	for i := range v.Heads {
		h := &v.Heads[i]
		facts := h.onlyLacks()
		if slices.ContainsFunc(facts, func(fact string) bool { return now.Sub(missing[fact]) >= wait }) {
			continue
		}
		h.waitsFor = facts
		for _, fact := range facts {
			wake = sooner(wake, missing[fact].Add(wait))
		}
	}
	return wake
}

func (v Evaluation) boundHeadWaits(waiting map[string]time.Time, now time.Time, wait time.Duration) time.Time {
	var wake time.Time
	for i := range v.Heads {
		h := &v.Heads[i]
		since, ok := waiting[h.Head]
		if !ok || len(h.waitsFor) == 0 {
			continue
		}
		if h.waitedBound = now.Sub(since) >= wait; !h.waitedBound {
			wake = sooner(wake, since.Add(wait))
		}
	}
	return wake
}

func (h HeadVerdict) onlyLacks() []string {
	if h.Conclusion == "success" {
		return nil
	}
	var facts []string
	for _, p := range h.PullRequests {
		if p.hasConfirmedHold() {
			return nil
		}
		if p.Kind == NotJudged || p.judgedNotJudged {
			facts = append(facts, p.unreadFacts()...)
		}
	}
	slices.Sort(facts)
	return slices.Compact(facts)
}

func (v PullRequestVerdict) unreadFacts() []string {
	if v.judgedNotJudged {
		return v.judgedUnread
	}
	return v.Unread
}

// JournalDecision is what the window's decision journal (merge_window_decisions) records of a pull
// request: the head it judged, its verdict ("held", "free" or "unread"), GitHub's conflict result
// at its base, what the merge bot may land it on (Admission), and whether the window still waits for
// the conflict worker's answer for it (ConflictReadPending). Admission is the kind of the admission
// the pass gave it at that head ("free", "waits_for_cap" and the other verdict kinds in snake case);
// where the pass gave it none, "repository_unread" if the pass read the repository or the merge
// bot's facts as unread, and "none" otherwise. A pass never writes an empty Admission: Store reads
// one for a row that a writer of an earlier build wrote or changed, which no evaluation matches.
type JournalDecision struct {
	Head, Verdict, Mergeable, Admission string
	ConflictReadPending                 bool
}

// JournalDecisions is, by number, what a pass that judged s as e records of each pull request in
// the decision journal, less the holders and the peer read bound.
func JournalDecisions(s Snapshot, e Evaluation) map[int]JournalDecision {
	decisions := decisionsOf(s, e)
	journal := make(map[int]JournalDecision, len(decisions))
	for _, d := range decisions {
		journal[d.number] = d.JournalDecision
	}
	return journal
}

func decisionsOf(s Snapshot, e Evaluation) []decision {
	heads := make(map[int]PullRequest, len(s.PullRequests))
	for _, p := range s.PullRequests {
		heads[p.Number] = p
	}
	var bases map[string]string
	var decisions []decision
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			p, ok := heads[v.Number]
			if !ok || v.Kind == MergeGroup {
				continue
			}
			d := decision{number: v.Number, holders: []HeadRef{}, peerReadUntil: v.PeerReadUntil, JournalDecision: JournalDecision{
				Head: p.Head, Verdict: journalFree, Admission: journalAdmission(s, e, v.Number, p.Head), ConflictReadPending: v.ConflictReadPending}}
			if s.Unread == "" {
				base := s.BaseSHA
				if p.BaseRef != s.DefaultBranch {
					if bases == nil {
						bases = BaseHeads(s)
					}
					base = bases[p.BaseRef]
				}
				if o := p.gitHubReadinessAt(base); o != nil {
					d.Mergeable = o.Conflict
				}
			}
			kind := v.Kind
			if v.judgedNotJudged {
				kind = NotJudged
			}
			switch kind {
			case Held:
				d.Verdict = journalHeld
				for _, holder := range v.Holders {
					if !slices.ContainsFunc(d.holders, func(r HeadRef) bool { return r.Number == holder.Number }) {
						d.holders = append(d.holders, HeadRef{Number: holder.Number, Head: heads[holder.Number].Head})
					}
				}
			case NotJudged, GivesWay:
				d.Verdict = journalUnread
			}
			decisions = append(decisions, d)
		}
	}
	slices.SortFunc(decisions, func(a, b decision) int { return a.number - b.number })
	return decisions
}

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

func (e *Evaluator) decide(ctx context.Context, lease *pgxpool.Conn, repo, input string, decisions []decision, ids []int64, now time.Time, judgement int64) error {
	numbers := make([]int32, len(decisions))
	heads, verdicts, holders, mergeables := make([]string, len(decisions)), make([]string, len(decisions)), make([]string, len(decisions)), make([]string, len(decisions))
	admissions, conflictReads := make([]string, len(decisions)), make([]bool, len(decisions))
	peerReadUntil := make([]*time.Time, len(decisions))
	for i, d := range decisions {
		encoded, err := json.Marshal(d.holders)
		if err != nil {
			return err
		}
		numbers[i], heads[i], verdicts[i], holders[i], mergeables[i] = int32(d.number), d.Head, d.Verdict, string(encoded), d.Mergeable
		admissions[i], conflictReads[i] = d.Admission, d.ConflictReadPending
		if !d.peerReadUntil.IsZero() {
			peerReadUntil[i] = &d.peerReadUntil
		}
	}
	tx, err := lease.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `with next_decision as (
			select n.*, n.verdict <> coalesce(p.verdict, 'free') as verdict_changed,
				(p.peer_read_until is not null or n.peer_read_until is not null) and
				((p.head,p.verdict,p.peer_read_until) is distinct from (n.head,n.verdict,n.peer_read_until)
					or coalesce(p.peer_read_until > prior.decided_at,false) is distinct from
						coalesce(n.peer_read_until > $8::timestamptz,false)) as peer_changed
			from unnest($2::int[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[])
				as n (number,head,verdict,holders,mergeable,peer_read_until)
			left join merge_window_decisions p on p.repo=$1 and p.number=n.number
			left join merge_window_decision_inputs prior on prior.repo=$1
		), filled as (
			update merge_window_events e set decided_at=$8, verdict=coalesce(d.verdict,''),
				changed=coalesce(d.verdict_changed or d.peer_changed,false),
				holders=coalesce(d.holders::jsonb,'[]'::jsonb), mergeable=coalesce(d.mergeable,''),
				peer_read_until=d.peer_read_until
			from merge_window_events x
			left join next_decision d on d.number=x.number and d.head=x.head
			where e.id=x.id and x.repo=$1 and x.id=any($10::bigint[]) and x.decided_at is null
			returning e.number,e.head,e.changed
		)
		insert into merge_window_events
			(repo,number,head,kind,source,source_id,event_at,decided_at,verdict,changed,holders,mergeable,peer_read_until)
		select $1,d.number,d.head,'peer_read_decision','dispatch',$9,$8,$8,
			d.verdict,true,d.holders::jsonb,d.mergeable,d.peer_read_until
		from next_decision d where d.peer_changed and not exists (
			select 1 from filled f where f.number=d.number and f.head=d.head and f.changed)
		on conflict do nothing`, repo, numbers, heads, verdicts, holders, mergeables, peerReadUntil, now, input, ids); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from merge_window_decisions where repo = $1 and not (number = any($2::int[]))`, repo, numbers); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_decisions (repo, number, head, verdict, holders, mergeable, peer_read_until, admission, conflict_read_pending)
		select $1, d.number, d.head, d.verdict, d.holders::jsonb, d.mergeable, d.peer_read_until, d.admission, d.conflict_read_pending
		from unnest($2::int[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[], $8::text[], $9::bool[])
			as d (number, head, verdict, holders, mergeable, peer_read_until, admission, conflict_read_pending)
		on conflict (repo, number) do update set head = excluded.head, verdict = excluded.verdict, holders = excluded.holders,
			mergeable = excluded.mergeable, peer_read_until = excluded.peer_read_until, admission = excluded.admission,
			conflict_read_pending = excluded.conflict_read_pending
		where (merge_window_decisions.head, merge_window_decisions.verdict, merge_window_decisions.holders, merge_window_decisions.mergeable,
				merge_window_decisions.peer_read_until, merge_window_decisions.admission, merge_window_decisions.conflict_read_pending)
			is distinct from (excluded.head, excluded.verdict, excluded.holders, excluded.mergeable, excluded.peer_read_until, excluded.admission,
				excluded.conflict_read_pending)`,
		repo, numbers, heads, verdicts, holders, mergeables, peerReadUntil, admissions, conflictReads); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_decision_inputs (repo, input, decided_at, judgement, admission_decided_at) values ($1, $2, $3, $4, $3)
		on conflict (repo) do update set input = excluded.input, decided_at = excluded.decided_at, judgement = excluded.judgement,
			admission_decided_at = excluded.admission_decided_at`,
		repo, input, now, judgement); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (e *Evaluator) fillDecided(ctx context.Context, lease *pgxpool.Conn, repo string, ids []int64, now time.Time) error {
	_, err := lease.Exec(ctx, `update merge_window_events e set decided_at = $3, verdict = coalesce(d.verdict, ''), changed = false,
			holders = coalesce(d.holders, '[]'::jsonb), mergeable = coalesce(d.mergeable, ''), peer_read_until = d.peer_read_until
		from merge_window_events x
		left join merge_window_decisions d on d.repo = x.repo and d.number = x.number and d.head = x.head
		where e.id = x.id and x.repo = $1 and x.id = any($2::bigint[]) and x.decided_at is null`, repo, ids, now)
	return err
}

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
