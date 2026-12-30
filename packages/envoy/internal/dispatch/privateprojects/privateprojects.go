// Package privateprojects keeps Envoy's private-projects bucket, which each listener reads to hold
// every session to the projects its token names, and Dispatch's database agreeing on which projects
// are private (Writer). Only a person's switch in the database takes a key out of the bucket. Where
// the bucket names a private project and no switch says why the database does not, as after a
// restore of the database from an older backup, the project is made private in the database again.
package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/pace"
)

// Interval is the longest a Writer waits between two passes with no wake: a change that appends no
// event, such as a restore of the database or a statement by hand, wakes no pass and is compared
// within it.
const Interval = 5 * time.Second

// MinGap is the least time from the start of one pass to the start of the next, so that a burst of
// events, each of which wakes the Writer, costs one pass a second.
const MinGap = time.Second

const syncTimeout = 30 * time.Second

const (
	repairTimeout = 5 * time.Second
	lockWait      = 2 * time.Second
	tryWait       = 10 * time.Millisecond
)

var (
	errLocked     = errors.New("another transaction holds a lock that the repair needs")
	errUnprepared = errors.New("the database did not store the project's new preparation")
)

// Writer compares the private-projects bucket with the database: every Dispatch process runs one,
// with no lease, since each pass is cheap, writes a key only where nothing was written or deleted
// since it read the list, and repairs a project only as the database stands under the project's
// lock. A project that the database lost whole goes to the first of Admins (DISPATCH_ADMINS) that
// may own one. A pass first repairs each project that no other transaction holds. Then it tries each
// other one again, with an equal share of two seconds as the longest wait for any one lock, and the
// next pass follows at once while one is still held: a project that somebody holds must not keep
// another one open.
//
// Compared, where it is set, has room for one value and is sent one: nil once a pass has read both
// stores and stored its repairs, or the error of the first pass that NATS refused the bucket or
// that found none. A pass that finds no connection sends nothing.
//
// A refusal of the bucket by the NATS hub's grant is a state the deployment can be in, an auth
// service whose build does not yet grant it, and not a failure: the Writer logs it once and runs
// on. A Dispatch that runs without NATS (DISPATCH_NATS_DISABLED=1), or that connects as a static
// user, runs no Writer (cmd/dispatch, startPrivateProjects).
type Writer struct {
	Bucket   *envoybus.PrivateProjects
	DB       *store.Pool
	Events   *events.Broker
	Count    *Count
	Clock    clock.Clock
	Admins   []string
	Wake     <-chan struct{}
	Compared chan<- error
	Logger   *slog.Logger
	Interval time.Duration

	missingLine pace.Repeat
	state       outcome
	unowned     map[string]bool
	locked      bool
	lockWait    time.Duration
	retryWait   time.Duration
	again       bool
	pending     []envoybus.MissingProject
	seen        map[string]int64
	lostEntries map[string]bool
	privacy     map[string]access.ProjectPrivacy
}

type outcome int

const (
	unreported outcome = iota
	synced
	waitingForNATS
	missing
	refused
	failed
)

// Run runs passes until ctx ends: one at once, one at each wake, and one each Interval with no
// wake, never two within MinGap of each other (duty.RunWoken). The Interval counts from the start
// of the pass before, and after a pass that failed from its end, so a slow NATS that refuses each key
// is never asked without a wait. A pass waits for the connection, so one that finds NATS away runs
// as soon as it is back.
func (w *Writer) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	var loops sync.WaitGroup
	if w.Count != nil {
		loops.Go(func() { w.Count.Run(ctx) })
	}
	defer loops.Wait()
	defer cancel()
	timers := cmp.Or(w.Clock, clock.Real())
	interval := cmp.Or(w.Interval, Interval)
	duty.RunWoken(ctx, duty.WokenLoop{
		Clock:  timers,
		Wake:   w.Wake,
		MinGap: min(MinGap, interval),
		Pass: func(ctx context.Context) time.Time {
			began := timers.Now()
			w.pass(ctx)
			if !w.Bucket.Connected() || w.locked || w.again {
				return timers.Now()
			}
			if w.state != synced {
				began = timers.Now()
			}
			return began.Add(interval)
		},
	})
}

