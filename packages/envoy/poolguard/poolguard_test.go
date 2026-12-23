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

func TestEachMarkKeepsItsOwnValues(t *testing.T) {
	t.Parallel()
	type key struct{}
	fresh := func() any { return new(int) }
	if Keep(context.Background(), key{}, fresh) != nil || Kept(context.Background(), key{}) != nil {
		t.Fatal("a context with no mark kept a value")
	}
	ctx := WithTransactionTracking(context.Background())
	if Kept(ctx, key{}) != nil {
		t.Fatal("a mark kept a value before any Keep")
	}
	kept := Keep(ctx, key{}, fresh)
	if again := Keep(ctx, key{}, fresh); again != kept || Kept(ctx, key{}) != kept {
		t.Fatal("the same mark answered a value other than the one its first Keep kept")
	}
	if Kept(WithTransactionTracking(ctx), key{}) != kept {
		t.Fatal("a context that keeps its parent's mark lost the mark's value")
	}
	Hold(ctx)()
	if Kept(ctx, key{}) != kept {
		t.Fatal("a hold's release cleared a kept value")
	}
	worker := ForConcurrentWorker(ctx)
	if Kept(worker, key{}) != nil {
		t.Fatal("a worker's fresh mark kept its starter's value")
	}
	if Keep(worker, key{}, fresh) == kept || Kept(ctx, key{}) != kept {
		t.Fatal("a worker's Keep shared or replaced its starter's value")
	}
	read, err := ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("concurrent read beside no held connection: %v", err)
	}
	if Kept(read, key{}) != nil {
		t.Fatal("a concurrent read's fresh mark kept its caller's value")
	}
}
