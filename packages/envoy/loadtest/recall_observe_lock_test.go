package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type observationLockContext struct {
	context.Context
	entered chan struct{}
}

func (c observationLockContext) Err() error {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	return c.Context.Err()
}

func TestRecallObserveContendedLockHonorsLiveCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := acquireRecallBuildLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		release, err := acquireRecallBuildLock(observationLockContext{base, entered}, path)
		if release != nil {
			release()
		}
		result <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("contended lock ignored cancellation")
	}
}

func TestRecallObserveContendedLockAcquiresAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := acquireRecallBuildLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() {
		release, err := acquireRecallBuildLock(observationLockContext{ctx, entered}, path)
		if release != nil {
			release()
		}
		result <- err
	}()
	<-entered
	unlock()
	if err := <-result; err != nil {
		t.Fatalf("released lock was not acquired: %v", err)
	}
}
