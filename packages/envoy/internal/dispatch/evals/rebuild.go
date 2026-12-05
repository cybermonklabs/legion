package evals

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// rebuild.go is the verified rebuild: how stored rows that serve readers are rebuilt where no
// input changed and every day may have moved. A release (a process whose first pass finds the rows
// served by another build), a lost change cursor, no change cursor recorded (no row of
// eval_days_cursor), and delivery settings the rows stand built under that are not recorded each
// rebuild the served families (eval_days_serving) aside and make what
// moved visible in one short commit. A family no rows are served of yet, a database's or a
// project's first seen, has nothing to keep serving: its walk builds it in the open, one day of
// every key a commit that moves its serving record past it (walkWrite, recordWalkIn), each day and
// every window through it readable once written and "no data" before (Built.Withhold).
//
//   - The stored rows keep serving through the rebuild. A rebuild walks each family's days as a
//     walk does (walkDays, with the walk's own builders and first input days), a batch a pass, and
//     stages only what differs from the stored rows, members and figures (eval_rebuild_days,
//     eval_rebuild_members, eval_rebuild_range_figures, eval_rebuild_day_figures, migration
//     20261117100021), op `u` or `d`; each batch's staged rows and its progress commit together,
//     in a short transaction, so a pass that fails resumes where the last batch left it. Once its
//     day walks are done it folds every stored figure of its projects over the stored rows overlaid
//     with the staged ones, a batch of end days a pass, and stages the figures that moved. Each
//     batch of either walk yields to a person's write, and a write that arrives while it runs rolls
//     it back whole, its walk where it stood and its days unspent of the pass's batch
//     (rebuildBatch, flip_yield.go).
//   - A page writes in the open during a rebuild, as it does at any time, and judges each
//     day's zero rows by what the stored rows are whole through (servingNext), so it keeps them.
//     Every statement that writes day rows, members or figures, whatever process runs it, an older
//     build's during a roll among them, queues the days it touched that the rebuild had built, and
//     the day the rebuild staged each member it touched on (eval_rebuild_reverify, by the tables'
//     triggers); once the walks are done the rebuild builds the queued days again, a batch a
//     transaction, the last of them immediately before the flip in the flip's pass, which replaces
//     what was staged of them (verifyQueued), so the flip neither undoes a write in the open nor
//     writes it twice. No writer deletes what was staged: the rebuild's own passes replace it. A
//     queued day that moves a series' first input day the rebuild found walks the rebuild back to
//     it. Each such run yields to a person's write, and a write that arrives while it runs rolls
//     it back whole, its days left on the queue (flip_yield.go).
//   - The flip's first transaction (flipRebuild) writes, in set-based statements that read the
//     staging by the rebuild's id and send no list (flipStatements), the staged rows and members
//     under the rebuild's mark (MarkRebuild), so each eval whose rows moved logs one eval_days
//     change; logs an eval_days change of each eval whose figures alone moved; moves the serving
//     record to the rebuild's build; records the walks the rebuild built as built; and marks stale
//     every cut whose figures the rebuild staged, naming the evals it staged them of, whatever mark
//     held the cut before (markStagedCuts). It writes no stored figure: from its commit, a first
//     paint of a marked cut lays the rebuild's staged figures over the stored ones wherever the
//     batch that applies each would write it now (flipStaging), and folds day rows only in the
//     one case ReadStoredFiguresIn names (held_through, logPastHeld), while a
//     read of an older range of a marked eval folds the day rows the flip wrote until the batch
//     that applies the stored rows it reads has committed (builtCut.refolded). The refold of those
//     marks applies the staged figures after it, each batch a short transaction under its project's
//     figures lock (rebuild_apply.go). Before committing, it checks under the refold lock that no
//     `refold` record from a default move or register write stands queued (refoldsQueued), rolling
//     back if one does so the next pass queues and folds it before flipping. A rebuild whose values
//     do not move stages nothing, so its flip writes no row, marks no cut and logs nothing.
//     The first transaction yields to a person's write, and a write that arrives while it runs
//     rolls it back whole (flip_yield.go). The staged rows are then deleted in short chunks once
//     no mark applies them (cleanRebuilds).
//
// At most one rebuild is building. A rewrite of a settings change and a page that finds a
// repository's runs gone abandon it and begin it again
// (replaceRebuild), since its staged rows may have missed what they moved; a lost cursor does too,
// as a rebuild of every served family. Only its own build's process walks it, and every pass of
// that process's walks touches it: while two builds roll, the build before the release, which
// served the rows when its process began, begins no rebuild (releaseWatch), so the roll flips once.
// A process of that build that begins after the flip finds the rows served by another build, as a
// release does, and rebuilds them back, as a rollback does; the newer build's processes then
// rebuild them again once no live server process serves the build that flipped them back
// (server_processes), where the image stamps the commit each process serves, and never while one
// does, so two builds that both run trade no flips. One no pass of its build has touched for
// staleRebuild, a build no process runs, is abandoned, and begun again by the build that finds it
// where it was no release.

// The reasons a rebuild begins for (eval_rebuilds.reason).
const (
	rebuildRelease  = "release"
	rebuildCursor   = "cursor"
	rebuildSettings = "settings"
	rebuildFirst    = "first"
)

// rebuildChunk is the most staged rows one statement of the staging's cleanup deletes, each
// statement a transaction of its own (cleanRebuilds).
const rebuildChunk = 5000

// servingState is one family's serving record (eval_days_serving): the build whose rules built the
// stored rows, and the first day they are not whole through.
type servingState struct {
	build string
	next  time.Time
}

// readServing is every serving record, by walk.
func (s *Store) readServing(ctx context.Context) (map[walkKey]servingState, error) {
	rows, err := s.database.Pool.Query(ctx, `select family, project_key, built_by, next_day from eval_days_serving`)
	if err != nil {
		return nil, fmt.Errorf("read what the day rows are served by: %w", err)
	}
	serving := map[walkKey]servingState{}
	var key walkKey
	var state servingState
	if _, err := pgx.ForEachRow(rows, []any{&key.family, &key.project, &state.build, &state.next}, func() error {
		state.next = measures.Midnight(state.next)
		serving[key] = state
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the day rows are served by: %w", err)
	}
	return serving, nil
}

// servingNext is the first day the stored rows of family (project's, for the Legion rows) are not
// whole through (eval_days_serving), nil where no walk has built a day of them and no rebuild has
// flipped them: every page write judges a day's zero rows by it, whatever walk or rebuild runs. It
// reads the records once a page.
func (r *refresh) servingNext(ctx context.Context, family, project string) (*time.Time, error) {
	if r.serving == nil {
		serving, err := r.store.readServing(ctx)
		if err != nil {
			return nil, err
		}
		r.serving = serving
	}
	state, served := r.serving[walkOf(family, project)]
	if !served {
		return nil, nil
	}
	next := state.next
	return &next, nil
}

// rebuildState is the rebuild that is building: its id, reason and build, whether no pass of its
// build has touched it for staleRebuild, and its walks.
type rebuildState struct {
	id     int64
	reason string
	build  string
	stale  bool
	walks  map[walkKey]*time.Time
}

// readRebuild is the rebuild that is building, nil where none is.
func (s *Store) readRebuild(ctx context.Context) (*rebuildState, error) {
	rows, err := s.database.Pool.Query(ctx, `
		select b.id, b.reason, b.built_by, b.updated_at < now() - $1::interval, w.family, w.project_key, w.next_day
		from eval_rebuilds b left join eval_rebuild_walks w on w.rebuild_id = b.id
		where b.state = 'building'
	`, staleRebuild)
	if err != nil {
		return nil, fmt.Errorf("read the rebuild that is building: %w", err)
	}
	var rb *rebuildState
	var id int64
	var reason, build string
	var stale bool
	var family, project *string
	var next *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &reason, &build, &stale, &family, &project, &next}, func() error {
		if rb == nil {
			rb = &rebuildState{id: id, reason: reason, build: build, stale: stale, walks: map[walkKey]*time.Time{}}
		}
		if family != nil {
			var day *time.Time
			if next != nil {
				day = new(measures.Midnight(*next))
			}
			rb.walks[walkKey{family: *family, project: *project}] = day
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the rebuild that is building: %w", err)
	}
	return rb, nil
}

// walksOf is rb's walks of family, in the order of their projects.
func (rb *rebuildState) walksOf(family string) []walkKey {
	var keys []walkKey
	for key := range rb.walks {
		if key.family == family {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b walkKey) int { return strings.Compare(a.project, b.project) })
	return keys
}

// releaseWatch is what a process's refresher keeps of the release rule from one pass to the next:
// whether its first pass has read whom the stored rows are served by, the builds it found there
// and the build of the rebuild building then (seen), whether this process rebuilds them (want),
// and whether its own build has served every family since it began (served). A process whose
// first pass finds them served by another build than its own wants to, a release; one whose first
// pass finds its own, or none, does not, so the build before a release, whose processes still run
// while the release rolls out, does not rebuild them back once the release has flipped. A process
// that wants to stops wanting once its own build serves every family, or once a build it did not
// find at its first pass serves one: another release began after this one, and the newest build's
// flip stands. A rebuild that was building at its first pass, an older release's, began before
// this one: its flip leaves this process wanting, and its own rebuild begins once that one has
// flipped.
//
// A process of another build that begins after the flip, an older build's restarted during the
// roll or a rollback's, finds the rows served by another build and rebuilds them, as a release. A
// process whose own build served every family and that finds one served by another build since
// wants them back only where no live server process serves that build (processes.Live): its
// processes have left, so nothing flips the rows again, and this build takes them back once.
// While one runs, a rollback rolling out or a straggler of the roll, it wants none, so two builds
// that both run trade no flips. The registry names a process's build by the commit the image
// stamps (server_processes.commit, the refresher's build where one is stamped); where it names
// none of this process's own, an unstamped build, the process keeps to wanting none.
type releaseWatch struct {
	decided bool
	want    bool
	served  bool
	seen    map[string]bool
}

// wants reports whether the process of build rebuilds the rows serving serves for a release;
// building is the build of the rebuild that is building, the empty string where none is, and
// live answers the builds the live server processes serve, which it reads only where this
// process's own build served every family and another build serves one now.
func (w *releaseWatch) wants(build, building string, serving map[walkKey]servingState, live func() (map[string]bool, error)) (bool, error) {
	builds := map[string]bool{}
	for _, state := range serving {
		builds[state.build] = true
	}
	if !w.decided {
		w.decided, w.seen = true, maps.Clone(builds)
		for served := range builds {
			w.want = w.want || served != build
		}
		if building != "" {
			w.seen[building] = true
		}
	}
	own := true
	for served := range builds {
		own = own && served == build
	}
	if own {
		w.want, w.served = false, w.served || len(builds) > 0
		return false, nil
	}
	if w.want {
		for served := range builds {
			if served != build && !w.seen[served] {
				w.want = false
			}
		}
		return w.want, nil
	}
	if !w.served {
		return false, nil
	}
	running, err := live()
	if err != nil {
		return false, err
	}
	if !running[build] {
		return false, nil
	}
	for served := range builds {
		if served != build && running[served] {
			return false, nil
		}
	}
	w.want = true
	maps.Copy(w.seen, builds)
	return true, nil
}

// flipped records that this process flipped a rebuild of its own build, which serves every family
// it rebuilt now: the process wants no release, and its build has served every family, as the
// next pass that reads the serving records would find. That pass can be long after the flip (a
// pass with no batch of the walks reads none), and a process of another build can rebuild the
// rows back meanwhile, which this process then takes back only once that build has left.
func (w *releaseWatch) flipped() {
	w.want, w.served = false, true
}

// liveBuilds is the build each live server process serves (processes.Live), by the commit its
// image stamped: an unstamped process registers none, and names no build.
func (s *Store) liveBuilds(ctx context.Context) (map[string]bool, error) {
	live, err := processes.Live(ctx, s.database.Pool)
	if err != nil {
		return nil, err
	}
	builds := map[string]bool{}
	for _, process := range live {
		if process.Commit != "" {
			builds[process.Commit] = true
		}
	}
	return builds, nil
}

// servedWalks is the walks a rebuild of every served family walks: the delivery and CI rows where
// delivery settings exist, and each project's Legion rows, where their rows are served
// (eval_days_serving), and each project's stored figures where they are built
// (eval_figures_built). A family no rows are served of is a walk's to build in the open, as a
// database or a project first seen is: there is nothing to keep serving.
func (r *refresh) servedWalks(ctx context.Context) ([]walkKey, error) {
	serving, err := r.store.readServing(ctx)
	if err != nil {
		return nil, err
	}
	built, err := figuresThrough(ctx, r.store.database.Pool, r.projects, "")
	if err != nil {
		return nil, err
	}
	var keys []walkKey
	if r.settings != nil && served(serving, walkKey{family: walkDelivery}) {
		keys = append(keys, walkKey{family: walkDelivery})
	}
	for _, project := range r.projects {
		if served(serving, walkKey{family: walkLegion, project: project}) {
			keys = append(keys, walkKey{family: walkLegion, project: project})
		}
		if _, held := built[project]; held {
			keys = append(keys, walkKey{family: walkFigures, project: project})
		}
	}
	return keys, nil
}

// served reports whether serving holds a serving record of the walk key.
func served(serving map[walkKey]servingState, key walkKey) bool {
	_, held := serving[key]
	return held
}

// caughtUp reports whether every walk of a served family has built today: no walk begun again is
// rebuilding them in the open, which a rebuild waits for.
func (r *refresh) caughtUp(walks map[walkKey]walkState, serving map[walkKey]servingState, families ...string) bool {
	for key := range serving {
		if len(families) > 0 && !slices.Contains(families, key.family) {
			continue
		}
		if walk, found := walks[key]; !found || walk.next == nil || !walk.next.After(r.today) {
			return false
		}
	}
	return true
}

// replaceRebuild abandons, in tx, the rebuild that is building, where one is, and begins one in its
// place: of reason (the abandoned one's where reason is empty) by build (the abandoned one's where
// build is empty), over walks and every walk the abandoned one held, each to begin. With no rebuild
// building and no walks it begins none. The abandoned one's staged rows are deleted in short chunks
// (cleanRebuilds).
func replaceRebuild(ctx context.Context, tx pgx.Tx, reason, build string, walks []walkKey) error {
	var was int64
	var wasReason, wasBuild string
	err := tx.QueryRow(ctx, `
		update eval_rebuilds set state = 'abandoned', updated_at = now() where state = 'building' returning id, reason, built_by
	`).Scan(&was, &wasReason, &wasBuild)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if len(walks) == 0 {
			return nil
		}
	case err != nil:
		return fmt.Errorf("abandon the rebuild that is building: %w", err)
	}
	if reason == "" {
		reason = wasReason
	}
	if build == "" {
		build = wasBuild
	}
	var id int64
	if err := tx.QueryRow(ctx, `insert into eval_rebuilds (reason, built_by) values ($1, $2) returning id`, reason, build).Scan(&id); err != nil {
		return fmt.Errorf("begin a rebuild for %s: %w", reason, err)
	}
	families, projects := walkColumns(walks)
	if _, err := tx.Exec(ctx, `
		insert into eval_rebuild_walks (rebuild_id, family, project_key)
		select $1, family, project_key from (
			select family, project_key from unnest($2::text[], $3::text[]) as given(family, project_key)
			union
			select family, project_key from eval_rebuild_walks where rebuild_id = $4
		) walks
		order by family, project_key
	`, id, families, projects, was); err != nil {
		return fmt.Errorf("record the walks of the rebuild for %s: %w", reason, err)
	}
	slog.Info("dispatch: the eval day-row refresher began a rebuild", "reason", reason, "build", build, "abandoned", was)
	return nil
}

