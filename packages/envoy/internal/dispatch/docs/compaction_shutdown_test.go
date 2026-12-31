package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestShutdownWaitsForACompactionsLateOwnershipGiveUp(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	answer := storetest.NewCommitBetweenReads("owner_fence = owner_fence + 1")
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = answer
	})
	fake := clocktest.New(time.Now())
	service := newShutdownTestServiceWithDeps(t, Deps{Store: traced, Clock: fake})
	compacting := storeAgedRows(t, database, 4, 20*time.Minute)
	untouched := storedRows(t, database, compacting)
	owned := createDocument(t, database, "owned")
	takeQueryOwner(t, service, owned)
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	answer.Arm(func() {
		close(entered)
		<-released
	})
	if _, err := service.persistence.Load(testwait.Context(t), compacting); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	fake.AwaitArmedAt(t, "the queue's first check of the document", fake.Now().Add(defaultCompactionTiming.firstCheck))
	fake.Advance(defaultCompactionTiming.firstCheck)
	testwait.Receive(t, "the compaction's ownership take to commit before its answer returns", entered)
	before, err := roomowner.Read(testwait.Context(t), database.Pool, compacting)
	if err != nil || before.Owner != service.processID {
		t.Fatalf("ownership while the take's answer is held = %+v (%v), want this process", before, err)
	}
	if service.roomOwners.Owns(compacting) {
		t.Fatal("the compaction recorded its ownership before the held take's answer returned")
	}

	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Hour)
	testcleanup.Add(t, cancel)
	shutdown, ids := make(chan error, 1), make(chan uint64, 1)
	go func() {
		ids <- goroutinetest.ID()
		shutdown <- service.Shutdown(ctx)
	}()
	shutdownID := testwait.Receive(t, "Shutdown's goroutine to start", ids)
	testwait.Until(t, "Shutdown to stop the queue's intake", func() (bool, bool) {
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return service.compactions.shut, service.compactions.shut
	})
	fake.Advance(time.Hour)
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "Shutdown to give up its recorded ownership while the compaction's take is still held", func() (roomowner.Standing, bool) {
		standing, err := roomowner.Read(reading, database.Pool, owned)
		if err != nil {
			t.Fatalf("read the recorded document's owner: %v", err)
		}
		return standing, standing.Owner == ""
	})
	own := fmt.Sprintf("goroutine %d ", shutdownID)
	testwait.Until(t, "Shutdown to wait for the cancelled compaction's late give-up", func() (string, bool) {
		select {
		case err := <-shutdown:
			t.Fatalf("Shutdown returned (%v) before the compaction's held ownership take could give up its document", err)
		default:
		}
		var trace string
		for _, each := range goroutinetest.Traces() {
			if strings.HasPrefix(each, own) {
				trace = each
				break
			}
		}
		header, frames, _ := strings.Cut(trace, "\n")
		calls := append(strings.Split(frames, "\n"), "", "")
		return trace, strings.Contains(header, " [select") && strings.Contains(calls[0], "(*compactionQueue).awaitStopped(") &&
			strings.Contains(calls[2], "(*Service).giveUpRooms(")
	})

	release()
	if err := testwait.Receive(t, "Shutdown to return once the compaction gave up its late ownership", shutdown); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown after the cancelled compaction: %v", err)
	}
	select {
	case <-service.compactions.done:
	default:
		t.Fatal("Shutdown returned before the compaction worker finished its late give-up")
	}
	after, err := roomowner.Read(testwait.Context(t), database.Pool, compacting)
	if err != nil || after.Owner != "" || after.Fence != before.Fence {
		t.Fatalf("ownership after shutdown = %+v (%v), want no owner at fence %d", after, err, before.Fence)
	}
	requireRowsAsStored(t, database, compacting, untouched)
}
