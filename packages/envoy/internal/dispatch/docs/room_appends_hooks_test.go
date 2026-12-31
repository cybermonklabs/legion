//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestARefusedRoomAppendsRollbackIsBoundedOnAHalfOpenLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "one")
	closedAgo := closeMargin + 30*time.Second
	if _, err := database.Pool.Exec(ctx,
		`update issues set closed_at = now() - make_interval(secs => $2) where key = $1`, "DOC-1", closedAgo.Seconds()); err != nil {
		t.Fatalf("close issue DOC-1 %v ago: %v", closedAgo, err)
	}

	config := database.Pool.Config().Copy()
	proxy := startBlockingProxy(t, net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port))))
	host, port, _ := net.SplitHostPort(proxy.listener.Addr().String())
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("read the proxy's port: %v", err)
	}
	config.ConnConfig.Host, config.ConnConfig.Port = host, uint16(number)
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	rollback := &rollbackWitness{ended: make(chan rollbackEnd, 1)}
	config.ConnConfig.Tracer = rollback
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool through the proxy: %v", err)
	}
	proxied := &store.Store{Pool: store.NewPool(opened)}
	defer func() {
		proxy.release()
		proxied.Pool.Close()
	}()
	appends, err := proxied.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("open the room-appends pool: %v", err)
	}
	versioned := NewPgVersioned(proxied)
	var stopped atomic.Bool
	rollingBack := make(chan struct{})
	versioned.beforeAppendRollback = func(room string, _ *pgxpool.Conn) {
		if room != artifactID || !stopped.CompareAndSwap(false, true) {
			return
		}
		proxy.block()
		close(rollingBack)
	}

	update := newProofHistory(t, 405).write("one\n")
	gated := withRoomCursor(ctx, &roomCursor{through: storedHead(t, database, artifactID)})
	refused := make(chan error, 1)
	go func() {
		_, err := versioned.AppendUpdatesWithCredit(gated, artifactID,
			[]BrowserUpdate{{Update: update, ContentChanged: true, Observed: time.Now()}})
		refused <- err
	}()
	lockTaken, reading, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	letReading := sync.OnceFunc(func() { close(reading) })
	defer letReading()
	go func() {
		<-rollingBack
		_, _, release, err := versioned.holdRoom(context.Background(), artifactID, true, func(ctx context.Context) (*pgxpool.Conn, error) {
			close(lockTaken)
			<-reading
			return appends.Acquire(ctx)
		})
		if err != nil {
			held <- err
			return
		}
		release()
		held <- nil
	}()

	probeStart := time.Now()
	probe, cancelProbe := duty.LeaseCall()
	probeDeadline, bounded := probe.Deadline()
	cancelProbe()
	if !bounded {
		t.Fatal("duty.LeaseCall gives its statement no deadline")
	}
	bound := probeDeadline.Sub(probeStart)
	var end rollbackEnd
	select {
	case end = <-rollback.ended:
	case err := <-refused:
		select {
		case end = <-rollback.ended:
			refused <- err
		default:
			t.Fatalf("the append answered %v before any rollback on the half-open connection ended, want ErrIssueClosed after its rollback", err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("no rollback batch on the half-open connection ended by the test's give-up")
	}
	if !end.bounded || end.budget > bound || !errors.Is(end.cause, context.DeadlineExceeded) || end.err == nil {
		t.Fatalf("the rollback's bounded context = %t, budget %v (want at most %v), context end %v, batch error %v; want its deadline on the half-open connection",
			end.bounded, end.budget, bound, end.cause, end.err)
	}
	if err := testwait.Receive(t, "the append to return after its rollback, which holds the room's lock, its connection and the document's lock in the transaction it is rolling back", refused); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the append of an update the gate refuses = %v, want ErrIssueClosed", err)
	}
	if !stopped.Load() {
		t.Fatal("the append returned without rolling a transaction back, so nothing here met the half-open connection")
	}
	testwait.Receive(t, "the room's next writer to get past the room's lock at holdRoom after the append", lockTaken)
	waitFor(t, roomWait(t), "the stuck connection to leave the room-appends pool", func() bool {
		return appends.Stat().TotalConns() == 0
	})
	letReading()
	if err := testwait.Receive(t, "the room's next writer to take a connection of the room-appends pool", held); err != nil {
		t.Fatalf("the room's next writer takes a connection of the room-appends pool: %v", err)
	}
}

