package store

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"
)

func TestSessionLockFinishJoinsStartedRetirementBeforeFinalizing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		resume := make(chan struct{})
		done := make(chan struct{})
		scope := &sessionLockScope{
			ctx:       ctx,
			life:      ctx,
			end:       cancel,
			ops:       1,
			dead:      new(pgx.Conn),
			watchDone: done,
		}
		scope.stopWatch = context.AfterFunc(ctx, func() {
			defer close(done)
			close(started)
			<-resume
			scope.retire()
		})
		cancel()
		<-started
		finished := make(chan error, 1)
		go func() { finished <- scope.finish("retirement-watch") }()
		synctest.Wait()
		scope.mu.Lock()
		markedFinished, finalized := scope.finished, scope.finalized
		scope.mu.Unlock()
		close(resume)
		if markedFinished || finalized {
			t.Fatalf("scope finished=%t finalized=%t before its running retirement watcher returned", markedFinished, finalized)
		}
		if err := <-finished; !errors.Is(err, errSessionLockOpenTransaction) {
			t.Fatalf("finish with a retained operation = %v, want %v", err, errSessionLockOpenTransaction)
		}
		scope.mu.Lock()
		markedFinished, retired, finalized := scope.finished, scope.retired, scope.finalized
		scope.mu.Unlock()
		if !markedFinished || !retired || finalized {
			t.Fatalf("scope finished=%t retired=%t finalized=%t; retained operation must still own driver cleanup", markedFinished, retired, finalized)
		}
	})
}
