package cievents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	silentGroup          = 500
	judgingLasts         = 15 * time.Second
	silentSearchLimit    = 90 * time.Second
	wholeReadsPerMessage = 3
	silentRowLasts       = 24 * time.Hour
	unaskedRowLasts      = 72 * time.Hour
	gapsNamed            = 20
	clocksDiffer         = time.Minute
)

var silentScope = `(exists (select 1 from pull_request_heads h where lower(h.repo) = %[1]s.repo and h.head_sha = %[1]s.head_sha
		and (h.state = 'open' or h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days'))
	or exists (select 1 from ci_workflow_runs w where lower(w.repo) = %[1]s.repo and w.head_sha = %[1]s.head_sha and not w.stub
		and (w.event = 'merge_group' or w.event = 'push' and w.on_default_branch) and w.first_stored_at > now() - interval '30 days'))`

var newestOf = func() string {
	var parts []string
	for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs", "ci_workflow_jobs", "ci_commit_statuses"} {
		stored := "max(x.first_stored_at) filter (where x.first_delivery_at is distinct from x.first_stored_at"
		switch table {
		case "ci_workflow_jobs":
			stored += ")"
		case "ci_commit_statuses":
			stored = "null::timestamptz"
		default:
			stored += " and not x.stub)"
		}
		parts = append(parts, `select max(x.last_delivery_at) as message, `+stored+` as stored, max(x.last_message_at) as last from `+table+` x
			where lower(x.repo) = %[1]s.repo and x.head_sha = %[1]s.head_sha`)
	}
	return `lateral (select max(p.message) as message, max(p.stored) as stored, max(p.last) as last from (` + strings.Join(parts, " union all ") + `) p offset 0)`
}()

const silentRowTime = `greatest(r.counts_from, r.first_asked_at, r.stored_at)`

const silentRowColumns = `r.message_at, r.stored_at, coalesce(r.counts_from, 'epoch'), coalesce(r.held, false), coalesce(r.requested, false),
	coalesce(r.named, false), coalesce(r.generation, 0), r.first_asked_at, r.asked_at, r.ended_at, coalesce(r.whole_reads, 0), coalesce(r.whole_reads, 0), r.whole_read_at, coalesce(r.refused_status, 0),
	r.compares_from, coalesce(r.ask_next, false)`

type silentRow struct {
	ref                              HeadRef
	message, stored                  *time.Time
	counts                           time.Time
	held, requested, named           bool
	generation                       int64
	firstAsked, asked, ended, readAt *time.Time
	wholeReads, storedReads, refused int
	compares                         *time.Time
	askNext                          bool
}

func (r *silentRow) columns() []any {
	return []any{&r.message, &r.stored, &r.counts, &r.held, &r.requested, &r.named, &r.generation, &r.firstAsked, &r.asked, &r.ended, &r.wholeReads, &r.storedReads,
		&r.readAt, &r.refused, &r.compares, &r.askNext}
}

type silentStep int

const (
	noStep silentStep = iota
	askSuites
	readWhole
)

func (r silentRow) next(w Waits) (step silentStep, due time.Time) {
	switch {
	case r.compares != nil && (r.asked == nil || r.askNext):
		return askSuites, time.Time{}
	case r.compares == nil && r.wholeReads >= wholeReadsPerMessage:
		return noStep, time.Time{}
	case r.ended != nil && r.wholeReads == 0:
		return readWhole, *r.ended
	case r.ended != nil && r.wholeReads < wholeReadsPerMessage:
		return readWhole, r.readAt.Add(2 * time.Duration(r.wholeReads) * w.W)
	case r.asked != nil:
		return askSuites, r.asked.Add(min(max(r.asked.Sub(r.counts), w.W), longestWait))
	case r.counts.After(latest(utc(r.message), utc(r.stored))):
		return askSuites, r.counts
	}
	return askSuites, r.counts.Add(w.W)
}

func (r silentRow) dueBy(w Waits, cutoff time.Time) (step silentStep, due time.Time, ok bool) {
	step, due = r.next(w)
	ended := r.compares == nil && r.firstAsked != nil && !r.firstAsked.Add(silentRowLasts).After(cutoff)
	return step, due, step != noStep && !ended && !due.After(cutoff)
}

