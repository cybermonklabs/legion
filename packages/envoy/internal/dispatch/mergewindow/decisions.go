package mergewindow

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	journalReadLimit   = 10_000
	journalLife        = 30 * 24 * time.Hour
	dispatchChangeLife = 24 * time.Hour
)

const (
	journalHeld   = "held"
	journalFree   = "free"
	journalUnread = "unread"
)

type decision struct {
	number                   int
	head, verdict, mergeable string
	holders                  []HeadRef
	peerReadUntil            time.Time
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
}

func (e *Evaluator) waitForFacts(ctx context.Context, lease *pgxpool.Conn, m *member, s Snapshot, v Evaluation, now time.Time) time.Time {
	var stored missingFacts
	err := lease.QueryRow(ctx, `select coalesce(missing_facts, '{}') from merge_window_passes where repo = $1`, m.repo).Scan(&stored)
	prior := stored.Since
	if now.Sub(stored.JudgedAt) > 2*GitHubReadBound {
		prior = nil
	}
	missing := missingSince(s, v, prior, now)
	if err == nil && len(stored.Since)+len(missing) > 0 {
		_, err = lease.Exec(ctx, `update merge_window_passes set missing_facts = $2 where repo = $1`, m.repo, missingFacts{JudgedAt: now, Since: missing})
	}
	wake := v.waitForFacts(missing, now, cmp.Or(e.FactWait, GitHubReadBound))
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
			d := decision{number: v.Number, head: p.Head, verdict: journalFree, holders: []HeadRef{}, peerReadUntil: v.PeerReadUntil}
			if s.Unread == "" {
				base := s.BaseSHA
				if p.BaseRef != s.DefaultBranch {
					if bases == nil {
						bases = BaseHeads(s)
					}
					base = bases[p.BaseRef]
				}
				if o := p.gitHubReadinessAt(base); o != nil {
					d.mergeable = o.Conflict
				}
			}
			kind := v.Kind
			if v.judgedNotJudged {
				kind = NotJudged
			}
			switch kind {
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
	if err := lockDecisionHeads(ctx, tx, repo, numbers, ids); err != nil {
		return err
	}
	if err := lockPeerReadItems(ctx, tx, repo, decisions); err != nil {
		return err
	}
	if err := lockDecisionEvents(ctx, tx, repo, ids); err != nil {
		return err
	}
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
		order by d.number
		on conflict do nothing`, repo, numbers, heads, verdicts, holders, mergeables, peerReadUntil, now, input, ids); err != nil {
		return err
	}
	if err := lockDecisionRows(ctx, tx, repo); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from merge_window_decisions where repo = $1 and not (number = any($2::int[]))`, repo, numbers); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_decisions (repo, number, head, verdict, holders, mergeable, peer_read_until)
		select $1, d.number, d.head, d.verdict, d.holders::jsonb, d.mergeable, d.peer_read_until
		from unnest($2::int[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[]) as d (number, head, verdict, holders, mergeable, peer_read_until)
		order by d.number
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

func (e *Evaluator) fillDecided(ctx context.Context, lease *pgxpool.Conn, repo string, ids []int64, now time.Time) error {
	tx, err := lease.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockFillDecisionHeads(ctx, tx, repo, ids); err != nil {
		return err
	}
	if err := lockDecisionEvents(ctx, tx, repo, ids); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update merge_window_events e set decided_at = $3, verdict = coalesce(d.verdict, ''), changed = false,
			holders = coalesce(d.holders, '[]'::jsonb), mergeable = coalesce(d.mergeable, ''), peer_read_until = d.peer_read_until
		from merge_window_events x
		left join merge_window_decisions d on d.repo = x.repo and d.number = x.number and d.head = x.head
		where e.id = x.id and x.repo = $1 and x.id = any($2::bigint[]) and x.decided_at is null`, repo, ids, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockDecisionHeads(ctx context.Context, tx pgx.Tx, repo string, numbers []int32, ids []int64) error {
	return store.ExecLockWait(ctx, tx, `select 1 from pull_request_heads p
		where lower(p.repo) = lower($1) and p.number in (
			select unnest($2::int[])
			union select number from merge_window_decisions where repo = $1
			union select number from merge_window_events where repo = $1 and id = any($3::bigint[]))
		order by p.repo, p.number for key share of p`, repo, numbers, ids)
}

func lockPeerReadItems(ctx context.Context, tx pgx.Tx, repo string, decisions []decision) error {
	rows, err := tx.Query(ctx, `select number from merge_window_decisions where repo = $1 and peer_read_until is not null`, repo)
	if err != nil {
		return err
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	var journaled []int
	for _, d := range decisions {
		if !d.peerReadUntil.IsZero() || slices.Contains(read, d.number) {
			journaled = append(journaled, d.number)
		}
	}
	if len(journaled) == 0 {
		return nil
	}
	return store.LockItemsOfRows(ctx, tx, store.PullRequestsOf(repo, journaled...))
}

func lockFillDecisionHeads(ctx context.Context, tx pgx.Tx, repo string, ids []int64) error {
	return store.ExecLockWait(ctx, tx, `select 1 from pull_request_heads p
		where lower(p.repo) = lower($1) and exists (
			select 1 from merge_window_events e
			where e.repo = $1 and e.id = any($2::bigint[]) and e.number = p.number)
		order by p.repo, p.number for key share of p`, repo, ids)
}

func lockDecisionEvents(ctx context.Context, tx pgx.Tx, repo string, ids []int64) error {
	return store.ExecLockWait(ctx, tx, `select id from merge_window_events
		where repo = $1 and id = any($2::bigint[]) and decided_at is null
		order by id for update`, repo, ids)
}

func lockDecisionRows(ctx context.Context, tx pgx.Tx, repo string) error {
	return store.ExecLockWait(ctx, tx, `select number from merge_window_decisions
		where repo = $1 order by number for update`, repo)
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
	if _, err := pool.Exec(ctx, `delete from merge_window_events
		where id in (select id from merge_window_events where event_at < $1 order by id for update skip locked)`,
		now.Add(-journalLife)); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `delete from merge_window_dispatch_changes
		where id in (select id from merge_window_dispatch_changes where changed_at < $1 order by id for update skip locked)`,
		now.Add(-dispatchChangeLife)); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, `delete from merge_window_label_writes
		where id in (select w.id from merge_window_label_writes w
			where w.written_at < $1 and (not `+countedLabelWrite("w")+`
				or exists (select from merge_window_label_writes l
					where l.repo = w.repo and l.number = w.number and l.id > w.id and `+countedLabelWrite("l")+`))
			order by w.id for update of w skip locked)`,
		now.Add(-labelWriteLife))
	return err
}