func (w *Writer) pass(ctx context.Context) {
	w.locked = false
	w.again = false
	w.pending = nil
	w.retryWait = 0
	ctx = envoybus.WithPrivateProjectsWriteBudget(ctx)
	if !w.Bucket.Connected() {
		w.report(waitingForNATS, nil)
		if !w.Bucket.AwaitConnected(ctx) {
			return
		}
	}
	synced, err := w.sync(ctx)
	var repaired bool
	var unrepaired error
	if synced.Compared || len(synced.Unexplained) != 0 {
		repaired, unrepaired = w.repair(ctx, synced.Unexplained)
		hadPending := len(w.pending) > 0
		pendingErr := w.preparePending(ctx)
		unrepaired = errors.Join(unrepaired, pendingErr)
		repaired = repaired || hadPending
	}
	if ctx.Err() != nil {
		return
	}
	switch {
	case synced.Compared && unrepaired == nil && !errors.Is(err, errUnprepared):
		if w.Count != nil {
			w.Count.NoteCompared()
		}
		w.tellCompared(nil)
	case !synced.Compared && (errors.Is(err, envoybus.ErrRefused) || envoybus.BucketMissing(err)):
		w.tellCompared(err)
	}
	syncErr := err
	err = errors.Join(err, unrepaired)
	if repaired && err == nil {
		synced, err = w.sync(ctx)
		syncErr = err
	}
	if w.Count != nil && ctx.Err() == nil {
		if syncErr != nil && !errors.Is(syncErr, errUnprepared) {
			synced.Compared = false
		}
		w.Count.Pass(ctx, synced, w.privacy)
	}
	if ctx.Err() == nil {
		w.report(outcomeOf(err), err)
	}
}

func (w *Writer) sync(ctx context.Context) (envoybus.PrivateProjectsSync, error) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	w.privacy = nil
	if w.seen == nil {
		w.seen = map[string]int64{}
		w.lostEntries = map[string]bool{}
	}
	result, err := w.Bucket.Sync(ctx, func(ctx context.Context, named map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
		read, err := access.ReadPrivacy(ctx, w.DB, named)
		if err != nil {
			return nil, err
		}
		w.privacy = read
		projects := make(map[string]envoybus.ProjectPrivacy, len(read))
		for project, privacy := range read {
			projects[project] = privacyOf(privacy)
		}
		return projects, nil
	}, w.prepare)
	w.again = w.again || result.Again
	for key, revision := range result.MissingRows {
		if w.seen[key] == revision && revision != 0 {
			w.lostEntry(key)
		}
	}
	if w.Count != nil {
		if err != nil && !result.Compared {
			w.Count.noteLost(w.committed(result.MissingRows))
		}
		w.Count.noteStanding(result.Entries)
	}
	for key, entry := range result.Entries {
		w.seen[key] = entry.Entry.Revision
		delete(w.lostEntries, key)
	}
	for _, key := range result.Deleted {
		delete(w.seen, key)
		delete(w.lostEntries, key)
	}
	for _, key := range result.Put {
		w.logger().Info("dispatch: marked a private project in the private-projects bucket", "project", key)
	}
	for _, key := range result.Deleted {
		w.logger().Info("dispatch: removed a project from the private-projects bucket, since a person made it public or cancelled its switch to private", "project", key)
	}
	return result, err
}

func (w *Writer) committed(missing map[string]int64) []envoybus.MissingProject {
	var projects []envoybus.MissingProject
	for project, revision := range missing {
		if state := w.privacy[project].NewestState; state == privacyentry.Committed {
			projects = append(projects, envoybus.MissingProject{Project: project, Revision: revision, State: state})
		}
	}
	return projects
}