// abandonRebuild abandons, in tx, the rebuild that is building, where one is, and begins none.
func abandonRebuild(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `update eval_rebuilds set state = 'abandoned', updated_at = now() where state = 'building'`); err != nil {
		return fmt.Errorf("abandon the rebuild that is building: %w", err)
	}
	return nil
}

// rebuildDays is the rebuild's part of the pass's walks (refresh.walk): it begins the rebuild a
// release asks for (releaseWatch) once no walk begun again rebuilds a served family in the open,
// abandons one no pass of its build has touched for staleRebuild, whether or not this process
// wants a rebuild of its own, touches one its own build runs, whether or not the pass stages
// anything of it, and, of such a rebuild, builds what the pass's
// batch (gapBatch) has left of each of its walks of the day rows, staging what differs from the
// stored rows. A walk of a family a walk begun again rebuilds in the open waits for it. walks and
// serving are the walk records and serving records the pass's walks read. It answers whether a
// walk of the day rows has days left.
func (r *refresh) rebuildDays(ctx context.Context, walks map[walkKey]walkState, serving map[walkKey]servingState) (bool, error) {
	r.serving = serving
	rb, err := r.store.readRebuild(ctx)
	if err != nil {
		return false, err
	}
	if rb != nil && rb.build != r.build && rb.stale {
		// No pass of its build touched it for staleRebuild: no process of it runs. A release's is
		// no other build's to make; any other is, since what it rebuilds for still stands.
		if err := r.store.inTx(ctx, "the rebuild of a build no process runs", func(tx pgx.Tx) error {
			if rb.reason == rebuildRelease {
				return abandonRebuild(ctx, tx)
			}
			return replaceRebuild(ctx, tx, "", r.build, nil)
		}); err != nil {
			return false, err
		}
		if rb, err = r.store.readRebuild(ctx); err != nil {
			return false, err
		}
	}
	building := ""
	if rb != nil {
		building = rb.build
	}
	release, err := r.release.wants(r.build, building, serving, func() (map[string]bool, error) { return r.store.liveBuilds(ctx) })
	if err != nil {
		return false, err
	}
	if rb == nil && release && r.caughtUp(walks, serving) {
		keys, err := r.servedWalks(ctx)
		if err != nil {
			return false, err
		}
		if err := r.store.inTx(ctx, "the rebuild of a release", func(tx pgx.Tx) error {
			return replaceRebuild(ctx, tx, rebuildRelease, r.build, keys)
		}); err != nil {
			return false, err
		}
		if rb, err = r.store.readRebuild(ctx); err != nil {
			return false, err
		}
	}
	if rb != nil && rb.build == r.build {
		// A pass that waits for a walk begun again stages nothing of it, and still shows that a
		// process of its build runs.
		if err := touchRebuild(ctx, r.store.database.Pool, rb.id); err != nil {
			return false, err
		}
	}
	r.rebuilding = rb
	return r.walkRebuild(ctx, walks)
}

// walkRebuild builds what the pass's batch has left of each walk of the day rows of the rebuild
// its own build runs (r.rebuilding), the delivery walk and then each project's Legion walk. Each
// batch yields to a person's write (rebuildBatch, flip_yield.go): one that waits as the batch
// would begin holds it back, and one that arrives while it runs rolls it back whole; either way
// the pass is yielded, and the walks after it stop at their first check (yields).
func (r *refresh) walkRebuild(ctx context.Context, walks map[walkKey]walkState) (bool, error) {
	rb := r.rebuilding
	if rb == nil || rb.build != r.build {
		return false, nil
	}
	pending := false
	for _, family := range []dayFamily{deliveryFamily, legionFamily} {
		for _, key := range rb.walksOf(family.walk) {
			if family.walk == walkDelivery && r.settings == nil {
				continue
			}
			if !r.caughtUp(walks, r.serving, family.walk) {
				// A walk begun again rebuilds the family in the open: the rebuild waits for it.
				pending = true
				continue
			}
			more, err := r.rebuildWalk(ctx, rb, family, key)
			if err != nil {
				return false, err
			}
			pending = pending || more
		}
	}
	return pending, nil
}

// stageBatch is what one batch of a rebuild's walk built: each project's day of its family, whole,
// which the batch stages once it is built (stageDays).
type stageBatch struct {
	rebuild *rebuildState
	days    []ProjectDay
	// loaded is each project whose first input days the batch read of the rebuild (firstOf), whose
	// first input days, as the batch's days moved them (noteBuilt), it records.
	loaded map[string]bool
}

// rebuildWalk builds what the pass's batch has left of rb's walk key of family, as the walk builds
// it (walkDays, by the walk's builders and the first input days the rebuild found), staging each
// batch and its progress in one transaction, under a watch of the pass's signal of a person's
// write (rebuildBatch).
func (r *refresh) rebuildWalk(ctx context.Context, rb *rebuildState, family dayFamily, key walkKey) (bool, error) {
	r.staging = &stageBatch{rebuild: rb, loaded: map[string]bool{}}
	r.done = map[builtDay]bool{}
	defer func() { r.staging = nil }()
	record := func(ctx context.Context, key walkKey, next time.Time) error {
		return r.stageWalk(ctx, rb, family, key, next)
	}
	if family.walk == walkDelivery {
		return r.walkDays(ctx, key, rb.walks[key], r.deliveryStart, r.deliveryWalkDay, record)
	}
	return r.walkDays(ctx, key, rb.walks[key],
		func(ctx context.Context) (*time.Time, error) { return r.legionStart(ctx, key.project) },
		func(ctx context.Context, day time.Time) error { return r.writeLegion(ctx, key.project, day) },
		record)
}

// stageWalk stages the days the batch of rb's walk key built (r.staging) with the walk's progress,
// from where it stood to next, and the first input days it has found (r.walkFirst), in one
// transaction, the batch's last (rebuildBatch), and moves the walk once it has committed.
func (r *refresh) stageWalk(ctx context.Context, rb *rebuildState, family dayFamily, key walkKey, next time.Time) error {
	firsts := map[string]map[evalKey]time.Time{}
	for project := range r.staging.loaded {
		if first, ok := r.walkFirst[walkKey{family: key.family, project: project}]; ok {
			firsts[project] = first
		}
	}
	if err := r.stageDays(ctx, rb, family, r.staging.days, &walkProgress{key: key, from: rb.walks[key], next: next, firsts: firsts}, nil); err != nil {
		return err
	}
	rb.walks[key] = &next
	return nil
}

// walkProgress is where a staged batch leaves its walk: where the walk stood before it (nil where
// it began with the batch), the first day it has not built, and the first input days it has
// found, by project.
type walkProgress struct {
	key    walkKey
	from   *time.Time
	next   time.Time
	firsts map[string]map[evalKey]time.Time
}

// rebuildFirsts is the first input days rb's walk of family has found, by project (of project
// alone where it is not empty): the days its batches recorded with their progress.
func (s *Store) rebuildFirsts(ctx context.Context, rb int64, family, project string) (map[string]map[evalKey]time.Time, error) {
	filter, args := `rebuild_id = $1 and family = $2`, []any{rb, family}
	if project != "" {
		filter, args = filter+` and project_key = $3`, append(args, project)
	}
	rows, err := s.database.Pool.Query(ctx, `select project_key, eval_id, deploy_repo, day from eval_rebuild_firsts where `+filter, args...)
	if err != nil {
		return nil, fmt.Errorf("read the first input days the rebuild found: %w", err)
	}
	firsts := map[string]map[evalKey]time.Time{}
	var one string
	var key evalKey
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&one, &key.eval, &key.deployRepo, &day}, func() error {
		if firsts[one] == nil {
			firsts[one] = map[evalKey]time.Time{}
		}
		firsts[one][key] = measures.Midnight(day)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the first input days the rebuild found: %w", err)
	}
	return firsts, nil
}

// stagedRow is a staged day row and its op.
type stagedRow struct {
	op  string
	row DayRow
}

// stagedMember is a staged member: its key, where the rebuild counts it (nil for op `d`), and the
// day the stored member stood on when it was staged (nil for none).
type stagedMember struct {
	op   string
	key  memberKey
	at   *memberAt
	from *time.Time
}

// stageDays stages what days, one family's days of rb as the rebuild built them, differ from the
// stored rows and members, in one transaction: it deletes what the rebuild had staged of those days
// (a batch walked again, or a day a page wrote that verifyQueued builds again), of a batch of a
// walk (progress) every day the batch walked, from where the walk stood to progress.next, the days
// it built no row of among them (unstageWalked); it stages each built row whose stored row holds
// other values or is missing (`u`), each stored row of a day the days no longer hold (`d`), each
// built member whose stored member stands elsewhere or is missing (`u`, from the day it stood on),
// and each stored member of a day that no day of the batch counts any more (`d`, which a `u` of
// another day staged before outranks). It records progress (where it is not nil), drops verified,
// the days it built again, from the queue of days to verify, and queues the end days of their
// figures that verifyQueued folds again (queueFigureEnds). The refresher writes the computation's
// rows and members one pass at a time (RefresherLease), so what it reads before the transaction is
// what stands at its commit, but for what a writer outside it writes meanwhile, as the boot's
// rename pass renames an owner key (store.RewriteRenamedRepositories) and a project's delete
// deletes the project's rows (eval_days_project_deleted, migration 20261117100006). Of a batch of
// the rebuild (rebuildBatch: a batch of a walk, or a check run), the transaction is the batch's
// last, so it makes the batch's check before the commit (writeWatch.beforeCommit), and the loop of
// its projects stops at a person's write's cancel.
func (r *refresh) stageDays(ctx context.Context, rb *rebuildState, family dayFamily, days []ProjectDay, progress *walkProgress, verified []projectDay) error {
	began := time.Now()
	pool := r.store.database.Pool
	byProject := map[string][]time.Time{}
	for _, day := range days {
		byProject[day.Project] = append(byProject[day.Project], measures.Midnight(day.Day))
	}
	var rows []stagedRow
	var members []stagedMember
	for _, project := range slices.Sorted(maps.Keys(byProject)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		watchOf(ctx).sending("its stored rows' reads")
		dates := byProject[project]
		evalIDs := make([]string, len(family.slugs))
		for i, slug := range family.slugs {
			evalIDs[i] = EvalID(project, slug)
		}
		read, err := pool.Query(ctx, `
			select `+dayColumns+` from eval_days
			where project_key = $1 and writer = $2 and eval_id = any($3) and day = any($4::date[])
		`, project, writerComputation, evalIDs, dates)
		if err != nil {
			return fmt.Errorf("read the stored rows of %s a rebuild built: %w", project, err)
		}
		held, err := pgx.CollectRows(read, func(row pgx.CollectableRow) (DayRow, error) { return scanDay(row) })
		if err != nil {
			return fmt.Errorf("read the stored rows of %s a rebuild built: %w", project, err)
		}
		onDays, err := r.store.membersOn(ctx, project, family.families, dates)
		if err != nil {
			return err
		}
		var builtRows [][]DayRow
		var built []memberKey
		builtAt := map[memberKey]memberAt{}
		for _, day := range days {
			if day.Project != project {
				continue
			}
			builtRows = append(builtRows, day.Rows)
			for _, member := range day.Members {
				key := memberKey{project: project, family: member.Family, deployRepo: member.DeployRepo, rowKey: member.RowKey}
				if _, twice := builtAt[key]; !twice {
					built = append(built, key)
				}
				builtAt[key] = memberAt{day: measures.Midnight(day.Day), repo: member.Repo, shippedBy: member.ShippedBy}
			}
		}
		moved, gone := diffDayRows(held, builtRows...)
		for _, row := range moved {
			rows = append(rows, stagedRow{op: "u", row: *row})
		}
		for _, row := range gone {
			rows = append(rows, stagedRow{op: "d", row: row})
		}
		// A member built that stands on one of the days is among onDays already, by its primary key;
		// only the others are read where they stand.
		var elsewhere []memberKey
		for _, key := range built {
			if _, held := onDays[key]; !held {
				elsewhere = append(elsewhere, key)
			}
		}
		standing, err := r.store.membersByKey(ctx, elsewhere)
		if err != nil {
			return err
		}
		for _, key := range built {
			at := builtAt[key]
			was, found := onDays[key]
			if !found {
				was, found = standing[key]
			}
			if found && was.day.Equal(at.day) && was.repo == at.repo && was.shippedBy == at.shippedBy {
				continue
			}
			one := stagedMember{op: "u", key: key, at: &at}
			if found {
				one.from = &was.day
			}
			members = append(members, one)
		}
		for _, key := range slices.SortedFunc(maps.Keys(onDays), compareMemberKeys) {
			if _, counted := builtAt[key]; !counted {
				members = append(members, stagedMember{op: "d", key: key, from: new(onDays[key].day)})
			}
		}
	}
	watchOf(ctx).sending("its staged rows' transaction")
	err := r.store.inTx(ctx, "a rebuild's staged rows", func(tx pgx.Tx) error {
		if progress != nil {
			if err := unstageWalked(ctx, tx, rb.id, family, *progress); err != nil {
				return err
			}
		} else {
			for _, project := range slices.Sorted(maps.Keys(byProject)) {
				evalIDs := make([]string, len(family.slugs))
				for i, slug := range family.slugs {
					evalIDs[i] = EvalID(project, slug)
				}
				if _, err := tx.Exec(ctx, `
					delete from eval_rebuild_days where rebuild_id = $1 and project_key = $2 and eval_id = any($3) and day = any($4::date[])
				`, rb.id, project, evalIDs, byProject[project]); err != nil {
					return fmt.Errorf("delete the staged rows of %s a rebuild builds again: %w", project, err)
				}
				if _, err := tx.Exec(ctx, `
					delete from eval_rebuild_members where rebuild_id = $1 and project_key = $2 and family = any($3)
						and (op = 'u' and day = any($4::date[]) or op = 'd' and from_day = any($4::date[]))
				`, rb.id, project, family.families, byProject[project]); err != nil {
					return fmt.Errorf("delete the staged members of %s a rebuild builds again: %w", project, err)
				}
			}
		}
		if err := stageRows(ctx, tx, rb, rows); err != nil {
			return err
		}
		if err := stageMembers(ctx, tx, rb.id, members); err != nil {
			return err
		}
		if progress != nil {
			if err := recordRebuildProgress(ctx, tx, rb.id, *progress); err != nil {
				return err
			}
		}
		if err := dropVerified(ctx, tx, rb.id, family.walk, "", verified); err != nil {
			return err
		}
		if err := r.queueFigureEnds(ctx, tx, rb, verified); err != nil {
			return err
		}
		return watchOf(ctx).beforeCommit()
	})
	if err != nil {
		return err
	}
	slog.Debug("dispatch: the eval day-row refresher staged a rebuild's days", "family", family.what, "days", len(days),
		"rows", len(rows), "members", len(members), "transaction_ms", time.Since(began).Milliseconds())
	return nil
}