func (r silentRow) isOver(cutoff time.Time) bool {
	return !latest(r.counts, latest(utc(r.firstAsked), utc(r.stored))).Add(silentRowLasts).After(cutoff)
}

type judgedCommit struct {
	silentRow
	silent  bool
	inScope bool
	open    bool
	suites  []int64
	gaps    []Gap
}

func (j judgedCommit) gapNames() []string {
	names := make([]string, 0, len(j.gaps))
	for _, gap := range j.gaps[:min(len(j.gaps), gapsNamed)] {
		names = append(names, strings.TrimSpace(gap.Reason+" "+strconv.FormatInt(gap.SuiteID, 10)+" "+gap.Name))
	}
	return names
}

type silentWork struct {
	moment    intakeMoment
	start     time.Time
	through   time.Time
	requests  map[HeadRef]bool
	listed    bool
	judged    map[HeadRef]judgedCommit
	questions map[string][]*askedCommit
	whole     map[string][]owed

	compared          map[HeadRef]comparedCommit
	reported          sync.Map
	gapTo, gapStarted time.Time
	starts, over      map[HeadRef]bool

	seen, judgements          int
	searchTook, judgingTook   time.Duration
	asked, queries            atomic.Int64
	wholeReads, wholeRequests atomic.Int64
}

type intakeMoment struct {
	now, cutoff, answersThrough time.Time
	known                       bool
}

func readCanEnd(gap Gap) bool {
	switch gap.Reason {
	case GapGone, GapStatusBeforeLaneGap, GapLaneNotActive, GapLaneSuspended, GapBeforeActivation, GapHeadBeforeActivation, GapCICopyNotApplied:
		return false
	}
	return !gap.FromStatus
}

func (s *RepairStep) lookForSilent(ctx context.Context, m intakeMoment) (*silentWork, error) {
	w := &silentWork{moment: m, through: m.cutoff, requests: map[HeadRef]bool{}, judged: map[HeadRef]judgedCommit{}, questions: map[string][]*askedCommit{},
		whole: map[string][]owed{}, compared: map[HeadRef]comparedCommit{}, starts: map[HeadRef]bool{}, over: map[HeadRef]bool{}}
	if !m.known {
		return w, nil
	}
	if err := s.listRequests(ctx, w); err != nil {
		return w, err
	}
	began := time.Now()
	found, err := s.searchSilent(ctx, w)
	w.searchTook = time.Since(began)
	if errors.Is(err, errSilentSearchLimit) {
		s.log().Warn("dispatch ci repair: the search for silent commits ran out of time, so the pass judges none", "took_ms", w.searchTook.Milliseconds())
		w.through = w.start.Add(s.Waits.W)
	} else if err != nil {
		return w, fmt.Errorf("search for silent commits: %w", err)
	}
	began = time.Now()
	defer func() { w.judgingTook = time.Since(began) }()
	size := cmp.Or(s.silentGroup, silentGroup)
	mayGoOn := func() bool { return time.Since(began) < cmp.Or(s.judgingLasts, judgingLasts) }
	for at := 0; at < len(found) && (at == 0 || mayGoOn()); at += size {
		group := found[at:min(at+size, len(found))]
		if w.through = m.cutoff; at+size < len(found) {
			w.through = group[len(group)-1].newest.Add(s.Waits.W)
		}
		refs := make([]HeadRef, len(group))
		for i, of := range group {
			refs[i] = of.ref
		}
		if err := s.judge(ctx, w, refs); err != nil {
			return w, fmt.Errorf("judge %d silent commits: %w", len(refs), err)
		}
	}
	if err := s.listCompared(ctx, w); err != nil {
		return w, fmt.Errorf("list the commits to compare after a gap: %w", err)
	}
	if err := s.listDue(ctx, w, size, mayGoOn); err != nil {
		return w, err
	}
	return w, s.endRows(ctx, w)
}

