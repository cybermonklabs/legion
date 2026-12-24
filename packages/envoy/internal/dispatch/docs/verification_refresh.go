package docs

import (
	"cmp"
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// VerificationRefresh resolves the affected issue in the write batch and reads the resulting
// basis before commit. The ledger publishes returned events only if that transaction commits.
type VerificationRefresh struct {
	QueueTarget func(batch *store.WriteBatch, artifactID string, issueKey *string)
	Refresh     func(context.Context, pgx.Tx, string, model.Actor) ([]model.Event, error)
}

func (s *Service) SetVerificationRefresh(refresh VerificationRefresh) {
	s.verificationRefresh.Store(&refresh)
}

type verificationChange struct {
	artifactID string
	actor      model.Actor
	issueKey   string
}

// RefreshVerification schedules a refresh once per document. A version and its carried approval
// can be in the same batch; the callback must read both, not the unapproved version in between.
func (l *Ledger) RefreshVerification(artifactID string, actor model.Actor) error {
	if l.service == nil || l.service.verificationRefresh.Load() == nil {
		return nil
	}
	change := verificationChange{artifactID: artifactID, actor: actor}
	if l.sealed {
		return ErrQueueSealed
	}
	for _, queued := range l.verificationChanges {
		if queued.artifactID == artifactID {
			return nil
		}
	}
	l.verificationChanges = append(l.verificationChanges, change)
	return nil
}

func (l *Ledger) queueVerificationChanges(batch *store.WriteBatch) {
	if len(l.verificationChanges) == 0 {
		return
	}
	queueTarget := l.service.verificationRefresh.Load().QueueTarget
	for i := range l.verificationChanges {
		change := &l.verificationChanges[i]
		queueTarget(batch, change.artifactID, &change.issueKey)
	}
}

func (l *Ledger) refreshVerificationChanges(ctx context.Context) error {
	changes := l.verificationChanges
	l.verificationChanges = nil
	tx := cmp.Or(l.writer, l.tx)
	for _, change := range changes {
		if change.issueKey == "" {
			continue
		}
		written, err := l.service.verificationRefresh.Load().Refresh(ctx, tx, change.issueKey, change.actor)
		if err != nil {
			return err
		}
		l.events = append(l.events, written...)
	}
	return nil
}