// unstageWalked deletes, in tx, what the rebuild rb had staged of family's days that the batch of
// progress's walk covers: every day from where the walk stood before it (every day, where it began
// with the batch) to the batch's next, the walk's project's alone where it has one (a project's
// Legion walk), and every project's and owner key's of the delivery walk; their rows, the members
// staged to count on them, and the stored members staged to go from them. A day the batch built no
// row of loses its staged rows too: a walk back (walkBack) walks a day again whose input and stored
// rows a page took since, which holds no row then, and the rows staged of it before would flip.
func unstageWalked(ctx context.Context, tx pgx.Tx, rb int64, family dayFamily, progress walkProgress) error {
	if _, err := tx.Exec(ctx, `
		delete from eval_rebuild_days where rebuild_id = $1 and ($2 = '' or project_key = $2) and day >= coalesce($3::date, '-infinity')
			and day < $4 and substr(eval_id, length(project_key) + 2) = any($5)
	`, rb, progress.key.project, progress.from, progress.next, family.slugs); err != nil {
		return fmt.Errorf("delete the staged rows of the rebuild's %s walk of %q it walks again: %w", progress.key.family, progress.key.project, err)
	}
	if _, err := tx.Exec(ctx, `
		delete from eval_rebuild_members where rebuild_id = $1 and ($2 = '' or project_key = $2) and family = any($5)
			and (op = 'u' and day >= coalesce($3::date, '-infinity') and day < $4 or op = 'd' and from_day >= coalesce($3::date, '-infinity') and from_day < $4)
	`, rb, progress.key.project, progress.from, progress.next, family.families); err != nil {
		return fmt.Errorf("delete the staged members of the rebuild's %s walk of %q it walks again: %w", progress.key.family, progress.key.project, err)
	}
	return nil
}

// membersOn is every stored member of project of families counted on one of days, by its key.
func (s *Store) membersOn(ctx context.Context, project string, families []string, days []time.Time) (map[memberKey]memberAt, error) {
	rows, err := s.database.Pool.Query(ctx, `
		select family, deploy_repo, row_key, day, repo, shipped_by from eval_day_members
		where project_key = $1 and family = any($2) and day = any($3::date[])
	`, project, families, days)
	if err != nil {
		return nil, fmt.Errorf("read the members of %s a rebuild built: %w", project, err)
	}
	held := map[memberKey]memberAt{}
	key := memberKey{project: project}
	var at memberAt
	if _, err := pgx.ForEachRow(rows, []any{&key.family, &key.deployRepo, &key.rowKey, &at.day, &at.repo, &at.shippedBy}, func() error {
		at.day = measures.Midnight(at.day)
		held[key] = at
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the members of %s a rebuild built: %w", project, err)
	}
	return held, nil
}

// membersByKey is where each of keys stands stored, by its primary key, in statements of at most
// statementBytes of parameters.
func (s *Store) membersByKey(ctx context.Context, keys []memberKey) (map[memberKey]memberAt, error) {
	held := map[memberKey]memberAt{}
	size := func(key *memberKey) int {
		return 4*4 + len(key.project) + len(key.family) + len(key.deployRepo) + len(key.rowKey)
	}
	for chunk := range statementChunks(keys, paramBytes(4), size) {
		projects, families, deployRepos, rowKeys := make([]string, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk))
		for i, key := range chunk {
			projects[i], families[i], deployRepos[i], rowKeys[i] = key.project, key.family, key.deployRepo, key.rowKey
		}
		rows, err := s.database.Pool.Query(ctx, `
			select stored.project_key, stored.family, stored.deploy_repo, stored.row_key, stored.day, stored.repo, stored.shipped_by
			from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as given(project_key, family, deploy_repo, row_key)
			join eval_day_members stored on stored.project_key = given.project_key and stored.family = given.family
				and stored.deploy_repo = given.deploy_repo and stored.row_key = given.row_key
		`, projects, families, deployRepos, rowKeys)
		if err != nil {
			return nil, fmt.Errorf("read where %d members a rebuild built stand: %w", len(chunk), err)
		}
		var key memberKey
		var at memberAt
		if _, err := pgx.ForEachRow(rows, []any{&key.project, &key.family, &key.deployRepo, &key.rowKey, &at.day, &at.repo, &at.shippedBy}, func() error {
			at.day = measures.Midnight(at.day)
			held[key] = at
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read where %d members a rebuild built stand: %w", len(chunk), err)
		}
	}
	return held, nil
}

// stageRowsStatement stages day rows as writeDayRows' statement writes them (dayRowRuns' arguments,
// the writer's place, $18, holding the rebuild's id), each with op $22. A row staged again takes
// the values and the moment of the later staging.
const stageRowsStatement = `
	insert into eval_rebuild_days (rebuild_id, op, project_key, eval_id, deploy_repo, series, repo, day, listed, n, sum, num, den, max,
		samples, last_value, last_at, last_recorded_at, last_reading, counts, via_repository, built_by)
	select $18::bigint, $22, project_key, eval_id, deploy_repo, series, repo, day, listed, n, sum, num, den, max,
		samples::double precision[], last_value, last_at, last_recorded_at, nullif(last_reading, '')::uuid, counts::jsonb, via_repository, $17
	from unnest($1::text[], $2::text[], $21::text[], $3::text[], $4::text[], $5::date[], $6::bool[], $7::int[],
		$8::double precision[], $9::double precision[], $10::double precision[], $11::double precision[], $12::text[],
		$13::double precision[], $14::timestamptz[], $19::timestamptz[], $20::text[], $15::text[], $16::int[])
		as given(project_key, eval_id, deploy_repo, series, repo, day, listed, n, sum, num, den, max, samples,
			last_value, last_at, last_recorded_at, last_reading, counts, via_repository)
	on conflict (rebuild_id, project_key, eval_id, deploy_repo, series, repo, day) do update
	set op = excluded.op, listed = excluded.listed, n = excluded.n, sum = excluded.sum, num = excluded.num, den = excluded.den,
		max = excluded.max, samples = excluded.samples, last_value = excluded.last_value, last_at = excluded.last_at,
		last_recorded_at = excluded.last_recorded_at, last_reading = excluded.last_reading, counts = excluded.counts,
		via_repository = excluded.via_repository, built_by = excluded.built_by, updated_at = excluded.updated_at`

// stageRows stages rows in tx, those of each op in statements of at most statementBytes of
// parameters (dayRowRuns), each a `u` row with rb's build, as the flip writes it. The owner key of
// each `u` row is recorded first (recordOwners), so a pass reads it among the owner keys
// (readOwners) before the flip writes its rows, and the rebuild's fold reads its staged rows.
func stageRows(ctx context.Context, tx pgx.Tx, rb *rebuildState, rows []stagedRow) error {
	var owners []string
	for _, one := range rows {
		if one.op == "u" && isOwner(one.row.ProjectKey) {
			owners = append(owners, one.row.ProjectKey)
		}
	}
	if err := recordOwners(ctx, tx, owners); err != nil {
		return err
	}
	for _, op := range []string{"u", "d"} {
		var of []DayRow
		for _, one := range rows {
			if one.op == op {
				of = append(of, one.row)
			}
		}
		if len(of) == 0 {
			continue
		}
		runs, err := dayRowRuns(of, rb.build, true, paramBytes(dayRowArrays, rb.build, writerComputation, op))
		if err != nil {
			return err
		}
		for args := range runs {
			args[17] = rb.id
			if _, err := tx.Exec(ctx, stageRowsStatement, append(args, op)...); err != nil {
				return fmt.Errorf("stage %d day rows of a rebuild: %w", len(of), err)
			}
		}
	}
	return nil
}

// stageMembers stages members in tx, in statements of at most statementBytes of parameters: a `u`
// member outranks a `d` one of its key, which a later `d` leaves as it stands.
func stageMembers(ctx context.Context, tx pgx.Tx, rb int64, members []stagedMember) error {
	size := func(one *stagedMember) int {
		return 9*4 + len(one.op) + len(one.key.project) + len(one.key.family) + len(one.key.deployRepo) + len(one.key.rowKey) + 2*8 + memberAtBytes(one.at)
	}
	for chunk := range statementChunks(members, paramBytes(9)+12, size) {
		count := len(chunk)
		ops, projects, families, deployRepos, rowKeys := make([]string, count), make([]string, count), make([]string, count), make([]string, count), make([]string, count)
		days, from := make([]*time.Time, count), make([]*time.Time, count)
		repos, shippedBy := make([]string, count), make([]string, count)
		for i, one := range chunk {
			ops[i], projects[i], families[i], deployRepos[i], rowKeys[i] = one.op, one.key.project, one.key.family, one.key.deployRepo, one.key.rowKey
			from[i] = one.from
			if one.at != nil {
				days[i], repos[i], shippedBy[i] = new(one.at.day), one.at.repo, one.at.shippedBy
			}
		}
		if _, err := tx.Exec(ctx, `
			insert into eval_rebuild_members (rebuild_id, op, project_key, family, deploy_repo, row_key, day, repo, shipped_by, from_day)
			select $1, given.op, given.project_key, given.family, given.deploy_repo, given.row_key, given.day, given.repo, given.shipped_by, given.from_day
			from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::date[], $8::text[], $9::text[], $10::date[])
				as given(op, project_key, family, deploy_repo, row_key, day, repo, shipped_by, from_day)
			on conflict (rebuild_id, project_key, family, deploy_repo, row_key) do update
			set op = excluded.op, day = excluded.day, repo = excluded.repo, shipped_by = excluded.shipped_by, from_day = excluded.from_day
			where excluded.op = 'u'
		`, rb, ops, projects, families, deployRepos, rowKeys, days, repos, shippedBy, from); err != nil {
			return fmt.Errorf("stage %d members of a rebuild: %w", count, err)
		}
	}
	return nil
}

// memberAtBytes is the bytes a member's place adds to stageMembers' statement: its repository and
// shipping run.
func memberAtBytes(at *memberAt) int {
	if at == nil {
		return 0
	}
	return len(at.repo) + len(at.shippedBy)
}

// recordRebuildProgress records, in tx, where a staged batch leaves its walk, and the first input
// days it found, in statements of at most statementBytes of parameters.
func recordRebuildProgress(ctx context.Context, tx pgx.Tx, rb int64, progress walkProgress) error {
	if _, err := tx.Exec(ctx, `update eval_rebuild_walks set next_day = $4 where rebuild_id = $1 and family = $2 and project_key = $3`,
		rb, progress.key.family, progress.key.project, progress.next); err != nil {
		return fmt.Errorf("record the progress of the rebuild's %s walk of %q: %w", progress.key.family, progress.key.project, err)
	}
	type first struct {
		project string
		key     evalKey
		day     time.Time
	}
	var firsts []first
	for _, project := range slices.Sorted(maps.Keys(progress.firsts)) {
		for _, key := range slices.SortedFunc(maps.Keys(progress.firsts[project]), compareEvalKeys) {
			firsts = append(firsts, first{project: project, key: key, day: progress.firsts[project][key]})
		}
	}
	size := func(one *first) int { return 4*4 + len(one.project) + len(one.key.eval) + len(one.key.deployRepo) + 8 }
	for chunk := range statementChunks(firsts, paramBytes(4, progress.key.family)+12, size) {
		projects, evalIDs, deployRepos, days := make([]string, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk)), make([]time.Time, len(chunk))
		for i, one := range chunk {
			projects[i], evalIDs[i], deployRepos[i], days[i] = one.project, one.key.eval, one.key.deployRepo, one.day
		}
		if _, err := tx.Exec(ctx, `
			insert into eval_rebuild_firsts (rebuild_id, family, project_key, eval_id, deploy_repo, day)
			select $1, $2, given.project_key, given.eval_id, given.deploy_repo, given.day
			from unnest($3::text[], $4::text[], $5::text[], $6::date[]) as given(project_key, eval_id, deploy_repo, day)
			on conflict (rebuild_id, family, project_key, eval_id, deploy_repo) do update set day = excluded.day
			where eval_rebuild_firsts.day <> excluded.day
		`, rb, progress.key.family, projects, evalIDs, deployRepos, days); err != nil {
			return fmt.Errorf("record the first input days the rebuild found: %w", err)
		}
	}
	return nil
}