func (s *RepairStep) listRequests(ctx context.Context, w *silentWork) error {
	if s.ListenerRequests == nil {
		return nil
	}
	requests, err := s.ListenerRequests(ctx)
	if err != nil {
		s.log().Warn("dispatch ci repair: the listener's requests are not known; the pass looks at the record's own commits", "error", err)
		return nil
	}
	w.listed, w.seen = true, len(requests)
	current, err := s.currentRequests(ctx, requests)
	if err != nil {
		return fmt.Errorf("read the commits of the listener's requests: %w", err)
	}
	for _, ref := range current {
		w.requests[ref] = true
	}
	asked := askHeads(current)
	_, err = duty.ExecFenced(ctx, s.Pool, `update ci_silent_commits r set requested = not r.requested
		where r.requested <> exists (select 1 from unnest($1::text[], $2::text[]) q(repo, head_sha) where q.repo = r.repo and q.head_sha = r.head_sha)`,
		asked.repos, asked.shas)
	return err
}

func (s *RepairStep) currentRequests(ctx context.Context, requests []contracts.CIReadRequest) ([]HeadRef, error) {
	var repos, shas []string
	var numbers []int64
	var created []time.Time
	for _, request := range requests {
		number, err := strconv.ParseInt(request.Head.Number, 10, 64)
		if err != nil {
			number = 0
		}
		repos, shas = append(repos, strings.ToLower(request.Head.Owner+"/"+request.Head.Repo)), append(shas, request.Head.SHA)
		numbers, created = append(numbers, number), append(created, request.Created)
	}
	return collect(ctx, s.Pool, `select distinct q.repo, q.head_sha
		from unnest($1::text[], $2::text[], $3::bigint[], $4::timestamptz[]) q(repo, head_sha, number, created)
		left join lateral (
			select p.state, coalesce(p.head_sha, '') as head_sha, p.event_at from pull_request_heads p
			where lower(p.repo) = q.repo and p.number = q.number order by p.repo limit 1) held on true
		where held.state is null
			or held.state = 'open' and (held.head_sha = q.head_sha
				or not coalesce(held.event_at > q.created, false)
					and not exists (select 1 from pull_request_former_heads f
						where lower(f.repo) = q.repo and f.number = q.number and f.head_sha = q.head_sha))
			or `+fmt.Sprintf(silentScope, "q"), func(ref *HeadRef) []any { return []any{&ref.Repo, &ref.SHA} }, repos, shas, numbers, created)
}

type silentFound struct {
	ref    HeadRef
	newest time.Time
}

var errSilentSearchLimit = errors.New("the search for silent commits reached its limit")

