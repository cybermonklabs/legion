package legionfacts

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const Lease = "legion-facts"

const Freshness = time.Minute

const PassRetry = 10 * time.Second

const horizonRetry = 250 * time.Millisecond

func heldBackoff() *duty.Backoff {
	return &duty.Backoff{First: horizonRetry, Max: PassRetry}
}

const feedPage = 1000

const (
	eventsCursor            = "events"
	observationsCursor      = "legion_observations"
	observationsAheadCursor = "legion_observations_ahead"
	changesCursor           = "delivery_changes"
	rollCursor              = "stamped_builds_roll"
)

var cursorRows = []string{eventsCursor, observationsCursor, observationsAheadCursor, changesCursor, rollCursor}

type Deps struct {
	Pool         *store.Pool
	Horizon      *events.Horizon
	Build        string
	Leases       duty.Leases
	Events       <-chan struct{}
	Observations <-chan struct{}
	Deliveries   <-chan struct{}
	Workflow     *WorkflowSignals
	kept         *keptInputs
	Logger       *slog.Logger
}

type schedule struct {
	page    int
	now     func() time.Time
	started time.Time
	clock   clock.Clock
}

func (s schedule) lineClock() clock.Clock {
	if s.clock == nil {
		return clock.Real()
	}
	return s.clock
}

var serverSchedule = schedule{
	page: feedPage,
	now:  func() time.Time { return time.Now().UTC() },
}

type process struct {
	build   string
	started time.Time
}

func Run(ctx context.Context, deps Deps) {
	run(ctx, deps, serverSchedule)
}

func run(ctx context.Context, deps Deps, sched schedule) {
	if deps.Build == "" {
		panic("legionfacts: Deps.Build is empty, and the loop needs the build this process is")
	}
	if sched.started.IsZero() {
		sched.started = sched.now()
	}
	deps.kept = newKeptInputs()
	ctx = poolguard.WithTransactionTracking(ctx)
	held := heldBackoff()
	loopClock := clock.Real()
	duty.RunWoken(ctx, duty.WokenLoop{
		Lease:  Lease,
		Leases: deps.Leases,
		Wake:   duty.MergeWakes(ctx, deps.Events, deps.Observations, deps.Deliveries, deps.Workflow.wakes()),
		Retry:  PassRetry,
		Clock:  loopClock,
		Pass:   func(ctx context.Context) time.Time { return runPass(ctx, deps, sched, held, loopClock) },
	})
}

func runPass(ctx context.Context, deps Deps, sched schedule, held *duty.Backoff, c clock.Clock) time.Time {
	sched.clock = c
	changed, heldBack, err := pass(ctx, deps, sched)
	if ctx.Err() != nil {
		return time.Time{}
	}
	if len(changed) > 0 {
		slog.Debug("dispatch: Legion facts written", "rows", len(changed))
	}
	if err != nil {
		slog.Warn("dispatch: the Legion facts pass failed", "error", err)
		return c.Now().Add(PassRetry)
	}
	if heldBack {
		return c.Now().Add(held.Next())
	}
	held.Reset()
	return time.Time{}
}

func pass(ctx context.Context, deps Deps, sched schedule) (changed []string, held bool, err error) {
	c := sched.lineClock()
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	line := passLine{started: c.Now()}
	log.Info("dispatch: Legion facts pass started", "started", line.started)
	defer func() { line.end(log, c, err) }()
	safe, err := safeHorizon(ctx, deps)
	if err != nil {
		return nil, false, err
	}
	changed = []string{}
	ran := sched.now()
	idle, err := idlePass(ctx, deps, safe, ran)
	if err != nil {
		return nil, false, err
	}
	if idle.idle {
		line.idle, line.cursor = true, idle.events
		return changed, deps.Horizon.HeldBack(safe), nil
	}
	page := nextPage{more: true, unfed: true}
	for page.more {
		var keys []string
		keys, page, err = passPage(ctx, deps, sched, safe, ran, page.unfed)
		line.add(page.line)
		changed = append(changed, keys...)
		if err != nil {
			return changed, false, err
		}
	}
	return changed, page.held || deps.Horizon.HeldBack(safe), nil
}