// dropVerified deletes, in tx, the days of family verified holds from the rebuild's queue of days
// to verify: every row of each day where eval is "", and where it is an eval, that eval's rows
// alone (a refold record's end days of it). The pass built them again, for every eval or for that
// one (verifyQueued).
func dropVerified(ctx context.Context, tx pgx.Tx, rb int64, family, eval string, verified []projectDay) error {
	size := func(one *projectDay) int { return 4 + len(one.project) + 4 + 8 }
	for chunk := range statementChunks(verified, paramBytes(2, family, eval)+12, size) {
		projects, days := make([]string, len(chunk)), make([]time.Time, len(chunk))
		for i, one := range chunk {
			projects[i], days[i] = one.project, one.day
		}
		if _, err := tx.Exec(ctx, `
			delete from eval_rebuild_reverify queued using unnest($3::text[], $4::date[]) as given(project_key, day)
			where queued.rebuild_id = $1 and queued.family = $2 and queued.project_key = given.project_key and queued.day = given.day
				and ($5 = '' or queued.eval_id = $5)
		`, rb, family, projects, days, eval); err != nil {
			return fmt.Errorf("drop %d verified days from the rebuild's queue: %w", len(chunk), err)
		}
	}
	return nil
}

// queueFigureEnds queues, in tx, the end day of every range that holds one of days, through the
// last end day figures are stored for (FigureLead days after today), of each project whose figures
// rb folds, for the flip's pass to fold again (eval_rebuild_reverify, family `figures`): days are
// days that pass built again, and their figures are folded again in a later transaction
// (verifyQueued), which a pass that ends first leaves to the next.
func (r *refresh) queueFigureEnds(ctx context.Context, tx pgx.Tx, rb *rebuildState, days []projectDay) error {
	last := r.today.AddDate(0, 0, FigureLead)
	ends := map[projectDay]bool{}
	for _, one := range days {
		if _, folds := rb.walks[walkKey{family: walkFigures, project: one.project}]; !folds {
			continue
		}
		for end := one.day.AddDate(0, 0, 1); !end.After(last) && !end.After(one.day.AddDate(0, 0, figureSpan)); end = end.AddDate(0, 0, 1) {
			ends[projectDay{project: one.project, day: end}] = true
		}
	}
	queued := slices.SortedFunc(maps.Keys(ends), func(a, b projectDay) int {
		return cmp.Or(strings.Compare(a.project, b.project), a.day.Compare(b.day))
	})
	size := func(one *projectDay) int { return 4 + len(one.project) + 4 + 8 }
	for chunk := range statementChunks(queued, paramBytes(2, walkFigures)+12, size) {
		projects, endDays := make([]string, len(chunk)), make([]time.Time, len(chunk))
		for i, one := range chunk {
			projects[i], endDays[i] = one.project, one.day
		}
		if _, err := tx.Exec(ctx, `
			insert into eval_rebuild_reverify (rebuild_id, project_key, family, day)
			select $1, given.project_key, $2, given.day from unnest($3::text[], $4::date[]) as given(project_key, day)
			on conflict do nothing
		`, rb.id, walkFigures, projects, endDays); err != nil {
			return fmt.Errorf("queue %d end days of the figures the rebuild folds again: %w", len(chunk), err)
		}
	}
	return nil
}

// touchRebuild records, in q, that a process of the rebuild rb's build runs it.
func touchRebuild(ctx context.Context, q executor, rb int64) error {
	if _, err := q.Exec(ctx, `update eval_rebuilds set updated_at = now() where id = $1`, rb); err != nil {
		return fmt.Errorf("record that the rebuild's build runs it: %w", err)
	}
	return nil
}

// finishRebuild is the rest of the rebuild's part of a pass, after the walks of the day rows, the
// stored figures' part (figuresPass) and the refold of the stale cuts (refoldStaleCuts): once the
// rebuild its own build runs has no day left to walk (rowsLeft), it folds what the pass's batch has
// left of its figures over the stored rows overlaid with its staged ones; once those are done, it
// builds again what the pass's batch has left of the days pages wrote while it ran (verifyQueued),
// and flips it (flipRebuild) in the pass that leaves none of them, unless a batch of its figures
// walks, one of those runs or the flip's first transaction yields to a person's write
// (flip_yield.go), which leaves the rebuild pending for a later pass. Then it deletes, in short
// chunks, the staged rows of every rebuild that is not building and whose staged figures no mark
// applies. It answers whether the rebuild, the apply of a flip's staged figures or its cleanup has
// work left.
func (r *refresh) finishRebuild(ctx context.Context, rowsLeft bool) (bool, error) {
	pending := rowsLeft
	if rb := r.rebuilding; rb != nil && rb.build == r.build && !rowsLeft {
		folding, err := r.foldRebuild(ctx, rb)
		if err != nil {
			return false, err
		}
		switch {
		case folding:
			pending = true
		default:
			left, err := r.verifyQueued(ctx, rb)
			if err != nil {
				return false, err
			}
			if left {
				pending = true
				break
			}
			if _, err := r.flipRebuild(ctx, rb); err != nil {
				return false, err
			}
			// A rebuild replaced since the pass read it (replaceRebuild, by a lost cursor of the
			// figures this pass) flips nothing; the one in its place is the next pass's. One whose
			// first transaction yielded to a person's write flips in a later pass. One that flipped
			// leaves its staged figures to the refold of the marks it made, which the next pass
			// applies (refoldStaleCuts), and its staging to the cleanup after that.
			pending = true
			r.rebuilding = nil
		}
	}
	cleaning, err := r.cleanRebuilds(ctx)
	if err != nil {
		return false, err
	}
	return pending || cleaning, nil
}

// foldRebuild builds what the pass's batch has left of each of rb's figures walks: from the first
// end day it has not folded, or, where it is to begin, from the day after the project's first
// listed row the stored rows overlaid with the staged ones hold, it folds up to the batch's end days
// left, and at most the end days the size of its scope gives it (gapBatch.sized), through
// FigureLead days after today and stages the figures that moved (stageFigures), each project's part
// one transaction with its progress; a walk that begins, as a walk back begins one again
// (walkBack), replaces in that transaction every figure staged before its first end day too, since
// no row the flip leaves holds one there. It stops between two projects for an owed wake (yields).
// Each project's part yields to a person's write (rebuildBatch, flip_yield.go): one that waits as
// it would begin holds it back, and one that arrives while it runs rolls it back whole, its walk
// where it stood and its end days unspent of the pass's batch, and halves its next part
// (gapBatch.sizes); either way the pass is yielded. It answers whether end days are left, as they
// are after such a yield.
func (r *refresh) foldRebuild(ctx context.Context, rb *rebuildState) (bool, error) {
	last := r.today.AddDate(0, 0, FigureLead)
	pending := false
	for _, key := range rb.walksOf(walkFigures) {
		if r.yields(ctx) {
			return true, nil
		}
		next := rb.walks[key]
		if next == nil {
			start, err := r.store.overlayFiguresStart(ctx, rb.id, key.project)
			if err != nil {
				return false, err
			}
			if start == nil {
				start = new(last.AddDate(0, 0, 1))
			}
			if start.After(last) {
				if err := r.store.inTx(ctx, "a rebuild's figures walk", func(tx pgx.Tx) error {
					if err := unstageFigures(ctx, tx, rb.id, key.project, "", nil, nil); err != nil {
						return err
					}
					return recordRebuildProgress(ctx, tx, rb.id, walkProgress{key: key, next: *start})
				}); err != nil {
					return false, err
				}
				rb.walks[key] = start
				continue
			}
			next = start
		}
		if next.After(last) {
			continue
		}
		spent := rebuildBatchKey(key)
		end, ok := r.batched.through(spent, r.batch, *next, last)
		if !ok {
			pending = true
			continue
		}
		scope := batchScope{key: spent}
		end = r.batched.sizedEnd(scope, r.batch, *next, end)
		days := int(end.Sub(*next)/(24*time.Hour)) + 1
		if yielded, err := r.rebuildBatch(ctx, rb, batchFigures, key, scope, days, func(ctx context.Context) error {
			return r.stageFigures(ctx, rb, key.project, "", *next, end, &walkProgress{key: key, from: rb.walks[key], next: end.AddDate(0, 0, 1)}, nil)
		}); yielded || err != nil {
			return yielded, err
		}
		rb.walks[key] = new(end.AddDate(0, 0, 1))
		r.batched.spend(spent, days)
		r.walkBuilt++
		pending = pending || end.Before(last)
	}
	return pending, nil
}

// overlayFiguresStart is the first end day of project's figures walk of the rebuild rb: the day
// after the first listed row the stored rows or the rebuild's staged ones hold, nil where neither
// holds one.
func (s *Store) overlayFiguresStart(ctx context.Context, rb int64, project string) (*time.Time, error) {
	var first *time.Time
	if err := s.database.Pool.QueryRow(ctx, `
		select least(
			(select min(d.day) from eval_project_owners o join eval_days d on d.project_key = o.owner where o.project_key = $1 and d.listed),
			(select min(s.day) from eval_project_owners o join eval_rebuild_days s on s.project_key = o.owner
				where o.project_key = $1 and s.rebuild_id = $2 and s.op = 'u' and s.listed))
	`, project, rb).Scan(&first); err != nil {
		return nil, fmt.Errorf("read the first day row of %s a rebuild holds: %w", project, err)
	}
	if first == nil {
		return nil, nil
	}
	return new(measures.Midnight(*first).AddDate(0, 0, 1)), nil
}

// stagedRange is a staged range figure row: its op, the row the rebuild folded (nil for op `d`),
// and the stored row it was staged against (nil where none stood).
type stagedRange struct {
	op       string
	key      rangeFigureKey
	row, was *rangeFigureRow
}

// stagedDay is a staged day figure row, as stagedRange is a range's.
type stagedDay struct {
	op       string
	key      dayFigureKey
	row, was *dayFigureRow
}

// foldEvalHook, nil in production, is called by stageFigures in the work's own context just
// before each eval's fold of a cut, with the cut, the evals of it the fold folds, in their order,
// and the index of the one it folds next (refold_runs_test.go).
var foldEvalHook func(ctx context.Context, cut figureCut, evals []string, index int)