func (s *RepairStep) searchSilent(ctx context.Context, w *silentWork) ([]silentFound, error) {
	m := w.moment
	day, before := m.cutoff.Add(-silentRowLasts), m.cutoff.Add(-s.Waits.W)
	if err := s.Pool.QueryRow(ctx, `select least($1::timestamptz, max(judged_through) - $2::bigint * interval '1 microsecond') from ci_silent_commits`,
		day, s.Waits.W.Microseconds()).Scan(&w.start); err != nil {
		return nil, err
	}
	asked := askHeads(slices.Collect(maps.Keys(w.requests)))
	var found []silentFound
	err := func() error {
		tx, err := s.Pool.BeginSet(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, store.StatementTimeoutSetting(cmp.Or(s.searchLasts, silentSearchLimit)))
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		found, err = collect(ctx, tx, `select q.repo, q.head_sha, 'epoch'::timestamptz
			from unnest($3::text[], $4::text[]) q(repo, head_sha)
			where not exists (select 1 from ci_silent_commits r where r.repo = q.repo and r.head_sha = q.head_sha)
		union all
		select * from (
			select q.repo, q.head_sha, greatest(newest.message, newest.stored)
			from (
				select moved.* from (
					select e.repo, e.head_sha, r.repo is not null as judged
					from ci_head_evidence e left join ci_silent_commits r on r.repo = e.repo and r.head_sha = e.head_sha
					where e.moved_at >= $1::timestamptz - $5::bigint * interval '1 microsecond' and e.repo not like 'id:%'
						and (r.repo is null or r.generation < e.generation)
					offset 0) moved
				where `+fmt.Sprintf(silentScope, "moved")+`
				offset 0) q
			cross join `+fmt.Sprintf(newestOf, "q")+` newest
			where case when q.judged then coalesce(newest.message <= $2, true)
				else greatest(newest.message, newest.stored) between $1 and $2 end) silent
		order by 3, 1, 2`, func(f *silentFound) []any {
			return []any{&f.ref.Repo, &f.ref.SHA, &f.newest}
		}, w.start, before, asked.repos, asked.shas, clocksDiffer.Microseconds())
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if store.ReadCancellation(ctx, err) == store.TimedOut {
		return nil, errSilentSearchLimit
	}
	if err != nil {
		return nil, err
	}
	seen := make(map[HeadRef]bool, len(found))
	return slices.DeleteFunc(found, func(f silentFound) bool {
		again := seen[f.ref]
		seen[f.ref] = true
		return again
	}), nil
}

type commitFacts struct {
	judgedCommit
	hasRow                bool
	heard, storedAt, last *time.Time
	moved                 int64
	readsStatuses         bool
}

func (s *RepairStep) factsOf(ctx context.Context, refs []HeadRef) ([]commitFacts, error) {
	asked := askHeads(refs)
	facts, err := collect(ctx, s.Pool, `select q.repo, q.head_sha, `+silentRowColumns+`, r.repo is not null, newest.message, newest.stored, newest.last, coalesce(e.generation, 0),
			`+fmt.Sprintf(silentScope, "q")+`, runs.open or exists (select 1 from ci_workflow_runs w where lower(w.repo) = q.repo and w.head_sha = q.head_sha
				and not w.stub and not w.gone and w.status <> 'completed'), runs.suites,
			not (`+gapCanGrow+` or `+receiptsUnmatched+`) and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = q.repo and h.head_sha = q.head_sha and h.state = 'open')
		from unnest($1::text[], $2::text[]) with ordinality q(repo, head_sha, place)
		left join ci_silent_commits r on r.repo = q.repo and r.head_sha = q.head_sha
		left join ci_head_evidence e on e.repo = q.repo and e.head_sha = q.head_sha
		cross join `+fmt.Sprintf(newestOf, "q")+` newest
		cross join lateral (
			select count(*) filter (where not coalesce(coalesce(j.run_attempt, x.listed_attempt) < ci_suite_newest_attempt(x.check_suite_id), false)) > 0 as open,
				coalesce(array_agg(distinct x.check_suite_id), '{}') as suites
			from ci_check_runs x left join ci_workflow_jobs j on j.job_id = x.check_run_id
			where lower(x.repo) = q.repo and x.head_sha = q.head_sha and not x.stub and not x.gone and x.status not in ('completed', '')
			offset 0) runs
		order by q.place`, func(f *commitFacts) []any {
		return slices.Concat([]any{&f.ref.Repo, &f.ref.SHA}, f.columns(), []any{&f.hasRow, &f.heard, &f.storedAt, &f.last, &f.moved, &f.inScope, &f.open, &f.suites, &f.readsStatuses})
	}, asked.repos, asked.shas)
	if err != nil {
		return nil, err
	}
	var heads []Head
	err = s.underNeedsLimit(ctx, readOfSilent, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		heads, err = ReadHeads(ctx, tx, refs)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range facts {
		f := &facts[i]
		f.gaps = slices.DeleteFunc(slices.Clone(heads[i].Missing), func(gap Gap) bool {
			return !readCanEnd(gap) && !(gap.Reason == GapStatusBeforeLaneGap && f.readsStatuses)
		})
		f.open = f.open || len(f.gaps) != 0
	}
	return facts, nil
}

func (f commitFacts) startsOver(requested bool, counts time.Time) silentRow {
	return silentRow{ref: f.ref, message: f.heard, stored: f.storedAt, counts: counts, held: f.open, requested: requested, generation: f.moved, compares: f.compares}
}

func (s *RepairStep) judge(ctx context.Context, w *silentWork, refs []HeadRef) error {
	m := w.moment
	facts, err := s.factsOf(ctx, refs)
	if err != nil {
		return err
	}
	silentBefore := m.cutoff.Add(-s.Waits.W)
	var starts, again []judgedCommit
	for _, f := range facts {
		j, message, newest := f.judgedCommit, utc(f.heard), latest(utc(f.heard), utc(f.storedAt))
		if f.hasRow {
			newest = message
		}
		j.silent = !newest.After(silentBefore)
		w.judgements++
		requested := w.requests[j.ref] || !w.listed && j.requested
		switch {
		case w.starts[j.ref]:
			j.silentRow = f.startsOver(requested, w.gapStarted)
			j.compares = &w.gapStarted
			starts = append(starts, j)
		case !j.silent || !f.hasRow && !j.inScope && !requested:
		case f.hasRow && !message.After(utc(j.message)):
			j.silentRow.held, j.generation = j.open, f.moved
			if f.storedAt != nil {
				j.stored = latestOf(j.stored, *f.storedAt)
			}
			again = append(again, j)
		default:
			if j.silentRow = f.startsOver(requested, newest); newest.Before(w.start) {
				j.counts = m.cutoff
			}
			starts = append(starts, j)
		}
		w.judged[j.ref] = j
	}
	return s.writeJudged(ctx, starts, again, w.through)
}

func (s *RepairStep) writeJudged(ctx context.Context, starts, again []judgedCommit, through time.Time) error {
	if len(starts)+len(again) == 0 {
		return nil
	}
	columns := func(of []judgedCommit) []any {
		repos, shas, held, generations := make([]string, len(of)), make([]string, len(of)), make([]bool, len(of)), make([]int64, len(of))
		messages, stored, counts, requested := make([]*time.Time, len(of)), make([]*time.Time, len(of)), make([]time.Time, len(of)), make([]bool, len(of))
		compares := make([]*time.Time, len(of))
		for i, j := range of {
			repos[i], shas[i], held[i], generations[i] = j.ref.Repo, j.ref.SHA, j.silentRow.held, j.generation
			messages[i], stored[i], counts[i], requested[i], compares[i] = j.message, j.stored, j.counts, j.requested, j.compares
		}
		return []any{repos, shas, held, generations, stored, messages, counts, requested, compares}
	}
	return duty.WriteFenced(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into ci_silent_commits (repo, head_sha, held, generation, stored_at, message_at, counts_from, requested, compares_from, judged_through)
			select q.*, $10 from unnest($1::text[], $2::text[], $3::boolean[], $4::bigint[], $5::timestamptz[], $6::timestamptz[], $7::timestamptz[], $8::boolean[],
				$9::timestamptz[]) q
			on conflict (repo, head_sha) do update set held = excluded.held, generation = excluded.generation, stored_at = excluded.stored_at,
				message_at = excluded.message_at, counts_from = excluded.counts_from, requested = excluded.requested, judged_through = excluded.judged_through,
				compares_from = excluded.compares_from, ask_next = false, first_asked_at = null, asked_at = null, ended_at = null, whole_reads = 0, whole_read_at = null, refused_status = null, named = false`,
			append(columns(starts), through)...); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update ci_silent_commits r set held = q.held, generation = q.generation, stored_at = q.stored_at
			from unnest($1::text[], $2::text[], $3::boolean[], $4::bigint[], $5::timestamptz[]) q(repo, head_sha, held, generation, stored_at)
			where r.repo = q.repo and r.head_sha = q.head_sha`, columns(again)[:5]...)
		return err
	})
}

