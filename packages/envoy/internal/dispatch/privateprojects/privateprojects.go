package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const Interval = 5 * time.Second

const MinGap = time.Second

const passTimeout = 30 * time.Second

type Writer struct {
	Bucket   *envoybus.PrivateProjects
	DB       store.Queryer
	Wake     <-chan struct{}
	Logger   *slog.Logger
	Interval time.Duration

	state outcome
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
	if state != w.state {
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