func safeHorizon(ctx context.Context, deps Deps) (int64, error) {
	for {
		safe, err := deps.Horizon.SafeOrAwait(ctx)
		if err != nil {
			return 0, err
		}
		var newest int64
		if err := deps.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
			return 0, fmt.Errorf("read the event log's newest event: %w", err)
		}
		if safe <= newest {
			return safe, nil
		}
		deps.Horizon.Reset()
	}
}

type idleProbe struct {
	idle   bool
	events int64
}

func idlePass(ctx context.Context, deps Deps, safe int64, now time.Time) (idleProbe, error) {
	standing := deps.kept.standing
	if !releaseCommit.MatchString(deps.Build) || standing == nil || !standing.settled || deps.Workflow.pending() {
		return idleProbe{}, nil
	}
	cursors, committed, err := readCursors(ctx, deps.Pool)
	if err != nil {
		return idleProbe{}, err
	}
	probe := idleProbe{events: cursors.events}
	if !committed || cursors.events < safe || cursors.observations.ahead > cursors.observations.through ||
		!cursors.rollAt.Equal(standing.rollAt) || now.Sub(cursors.changes.ReadAt) > delivery.ChangeRetention/2 {
		return probe, nil
	}
	heads, err := readFeedHeads(ctx, deps.Pool, safe, time.Time{})
	if err != nil {
		return probe, err
	}
	if heads.observations.position != cursors.observations.through || heads.changes.position != cursors.changes.Seq ||
		!sameMoment(heads.changes.at, cursors.changes.At) {
		return probe, nil
	}
	pending, err := readChangesPending(ctx, deps.Pool)
	if err != nil || pending {
		return probe, err
	}
	settings, err := readSettingsMark(ctx, deps.Pool)
	if err != nil || !settings.equal(standing.settings) {
		return probe, err
	}
	live, err := processes.Live(ctx, deps.Pool)
	if err != nil {
		return probe, err
	}
	probe.idle = slices.Equal(stampedBuilds(live, process{build: deps.Build}), standing.stamped)
	return probe, nil
}

type nextPage struct {
	more, unfed, held bool
	line              pageLine
}

type pageLine struct {
	cursor    int64
	committed time.Time
	events    int
	oldest    time.Time
}

type passLine struct {
	started   time.Time
	idle      bool
	committed bool
	events    int
	maxAge    time.Duration
	cursor    int64
}

func (l *passLine) add(page pageLine) {
	if page.committed.IsZero() {
		if !l.committed {
			l.cursor = page.cursor
		}
		return
	}
	l.committed, l.cursor, l.events = true, page.cursor, l.events+page.events
	if page.events > 0 {
		l.maxAge = max(l.maxAge, page.committed.Sub(page.oldest))
	}
}

func (l passLine) end(log *slog.Logger, c clock.Clock, err error) {
	log.Info("dispatch: Legion facts pass", "started", l.started, "took", c.Now().Sub(l.started), "failed", err != nil,
		"idle", l.idle, "events", l.events, "max_event_age", l.maxAge, "events_cursor", l.cursor)
}

func passPage(ctx context.Context, deps Deps, sched schedule, safe int64, ran time.Time, unfed bool) ([]string, nextPage, error) {
	cursors, committed, err := readCursors(ctx, deps.Pool)
	if err != nil {
		return nil, nextPage{}, err
	}
	deps.kept.judge(cursors, committed)
	page, err := readPage(ctx, deps, sched, cursors, committed, safe, ran, unfed)
	if err != nil {
		return nil, nextPage{line: pageLine{cursor: cursors.events}}, err
	}
	return writePage(ctx, deps, sched, page)
}

type pageRead struct {
	from      feedCursors
	committed bool
	computed  []projectPass
	to        feedCursors
	now       time.Time
	ran       time.Time
	next      nextPage
	workflow  workflowWork
	standing  *pageStanding
}