func (s *RepairStep) listDue(ctx context.Context, w *silentWork, size int, mayGoOn func() bool) error {
	m, asked := w.moment, askHeads(slices.Collect(maps.Keys(w.requests)))
	rows, err := collect(ctx, s.Pool, `select r.repo, r.head_sha, `+silentRowColumns+` from ci_silent_commits r
		where r.held or r.requested or r.compares_from is not null or exists (select 1 from unnest($1::text[], $2::text[]) q(repo, head_sha) where q.repo = r.repo and q.head_sha = r.head_sha)`,
		func(r *silentRow) []any { return append([]any{&r.ref.Repo, &r.ref.SHA}, r.columns()...) }, asked.repos, asked.shas)
	if err != nil {
		return fmt.Errorf("read the held commits: %w", err)
	}
	type dueRow struct {
		silentRow
		step  silentStep
		at    time.Time
		class questionClass
		event time.Time
	}
	var due []dueRow
	var toName []HeadRef
	taken, openDue := map[string]map[silentStep]int{}, map[string]bool{}
	hasPlace := func(ref HeadRef, step silentStep, class questionClass) bool {
		account, most := accountOf(ref), QuestionsPerPass*commitsPerQuestion
		if step == readWhole {
			most = NeedReadsPerPass / leastWholeRequests
		} else if class == silentCommit && openDue[account] {
			most -= commitsPerQuestion
		}
		return taken[account][step] < most
	}
	known := make(map[HeadRef]bool, len(rows))
	for _, r := range rows {
		known[r.ref] = true
	}
	for ref := range w.compared {
		if !known[ref] {
			rows = append(rows, silentRow{ref: ref})
		}
	}
	var namedOver []HeadRef
	for _, r := range rows {
		c, compares := w.compared[r.ref]
		if compares && c.over(m.now) {
			if w.over[r.ref] = true; r.named {
				namedOver = append(namedOver, r.ref)
			} else {
				toName = append(toName, r.ref)
			}
			delete(w.compared, r.ref)
			compares = false
		}
		if !compares {
			r.compares, r.askNext, c = nil, false, comparedCommit{class: silentCommit}
		}
		if !r.held && !w.requests[r.ref] && !compares {
			continue
		}
		step, at, ok := r.dueBy(s.Waits, m.cutoff)
		if compares && (r.compares == nil || !r.compares.Equal(w.gapStarted)) {
			step, at, ok, w.starts[r.ref] = askSuites, time.Time{}, true, true
		}
		if ok = ok && !(r.askNext && latest(utc(r.asked), utc(r.readAt)).After(m.answersThrough)); ok {
			due = append(due, dueRow{r, step, at, c.class, c.event})
			openDue[accountOf(r.ref)] = openDue[accountOf(r.ref)] || step == askSuites && c.class == openHead
		}
		if (r.held || w.requests[r.ref]) && !r.named && !w.over[r.ref] && (r.isOver(m.cutoff) || r.wholeReads >= wholeReadsPerMessage && !r.readAt.After(m.answersThrough)) {
			toName = append(toName, r.ref)
		}
	}
	slices.SortFunc(due, func(a, b dueRow) int {
		return cmp.Or(cmp.Compare(a.class, b.class), b.event.Compare(a.event), compareBool(a.firstAsked != nil, b.firstAsked != nil), a.at.Compare(b.at), strings.Compare(a.ref.Repo, b.ref.Repo), strings.Compare(a.ref.SHA, b.ref.SHA))
	})
	for at := 0; at < len(due) && (at == 0 || mayGoOn()); at += size {
		var refs []HeadRef
		classes := map[HeadRef]questionClass{}
		for _, r := range due[at:min(at+size, len(due))] {
			if hasPlace(r.ref, r.step, r.class) {
				refs, classes[r.ref] = append(refs, r.ref), r.class
			}
			if w.starts[r.ref] {
				delete(w.judged, r.ref)
			}
		}
		if err := s.judgeAgain(ctx, w, refs); err != nil {
			return err
		}
		waiting, err := s.waitsForReads(ctx, m, refs)
		if err != nil {
			return fmt.Errorf("read what the silent commits wait for: %w", err)
		}
		var toRead []silentRow
		for _, ref := range refs {
			j, account := w.judged[ref], accountOf(ref)
			_, compares := w.compared[ref]
			if !compares {
				j.compares, j.askNext = nil, false
			}
			step, _, ok := j.dueBy(s.Waits, m.cutoff)
			owes := compares || j.silent && (j.silentRow.held || w.requests[ref])
			if !ok || !owes || waiting[ref] && !(compares && step == askSuites) || !hasPlace(ref, step, classes[ref]) {
				continue
			}
			if taken[account] == nil {
				taken[account] = map[silentStep]int{}
			}
			if taken[account][step]++; step == readWhole {
				toRead = append(toRead, j.silentRow)
				continue
			}
			w.questions[account] = append(w.questions[account], &askedCommit{silentRow: j.silentRow, suites: j.suites, class: classes[ref]})
		}
		reads, err := s.oweWhole(ctx, toRead)
		if err != nil {
			return err
		}
		for _, n := range reads {
			account := accountOf(HeadRef{Repo: n.object.Repo})
			w.whole[account] = append(w.whole[account], n)
		}
	}
	if err := s.endComparisons(ctx, namedOver); err != nil {
		return err
	}
	for at := 0; at < len(toName) && (at == 0 || mayGoOn()); at += size {
		group := toName[at:min(at+size, len(toName))]
		if err := s.nameHeld(ctx, w, group); err != nil {
			return err
		}
		if err := s.endComparisons(ctx, slices.DeleteFunc(slices.Clone(group), func(ref HeadRef) bool { return !w.over[ref] })); err != nil {
			return err
		}
	}
	if !mayGoOn() {
		return nil
	}
	if err := s.compareOthers(ctx, w, func(account string) int { return taken[account][askSuites] }); err != nil && !errors.Is(err, errNeedsReadLimit) {
		return fmt.Errorf("compare the other commits after a gap: %w", err)
	}
	return nil
}

