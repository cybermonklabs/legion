// Package privateprojects keeps Envoy's private-projects bucket, which each listener reads to hold
// every session to the projects its token names, and Dispatch's database agreeing on which projects
// are private (Writer). Only a person's switch in the database takes a key out of the bucket. Where
// the bucket names a private project and no switch says why the database does not, as after a
// restore of the database from an older backup, the project is made private in the database again.
// An entry that Dispatch did not write (envoybus.ForeignEntry) names no project: what the database
// says takes its place.
package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const (
	listWait      = 10 * time.Second
	readAgain     = time.Second
	listenersRead = 3 * time.Second
)

var errLocked = errors.New("another transaction holds a lock that the repair needs")

var errNotListed = errors.New("the private-projects bucket does not hold the project's newest switch in time")

// Writer compares the private-projects bucket with the database: every Dispatch process runs one,
// with no lease, since each pass is cheap, writes a key only where nothing was written or deleted
// since it read the list, and repairs a project only as the database stands under the project's
// lock. A project that the database lost whole goes to the first of Admins (DISPATCH_ADMINS) that
// may own one. A pass first repairs each project that no other transaction holds. Then it tries each
// other one again, with an equal share of two seconds as the longest wait for any one lock, and the
// next pass follows at once while one is still held: a project that somebody holds must not keep
// another one open. It also follows at once where another process wrote a key or the completion marker
// first, so that the list this one knows holds what stands there.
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
	Admins   []string
	Wake     <-chan struct{}
	Compared chan<- error
	Logger   *slog.Logger
	Interval time.Duration

	missingLine pace.Repeat
	state       outcome
	unowned     map[string]bool
	refused     []string
	locked      bool
	overtaken   bool
	lockWait    time.Duration

	mu            sync.Mutex
	listed        map[string]int64
	passed        chan struct{}
	listWait      time.Duration
	listenersRead time.Duration
}

type outcome int

const (
	unreported outcome = iota
	synced
	waitingForNATS
	missing
	refused
	failed
	incomplete
)

// Run runs passes until ctx ends: one at once, one at each wake, and one each Interval with no
// wake, never two within MinGap of each other (duty.RunWoken). A pass waits for the connection, so
// one that finds NATS away runs as soon as it is back.
func (w *Writer) Run(ctx context.Context) {
	interval := cmp.Or(w.Interval, Interval)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   w.Wake,
		MinGap: min(MinGap, interval),
		Pass: func(ctx context.Context) time.Time {
			w.pass(ctx)
			if !w.Bucket.Connected() || w.locked || w.overtaken {
				return time.Now()
			}
			return time.Now().Add(interval)
		},
	})
}

func (w *Writer) pass(ctx context.Context) {
	w.locked, w.overtaken = false, false
	if !w.Bucket.Connected() {
		w.report(waitingForNATS, nil)
		if !w.Bucket.AwaitConnected(ctx) {
			return
		}
	}
	synced, err := w.sync(ctx)
	var repaired bool
	var unrepaired error
	if synced.Compared {
		repaired, unrepaired = w.repair(ctx, synced.Unexplained)
	}
	if ctx.Err() != nil {
		return
	}
	switch {
	case synced.Compared && unrepaired == nil:
		w.tellCompared(nil)
	case !synced.Compared && (errors.Is(err, envoybus.ErrRefused) || envoybus.BucketMissing(err)):
		w.tellCompared(err)
	}
	err = errors.Join(err, unrepaired)
	if repaired && err == nil {
		synced, err = w.sync(ctx)
	}
	if ctx.Err() == nil {
		w.report(outcomeOf(synced, err), err)
	}
}

func (w *Writer) sync(ctx context.Context) (envoybus.PrivateProjectsSync, error) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	var listed map[string]int64
	var projects map[string]envoybus.ProjectPrivacy
	// arch: sends id=dispatch-listener-project-privacy in="Dispatch server" to="Envoy listener" via="NATS (JetStream key-value)" crosses="Which projects are private"
	result, err := w.Bucket.Sync(ctx, func(ctx context.Context, named map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
		read, err := access.ReadPrivacy(ctx, w.DB, named)
		if err != nil {
			return nil, err
		}
		listed, projects = maps.Clone(named), make(map[string]envoybus.ProjectPrivacy, len(read))
		for project, privacy := range read {
			projects[project] = envoybus.ProjectPrivacy{Explained: privacy.Explained(), Newest: privacy.Newest, NewestState: privacy.NewestState}
		}
		return projects, nil
	})
	w.overtaken = result.Overtaken
	for _, key := range result.Put {
		listed[key] = projects[key].Newest
	}
	for _, key := range result.Lost {
		delete(listed, key)
	}
	w.logKeys(result)
	if result.Marked && (err == nil || result.RewritesFailed) {
		w.tellListed(listed)
	}
	return result, err
}

