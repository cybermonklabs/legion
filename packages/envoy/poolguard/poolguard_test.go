package poolguard

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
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

func TestContextsOfOneRequestShareItsIdentity(t *testing.T) {
	t.Parallel()
	if request := RequestOf(context.Background()); request != nil {
		t.Fatalf("an untracked context belongs to the request %v, want none", request)
	}
	ctx, cancel := context.WithCancel(WithTransactionTracking(context.Background()))
	defer cancel()
	request := RequestOf(ctx)
	if request == nil {
		t.Fatal("a tracked context belongs to no request")
	}
	if RequestOf(context.WithoutCancel(ctx)) != request || RequestOf(WithTransactionTracking(ctx)) != request {
		t.Error("work of a request that outlives its client belongs to another request")
	}
	if RequestOf(WithTransactionTracking(context.Background())) == request {
		t.Error("two requests share one identity")
	}
	if RequestOf(ForConcurrentWorker(ctx)) == request {
		t.Error("a worker given a mark of its own keeps the request's identity")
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