func accountOf(ref HeadRef) string {
	account, _, _ := strings.Cut(ref.Repo, "/")
	return account
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

func (s *RepairStep) judgeAgain(ctx context.Context, w *silentWork, refs []HeadRef) error {
	left := slices.DeleteFunc(slices.Clone(refs), func(ref HeadRef) bool { _, judged := w.judged[ref]; return judged })
	if len(left) == 0 {
		return nil
	}
	if err := s.judge(ctx, w, left); err != nil {
		return fmt.Errorf("judge %d held commits again: %w", len(left), err)
	}
	return nil
}

func (s *RepairStep) waitsForReads(ctx context.Context, m intakeMoment, refs []HeadRef) (map[HeadRef]bool, error) {
	asked := askHeads(refs)
	var found []HeadRef
	err := s.underNeedsLimit(ctx, readOfWaits, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		found, err = collect(ctx, tx, `select q.repo, q.head_sha from unnest($1::text[], $2::text[]) q(repo, head_sha)
		where `+owesReceipt("q", "$3", "$4", "$5", "$6")+`
			or exists (select 1 from ci_repair_needs n where lower(n.repo) = q.repo and n.head_sha = q.head_sha
				and (n.read_at is null or n.read_at < n.origin) and (n.gave_up_at is null or n.gave_up_at > $7))`,
			func(ref *HeadRef) []any { return []any{&ref.Repo, &ref.SHA} },
			asked.repos, asked.shas, s.Publisher.CopyStream(), copyPositionKey(s.Publisher.CopyStream()), s.Waits.W.Microseconds(), m.answersThrough, m.now)
		return err
	})
	if errors.Is(err, errNeedsReadLimit) {
		found, err = refs, nil
	}
	waiting := make(map[HeadRef]bool, len(found))
	for _, ref := range found {
		waiting[ref] = true
	}
	return waiting, err
}

