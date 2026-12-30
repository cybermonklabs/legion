package docs

import (
	"context"
	"errors"
	"fmt"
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
		queued := queuedConditionalEdits(service, artifactID)
		return queued, queued == want
	})
}

func requireNoEditGate(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if _, kept := service.editGates.Load(artifactID); kept {
		t.Error("the process kept the gate of a document with no edit")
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
		release, err := service.acquireEditTurn(ctx, artifactID, true)
		if err != nil {
			t.Fatalf("process %d's first conditional edit: %v", index+1, err)
		}
		releases = append(releases, release)
		for range limit - 1 {
			waiting.Add(1)
			go func() {
				defer waiting.Done()
				release, err := service.acquireEditTurn(ctx, artifactID, true)
				if err == nil {
					release()
				} else if !errors.Is(err, context.Canceled) {
					t.Errorf("a conditional edit within process %d's limit: %v", index+1, err)
				}
			}()
		}
		waitForQueuedConditionalEdits(t, service, artifactID, limit)
		if _, err := service.acquireEditTurn(testwait.Context(t), artifactID, true); !errors.Is(err, ErrPreconditionBusy) {
			t.Fatalf("process %d's 33rd conditional edit = %v, want ErrPreconditionBusy", index+1, err)
		}
	}

	cancel()
	for _, release := range releases {
		release()
	}
	testwait.Returns(t, "the waiting conditional edits to return", waiting.Wait)
	for _, service := range storelessProcesses {
		requireNoEditGate(t, service, artifactID)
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
	first, err := service.acquireEditTurn(ctx, artifactID, true)
	if err != nil {
		t.Fatalf("the first conditional edit: %v", err)
	}
	for range storm {
		callers.Add(1)
		go func() {
			defer callers.Done()
			release, err := service.acquireEditTurn(ctx, artifactID, true)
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
		_, err := service.acquireEditTurn(leaving, artifactID, true)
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
	requireNoEditGate(t, service, artifactID)
}

func TestABurstOfEditsWithoutAPreconditionIsNeverRefusedAsBusy(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	_, first, err := service.LoadBeforeLock(ctx, artifactID, false)
	if err != nil {
		t.Fatalf("take the first turn: %v", err)
	}
	held := sync.OnceFunc(first)
	testcleanup.Add(t, held)
	const burst = maxQueuedConditionalEdits + 8
	answers := make(chan error, burst+1)
	var answered atomic.Int64
	take := func(conditional bool) {
		_, release, err := service.LoadBeforeLock(ctx, artifactID, conditional)
		if err == nil {
			release()
		}
		answered.Add(1)
		answers <- err
	}
	for range burst {
		go take(false)
	}
	waitForEditGateUsers(t, service, artifactID, &answered, burst+1)
	if queued := queuedConditionalEdits(service, artifactID); queued != 0 {
		t.Fatalf("%d edits without a precondition hold %d places in the conditional edit queue, want none", burst+1, queued)
	}
	go take(true)
	waitForEditGateUsers(t, service, artifactID, &answered, burst+2)
	testwait.Until(t, "the conditional edit's place in the queue", func() (int, bool) {
		queued := queuedConditionalEdits(service, artifactID)
		return queued, queued == 1 || answered.Load() > 0
	})
	held()
	for range burst + 1 {
		if err := testwait.Receive(t, "an edit's turn", answers); err != nil {
			t.Fatalf("an edit beside %d edits without a precondition = %v, want its turn: an edit without one holds no place in the conditional edit queue", burst, err)
		}
	}
}

func waitForEditGateUsers(t *testing.T, service *Service, artifactID string, answered *atomic.Int64, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d edits to wait at the document's gate or answer", want), func() (int, bool) {
		users := int(answered.Load())
		if value, ok := service.editGates.Load(artifactID); ok {
			gate := value.(*editGate)
			gate.mu.Lock()
			users += gate.users
			gate.mu.Unlock()
		}
		return users, users == want
	})
}

func queuedConditionalEdits(service *Service, artifactID string) int {
	value, ok := service.editGates.Load(artifactID)
	if !ok {
		return 0
	}
	gate := value.(*editGate)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return gate.queued
}