// A room's batch takes the room's state before its commit goes, and holds it until its run has
// landed or dropped (appendRoomTx). Every other holder of that state on this process waits behind
// it: the drain of the room's updates, under which every peer's commit to the room runs, a failure
// of the room, a live write's open and a settlement. So the commit runs under a bound of its own
// (roomCommitTimeout), which its writes before it do not have: unbounded, on a half-open connection
// the commit waits for the kernel's retransmission limit, and the room stalls for all of it. A
// commit that meets the bound takes a failed commit's path: the batch fails its room while it
// holds the state, drops the versions it had in flight, and lets the state go.
//
// Here the link under the room's persistence stops forwarding as the batch starts to send its
// commit (blockAtCommit), when it holds the room's state and its run stands in flight, so that send
// meets a connection whose sends draw neither an answer nor an error. Another
// holder of the state must then get it within three times the bound, by which time the commit has
// failed on its deadline with the run in flight, the room is failed, and the cursor holds the run
// neither in flight nor as held.
func TestARoomBatchsCommitIsBoundedOnAHalfOpenLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")

	config := database.Pool.Config().Copy()
	proxy := startBlockingProxy(t, net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port))))
	blocker := &blockAtCommit{room: artifactID, proxy: proxy, blocked: make(chan struct{})}
	config.ConnConfig.Tracer = blocker
	host, port, _ := net.SplitHostPort(proxy.listener.Addr().String())
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("read the proxy's port: %v", err)
	}
	config.ConnConfig.Host, config.ConnConfig.Port = host, uint16(number)
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool through the proxy: %v", err)
	}
	proxied := &store.Store{Pool: store.NewPool(opened)}
	versioned := NewPgVersioned(proxied)
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = versioned, time.Hour
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, proxied.Pool.Close)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	testcleanup.Add(t, proxy.release)

	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	roomFailed := watchRoomFailed(t, service, artifactID)
	cursor := residentCursor(t, service, artifactID)
	head := storedHead(t, database, artifactID)

	blocker.armed.Store(true)
	type failedCommit struct {
		cause    error
		inFlight []int64
	}
	failed := make(chan failedCommit, 1)
	versioned.afterAppendCommitFailed = func(room string, cause error) {
		if room != artifactID {
			return
		}
		select {
		case failed <- failedCommit{cause: cause, inFlight: inFlightVersions(cursor)}:
		default:
		}
	}

	typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
	testwait.Receive(t, "the batch to send its commit", blocker.blocked)
	start := time.Now()
	stateFree := make(chan struct{})
	go func() {
		if state := service.lockExistingState(artifactID); state != nil {
			service.unlockState(artifactID, state)
		}
		close(stateFree)
	}()
	select {
	case <-stateFree:
	case <-time.After(3 * roomCommitTimeout):
		t.Fatalf("another holder of the room's state was still waiting %v after the batch began to send its commit, three times the commit's %v bound: the batch holds the room's state across a commit on a half-open connection",
			time.Since(start), roomCommitTimeout)
	}

	var commit failedCommit
	select {
	case commit = <-failed:
	default:
		t.Fatal("the batch let the room's state go with no failed commit")
	}
	if !errors.Is(commit.cause, context.DeadlineExceeded) || !strings.Contains(commit.cause.Error(), "commit document update") {
		t.Errorf("the batch's commit failed with %v, want it ended at its deadline", commit.cause)
	}
	if !slices.Equal(commit.inFlight, []int64{head + 1}) {
		t.Errorf("the room's cursor held %v in flight as the batch's commit failed, want the batch's version %d", commit.inFlight, head+1)
	}
	if !roomFailed() {
		t.Error("the room is not failed once the batch whose commit met its bound let the room's state go")
	}
	requireNoFailedVersionHeld(t, cursor, head+1)
}