func owesReceipt(of, stream, position, wait, answersThrough string) string {
	return `exists (select 1 from ci_receipt_debts u
		where u.repo = ` + of + `.repo and u.head_sha = ` + of + `.head_sha and u.raw_stream = ` + stream + `
			and u.stream_epoch = (select stream_epoch from ci_event_positions where durable = ` + position + ` and worker = 0)
			and ` + uncoveredReceipt + ` and ` + recoveryOwes(wait, answersThrough) + `)`
}

func (s *RepairStep) nameHeld(ctx context.Context, w *silentWork, refs []HeadRef) error {
	if err := s.judgeAgain(ctx, w, refs); err != nil {
		return err
	}
	var named []HeadRef
	for _, ref := range refs {
		j := w.judged[ref]
		if j.named || !w.over[ref] && (!j.silent || !j.silentRow.held && !w.requests[ref]) {
			continue
		}
		s.log().Warn("dispatch ci repair: a silent commit is still held", "repo", ref.Repo, "head_sha", ref.SHA, "held_by_record", j.silentRow.held,
			"held_by_listener", w.requests[ref], "held_after_gap", w.over[ref], "gaps", j.gapNames(), "gap_count", len(j.gaps), "counts_from", j.counts, "first_asked_at", j.firstAsked,
			"runs_ended_at", j.ended, "whole_reads", j.wholeReads, "refused_status", j.refused)
		named = append(named, ref)
	}
	asked := askHeads(named)
	_, err := duty.ExecFenced(ctx, s.Pool, `update ci_silent_commits r set named = true from unnest($1::text[], $2::text[]) q(repo, head_sha)
		where r.repo = q.repo and r.head_sha = q.head_sha`, asked.repos, asked.shas)
	return err
}

