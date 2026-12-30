//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAMissingReaderIsNoReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	if _, err := core.CallerMissesProject(context.Background(), nil); !errors.Is(err, core.ErrNoRequestViewer) {
		t.Errorf("a context that carries no reader: %v, want %v", err, core.ErrNoRequestViewer)
	}
	if misses, err := core.CallerMissesProject(core.WithHeldViewer(context.Background(), *model.ServerViewer), nil); misses || err != nil {
		t.Errorf("the server's own work misses a project: %t (%v), want none missed", misses, err)
	}
}
