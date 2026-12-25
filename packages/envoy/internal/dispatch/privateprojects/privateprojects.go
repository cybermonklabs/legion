// Package privateprojects keeps Envoy's private-projects bucket holding a key for each project
// Dispatch's database holds private, and no other key (Writer): the bucket each listener reads to
// hold every session to the projects its token names.
package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Interval is the longest a Writer waits between two passes with no wake: a project made private
// or public by a statement that appends no event wakes no pass, and reaches the bucket within it.
const Interval = 5 * time.Second

// MinGap is the least time from the start of one pass to the start of the next, so that a burst of
// events, each of which wakes the Writer, costs one pass a second.
const MinGap = time.Second

// passTimeout bounds one pass: the open, the list and the writes, which a NATS server that answers
// nothing would otherwise hold for the bus's hang guard.
const passTimeout = 30 * time.Second

// Writer keeps the private-projects bucket matching the projects the database holds private:
// every Dispatch process runs one, with no lease, since each pass is cheap and its writes
// converge however many processes make them (envoybus.PrivateProjects.Sync). A refusal of the
// bucket by the NATS hub's grant is a state the deployment can be in, an auth service whose build
// does not yet grant it, and not a failure: the Writer logs it once and runs on. A Dispatch that
// connects as a static user runs no Writer (cmd/dispatch, startPrivateProjects).
type Writer struct {
	// Bucket is the writer of the bucket, on a connection of its own.
	Bucket *envoybus.PrivateProjects
	// DB is where the projects' visibility is read (Private).
	DB store.Queryer
	// Wake is signalled when a project's visibility may have changed: a pglisten.Hub wake on
	// every event commit, whose project.access_changed events include each switch the API makes.
	Wake <-chan struct{}
	// Logger is where the Writer's lines go; nil is slog.Default().
	Logger *slog.Logger
	// Interval is Interval, or a shorter wait a test sets: no test could otherwise tell a timed
	// pass from a pass a wake started without waiting Interval for each.
	Interval time.Duration
	// LogEvery is the longest wait between two lines that say the bucket is missing, while it is; a
	// pass whose next one comes later than that writes one. Zero writes one at each pass.
	LogEvery time.Duration

	missingLine clock.Repeat
	// state is the last pass's outcome, whose changes the Writer logs.
	state outcome
}

// outcome is what a pass came to, as the Writer logs it.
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
// wake, never two within MinGap of each other (duty.RunWoken).
func (w *Writer) Run(ctx context.Context) {
	interval := cmp.Or(w.Interval, Interval)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   w.Wake,
		MinGap: min(MinGap, interval),
		Pass: func(ctx context.Context) time.Time {
			w.pass(ctx)
			return time.Now().Add(interval)
		},
	})
}

// pass makes one Sync of the bucket, under passTimeout, and logs what changed: each key it put or
// deleted, and its outcome where that differs from the last pass's or, of a missing bucket, where
// LogEvery asks for the line again.
func (w *Writer) pass(ctx context.Context) {
	passCtx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	result, err := w.Bucket.Sync(passCtx, func(ctx context.Context) ([]string, error) { return Private(ctx, w.DB) })
	if ctx.Err() != nil {
		return
	}
	logger := cmp.Or(w.Logger, slog.Default())
	for _, key := range result.Put {
		logger.Info("dispatch: marked a private project in the private-projects bucket", "project", key)
	}
	for _, key := range result.Deleted {
		logger.Info("dispatch: removed a project that is not private from the private-projects bucket", "project", key)
	}
	state := outcomeOf(err)
	repeat := false
	if state == missing {
		w.missingLine.Every = w.LogEvery
		repeat = w.missingLine.Due(time.Now(), cmp.Or(w.Interval, Interval))
	} else {
		w.missingLine.End()
	}
	if state != w.state || repeat {
		w.state = state
		switch state {
		case synced:
			logger.Info("dispatch: the private-projects bucket holds the private projects")
		case waitingForNATS:
			logger.Info("dispatch: the private-projects bucket waits for NATS to connect")
		case refused:
			logger.Info("dispatch: the NATS hub's grant refuses Dispatch the private-projects bucket; Dispatch asks again", "error", err)
		case missing:
			logger.Info("dispatch: the private-projects bucket waits for topology provisioning", "error", err)
		case failed:
			logger.Warn("dispatch: the private-projects bucket was not brought up to date; the next pass tries again", "error", err)
		}
	}
}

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

// Private answers the keys of the projects q holds private, sorted.
func Private(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select key from projects where visibility = 'private' order by key`)
	if err != nil {
		return nil, fmt.Errorf("read the private projects: %w", err)
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("read the private projects: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the private projects: %w", err)
	}
	return keys, nil
}