func (s *RepairStep) endRows(ctx context.Context, w *silentWork) error {
	m, asked := w.moment, askHeads(slices.Collect(maps.Keys(w.requests)))
	_, err := duty.ExecFenced(ctx, s.Pool, `delete from ci_silent_commits r
		where r.compares_from is null and ((r.held or r.requested) and ($3 or not r.requested) and not `+fmt.Sprintf(silentScope, "r")+`
				and not exists (select 1 from unnest($1::text[], $2::text[]) q(repo, head_sha) where q.repo = r.repo and q.head_sha = r.head_sha)
			or `+silentRowTime+` <= $4::timestamptz - $5::bigint * interval '1 microsecond' and not r.requested and (r.named or not r.held)
				and not (r.first_asked_at is null and `+silentRowTime+` > $4::timestamptz - $6::bigint * interval '1 microsecond'
					and (r.held or `+owesReceipt("r", "$7", "$8", "$9", "$10")+`))
				and (r.repo, r.head_sha) <> (select repo, head_sha from ci_silent_commits
					order by judged_through desc, first_asked_at is null desc, repo, head_sha limit 1))`,
		asked.repos, asked.shas, w.listed, m.cutoff, silentRowLasts.Microseconds(), unaskedRowLasts.Microseconds(),
		s.Publisher.CopyStream(), copyPositionKey(s.Publisher.CopyStream()), s.Waits.W.Microseconds(), m.answersThrough)
	if err == nil {
		_, err = duty.ExecFenced(ctx, s.Pool, `update ci_silent_commits set judged_through = $1 where judged_through < $1
			and (repo, head_sha) = (select repo, head_sha from ci_silent_commits order by judged_through desc, first_asked_at is null desc, repo, head_sha limit 1)`, w.through)
	}
	if err != nil {
		return fmt.Errorf("end the rows of silent commits: %w", err)
	}
	return nil
}

const heldStates = `select case when r.whole_reads >= $1 or r.named then 'held' when r.ended_at is not null then 'read'
		when r.asked_at is not null then 'running' else 'waiting' end, count(*)
	from ci_silent_commits r where r.held or r.requested group by 1
	union all select 'comparison', ` + comparisonsOwed

func (s *RepairStep) reportSilent(ctx context.Context, w *silentWork) {
	type state struct {
		name    string
		commits int64
	}
	states, err := collect(ctx, s.Pool, heldStates, func(of *state) []any { return []any{&of.name, &of.commits} }, wholeReadsPerMessage)
	if err != nil {
		s.log().Error("dispatch ci repair: count the held commits", "error", err)
		return
	}
	counts := map[string]int64{}
	for _, of := range states {
		counts[of.name] = of.commits
	}
	samples := make([]metrics.GaugeSample, 0, len(heldCommitStates))
	for _, name := range heldCommitStates {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"state", name}}, Value: counts[name]})
	}
	s.mu.Lock()
	s.heldCommits = samples
	s.mu.Unlock()
	s.log().Info("dispatch ci repair: silent commits", "judged", w.judgements, "asked", w.asked.Load(), "queries", w.queries.Load(),
		"whole_reads", w.wholeReads.Load(), "whole_requests", w.wholeRequests.Load(), "requests_of_listener", w.seen, "held", counts,
		"search_ms", w.searchTook.Milliseconds(), "judging_ms", w.judgingTook.Milliseconds())
}

var heldCommitStates = []string{"comparison", "held", "read", "running", "waiting"}

func (s *RepairStep) registerHeld(registry *metrics.Registry) {
	registry.NewGaugeSetFunc("dispatch_ci_held_commits",
		"Commits whose CI messages stopped and that the CI record or the webhook listener holds open, by what they wait for: runs that GitHub "+
			"still calls running (running), the loss recovery or a place in a pass (waiting), a read of the whole commit (read), or nothing "+
			"more, since the last read did not end the wait (held). Also the open heads that wait for their comparison with GitHub after a gap "+
			"of the lane (comparison)",
		func() []metrics.GaugeSample {
			s.mu.Lock()
			defer s.mu.Unlock()
			return slices.Clone(s.heldCommits)
		})
}