func readPage(ctx context.Context, deps Deps, sched schedule, cursors feedCursors, committed bool, safe int64, ran time.Time, unfed bool) (_ pageRead, err error) {
	self := process{build: deps.Build, started: sched.started}
	read, err := readPages(ctx, deps.Pool, cursors, committed, safe, sched.now, sched.page, unfed)
	if err != nil {
		return pageRead{}, err
	}
	now := read.at
	var settings settingsMark
	if unfed {
		if settings, err = readSettingsMark(ctx, deps.Pool); err != nil {
			return pageRead{}, err
		}
	}
	judged, err := legionProjects(ctx, deps.Pool, self, now, cursors.rollAt, read.lost)
	if err != nil {
		return pageRead{}, err
	}
	projects := judged.projects

	work := map[string]*projectWork{}
	needed := func(project string) *projectWork {
		if _, known := projects[project]; !known {
			return nil
		}
		if work[project] == nil {
			work[project] = &projectWork{
				keys: map[string]bool{}, moved: map[string]bool{}, repos: map[string]bool{}, filed: map[string]bool{},
				yielded: projects[project].yielded, taken: projects[project].taken,
			}
		}
		return work[project]
	}
	for _, page := range []feed{read.events, read.observations, read.changes} {
		for _, touched := range page.touches {
			if project := needed(touched.project); project != nil {
				if touched.admission {
					project.admission = true
				}
				if touched.issue == legion.AdmissionKey {
					continue
				}
				project.keys[touched.issue] = true
				if touched.moved {
					project.moved[touched.issue] = true
				}
				if touched.repo {
					project.repos[touched.issue] = true
				}
			}
		}
	}
	for _, page := range []feed{read.events, read.changes} {
		for _, touched := range page.touches {
			deps.kept.inputs.Forget(touched.project, []string{touched.issue})
		}
	}
	for _, filed := range read.events.filings {
		for project := range projects {
			if !(filed.legion && filed.filer.OfProject(project)) && project != filed.stored {
				continue
			}
			if work := needed(project); work != nil {
				work.filed[filed.issue] = true
			}
		}
	}
	var workflow workflowWork
	if unfed {
		workflow = deps.Workflow.take()
		defer func() {
			if err != nil {
				deps.Workflow.restore(workflow)
			}
		}()
		signalled, err := workflowIssues(ctx, deps.Pool, workflow, projects)
		if err != nil {
			return pageRead{}, err
		}
		if workflow.compare {
			deps.kept.inputs.ForgetKeyed()
		}
		for _, touched := range signalled {
			deps.kept.inputs.Forget(touched.project, []string{touched.issue})
			if work := needed(touched.project); work != nil {
				work.keys[touched.issue] = true
			}
		}
		for project, standing := range projects {
			if !standing.whole {
				continue
			}
			if work := needed(project); work != nil {
				work.backfill = true
			}
		}
		rows, err := otherBuildsRows(ctx, deps.Pool, self.build)
		if err != nil {
			return pageRead{}, err
		}
		filings, err := otherBuildsFilings(ctx, deps.Pool, self.build)
		if err != nil {
			return pageRead{}, err
		}
		narrow := func(project string) *projectWork {
			if projects[project].whole {
				return nil
			}
			return needed(project)
		}
		for project, keys := range rows {
			if work := narrow(project); work != nil {
				for _, key := range keys {
					work.keys[key] = true
				}
			}
		}
		for project, issues := range filings {
			if work := narrow(project); work != nil {
				for _, issue := range issues {
					work.filed[issue] = true
				}
			}
		}
	}

	computed := []projectPass{}
	for _, project := range slices.Sorted(maps.Keys(work)) {
		one, err := computeProjectWork(ctx, deps.Pool, project, work[project], now, deps.kept.inputs)
		if err != nil {
			return pageRead{}, err
		}
		computed = append(computed, one)
	}

	stamped := now
	if read.observations.held || read.more {
		stamped = cursors.observations.stamped
	}
	var standing *pageStanding
	if unfed {
		settled := !judged.roll()
		for _, one := range projects {
			settled = settled && !one.yielded
		}
		standing = &pageStanding{stamped: judged.stamped, settings: settings, settled: settled, rollAt: judged.rollAt.Truncate(time.Microsecond)}
	}
	return pageRead{
		from:      cursors,
		committed: committed,
		computed:  computed,
		to: feedCursors{
			events: read.events.position,
			observations: observationCursor{
				through: read.observations.position, ahead: read.observations.ahead, aheadAt: now, stamped: stamped,
			},
			changes: delivery.ChangeCursor{Seq: read.changes.position, At: read.changes.at, ReadAt: read.changes.readAt},
			rollAt:  judged.rollAt,
		},
		now: now,
		ran: ran,
		next: nextPage{
			more: read.more, unfed: read.unfed, held: read.observations.held,
			line: pageLine{cursor: read.events.position, events: read.events.count, oldest: read.events.oldest},
		},
		workflow: workflow,
		standing: standing,
	}, nil
}

