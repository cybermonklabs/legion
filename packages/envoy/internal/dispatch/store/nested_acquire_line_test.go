package store

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testcheckout"
)

// What Begin writes when it refuses a nested acquire is the fixture that infra/aws's
// TestDispatchLogFiltersCountTheLinesDispatchWrites holds aws:Dispatch's nested-pool-acquire filter
// to, with the time and the stack, which differ by run, written as the fixture writes them.
//
//nolint:paralleltest // it clears the process's loggedSites and swaps the default logger (logtest.SetDefault), both of which every refusal in the process writes.
func TestTheNestedAcquireLineIsTheOneAWSCounts(t *testing.T) {
	loggedSites.Clear()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "stack") {
			return slog.String(a.Key, "fixture")
		}
		return a
	}}))
	ctx, release := poolguard.HoldsConnection(context.Background())
	defer release()
	if _, err := NewPool(nil).Begin(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("Begin under a held connection: %v, want ErrNestedAcquire", err)
	}

	want, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/contracts/fixtures/dispatch-log-lines/nested-pool-acquire.txt"))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	if got := logs.String(); got != string(want) {
		t.Fatalf("Begin under a held connection wrote:\n%s\nwant the fixture's lines:\n%s", got, want)
	}
}