// stageFigures folds every stored figure of project whose range ends on a day from first through
// last, and the day row of every day before one of those end days, as buildFigureEnds folds them,
// of every eval of the project, or of eval alone where it is not "" (a refold record's end days of
// that eval, verifyQueued), of every cut the stored rows or rb's staged ones hold, over the stored
// rows overlaid with the staged ones (readOverlayGroups), compares each with the stored figure, and
// stages, in one transaction, each that moved or is new (`u`) and each stored one no row holds any
// more (`d`), each beside the stored row it was staged against, after deleting what rb had staged
// of those end days and days, and of every end day before them where progress begins its walk
// (progress.from nil), of eval alone where it is not "", so every other eval's staged figures
// stand; with progress, where it is not nil, and dropping verified, the end days the flip's pass
// folds again, from the queue of days to verify (dropVerified: every row of those days, or eval's
// alone). It reads the stored figures before the rows, which no lock holds still between the two
// reads: a readings write of a logged eval that commits between them moves the stored figure the
// staged one was staged against, which the flip then leaves as it stands (flipStatements), where a
// figure folded of the rows before the write and staged against the figure after it would be
// written over the write's. Of a batch of the rebuild (rebuildBatch: a batch of a figures walk, or
// a check run or refold run), the transaction is the batch's last, so it makes the batch's check
// before the commit (writeWatch.beforeCommit), and the fold of its cuts stops at a person's write's
// cancel before each cut, before each eval's fold of a cut, and in that fold before each end day's
// ranges and before its day rows (figureGroup.foldEnds): a cancel that arrives while an eval of a
// cut is folded stops the fold before its next end day.
func (r *refresh) stageFigures(ctx context.Context, rb *rebuildState, project, eval string, first, last time.Time, progress *walkProgress, verified []projectDay) error {
	began := time.Now()
	pool := r.store.database.Pool
	var only []string
	if eval != "" {
		only = []string{eval}
	}
	entries, err := readEntries(ctx, pool, project, only)
	if err != nil {
		return err
	}
	byID := entriesByID(entries)
	evalIDs := slices.Sorted(maps.Keys(byID))
	if only != nil {
		evalIDs = only
	}
	storedRanges, storedDays, err := readStoredFigures(ctx, pool, project, eval, evalIDs, first, last)
	if err != nil {
		return err
	}
	scope := figureScope{build: rb.build, project: project, through: last}
	read := Range{From: first.AddDate(0, 0, -figureSpan), To: last}
	cuts, err := readFigureCuts(ctx, pool, project, read, nil)
	if err != nil {
		return err
	}
	staged, err := pool.Query(ctx, `
		select distinct cut.repo, s.deploy_repo from eval_project_owners o join eval_rebuild_days s on s.project_key = o.owner
		cross join lateral (select `+cutOf("s", "$2")+` as repo) cut
		where o.project_key = $2 and s.rebuild_id = $1 and s.op = 'u' and s.listed and s.day >= $3 and s.day < $4 and cut.repo is not null
	`, rb.id, project, read.From, read.To)
	if err != nil {
		return fmt.Errorf("read the cuts of %s's staged rows: %w", project, err)
	}
	more, err := pgx.CollectRows(staged, scanFigureCut)
	if err != nil {
		return fmt.Errorf("read the cuts of %s's staged rows: %w", project, err)
	}
	cuts = slices.Concat(cuts, more)
	slices.SortFunc(cuts, compareFigureCuts)
	cuts = slices.Compact(cuts)
	built := map[rangeFigureKey]rangeFigureRow{}
	builtDays := map[dayFigureKey]dayFigureRow{}
	for _, cut := range cuts {
		if err := ctx.Err(); err != nil {
			return err
		}
		watchOf(ctx).sending("its fold of a cut")
		groups, err := readOverlayGroups(ctx, pool, rb.id, scope, byID, evalIDs, cut, read)
		if err != nil {
			return err
		}
		// The fold of a cut, every eval of it over every end day of the batch, runs in Go, which no
		// cancel ends, so it stops for a person's write's cancel before each eval's fold, and that
		// fold before each of its end days and before its day rows (foldEnds), as the loop does
		// before each cut.
		folding := slices.Sorted(maps.Keys(groups))
		for index, evalID := range folding {
			if err := ctx.Err(); err != nil {
				return err
			}
			if foldEvalHook != nil {
				foldEvalHook(ctx, cut, folding, index)
			}
			if err := groups[evalID].foldEnds(ctx, evalID, cut, first, last, func(row rangeFigureRow) { built[row.rangeFigureKey] = row },
				func(row dayFigureRow) { builtDays[row.dayFigureKey] = row }); err != nil {
				return err
			}
		}
	}
	var ranges []stagedRange
	for _, key := range slices.SortedFunc(maps.Keys(built), compareRangeKeys) {
		row := built[key]
		was, held := storedRanges[key]
		if held && was.key == row.key && bytes.Equal(was.figures, row.figures) && was.oldest.Equal(row.oldest) {
			continue
		}
		one := stagedRange{op: "u", key: key, row: &row}
		if held {
			one.was = &was
		}
		ranges = append(ranges, one)
	}
	for _, key := range slices.SortedFunc(maps.Keys(storedRanges), compareRangeKeys) {
		if _, kept := built[key]; !kept {
			was := storedRanges[key]
			ranges = append(ranges, stagedRange{op: "d", key: key, was: &was})
		}
	}
	var days []stagedDay
	for _, key := range slices.SortedFunc(maps.Keys(builtDays), compareDayFigureKeys) {
		row := builtDays[key]
		was, held := storedDays[key]
		if held && was.key == row.key && bytes.Equal(was.figures, row.figures) && was.stamp == row.stamp {
			continue
		}
		one := stagedDay{op: "u", key: key, row: &row}
		if held {
			one.was = &was
		}
		days = append(days, one)
	}
	for _, key := range slices.SortedFunc(maps.Keys(storedDays), compareDayFigureKeys) {
		if _, kept := builtDays[key]; !kept {
			was := storedDays[key]
			days = append(days, stagedDay{op: "d", key: key, was: &was})
		}
	}
	watchOf(ctx).sending("its staged figures' transaction")
	if err := r.store.inTx(ctx, "a rebuild's staged figures", func(tx pgx.Tx) error {
		from := &first
		if progress != nil && progress.from == nil {
			from = nil
		}
		if err := unstageFigures(ctx, tx, rb.id, project, eval, from, &last); err != nil {
			return err
		}
		if err := stageRanges(ctx, tx, rb.id, project, ranges); err != nil {
			return err
		}
		if err := stageDayFigures(ctx, tx, rb.id, project, days); err != nil {
			return err
		}
		if progress != nil {
			if err := recordRebuildProgress(ctx, tx, rb.id, *progress); err != nil {
				return err
			}
		}
		if err := dropVerified(ctx, tx, rb.id, walkFigures, eval, verified); err != nil {
			return err
		}
		return watchOf(ctx).beforeCommit()
	}); err != nil {
		return err
	}
	slog.Debug("dispatch: the eval day-row refresher staged a rebuild's figures", "project", project, "eval", eval, "first_end", first.Format(time.DateOnly),
		"last_end", last.Format(time.DateOnly), "ranges", len(ranges), "days", len(days), "transaction_ms", time.Since(began).Milliseconds())
	return nil
}

