package docs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitForQueuedConditionalEdits(t *testing.T, service *Service, artifactID string, want int) {
	t.Helper()
	testwait.Until(t, "the document's conditional edits to queue", func() (int, bool) {
		value, _ := service.conditionalGates.Load(artifactID)
		gate, _ := value.(*conditionalEditGate)
		if gate == nil {
			return 0, false
		}
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.queued, gate.queued == want
	})
}

func requireNoConditionalGate(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if _, kept := service.conditionalGates.Load(artifactID); kept {
		t.Error("the process kept the gate of a document with no conditional edit")
	}
}

func TestEachProcessQueuesItsOwnConditionalEdits(t *testing.T) {
	t.Parallel()
	const limit = 32
	artifactID := uuid.NewString()
	ctx, cancel := context.WithCancel(context.Background())
	var waiting sync.WaitGroup
	testcleanup.Add(t, func() {
		cancel()
		testwait.Returns(t, "the waiting conditional edits to return", waiting.Wait)
	})
	storelessProcesses := []*Service{{}, {}}
	var releases []func()
	for index, service := range storelessProcesses {
		release, err := service.AcquireConditionalEdit(ctx, artifactID)
		if err != nil {
			t.Fatalf("process %d's first conditional edit: %v", index+1, err)
		}
		releases = append(releases, release)
		for range limit - 1 {
			waiting.Add(1)
			go func() {
				defer waiting.Done()
				release, err := service.AcquireConditionalEdit(ctx, artifactID)
				if err == nil {
					release()
				} else if !errors.Is(err, context.Canceled) {
					t.Errorf("a conditional edit within process %d's limit: %v", index+1, err)
				}
			}()
		}
		waitForQueuedConditionalEdits(t, service, artifactID, limit)
		if _, err := service.AcquireConditionalEdit(testwait.Context(t), artifactID); !errors.Is(err, ErrPreconditionBusy) {
			t.Fatalf("process %d's 33rd conditional edit = %v, want ErrPreconditionBusy", index+1, err)
		}
	}

	cancel()
	for _, release := range releases {
		release()
	}
	testwait.Returns(t, "the waiting conditional edits to return", waiting.Wait)
	for _, service := range storelessProcesses {
		requireNoConditionalGate(t, service, artifactID)
	}
}

func TestConditionalEditsOfADocumentTakeTurns(t *testing.T) {
	t.Parallel()
	const storm = 20
	artifactID := uuid.NewString()
	service := new(Service)
	ctx, cancel := context.WithCancel(context.Background())
	type acquired struct {
		release func()
		err     error
	}
	results := make(chan acquired, storm)
	var working atomic.Int32
	var callers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancel()
		testwait.Returns(t, "the conditional edits to return", callers.Wait)
	})
	first, err := service.AcquireConditionalEdit(ctx, artifactID)
	if err != nil {
		t.Fatalf("the first conditional edit: %v", err)
	}
	for range storm {
		callers.Add(1)
		go func() {
			defer callers.Done()
			release, err := service.AcquireConditionalEdit(ctx, artifactID)
			if err == nil {
				working.Add(1)
			}
			results <- acquired{release: release, err: err}
		}()
	}
	waitForQueuedConditionalEdits(t, service, artifactID, 1+storm)

	leaving, leave := context.WithCancel(ctx)
	left := make(chan error, 1)
	callers.Add(1)
	go func() {
		defer callers.Done()
		_, err := service.AcquireConditionalEdit(leaving, artifactID)
		left <- err
	}()
	waitForQueuedConditionalEdits(t, service, artifactID, 2+storm)
	leave()
	if err := testwait.Receive(t, "the conditional edit whose context ended to leave the queue", left); !errors.Is(err, context.Canceled) {
		t.Fatalf("a conditional edit whose context ended while another was at work = %v, want its context's cancellation", err)
	}
	waitForQueuedConditionalEdits(t, service, artifactID, 1+storm)

	first()
	for range storm {
		result := testwait.Receive(t, "the next conditional edit to take its turn", results)
		if result.err != nil {
			t.Fatalf("a conditional edit within the limit: %v", result.err)
		}
		if at := working.Load(); at != 1 {
			t.Fatalf("%d conditional edits of the document are at work at once, want 1", at)
		}
		working.Add(-1)
		result.release()
	}
	requireNoConditionalGate(t, service, artifactID)
}
