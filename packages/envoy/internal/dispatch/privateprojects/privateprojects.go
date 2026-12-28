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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Interval is the longest a Writer waits between two passes with no wake: a change that appends no
// event, such as a restore of the database or a statement by hand, wakes no pass and is compared
// within it.
const Interval = 5 * time.Second

// MinGap is the least time from the start of one pass to the start of the next, so that a burst of
// events, each of which wakes the Writer, costs one pass a second.
const MinGap = time.Second

const passTimeout = 30 * time.Second

const repairTimeout = 5 * time.Second

// Writer compares the private-projects bucket with the database: every Dispatch process runs one,
// with no lease, since each pass is cheap, writes a key only over the one it read, and repairs a
// project only as the database stands under the project's lock. A project that the database lost
// whole goes to the first of Admins (DISPATCH_ADMINS) that may own one.
//
// Compared, where it is set, has room for one value and is sent one: nil once a pass has read both
// stores and stored its repairs, or the error of the first pass that NATS refused the bucket or
// that found none. A pass that finds no connection sends nothing.
//
// A refusal of the bucket by the NATS hub's grant is a state the deployment can be in, an auth
// service whose build does not yet grant it, and not a failure: the Writer logs it once and runs
// on. A Dispatch that connects as a static user runs no Writer (cmd/dispatch, startPrivateProjects).
type Writer struct {
	Bucket   *envoybus.PrivateProjects
	DB       *store.Pool
	Events   *events.Broker
	Admins   []string
	Wake     <-chan struct{}
	Compared chan<- error
	Logger   *slog.Logger
	Interval time.Duration

	state   outcome
	unowned map[string]bool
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
// wake, never two within MinGap of each other (duty.RunWoken). A pass waits for the connection, so
// one that finds NATS away runs as soon as it is back.
func (w *Writer) Run(ctx context.Context) {
	interval := cmp.Or(w.Interval, Interval)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   w.Wake,
		MinGap: min(MinGap, interval),
		Pass: func(ctx context.Context) time.Time {
			w.pass(ctx)
			if !w.Bucket.Connected() {
				return time.Now()
			}
			return time.Now().Add(interval)
		},
	})
}

func (w *Writer) pass(ctx context.Context) {
	if !w.Bucket.Connected() {
		w.report(waitingForNATS, nil)
		if !w.Bucket.AwaitConnected(ctx) {
			return
		}
	}
	passCtx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	unexplained, err := w.sync(passCtx)
	repaired := false
	if err == nil || len(unexplained) > 0 {
		var failed error
		repaired, failed = w.repair(passCtx, unexplained)
		err = errors.Join(err, failed)
	}
	if ctx.Err() != nil {
		return
	}
	state := outcomeOf(err)
	w.tellCompared(state, err)
	if repaired && err == nil {
		_, err = w.sync(passCtx)
		state = outcomeOf(err)
	}
	if ctx.Err() == nil {
		w.report(state, err)
	}
}

func (w *Writer) sync(ctx context.Context) ([]envoybus.UnexplainedProject, error) {
	result, err := w.Bucket.Sync(ctx, func(ctx context.Context, named map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
		read, err := access.ReadPrivacy(ctx, w.DB, named)
		if err != nil {
			return nil, err
		}
		projects := make(map[string]envoybus.ProjectPrivacy, len(read))
		for project, privacy := range read {
			projects[project] = envoybus.ProjectPrivacy(privacy)
		}
		return projects, nil
	})
	for _, key := range result.Put {
		w.logger().Info("dispatch: marked a private project in the private-projects bucket", "project", key)
	}
	for _, key := range result.Deleted {
		w.logger().Info("dispatch: removed a project that a person made public from the private-projects bucket", "project", key)
	}
	return result.Unexplained, err
}

func (w *Writer) repair(ctx context.Context, unexplained []envoybus.UnexplainedProject) (bool, error) {
	var stored bool
	var failures []error
	unowned := map[string]bool{}
	for _, project := range unexplained {
		did, err := w.repairOne(ctx, project)
		if err != nil {
			failures = append(failures, fmt.Errorf("keep project %s private: %w", project.Project, err))
			continue
		}
		if did == access.ProjectUnowned {
			unowned[project.Project] = true
			if !w.unowned[project.Project] {
				w.logger().Warn("dispatch: a private project is missing from the database, and no administrator who has signed in can own it", "project", project.Project)
			}
		}
		stored = stored || did != access.ProjectUnowned && did != access.PrivacyStands
	}
	w.unowned = unowned
	return stored, errors.Join(failures...)
}

func (w *Writer) repairOne(ctx context.Context, project envoybus.UnexplainedProject) (access.Restoration, error) {
	ctx, cancel := context.WithTimeout(ctx, repairTimeout)
	defer cancel()
	var restored access.Restored
	err := pgx.BeginFunc(ctx, w.DB, func(tx pgx.Tx) error {
		var err error
		restored, err = access.RestorePrivate(ctx, tx, w.Events, access.LostPrivacy{
			Project: project.Project, Revision: project.Revision, State: project.State, Read: access.ProjectPrivacy(project.Read),
		}, w.Admins)
		if err == nil && (restored.Did == access.PrivacyRestored || restored.Did == access.ProjectRestored) {
			w.logger().Warn("dispatch: restored a private project in the database", "project", project.Project, "found", found(project.Read))
		}
		return err
	})
	if err == nil && restored.Event.ID != 0 {
		w.Events.Publish(restored.Event)
	}
	return restored.Did, err
}

func found(read envoybus.ProjectPrivacy) string {
	switch {
	case !read.Exists:
		return "no project"
	case read.Private:
		return "private, without its switch"
	}
	return "public"
}

func (w *Writer) tellCompared(state outcome, err error) {
	if w.Compared == nil || state != synced && state != refused && state != missing {
		return
	}
	w.Compared <- err
	w.Compared = nil
}

func (w *Writer) report(state outcome, err error) {
	if state == w.state {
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