// unstageFigures deletes, in tx, what the rebuild rb had staged of project's figures, of every eval
// or of eval alone where it is not "": of the ranges ending from from through through, and of the
// days before those end days, a bound that is nil standing for none.
func unstageFigures(ctx context.Context, tx pgx.Tx, rb int64, project, eval string, from, through *time.Time) error {
	if _, err := tx.Exec(ctx, `
		delete from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2
			and end_day >= coalesce($3::date, '-infinity') and end_day <= coalesce($4::date, 'infinity') and ($5 = '' or eval_id = $5)
	`, rb, project, from, through, eval); err != nil {
		return fmt.Errorf("delete the staged range figures of %s a rebuild folds again: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `
		delete from eval_rebuild_day_figures where rebuild_id = $1 and project_key = $2
			and day >= coalesce($3::date - 1, '-infinity') and day < coalesce($4::date, 'infinity') and ($5 = '' or eval_id = $5)
	`, rb, project, from, through, eval); err != nil {
		return fmt.Errorf("delete the staged day figures of %s a rebuild folds again: %w", project, err)
	}
	return nil
}

// readStoredFigures reads project's stored range figures ending first through last, of every eval
// or of eval alone where it is not "", and its stored day figures of the evals evalIDs of the days
// before them, by their keys: evalIDs, every eval of the project, or eval alone, which no route
// bounds, in statements of at most statementBytes.
func readStoredFigures(ctx context.Context, q delivery.Querier, project, eval string, evalIDs []string, first, last time.Time) (map[rangeFigureKey]rangeFigureRow, map[dayFigureKey]dayFigureRow, error) {
	rows, err := q.Query(ctx, `
		select repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at from eval_range_figures
		where project_key = $1 and end_day >= $2 and end_day <= $3 and ($4 = '' or eval_id = $4)
	`, project, first, last, eval)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s's stored range figures: %w", project, err)
	}
	ranges := map[rangeFigureKey]rangeFigureRow{}
	var one rangeFigureRow
	var n int32
	if _, err := pgx.ForEachRow(rows, []any{&one.repo, &n, &one.end, &one.eval, &one.deployRepo, &one.key, &one.figures, &one.oldest}, func() error {
		one.days, one.end, one.oldest = int(n), one.end.UTC(), one.oldest.UTC()
		ranges[one.rangeFigureKey] = one
		one.figures = nil
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read %s's stored range figures: %w", project, err)
	}
	days := map[dayFigureKey]dayFigureRow{}
	for chunk := range statementChunks(evalIDs, paramBytes(1, project)+2*(4+8), textBytes) {
		rows, err = q.Query(ctx, `
			select repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp from eval_day_figures
			where project_key = $1 and eval_id = any($4) and day >= $2 and day < $3
		`, project, first.AddDate(0, 0, -1), last, chunk)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s's stored day figures: %w", project, err)
		}
		var day dayFigureRow
		if _, err := pgx.ForEachRow(rows, []any{&day.repo, &day.day, &day.eval, &day.deployRepo, &day.key, &day.figures, &day.stamp}, func() error {
			day.day = day.day.UTC()
			days[day.dayFigureKey] = day
			day.figures = nil
			return nil
		}); err != nil {
			return nil, nil, fmt.Errorf("read %s's stored day figures: %w", project, err)
		}
	}
	return ranges, days, nil
}

// stageRanges stages ranges, project's range figures of the rebuild rb, in tx, in statements of
// at most statementBytes of parameters.
func stageRanges(ctx context.Context, tx pgx.Tx, rb int64, project string, ranges []stagedRange) error {
	size := func(one *stagedRange) int {
		n := 13*4 + len(one.op) + len(one.key.repo) + len(one.key.eval) + len(one.key.deployRepo) + 2*8 + 1
		if one.row != nil {
			n += len(one.row.figures) + 2*8
		}
		if one.was != nil {
			n += len(one.was.figures) + 2*8
		}
		return n
	}
	for chunk := range statementChunks(ranges, paramBytes(13, project)+12, size) {
		count := len(chunk)
		ops, repos, evalIDs, deployRepos := make([]string, count), make([]string, count), make([]string, count), make([]string, count)
		ns, ends, held := make([]int32, count), make([]time.Time, count), make([]bool, count)
		keys, wasKeys := make([]*int64, count), make([]*int64, count)
		figures, wasFigures := make([][]byte, count), make([][]byte, count)
		oldest, wasOldest := make([]*time.Time, count), make([]*time.Time, count)
		for i, one := range chunk {
			ops[i], repos[i], evalIDs[i], deployRepos[i] = one.op, one.key.repo, one.key.eval, one.key.deployRepo
			ns[i], ends[i], held[i] = int32(one.key.days), one.key.end, one.was != nil
			if one.row != nil {
				keys[i], figures[i], oldest[i] = new(one.row.key), one.row.figures, new(one.row.oldest)
			}
			if one.was != nil {
				wasKeys[i], wasFigures[i], wasOldest[i] = new(one.was.key), one.was.figures, new(one.was.oldest)
			}
		}
		if _, err := tx.Exec(ctx, `
			insert into eval_rebuild_range_figures (rebuild_id, op, project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures,
				oldest_updated_at, held, was_fold_key, was_figures, was_oldest_updated_at)
			select $1, given.op, $2, given.repo, given.days, given.end_day, given.eval_id, given.deploy_repo, given.fold_key, given.figures,
				given.oldest, given.held, given.was_key, given.was_figures, given.was_oldest
			from unnest($3::text[], $4::text[], $5::int[], $6::date[], $7::text[], $8::text[], $9::bigint[], $10::bytea[], $11::timestamptz[],
				$12::bool[], $13::bigint[], $14::bytea[], $15::timestamptz[])
				as given(op, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest, held, was_key, was_figures, was_oldest)
		`, rb, project, ops, repos, ns, ends, evalIDs, deployRepos, keys, figures, oldest, held, wasKeys, wasFigures, wasOldest); err != nil {
			return fmt.Errorf("stage %d range figures of %s: %w", count, project, err)
		}
	}
	return nil
}

// stageDayFigures stages days, project's day figures of the rebuild rb, in tx, in statements of at
// most statementBytes of parameters.
func stageDayFigures(ctx context.Context, tx pgx.Tx, rb int64, project string, days []stagedDay) error {
	size := func(one *stagedDay) int {
		n := 12*4 + len(one.op) + len(one.key.repo) + len(one.key.eval) + len(one.key.deployRepo) + 8 + 1
		if one.row != nil {
			n += len(one.row.figures) + 2*8
		}
		if one.was != nil {
			n += len(one.was.figures) + 2*8
		}
		return n
	}
	for chunk := range statementChunks(days, paramBytes(12, project)+12, size) {
		count := len(chunk)
		ops, repos, evalIDs, deployRepos := make([]string, count), make([]string, count), make([]string, count), make([]string, count)
		dates, held := make([]time.Time, count), make([]bool, count)
		keys, wasKeys, stamps, wasStamps := make([]*int64, count), make([]*int64, count), make([]*int64, count), make([]*int64, count)
		figures, wasFigures := make([][]byte, count), make([][]byte, count)
		for i, one := range chunk {
			ops[i], repos[i], evalIDs[i], deployRepos[i] = one.op, one.key.repo, one.key.eval, one.key.deployRepo
			dates[i], held[i] = one.key.day, one.was != nil
			if one.row != nil {
				keys[i], figures[i], stamps[i] = new(one.row.key), one.row.figures, new(one.row.stamp)
			}
			if one.was != nil {
				wasKeys[i], wasFigures[i], wasStamps[i] = new(one.was.key), one.was.figures, new(one.was.stamp)
			}
		}
		if _, err := tx.Exec(ctx, `
			insert into eval_rebuild_day_figures (rebuild_id, op, project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp,
				held, was_fold_key, was_figures, was_rows_stamp)
			select $1, given.op, $2, given.repo, given.day, given.eval_id, given.deploy_repo, given.fold_key, given.figures, given.stamp,
				given.held, given.was_key, given.was_figures, given.was_stamp
			from unnest($3::text[], $4::text[], $5::date[], $6::text[], $7::text[], $8::bigint[], $9::bytea[], $10::bigint[],
				$11::bool[], $12::bigint[], $13::bytea[], $14::bigint[])
				as given(op, repo, day, eval_id, deploy_repo, fold_key, figures, stamp, held, was_key, was_figures, was_stamp)
		`, rb, project, ops, repos, dates, evalIDs, deployRepos, keys, figures, stamps, held, wasKeys, wasFigures, wasStamps); err != nil {
			return fmt.Errorf("stage %d day figures of %s: %w", count, project, err)
		}
	}
	return nil
}

// readOverlayGroups is readFigureGroups over the stored rows overlaid with the rebuild rb's staged
// ones: each stored row of a computed eval a staged row of its key stands for is left out, and
// each staged `u` row that is listed takes its place or is added, its via_repository as the project
// reads it (viaAsRead), as DayWindowIn reads a stored row's. A logged eval's rows are the
// readings write's, which no rebuild stages. A cut's rows hold one row of each owner (the
// project's own key, or an owner key it reads, owners.go), eval, series, repository and day: a
// staged row of an owner key stands for that owner's row alone, beside the project's own row of
// the same series and day, and a staged row of the project's default repository for that one
// alone, beside its own row of the same series and day stored under legionfacts.DefaultRepo, which
// the default's cut folds too (cutOf); so the stored rows are read with the repository each stands
// under (WindowRow.repo: DayWindowIn answers it in the read of a repository's cut, and every row of
// the project's own cut stands under ""), and a staged row stands for the stored row of its whole
// key. The staged rows come after the stored ones, and newFigureGroup sorts the group into the
// folds' one order (sortWindowRows), so each is folded where a read of the rows the flip leaves
// folds it.
func readOverlayGroups(ctx context.Context, q delivery.Querier, rb int64, scope figureScope, entries map[string]Entry, evalIDs []string, cut figureCut, r Range) (map[string]*figureGroup, error) {
	groups := map[string]*figureGroup{}
	var read []Entry
	var computed []string
	for _, evalID := range evalIDs {
		if entry, held := entries[evalID]; held && KeyedByDeployRepo(entry.Definition) == (cut.deployRepo != "") {
			read = append(read, entry)
			if entry.Definition.Computed() {
				computed = append(computed, evalID)
			}
		}
	}
	if len(read) == 0 || !r.From.Before(r.To) {
		return groups, nil
	}
	live, err := DayWindowIn(ctx, q, []string{scope.project}, read, cut.deployRepo, cut.repos(), r, nil)
	if err != nil {
		return nil, err
	}
	type rowKey struct {
		owner, repo, eval, series string
		day                       time.Time
	}
	shadowed := map[rowKey]bool{}
	var added []WindowRow
	if len(computed) > 0 {
		rows, err := q.Query(ctx, `
			select s.project_key, s.repo, s.op, s.listed, `+evalIDAs("o.project_key", "s.eval_id", "o.owner")+`, s.series, s.day, s.n, s.sum, s.num,
				s.den, s.max, s.samples, s.last_value, s.last_at, nullif(s.counts, '{}'), `+viaAsRead("s.via_repository")+`, s.updated_at
			from eval_project_owners o join eval_rebuild_days s on s.project_key = o.owner
			where o.project_key = $2 and s.rebuild_id = $1 and `+evalIDAs("o.project_key", "s.eval_id", "o.owner")+` = any($3)
				and `+repoCut("s", "$7::text[]", "$2")+` and s.deploy_repo = $4 and s.day >= $5::date and s.day < $6::date
		`, rb, scope.project, computed, cut.deployRepo, r.From.UTC(), r.To.UTC(), []string{cut.repo})
		if err != nil {
			return nil, fmt.Errorf("read the staged rows of %s: %w", scope.project, err)
		}
		var op, owner, repo string
		var listed bool
		var row WindowRow
		part := &row.Part
		if _, err := pgx.ForEachRow(rows, []any{&owner, &repo, &op, &listed, &row.EvalID, &part.Series, &part.Day, &part.N, &part.Sum, &part.Num, &part.Den,
			&part.Max, &part.Samples, &part.LastValue, &part.LastAt, &part.Counts, &part.ViaRepository, &row.UpdatedAt}, func() error {
			row.Range, row.UpdatedAt, row.owner, row.repo = RangeWindow, row.UpdatedAt.UTC(), owner, repo
			part.LastRecordedAt, part.LastReading = nil, ""
			utcPart(part)
			shadowed[rowKey{owner: owner, repo: repo, eval: row.EvalID, series: part.Series, day: part.Day}] = true
			if op == "u" && listed {
				added = append(added, row)
			}
			row = WindowRow{}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the staged rows of %s: %w", scope.project, err)
		}
	}
	byEval := map[string][]WindowRow{}
	for _, row := range live {
		if !shadowed[rowKey{owner: row.owner, repo: row.repo, eval: row.EvalID, series: row.Part.Series, day: row.Part.Day}] {
			byEval[row.EvalID] = append(byEval[row.EvalID], row)
		}
	}
	for _, row := range added {
		byEval[row.EvalID] = append(byEval[row.EvalID], row)
	}
	for evalID, held := range byEval {
		entry := entries[evalID]
		groups[evalID] = newFigureGroup(entry, foldKeyOf(entry), held)
	}
	return groups, nil
}

// verifyQueued builds again, by rb's rules, every day a statement wrote in the open while rb ran
// and after rb had built it (eval_rebuild_reverify, which the triggers of the day rows, the members
// and the stored figures fill whatever process's statement it was), and every end day a `refold`
// record queued (queueRefolds), and stages what differs from what stands, replacing what it had
// staged of the day: so the flip neither undoes a write in the open nor writes it twice, and holds
// what a default move or a definition change moved. It runs one transaction at a time, and stops
// before each for an owed wake (yields). First the queued days of each walk of the day rows, as the
// walks take their days, what the pass's batch (gapBatch) has left each walk of rb, in day order,
// staged (stageDays) in a transaction that drops them from the queue and queues the end days of the
// ranges that hold them (queueFigureEnds). Then each project's queued end days, a run of
// consecutive ones at a time, folded again (stageFigures) in a transaction that drops them from the
// queue: first those a refold record queued, of every eval of the project and then of each eval
// alone, none of them of the gap's batch (refold runs), each run up to the pass's batch size of
// end days (refresh.batch, walkBatch in the server), as a check run's; once the refold runs of the
// pass have taken the schedule's gap (refresh.gap), it begins none, and leaves their end days to
// the next pass. Then the others, as the walks take their days (check runs). A day that holds a
// row of every eval (eval "") is folded once, for every eval, with that row, which drops every row
// of the day, so no run of one eval folds it. So no transaction holds more than a batch of days or
// of end days, and a pass that ends between two leaves the queue holding what is left. Each run
// yields to a person's write (rebuildBatch, flip_yield.go): one that waits holds it back, one that
// arrives while it runs rolls it back whole, its days left on the queue and in the pass's batch,
// and the pass ends; the next run of its scope then folds or builds half as many days or end days,
// down to one, and each run of it that commits doubles that size again, up to the pass's batch
// size (gapBatch.sizes). A day whose input moves a first input day rb found (one before it, or a
// first input day that holds no input of it any more) walks rb back to it instead (walkBack), and
// the days after it are built by the walk again. It answers whether the queue holds days it left,
// it walked rb back or a person's write ended the pass: each keeps rb from its flip.
func (r *refresh) verifyQueued(ctx context.Context, rb *rebuildState) (bool, error) {
	queued, err := r.store.readQueued(ctx, rb.id, walkDelivery, walkLegion)
	if err != nil {
		return false, err
	}
	left := false
	for _, family := range []dayFamily{deliveryFamily, legionFamily} {
		byWalk := map[string][]projectDay{}
		for _, one := range queued[family.walk] {
			walk := walkOf(family.walk, one.project).project
			byWalk[walk] = append(byWalk[walk], one.projectDay)
		}
		if len(byWalk) == 0 {
			continue
		}
		firsts, err := r.store.rebuildFirsts(ctx, rb.id, family.walk, "")
		if err != nil {
			return false, err
		}
		for _, walk := range slices.Sorted(maps.Keys(byWalk)) {
			if r.yields(ctx) {
				return true, nil
			}
			days := byWalk[walk]
			key := walkKey{family: family.walk, project: walk}
			spent := rebuildBatchKey(key)
			scope := batchScope{key: spent}
			batch, built := r.verifyBatch(scope, days)
			left = left || len(batch) < len(days)
			if len(batch) == 0 {
				continue
			}
			back := false
			if yielded, err := r.rebuildBatch(ctx, rb, batchCheck, key, scope, built, func(ctx context.Context) (err error) {
				back, err = r.verifyDays(ctx, rb, family, firsts, batch)
				return err
			}); yielded || err != nil {
				return yielded, err
			}
			r.batched.spend(spent, built)
			if back {
				return true, nil
			}
		}
	}
	// A refold record a write left since the pass began (a register write's) is queued now, so its
	// end days are among those this pass folds again before it flips (queueRefolds).
	if err := r.queueRefolds(ctx); err != nil {
		return false, err
	}
	if queued, err = r.store.readQueued(ctx, rb.id, walkFigures); err != nil {
		return false, err
	}
	byProject := map[string][]queuedDay{}
	for _, one := range queued[walkFigures] {
		byProject[one.project] = append(byProject[one.project], one)
	}
	var refolding time.Duration
	for _, project := range slices.Sorted(maps.Keys(byProject)) {
		key := walkKey{family: walkFigures, project: project}
		records, ends := refoldEnds(byProject[project])
		for _, eval := range slices.Sorted(maps.Keys(records)) {
			days, scope := records[eval], batchScope{key: key, eval: eval}
			for len(days) > 0 {
				if r.gap > 0 && refolding >= r.gap {
					left = true
					break
				}
				if r.yields(ctx) {
					return true, nil
				}
				// A refold run folds up to the pass's batch size of consecutive end days, as a check
				// run does, its scope's first in the pass too, fewer after a person's write cancelled
				// one (gapBatch.sized), and no time budget sizes it (refoldBatchBudget,
				// refoldBatchDays). That budget keeps short the batches that hold the locks of the
				// logged evals they fold for their whole transaction (refoldCut, buildFigures), which
				// a readings write of one of those evals waits on; stageFigures takes neither those
				// locks nor the figures lock, so the budget guards nothing here. A person's write
				// meets a refold run only through its watch (rebuildBatch), as it meets a check run.
				// A run of one end day would spend most of its time on what every run costs.
				folded := min(consecutive(days), r.batched.sized(scope, r.batch))
				began := time.Now()
				if yielded, err := r.rebuildBatch(ctx, rb, batchRefold, key, scope, folded, func(ctx context.Context) error {
					return r.stageFigures(ctx, rb, project, eval, days[0].day, days[folded-1].day, nil, days[:folded])
				}); yielded || err != nil {
					return yielded, err
				}
				refolding += time.Since(began)
				r.walkBuilt++
				days = days[folded:]
			}
		}
		spent := rebuildBatchKey(key)
		scope := batchScope{key: spent}
		for len(ends) > 0 {
			if r.yields(ctx) {
				return true, nil
			}
			through, ok := r.batched.through(spent, r.batch, ends[0].day, ends[consecutive(ends)-1].day)
			if !ok {
				left = true
				break
			}
			through = r.batched.sizedEnd(scope, r.batch, ends[0].day, through)
			folded := int(through.Sub(ends[0].day)/(24*time.Hour)) + 1
			if yielded, err := r.rebuildBatch(ctx, rb, batchCheck, key, scope, folded, func(ctx context.Context) error {
				return r.stageFigures(ctx, rb, project, "", ends[0].day, through, nil, ends[:folded])
			}); yielded || err != nil {
				return yielded, err
			}
			r.batched.spend(spent, folded)
			r.walkBuilt++
			ends = ends[folded:]
		}
	}
	return left, nil
}

// queuedDay is one row of a rebuild's queue (eval_rebuild_reverify): a project's day, the eval a
// refold record's end day folds ("" for every eval of the project), and whether a refold record
// queued it (refold), where a trigger, or the rebuild's own queue of the days it builds again,
// queued every other.
type queuedDay struct {
	projectDay
	eval   string
	refold bool
}

// refoldEnds splits days, one project's queued end days in day order, into those a refold record
// queued, by the eval they fold ("" for every eval), and the others, each folded for every eval
// (verifyQueued). An end day of one eval that also holds a row of every eval, a record's or
// another's, is in neither: it is folded with that row, for every eval.
func refoldEnds(days []queuedDay) (map[string][]projectDay, []projectDay) {
	every := map[time.Time]bool{}
	for _, one := range days {
		if one.eval == "" {
			every[one.day] = true
		}
	}
	records := map[string][]projectDay{}
	var others []projectDay
	for _, one := range days {
		switch {
		case one.eval == "" && !one.refold:
			others = append(others, one.projectDay)
		case one.eval == "" || !every[one.day]:
			records[one.eval] = append(records[one.eval], one.projectDay)
		}
	}
	return records, others
}

// consecutive is how many of days, in day order and none of them twice, run day after day from
// the first, at least one.
func consecutive(days []projectDay) int {
	run := 1
	for run < len(days) && days[run].day.Equal(days[run-1].day.AddDate(0, 0, 1)) {
		run++
	}
	return run
}

// The batches that yield to a person's write (watchedBatch), as the lines a yield logs name them:
// of the rebuild (rebuildBatch), a batch of a walk of its day rows (rebuildWalk), a batch of a
// figures walk (foldRebuild), and a check run and a refold run of verifyQueued, a run of the end
// days a refold record queued; a day of a walk in the open (walkBatch); and a project's fold of the
// figures of the days the walks wrote (foldWalked).
const (
	batchWalk          = "walk"
	batchFigures       = "figures walk"
	batchCheck         = "check run"
	batchRefold        = "refold run"
	batchOpenWalk      = "open walk"
	batchWalkedFigures = "walked figures"
)

// rebuildBatch runs run, one batch of kind that builds days days or end days of rb's walk key, as
// a batch that yields to a person's write (watchedBatch, flip_yield.go), and answers whether a
// write ended the pass. Each batch reads what it builds from, builds it in Go and stages it in one
// transaction, its last. A write that waits as the batch would begin, whatever the pass has built
// (yields leaves the pass's first write to it), holds it back, and one that arrives while it runs
// rolls it back whole, so what the batch records with its staging, a walk's position and first
// input days or the queue's days, stands as it stood; either way the batch's days are spent of no
// batch of the gap, and its line names it by the rebuild, its kind, family, walk and days, and,
// where its scope's size is below the pass's batch size, by that size (check_size). The batch
// sizes its scope's next (gapBatch.sizes): one the write rolled back halves it, and one that
// commits doubles a size below the pass's batch size; one held back began nothing and moves none.
func (r *refresh) rebuildBatch(ctx context.Context, rb *rebuildState, kind string, key walkKey, scope batchScope, days int, run func(context.Context) error) (bool, error) {
	fields := append(make([]any, 0, 12), "rebuild", rb.id, "batch", kind, "check_family", key.family, "check_walk", key.project, "check_days", days)
	if size := r.batched.sized(scope, r.batch); size < max(r.batch, 1) {
		fields = append(fields, "check_size", size)
	}
	yielded, rolledBack, err := r.watchedBatch(ctx, run, fields...)
	switch {
	case rolledBack:
		r.batched.cancelled(scope, days)
	case !yielded && err == nil:
		r.batched.committed(scope, r.batch)
	}
	return yielded, err
}

// readQueued is the days of each of families the rebuild rb's queue holds (eval_rebuild_reverify),
// by family, in day order, each day's rows in the byte order of their projects and evals.
func (s *Store) readQueued(ctx context.Context, rb int64, families ...string) (map[string][]queuedDay, error) {
	rows, err := s.database.Pool.Query(ctx, `
		select family, project_key, day, eval_id, refold from eval_rebuild_reverify where rebuild_id = $1 and family = any($2)
		order by family, day, project_key collate "C", eval_id collate "C"
	`, rb, families)
	if err != nil {
		return nil, fmt.Errorf("read the days the rebuild builds again: %w", err)
	}
	queued := map[string][]queuedDay{}
	var family string
	var one queuedDay
	if _, err := pgx.ForEachRow(rows, []any{&family, &one.project, &one.day, &one.eval, &one.refold}, func() error {
		one.day = measures.Midnight(one.day)
		queued[family] = append(queued[family], one)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the days the rebuild builds again: %w", err)
	}
	return queued, nil
}

// verifyBatch is the first of days, one walk's queued days in day order, whose days the pass's
// batch (gapBatch) has left the walk to build, counted under scope's key, and at most the days
// scope's size gives the run (gapBatch.sized), and how many days they are, which the caller spends
// once the run that builds them has committed: a run a person's write rolls back spends none, so
// the next pass, which keeps a yielded pass's batch, builds them still.
func (r *refresh) verifyBatch(scope batchScope, days []projectDay) ([]projectDay, int) {
	left := min(r.batched.left(scope.key, r.batch), r.batched.sized(scope, r.batch))
	n, built := 0, 0
	for n < len(days) && built < left {
		day := days[n].day
		for n < len(days) && days[n].day.Equal(day) {
			n++
		}
		built++
	}
	return days[:n], built
}

// verifyDays builds days again, queued days of one walk of family, by rb's rules and the first
// input days rb's walks of family found (firsts), and stages what differs from what stands
// (stageDays); or, where one of them moves a first input day, walks rb back to it (walkBack) and
// answers true.
func (r *refresh) verifyDays(ctx context.Context, rb *rebuildState, family dayFamily, firsts map[string]map[evalKey]time.Time, days []projectDay) (bool, error) {
	named := newPageDays(family)
	if family.walk == walkDelivery && r.settings != nil {
		dates := make([]time.Time, len(days))
		for i, one := range days {
			dates[i] = one.day
		}
		if err := r.readDeliveries(ctx, dates); err != nil {
			return false, err
		}
	}
	for _, one := range days {
		// A person's write that cancels the check run stops it here (rebuildBatch).
		if err := ctx.Err(); err != nil {
			return false, err
		}
		switch {
		case family.walk == walkDelivery && r.settings == nil:
			// No delivery settings, no delivery row: the day holds none.
			named.add(&namedDay{project: one.project, day: one.day, raw: ProjectDay{Project: one.project, Day: one.day}})
		case family.walk == walkDelivery:
			read, err := r.readDelivery(ctx, one.day, nil)
			if err != nil {
				return false, err
			}
			r.nameDelivery(named, read, one.project)
		default:
			if err := r.nameLegion(ctx, named, one.project, one.day); err != nil {
				return false, err
			}
		}
	}
	back := map[string]time.Time{}
	for _, key := range named.order {
		day := named.days[key]
		input, first := inputKeys(day.raw.Rows), firsts[day.project]
		shifts := false
		for key := range input {
			if since, found := first[key]; !found || day.day.Before(since) {
				shifts = true
			}
		}
		for key, since := range first {
			if since.Equal(day.day) && !input[key] {
				shifts = true
			}
		}
		walk := walkOf(family.walk, day.project).project
		if at, held := back[walk]; shifts && (!held || day.day.Before(at)) {
			back[walk] = day.day
		}
	}
	if len(back) > 0 {
		return true, r.walkBack(ctx, rb, family, back)
	}
	built := make([]ProjectDay, len(named.order))
	for i, key := range named.order {
		day := named.days[key]
		built[i] = day.finalize(firsts[day.project], true)
	}
	if err := r.stageDays(ctx, rb, family, built, nil, days); err != nil {
		return false, err
	}
	r.walkBuilt++
	return false, nil
}

// walkBack moves rb's walks of family back to the days back holds, by the walk's project (the
// empty string for the delivery walk), in one transaction: each walk stands at its day, forgets
// the first input days it found from it on and the queued days from it on, which it builds again,
// each batch replacing what was staged of every day it walks (unstageWalked), and the figures walk
// of each project whose rows it walks again begins again. That transaction ends a check run
// (rebuildBatch), so it makes the run's check before the commit (writeWatch.beforeCommit).
func (r *refresh) walkBack(ctx context.Context, rb *rebuildState, family dayFamily, back map[string]time.Time) error {
	projects := []string{}
	for walk := range back {
		if walk == "" {
			projects = slices.Clone(r.projects)
			break
		}
		projects = append(projects, walk)
	}
	if err := r.store.inTx(ctx, "the walk back of a rebuild", func(tx pgx.Tx) error {
		for _, walk := range slices.Sorted(maps.Keys(back)) {
			day := back[walk]
			if _, err := tx.Exec(ctx, `
				update eval_rebuild_walks set next_day = $4
				where rebuild_id = $1 and family = $2 and project_key = $3 and (next_day is null or next_day > $4)
			`, rb.id, family.walk, walk, day); err != nil {
				return fmt.Errorf("walk the rebuild's %s walk of %q back: %w", family.walk, walk, err)
			}
			for _, statement := range []string{
				`delete from eval_rebuild_firsts where rebuild_id = $1 and family = $2 and ($3 = '' or project_key = $3) and day >= $4`,
				`delete from eval_rebuild_reverify where rebuild_id = $1 and family = $2 and ($3 = '' or project_key = $3) and day >= $4`,
			} {
				if _, err := tx.Exec(ctx, statement, rb.id, family.walk, walk, day); err != nil {
					return fmt.Errorf("walk the rebuild's %s walk of %q back: %w", family.walk, walk, err)
				}
			}
		}
		if _, err := tx.Exec(ctx, `update eval_rebuild_walks set next_day = null where rebuild_id = $1 and family = $2 and project_key = any($3)`,
			rb.id, walkFigures, projects); err != nil {
			return fmt.Errorf("begin the rebuild's figures walks again: %w", err)
		}
		return watchOf(ctx).beforeCommit()
	}); err != nil {
		return err
	}
	slog.Info("dispatch: a day a page wrote moved a first input day the rebuild found; the rebuild walks back", "family", family.what, "to", back)
	return nil
}

// flipStatements is the statements of the flip's first transaction (flipRebuild) that write what
// the rebuild staged, each set-based over the staging of the rebuild $1 and sending nothing else:
// first the rebuild flipped, where it is still building, so the triggers that queue the days a
// write touches for the building rebuild (migration 20261117100021) queue none of the flip's own;
// then the staged rows and the members, the order every writer of the two takes them in, each
// written in the byte order of its keys; an eval_days change of each eval whose figures the
// rebuild staged, which widens the change its rows logged in the transaction where they moved; and
// the serving records, the walks and the figures' marker. They write no stored figure and take no
// figures lock: the refold of the marks the transaction makes after them applies the staged
// figures (markStagedCuts, applyStagedFigures). The refresher's lease keeps every other writer of
// the rebuild's record out of the transaction. A staged row of a project deleted since is left; an
// owner key's (owners.go) belongs to its repository, no project, and is written.
var flipStatements = []struct{ what, sql string }{
	{"rebuild flipped", `update eval_rebuilds set state = 'flipped', updated_at = now() where id = $1 and state = 'building'`},
	{"day rows written", `
		insert into eval_days (project_key, eval_id, writer, deploy_repo, series, repo, day, listed, n, sum, num, den, max, samples,
			last_value, last_at, last_recorded_at, last_reading, counts, via_repository, built_by, updated_at)
		select s.project_key, s.eval_id, '` + writerComputation + `', s.deploy_repo, s.series, s.repo, s.day, s.listed, s.n, s.sum, s.num, s.den,
			s.max, s.samples, s.last_value, s.last_at, s.last_recorded_at, s.last_reading, s.counts, s.via_repository, s.built_by, s.updated_at
		from eval_rebuild_days s
		where s.rebuild_id = $1 and s.op = 'u' and (starts_with(s.project_key, '` + ownerPrefix + `') or s.project_key in (select key from projects))
		order by s.project_key collate "C", s.eval_id collate "C", s.deploy_repo collate "C", s.series collate "C", s.repo collate "C", s.day
		on conflict (project_key, eval_id, writer, deploy_repo, series, repo, day) do update
		set listed = excluded.listed, n = excluded.n, sum = excluded.sum, num = excluded.num, den = excluded.den, max = excluded.max,
			samples = excluded.samples, last_value = excluded.last_value, last_at = excluded.last_at,
			last_recorded_at = excluded.last_recorded_at, last_reading = excluded.last_reading, counts = excluded.counts,
			via_repository = excluded.via_repository, built_by = excluded.built_by, updated_at = excluded.updated_at
		where (eval_days.listed, eval_days.n, eval_days.sum, eval_days.num, eval_days.den, eval_days.max, eval_days.samples,
				eval_days.last_value, eval_days.last_at, eval_days.last_recorded_at, eval_days.last_reading, eval_days.counts,
				eval_days.via_repository)
			is distinct from (excluded.listed, excluded.n, excluded.sum, excluded.num, excluded.den, excluded.max, excluded.samples,
				excluded.last_value, excluded.last_at, excluded.last_recorded_at, excluded.last_reading, excluded.counts,
				excluded.via_repository)`},
	{"day rows deleted", `
		delete from eval_days d using eval_rebuild_days s
		where s.rebuild_id = $1 and s.op = 'd' and d.project_key = s.project_key and d.eval_id = s.eval_id and d.writer = '` + writerComputation + `'
			and d.deploy_repo = s.deploy_repo and d.series = s.series and d.repo = s.repo and d.day = s.day`},
	{"members written", `
		insert into eval_day_members (project_key, family, deploy_repo, row_key, day, repo, shipped_by)
		select s.project_key, s.family, s.deploy_repo, s.row_key, s.day, s.repo, s.shipped_by
		from eval_rebuild_members s
		where s.rebuild_id = $1 and s.op = 'u' and (starts_with(s.project_key, '` + ownerPrefix + `') or s.project_key in (select key from projects))
		order by s.project_key collate "C", s.family collate "C", s.deploy_repo collate "C", s.row_key collate "C"
		on conflict (project_key, family, deploy_repo, row_key) do update
		set day = excluded.day, repo = excluded.repo, shipped_by = excluded.shipped_by
		where (eval_day_members.day, eval_day_members.repo, eval_day_members.shipped_by)
			is distinct from (excluded.day, excluded.repo, excluded.shipped_by)`},
	{"members deleted", `
		delete from eval_day_members m using eval_rebuild_members s
		where s.rebuild_id = $1 and s.op = 'd' and m.project_key = s.project_key and m.family = s.family
			and m.deploy_repo = s.deploy_repo and m.row_key = s.row_key and m.day = s.from_day`},
	{"evals whose figures moved", `
		select eval_days_change_log(moved.project_key, moved.eval_id, moved.first_day, moved.last_day)
		from (
			select project_key, eval_id, min(first_day) as first_day, max(last_day) as last_day
			from (
				select project_key, eval_id, end_day - days as first_day, end_day - 1 as last_day from eval_rebuild_range_figures where rebuild_id = $1
				union all
				select project_key, eval_id, day, day from eval_rebuild_day_figures where rebuild_id = $1
			) spans
			where project_key in (select key from projects)
			group by project_key, eval_id
			order by project_key, eval_id
		) moved`},
	{"serving records", `
		insert into eval_days_serving (family, project_key, built_by, next_day, updated_at)
		select w.family, w.project_key, b.built_by, w.next_day, now()
		from eval_rebuild_walks w join eval_rebuilds b on b.id = w.rebuild_id
		where w.rebuild_id = $1 and w.family in ('` + walkDelivery + `', '` + walkLegion + `') and w.next_day is not null
			and (w.family = '` + walkDelivery + `' or w.project_key in (select key from projects))
		order by w.family, w.project_key
		on conflict (family, project_key) do update
		set built_by = excluded.built_by, next_day = greatest(eval_days_serving.next_day, excluded.next_day), updated_at = excluded.updated_at`},
	{"walks", `
		insert into eval_days_walks (family, project_key, built_by, next_day, updated_at)
		select w.family, w.project_key, b.built_by, w.next_day, now()
		from eval_rebuild_walks w join eval_rebuilds b on b.id = w.rebuild_id
		where w.rebuild_id = $1 and w.next_day is not null and (w.family = '` + walkDelivery + `' or w.project_key in (select key from projects))
		order by w.family, w.project_key
		on conflict (family, project_key) do update
		set built_by = excluded.built_by, next_day = excluded.next_day, updated_at = excluded.updated_at
		where eval_days_walks.next_day < excluded.next_day`},
	{"figures built", `
		insert into eval_figures_built (project_key, through, built_by, updated_at)
		select w.project_key, w.next_day - 1, b.built_by, now()
		from eval_rebuild_walks w join eval_rebuilds b on b.id = w.rebuild_id
		where w.rebuild_id = $1 and w.family = '` + walkFigures + `' and w.next_day is not null and w.project_key in (select key from projects)
		order by w.project_key
		on conflict (project_key) do update set through = excluded.through, updated_at = excluded.updated_at
		where eval_figures_built.through < excluded.through`},
}

// flipRebuild makes what rb staged visible in the flip's first transaction, a short one: it writes
// flipStatements, marked a rebuild's (MarkRebuild), so its eval_days changes carry the rebuild's
// mark, one change per eval, and then marks stale every cut whose figures rb staged, naming the
// evals it staged them of, with the staged figures for each mark's refold to apply in batches after
// it (markStagedCuts, applyStagedFigures); it writes no stored figure and takes no figures lock.
// It reads those cuts on the pool before the transaction (stagedMarks), which no write moves once
// the pass that flips has verified its queue, since only the refresher's pass stages. The flip of
// a rebuild that staged nothing writes no row or member, marks no cut and logs no change, and
// moves the rebuild's state, the serving records, the walks and the figures' marker alone. The
// transaction first locks rb's row and reads it again: a rebuild replaced since the pass read it
// (replaceRebuild abandoned it) flips nothing, and flipRebuild answers false. It then moves the
// change log's outbox into the log, logs how many rows each statement wrote, how many cuts it
// marked and how long the transaction was open, and records in the process's watch of the release
// rule that its own build serves the rows (releaseWatch's flipped).
//
// The transaction yields to a person's write (flip_yield.go). Where one waits on the pass's signal
// before the cuts are read, or once they are, flipRebuild takes it and begins no transaction
// (holdFlip), so a write that waits as it begins costs no read of the cuts. Every statement of the
// transaction, markStagedCuts' among them, runs under a context of its own (watchWrites), which a
// write that arrives while they run cancels, and its check before its commit
// (writeWatch.beforeCommit) rolls it back for a write that came after its last statement. Either
// way it answers false, the transaction rolled back whole, and the pass is yielded
// (refreshed.yielded), so the next pass serves the write's page and begins the transaction again.
// It logs each transaction it begins, each it holds back, each a write rolls back (flipYielded),
// and, on the line of the one that flips, how many began, were rolled back and were held back.
func (r *refresh) flipRebuild(ctx context.Context, rb *rebuildState) (bool, error) {
	flips := r.flips.of(rb.id)
	if r.holdFlip(rb, flips) {
		return false, nil
	}
	read := time.Now()
	staged, err := r.store.stagedMarks(ctx, rb.id)
	if err != nil {
		return false, err
	}
	if r.holdFlip(rb, flips) {
		return false, nil
	}
	began := time.Now()
	attempt := flips.begin(began)
	slog.Info("dispatch: the eval day-row refresher began a flip's first transaction",
		"rebuild", rb.id, "reason", rb.reason, "attempt", attempt, "since_first_attempt_ms", began.Sub(flips.first).Milliseconds())
	t0, watch := r.watchWrites(ctx)
	defer watch.stop()
	written := make([]any, 0, 2*len(flipStatements)+4)
	building := false
	var redefined int
	err = r.store.inTx(ctx, "the flip of a rebuild", func(tx pgx.Tx) error {
		watch.sending("the rebuild's row")
		if err := tx.QueryRow(t0, `select state = 'building' from eval_rebuilds where id = $1 for update`, rb.id).Scan(&building); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the rebuild %d before its flip: %w", rb.id, err)
		}
		if !building {
			return nil
		}
		watch.sending("the rebuild's mark")
		if err := MarkRebuild(t0, tx); err != nil {
			return err
		}
		for _, statement := range flipStatements {
			watch.sending(statement.what)
			tag, err := tx.Exec(t0, statement.sql, rb.id)
			if err != nil {
				return fmt.Errorf("flip the rebuild (%s): %w", statement.what, err)
			}
			written = append(written, strings.ReplaceAll(statement.what, " ", "_"), tag.RowsAffected())
		}
		watch.sending("cuts marked")
		marked, applying, err := markStagedCuts(t0, tx, rb.id, staged)
		if err != nil {
			return err
		}
		written = append(written, "cuts_marked", marked, "cuts_applying_staged_figures", applying)
		watch.sending("refold records")
		if redefined, err = refoldsQueued(t0, tx, rb.id); err != nil || redefined > 0 {
			return cmp.Or(err, errRefoldsQueued)
		}
		return watch.beforeCommit()
	})
	// A write that came once the transaction found the rebuild replaced rolled back nothing.
	if yield := watch.stop(); yield != nil && err != nil {
		r.flipYielded(ctx, rb, attempt, began, yield, err)
		return false, nil
	}
	if errors.Is(err, errRefoldsQueued) {
		flips.redefined++
		slog.Info("dispatch: the eval day-row refresher rolled back a flip's first transaction for refold records queued since its pass verified the rebuild",
			"rebuild", rb.id, "reason", rb.reason, "attempt", attempt, "records", redefined, "attempts_rolled_back_for_records", flips.redefined,
			"transaction_ms", time.Since(began).Milliseconds())
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !building {
		slog.Info("dispatch: the eval day-row refresher flipped nothing: the rebuild was replaced before its flip",
			"rebuild", rb.id, "reason", rb.reason, "build", rb.build)
		return false, nil
	}
	open := time.Since(began)
	r.store.drainChanges(ctx)
	r.serving = nil
	r.release.flipped()
	slog.Info("dispatch: the eval day-row refresher flipped a rebuild",
		append([]any{"reason", rb.reason, "build", rb.build, "rebuild", rb.id, "transaction_ms", open.Milliseconds(),
			"staged_read_ms", began.Sub(read).Milliseconds(), "attempt", attempt, "attempts_cancelled", flips.cancelled, "held", flips.held,
			"since_first_attempt_ms", time.Since(flips.first).Milliseconds()}, written...)...)
	return true, nil
}

// holdFlip takes the person's write that waits on the pass's signal, where one does, and holds the
// first transaction of rb's flip back for it: the pass is yielded to the write (yieldToWrite), and
// one line logs the write, how long it had waited, and how many first transactions began and were
// held back (flips). It answers whether it held the transaction back.
func (r *refresh) holdFlip(rb *rebuildState, flips *flipAttempts) bool {
	write, waits := r.takeWrite()
	if !waits {
		return false
	}
	flips.held++
	r.yieldToWrite()
	slog.Info("dispatch: the eval day-row refresher held a flip's first transaction back for a person's write",
		"rebuild", rb.id, "reason", rb.reason, "attempts", flips.began, "held", flips.held, "channel", write.Channel,
		"project", write.Project, "known_ms", msSince(write.At, time.Now()))
	return true
}

// flipYielded records a first transaction of rb that yield rolled back, the transaction's attempt
// attempt, begun at began, cause its answer: the pass is yielded, and one line logs the write and
// the times of its rollback (logRollback), the end of the rollback on Postgres read by flipEnded.
func (r *refresh) flipYielded(ctx context.Context, rb *rebuildState, attempt int, began time.Time, yield *writeYield, cause error) {
	flips := r.flips.of(rb.id)
	flips.cancelled++
	r.logRollback("dispatch: the eval day-row refresher rolled back a flip's first transaction for a person's write", began, yield, cause,
		func() (time.Time, error) { return r.store.flipEnded(ctx, rb.id) },
		"rebuild", rb.id, "reason", rb.reason, "attempt", attempt, "attempts_cancelled", flips.cancelled)
}

// rebuildsLeft is cleanRebuilds' read of the rebuilds and stagings whose staged rows it deletes:
// each that is not building whose rows are left (staged), but for a staging of first paints a mark
// points at (painted) and a rebuild whose staged figures a mark lays (staged_rebuild, flipLaid). It
// reads eval_rebuilds through eval_rebuilds_staged, the index of the rows whose staged rows are left
// (migration 20261120072042), so it reads those rows alone, however many rows the table holds.
const rebuildsLeft = `
	select coalesce(array_agg(b.id), '{}') from eval_rebuilds b
	where b.state <> 'building' and b.staged
		and not exists (select 1 from eval_figure_cuts_stale s where s.painted = b.id)
		and not exists (select 1 from eval_figure_cuts_stale s where s.staged_rebuild = b.id and ` + flipLaid + `)`

// cleanRebuilds deletes the rows every rebuild and staging that is not building holds
// (rebuildsLeft), in each table that holds a rebuild's rows besides eval_rebuilds itself, a
// statement of at most rebuildChunk rows each, each a transaction of its own, so no delete holds a
// lock or the event horizon for long; then deletes the eval_rebuilds row of each staging of first
// paints among them (state staged), and marks each rebuild whose rows are gone (staged false),
// whose row stays. It leaves the rows of a staging a mark points at (painted, precommit.go), until
// the refresher has written them into the stored figures (mergeStagedPaints), and those of a
// rebuild whose staged figures a mark lays over the stored ones (staged_rebuild, flipLaid: the mark
// its flip made, whose refold applies them, or one made again since whose first paint is owed),
// until that mark is gone or its first paint folded. When it deletes a staging's row, nothing
// names the staging. No mark points at it: rebuildsLeft leaves a staging a mark points at, and only
// the publishing transaction that holds a staging points marks at it (commitPaints.record), whose
// commit makes the staging's row visible together with those marks, or, where its folds ran on
// connections of their own and committed the row first, is a page's commit, which runs in a pass
// under the refresher's lease, before that pass's cleanup and beside no other's. No mark's
// staged_rebuild names it: a flip's first transaction writes its own rebuild's id there alone
// (markStagedCuts). And eval_rebuild_moved holds no row of it: its trigger records rebuilds
// building or flipped alone (eval_rebuild_record_moved). Each statement names its table, so the
// item-row census (api's TestEveryWriterOfAnItemRowIsOnTheOwnerLockCensus) reads it as a write of
// no item row. It stops between two statements for an owed wake (yields), and answers whether rows
// are left.
func (r *refresh) cleanRebuilds(ctx context.Context) (bool, error) {
	pool := r.store.database.Pool
	var ids []int64
	if err := pool.QueryRow(ctx, rebuildsLeft).Scan(&ids); err != nil {
		return false, fmt.Errorf("read the rebuilds whose staged rows are left: %w", err)
	}
	if len(ids) == 0 {
		return false, nil
	}
	for _, statement := range []string{
		`delete from eval_rebuild_days where ctid = any(array(select ctid from eval_rebuild_days where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_members where ctid = any(array(select ctid from eval_rebuild_members where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_range_figures where ctid = any(array(select ctid from eval_rebuild_range_figures where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_day_figures where ctid = any(array(select ctid from eval_rebuild_day_figures where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_firsts where ctid = any(array(select ctid from eval_rebuild_firsts where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_reverify where ctid = any(array(select ctid from eval_rebuild_reverify where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_walks where ctid = any(array(select ctid from eval_rebuild_walks where rebuild_id = any($1) limit $2))`,
		`delete from eval_rebuild_moved where ctid = any(array(select ctid from eval_rebuild_moved where rebuild_id = any($1) limit $2))`,
	} {
		for {
			if r.yields(ctx) {
				return true, nil
			}
			tag, err := pool.Exec(ctx, statement, ids, rebuildChunk)
			if err != nil {
				return false, fmt.Errorf("delete the staged rows of %v (%s): %w", ids, statement, err)
			}
			r.walkBuilt++
			if tag.RowsAffected() < rebuildChunk {
				break
			}
		}
	}
	if _, err := pool.Exec(ctx, `delete from eval_rebuilds where id = any($1) and state = 'staged'`, ids); err != nil {
		return false, fmt.Errorf("delete the stagings among %v, whose staged rows are deleted: %w", ids, err)
	}
	if _, err := pool.Exec(ctx, `update eval_rebuilds set staged = false where id = any($1)`, ids); err != nil {
		return false, fmt.Errorf("record the staged rows of %v deleted: %w", ids, err)
	}
	return false, nil
}