func (w *Writer) repair(ctx context.Context, unexplained []envoybus.UnexplainedProject) (bool, error) {
	var stored bool
	var locked []envoybus.UnexplainedProject
	var failures []error
	unowned := map[string]bool{}
	attempt := func(project envoybus.UnexplainedProject, wait time.Duration) error {
		did, err := w.repairOne(ctx, project, wait)
		if err != nil {
			unowned[project.Project] = w.unowned[project.Project]
			return fmt.Errorf("keep project %s private: %w", project.Project, err)
		}
		unowned[project.Project] = did == access.ProjectUnowned
		if did == access.ProjectUnowned && !w.unowned[project.Project] {
			w.logger().Warn("dispatch: a private project is missing from the database, and no administrator who has signed in can own it", "project", project.Project)
		}
		stored = stored || did != access.ProjectUnowned && did != access.PrivacyStands
		return nil
	}
	for _, project := range unexplained {
		if err := attempt(project, 0); errors.Is(err, errLocked) {
			locked = append(locked, project)
		} else if err != nil {
			failures = append(failures, err)
		}
	}
	waiting := len(locked) + len(w.pending)
	if waiting > 0 {
		w.retryWait = cmp.Or(w.lockWait, lockWait) / time.Duration(waiting)
	}
	for _, project := range locked {
		if err := attempt(project, w.retryWait); err != nil {
			w.locked = w.locked || errors.Is(err, errLocked)
			failures = append(failures, err)
		}
	}
	w.unowned = unowned
	return stored, errors.Join(failures...)
}

func (w *Writer) repairOne(ctx context.Context, project envoybus.UnexplainedProject, wait time.Duration) (access.Restoration, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+repairTimeout)
	defer cancel()
	var restored access.Restored
	err := pgx.BeginFunc(ctx, w.DB, func(tx pgx.Tx) error {
		if wait == 0 {
			held, err := store.TryLockOwners(ctx, tx, store.ProjectOwner(project.Project))
			if err != nil {
				return err
			}
			if len(held) == 0 {
				return errLocked
			}
		}
		bound := fmt.Sprintf("%dms", max(wait, tryWait).Milliseconds())
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, bound); err != nil {
			return fmt.Errorf("bound the waits for its locks: %w", err)
		}
		var err error
		restored, err = access.RestorePrivate(ctx, tx, w.Events, access.LostPrivacy(project), w.Admins)
		if err == nil && restored.Did == access.PrivacyRestored {
			w.logger().Warn("dispatch: restored a private project in the database", "project", project.Project, "found", found(restored.Found))
		}
		return err
	})
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		err = fmt.Errorf("%w: %w", errLocked, err)
	}
	if err == nil && restored.Event.ID != 0 {
		w.Events.Publish(restored.Event)
	}
	return restored.Did, err
}

func found(stood access.ProjectPrivacy) string {
	switch {
	case !stood.Exists:
		return "no project"
	case stood.Private:
		return "private, without its switch"
	}
	return "public"
}

func (w *Writer) tellCompared(err error) {
	if w.Compared != nil {
		w.Compared <- err
		w.Compared = nil
	}
}

func (w *Writer) report(state outcome, err error) {
	repeat := false
	if state == missing {
		repeat = w.missingLine.Due(time.Now(), cmp.Or(w.Interval, Interval))
	} else {
		w.missingLine.End()
	}
	if state == w.state && !repeat {
		return
	}
	w.state = state
	switch state {
	case synced:
		w.logger().Info("dispatch: the private-projects bucket holds the private projects")
	case waitingForNATS:
		w.logger().Info("dispatch: the private-projects bucket waits for NATS to connect")
	case refused:
		w.logger().Info("dispatch: the NATS hub's grant refuses Dispatch the private-projects bucket; Dispatch asks again", "error", err)
	case missing:
		w.logger().Info("dispatch: the private-projects bucket waits for topology provisioning", "error", err)
	case failed:
		w.logger().Warn("dispatch: the private-projects bucket was not brought up to date; the next pass tries again", "error", err)
	}
}

func (w *Writer) logger() *slog.Logger { return cmp.Or(w.Logger, slog.Default()) }

func outcomeOf(err error) outcome {
	switch {
	case err == nil:
		return synced
	case errors.Is(err, envoybus.ErrReconnecting):
		return waitingForNATS
	case errors.Is(err, envoybus.ErrRefused):
		return refused
	case envoybus.BucketMissing(err):
		return missing
	}
	return failed
}
