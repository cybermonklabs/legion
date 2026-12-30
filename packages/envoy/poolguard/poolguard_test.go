package poolguard

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
)

func TestAMarkedCallerHoldingAConnectionIsRefusedASecond(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if Tracked(ctx) {
		t.Fatal("background context is tracked")
	}
	untrackedRelease := Hold(ctx)
	if untrackedRelease == nil {
		t.Fatal("Hold returned a nil release for an untracked context")
	}
	untrackedRelease()
	if err := Check(ctx); err != nil {
		t.Fatalf("unmarked caller: %v", err)
	}
	ctx = WithTransactionTracking(ctx)
	if !Tracked(ctx) {
		t.Fatal("marked context is not tracked")
	}
	release := Hold(ctx)
	if err := Check(ctx); !errors.Is(err, ErrNestedAcquire) {
		t.Fatalf("held caller: got %v, want %v", err, ErrNestedAcquire)
	}
	if err := Check(ForConcurrentWorker(ctx)); err != nil {
		t.Fatalf("worker's fresh mark: %v", err)
	}
	if _, err := ForConcurrentRead(ctx); !errors.Is(err, ErrNestedAcquire) {
		t.Fatalf("concurrent read under held mark: got %v, want %v", err, ErrNestedAcquire)
	}
	release()
	if err := Check(ctx); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAConcurrentReadRefusalIsLoggedOncePerCaller(t *testing.T) {
	loggedSites.Clear()
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	ctx, release := HoldsConnection(context.Background())
	defer release()
	for range 2 {
		_, _ = ForConcurrentRead(ctx)
	}
	_, _ = ForConcurrentRead(ctx)
	const message = "second pooled connection requested while one is held"
	if n := strings.Count(out.String(), message); n != 2 {
		t.Fatalf("got %d refusal lines, want 2: %s", n, out.String())
	}
}

func TestARefusalOfARequestGoesToItsErrorLogger(t *testing.T) {
	loggedSites.Clear()
	var request, direct bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&direct, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	ctx, release := HoldsConnection(errorlines.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&request, nil))))
	defer release()
	_, _ = ForConcurrentRead(ctx)
	_ = ReadSideBySide(ctx, func(context.Context) error { t.Fatal("read ran under the held connection"); return nil })
	const line = `level=ERROR msg="dispatch: second pooled connection requested while one is held"`
	if n := strings.Count(request.String(), line); n != 2 || direct.Len() != 0 {
		t.Fatalf("the request's logger got %d refusal lines, want 2, and the default logger %q, want nothing: %s", n, direct.String(), request.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestReadSideBySideLogsEachRefusingCaller(t *testing.T) {
	loggedSites.Clear()
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	ctx, release := HoldsConnection(context.Background())
	defer release()
	read := func(context.Context) error { t.Fatal("read ran under the held connection"); return nil }
	for range 2 {
		if err := ReadSideBySide(ctx, read); !errors.Is(err, ErrNestedAcquire) {
			t.Fatalf("first caller: %v", err)
		}
	}
	if err := ReadSideBySide(ctx, read); !errors.Is(err, ErrNestedAcquire) {
		t.Fatalf("second caller: %v", err)
	}
	if n := strings.Count(out.String(), "second pooled connection requested while one is held"); n != 2 {
		t.Fatalf("got %d refusal lines, want 2: %s", n, out.String())
	}
}