func writePage(ctx context.Context, deps Deps, sched schedule, page pageRead) ([]string, nextPage, error) {
	self := process{build: deps.Build, started: sched.started}
	changed, committed, reset, err := writePass(ctx, deps.Pool, page, self, sched.lineClock())
	if err != nil || reset {
		deps.Workflow.restore(page.workflow)
	}
	unwritten := pageLine{cursor: page.from.events}
	if err != nil {
		return changed, nextPage{line: unwritten}, err
	}
	if reset {
		deps.kept.forgetAll()
		slog.Warn("dispatch: the event log or the Legion observations were reset under a Legion facts pass; it wrote nothing and the next pass reads them from their heads")
		return nil, nextPage{held: true, line: unwritten}, nil
	}
	deps.kept.committed(page.to)
	if page.standing != nil {
		deps.kept.standing = page.standing
	}
	next := page.next
	next.line.committed = committed
	return changed, next, nil
}

type projectWork struct {
	keys      map[string]bool
	moved     map[string]bool
	repos     map[string]bool
	admission bool
	filed     map[string]bool
	backfill  bool
	yielded   bool
	taken     string
}

type projectPass struct {
	facts   ProjectWrite
	filings FilingsWrite
	taken   string
}

func computeProjectWork(ctx context.Context, pool *store.Pool, project string, work *projectWork, now time.Time, kept *metrics.Kept) (projectPass, error) {
	if work.backfill {
		kept.ForgetProject(project)
		rows, filings, err := ComputeProject(ctx, pool, project, now)
		if err != nil {
			return projectPass{}, err
		}
		return projectPass{
			facts:   ProjectWrite{Project: project, Whole: true, Rows: rows, Yielded: work.yielded},
			filings: FilingsWrite{Project: project, Whole: true, Filings: filings, Yielded: work.yielded},
			taken:   work.taken,
		}, nil
	}
	size := projectSize{project: project}
	named := slices.Sorted(maps.Keys(work.keys))
	linksWhole, err := size.readsWhole(ctx, pool, len(named))
	if err != nil {
		return projectPass{}, err
	}
	var above map[string]string
	if linksWhole {
		above, err = metrics.ProjectTreeLinks(ctx, pool, project)
	} else {
		above, err = metrics.TreeLinksOf(ctx, pool, project, named)
	}
	if err != nil {
		return projectPass{}, err
	}
	keys, err := rowsToCompute(ctx, pool, project, named, work.moved, work.repos, work.admission, above)
	if err != nil {
		return projectPass{}, err
	}
	filed, err := filingsToCompute(ctx, pool, project, keys, work.filed)
	if err != nil {
		return projectPass{}, err
	}
	populationWhole, err := size.readsWhole(ctx, pool, len(keys))
	if err != nil {
		return projectPass{}, err
	}
	var rows []Row
	var filings []Filing
	if populationWhole {
		rows, filings, err = computeKeysWith(ctx, metrics.ReadIssuesWhole, pool, project, keys, filed, now, kept)
	} else {
		rows, filings, err = computeKeys(ctx, pool, project, keys, filed, now, kept)
	}
	if err != nil {
		return projectPass{}, err
	}
	return projectPass{
		facts:   ProjectWrite{Project: project, Stated: keys, Rows: rows, Yielded: work.yielded},
		filings: FilingsWrite{Project: project, Stated: filed, Filings: filings, Yielded: work.yielded},
	}, nil
}