func (w *Writer) logKeys(result envoybus.PrivateProjectsSync) {
	for _, entry := range result.Foreign {
		w.logger().Warn("dispatch: the private-projects bucket held an entry that Dispatch did not write, and what the database says took its place", "key", entry.Key, "found", entry.Found)
	}
	for _, key := range result.Put {
		w.logger().Info("dispatch: marked a private project in the private-projects bucket", "project", key)
	}
	for _, key := range result.NoProject {
		w.logger().Warn("dispatch: wrote a project's key in the private-projects bucket again, since its deletion is not Dispatch's and the database does not have the project; the next pass makes the project as a private one", "project", key)
	}
	for _, key := range result.Deleted {
		w.logger().Info("dispatch: removed a project from the private-projects bucket, since a person made it public or cancelled its switch to private", "project", key)
	}
	for _, key := range result.Rewritten {
		w.logger().Info("dispatch: wrote a project's entry in the private-projects bucket again as it stood, since the leader of the bucket's stream did not give it or Dispatch had not written its deletion", "project", key)
	}
	if !result.Compared && !result.Overtaken {
		return
	}
	for _, key := range result.Refused {
		if !slices.Contains(w.refused, key) {
			w.logger().Warn("dispatch: the leader of the private-projects bucket's stream refused a write over an entry, since it finds no number for it; the entry stays as it is, and each pass tries again", "key", key)
		}
	}
	w.refused = result.Refused
}

// AwaitListed waits until every listener has had 3 seconds to read project's newest switch to
// private from the bucket (cmd/listener reads it again every 2 seconds), and says what the project is
// then: model.ProjectPrivate, or model.ProjectPublic at once where the database says so. Its error is
// that of a project that is still private and whose newest switch the bucket does not hold: 10
// seconds have passed, or the database does not answer. It reads the database again each second and
// after each pass, also through those 3 seconds, so that a switch by somebody else ends the wait or
// starts the 3 seconds again. The passes alone would not do: none ends while NATS is out of reach.
// The wait takes 14 seconds at most.
func (w *Writer) AwaitListed(ctx context.Context, project string) (visibility string, err error) {
	wait, read := cmp.Or(w.listWait, listWait), cmp.Or(w.listenersRead, listenersRead)
	ctx, cancel := context.WithTimeout(ctx, wait+read+readAgain)
	defer cancel()
	giveUp := time.Now().Add(wait)
	var held int64
	var readBy time.Time
	for {
		listed, passed := w.lastListed()
		privacy, err := access.ReadPrivacy(ctx, w.DB, map[string]int64{project: 0})
		if err != nil {
			return model.ProjectPrivate, err
		}
		says, now := privacy[project], time.Now()
		if !says.Private {
			return model.ProjectPublic, nil
		}
		revision := listed[project]
		stands, end := revision != 0 && revision == says.Newest, giveUp
		switch {
		case !stands:
			held = 0
		case held != says.Newest:
			held, readBy = says.Newest, now.Add(read)
		}
		if stands {
			end = readBy
		}
		switch {
		case now.Before(end):
		case stands:
			return model.ProjectPrivate, nil
		default:
			return model.ProjectPrivate, errNotListed
		}
		select {
		case <-passed:
		case <-clock.Real().After(min(readAgain, end.Sub(now))):
		case <-ctx.Done():
			return model.ProjectPrivate, ctx.Err()
		}
	}
}

func (w *Writer) lastListed() (listed map[string]int64, passed <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.passed == nil {
		w.passed = make(chan struct{})
	}
	return w.listed, w.passed
}

func (w *Writer) tellListed(listed map[string]int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.listed = listed
	if w.passed != nil {
		close(w.passed)
		w.passed = nil
	}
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
	for _, project := range locked {
		if err := attempt(project, cmp.Or(w.lockWait, lockWait)/time.Duration(len(locked))); err != nil {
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
	waiting, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)
	bound, owner := max(wait, tryWait), store.ProjectOwner(project.Project)
	var patience *time.Timer
	var restored access.Restored
	err := w.DB.InBackground(waiting, store.BackgroundStep{
		Name: "private-projects", Subject: project.Project, GiveWay: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if wait == 0 {
				held, err := store.TryLockOwners(ctx, tx, owner)
				if err != nil {
					return err
				}
				if len(held) == 0 {
					return errLocked
				}
			}
			err := store.LockOwner(ctx, tx, owner)
			if err != nil && patience == nil {
				patience = time.AfterFunc(bound, func() { giveUp(errLocked) })
			}
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if patience != nil && !patience.Stop() {
				return errLocked
			}
			if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", bound.Milliseconds())); err != nil {
				return fmt.Errorf("bound the waits for its locks: %w", err)
			}
			restored, err = access.RestorePrivate(ctx, tx, w.Events, access.LostPrivacy(project), w.Admins)
			if err == nil && restored.Did == access.PrivacyRestored {
				w.logger().Warn("dispatch: restored a private project in the database", "project", project.Project, "found", found(restored.Found))
			}
			return err
		},
	})
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || err != nil && errors.Is(context.Cause(waiting), errLocked) {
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
	if state == unreported || state == w.state && !repeat {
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
	case incomplete:
		w.logger().Warn("dispatch: the private-projects bucket does not hold the whole list of private projects; the next pass tries again")
	}
}

func (w *Writer) logger() *slog.Logger { return cmp.Or(w.Logger, slog.Default()) }

func outcomeOf(result envoybus.PrivateProjectsSync, err error) outcome {
	switch {
	case err == nil && result.Complete:
		return synced
	case err == nil && result.Overtaken:
		return unreported
	case err == nil:
		return incomplete
	case errors.Is(err, envoybus.ErrReconnecting):
		return waitingForNATS
	case errors.Is(err, envoybus.ErrRefused):
		return refused
	case envoybus.BucketMissing(err):
		return missing
	}
	return failed
}
