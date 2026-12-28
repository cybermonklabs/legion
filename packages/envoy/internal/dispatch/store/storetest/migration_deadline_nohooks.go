//go:build !testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// buildContext ends a template's build at the binary's give-up. The migration runner restores the
// session's settings on this context when it holds no Deadline, which only the testhooks build can
// give it, so without this end a stalled restore would hang the binary and name nothing. It ends
// testwait.CleanupShare after the give-up, as templateBounds' statement_timeout does, so a lock
// wait still ends first, with the error that names the lock's holder.
func buildContext() (context.Context, context.CancelFunc) {
	end, bounded := testwait.MainGiveUpAt()
	if !bounded {
		return context.Background(), func() {}
	}
	return context.WithDeadline(context.Background(), end.Add(testwait.CleanupShare()))
}

func withTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

func WithTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

func WithBuildDeadline(database *store.Store) *store.Store { return database }