const (
	wholeReadFloor = 64
	wholeReadShare = 32
)

type projectSize struct {
	project string
	rows    int64
	read    bool
}

func (s *projectSize) readsWhole(ctx context.Context, q store.Queryer, keys int) (bool, error) {
	if keys < wholeReadFloor {
		return false, nil
	}
	if !s.read {
		if err := q.QueryRow(ctx, `select coalesce((select computed_rows from issue_facts_computed where project_key = $1), 0)`,
			s.project).Scan(&s.rows); err != nil {
			return false, fmt.Errorf("read the rows of %s's last whole read: %w", s.project, err)
		}
		s.read = true
	}
	return int64(keys)*wholeReadShare >= s.rows, nil
}

func writePass(ctx context.Context, pool *store.Pool, page pageRead, self process, c clock.Clock) (changed []string, committed time.Time, reset bool, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, time.Time{}, false, fmt.Errorf("open the Legion facts' write: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockCursors(ctx, tx); err != nil {
		return nil, time.Time{}, false, err
	}
	if reset, err := resetSinceRead(ctx, tx, page); err != nil || reset {
		return nil, time.Time{}, reset, err
	}
	changed = []string{}
	for _, project := range page.computed {
		facts, filings := project.facts, project.filings
		facts.Build, filings.Build = self.build, self.build
		written, err := WriteProject(ctx, tx, facts)
		if err != nil {
			return nil, time.Time{}, false, err
		}
		changed = append(changed, written...)
		if err := WriteFilings(ctx, tx, filings); err != nil {
			return nil, time.Time{}, false, err
		}
	}
	if err := markComputedWhole(ctx, tx, page.computed, page.now, self); err != nil {
		return nil, time.Time{}, false, err
	}
	if err := advanceCursors(ctx, tx, page.to, page.ran); err != nil {
		return nil, time.Time{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, time.Time{}, false, fmt.Errorf("commit the Legion facts: %w", err)
	}
	committed = c.Now()
	if _, err := delivery.DrainPending(ctx, pool); err != nil && ctx.Err() == nil {
		slog.Warn("dispatch: the Legion facts consumer could not move its changes into the delivery change log; the next drain moves them", "error", err)
	}
	return changed, committed, false, nil
}

func markComputedWhole(ctx context.Context, tx pgx.Tx, computed []projectPass, now time.Time, self process) error {
	projects := []string{}
	answered := []int32{}
	taken := []string{}
	for _, one := range computed {
		if !one.facts.Whole {
			continue
		}
		projects = append(projects, one.facts.Project)
		answered = append(answered, int32(len(one.facts.Rows)))
		taken = append(taken, one.taken)
	}
	if len(projects) == 0 {
		return nil
	}
	if slices.ContainsFunc(taken, func(build string) bool { return build != "" }) {
		if _, err := tx.Exec(ctx, `
			update issue_facts_computed mark set computed_build = $3
			from unnest($1::text[], $2::text[]) as given(project, gone)
			where mark.project_key = given.project and given.gone <> '' and mark.computed_build = given.gone
		`, projects, taken, self.build); err != nil {
			return fmt.Errorf("take the records of the builds no live process serves: %w", err)
		}
	}
	_, err := tx.Exec(ctx, `
		insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build)
		select project, $3, rows, $4 from unnest($1::text[], $2::integer[]) as given(project, rows)
		on conflict (project_key) do update
		set computed_at = excluded.computed_at,
		    computed_rows = excluded.computed_rows,
		    computed_build = excluded.computed_build
		where issue_facts_computed.computed_build is not distinct from excluded.computed_build
		   or issue_facts_computed.computed_at < $5
	`, projects, answered, now, self.build, self.started)
	if err != nil {
		return fmt.Errorf("record the %d projects computed whole: %w", len(projects), err)
	}
	return nil
}
