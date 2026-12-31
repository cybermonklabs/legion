package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const roomSyncMembersStatement = `
	select application_name from pg_stat_activity
	where datname = current_database() and application_name like '` + ListenerApplicationPrefix + `%'
	order by application_name`

func roomSyncMembers(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, roomSyncMembersStatement)
	if err != nil {
		return nil, fmt.Errorf("read the room-sync members: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the room-sync members: %w", err)
	}
	for index, name := range names {
		names[index] = strings.TrimPrefix(name, ListenerApplicationPrefix)
	}
	return names, nil
}

func newListenerHub(service *Service) *pglisten.Hub {
	return &pglisten.Hub{
		Owner: "dispatch test",
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return service.store.Pool.Dedicated(ctx, ListenerApplicationPrefix+service.ProcessID())
		},
	}
}

func startRoomSync(t *testing.T, hub *pglisten.Hub, rs *roomSync) (listening <-chan struct{}, stop func()) {
	t.Helper()
	hub.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	connected := make(chan struct{}, 4)
	run := rs.register(hub)
	hub.OnConnected(func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		hub.Run(ctx)
	}()
	go func() {
		defer running.Done()
		run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			testwait.Returns(t, "the room sync and its listener hub to return once their context ended", running.Wait)
		})
	}
	testcleanup.Add(t, stop)
	return connected, stop
}

func runRoomSync(t *testing.T, rs *roomSync) (stop func()) {
	t.Helper()
	listening, stop := startRoomSync(t, newListenerHub(rs.service), rs)
	testwait.Receive(t, "the room sync's listener hub to listen", listening)
	return stop
}

func TestEveryProcessesRoomSyncListenerIsAMemberUntilItStops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, second)
	if taskA.processID == "" || taskA.processID == taskB.processID {
		t.Fatalf("the two services' process ids are %q and %q, want two distinct ids", taskA.processID, taskB.processID)
	}

	runRoomSync(t, newRoomSync(taskA))
	stopB := runRoomSync(t, newRoomSync(taskB))
	if err := taskA.roomSyncSender.Notify(ctx, documentAwarenessChannel, "{}"); err != nil {
		t.Fatalf("send through task A's sender: %v", err)
	}

	want := []string{taskA.processID, taskB.processID}
	slices.Sort(want)
	for _, process := range []struct {
		name     string
		database *store.Store
	}{{"task A", database}, {"task B", second}} {
		members, err := roomSyncMembers(ctx, process.database.Pool)
		if err != nil {
			t.Fatalf("%s reads the members: %v", process.name, err)
		}
		if !slices.Equal(members, want) {
			t.Fatalf("%s reads the members %v, want %v: both listeners, and not the sender", process.name, members, want)
		}
	}

	stopB()
	testwait.Until(t, "task B to leave the members once its listener stopped", func() ([]string, bool) {
		members, err := roomSyncMembers(ctx, database.Pool)
		if err != nil {
			t.Fatalf("read the members: %v", err)
		}
		return members, slices.Equal(members, []string{taskA.processID})
	})
}

func TestTheRoomSyncSenderReachesTheOtherProcessFromInsideATransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	heard := make(chan string, 4)
	listenerB := newRoomSync(taskB)
	listenerB.awareness = func(_ context.Context, payload string) { heard <- payload }
	runRoomSync(t, listenerB)

	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the request's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := database.Pool.Exec(ctx, `select 1`); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("a second shared connection inside the transaction = %v, want ErrNestedAcquire: the guard this test leans on is not armed", err)
	}
	send := func(when, payload string) {
		t.Helper()
		if err := taskA.roomSyncSender.Notify(ctx, documentAwarenessChannel, payload); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := testwait.Receive(t, when+": task B's handler to hear the send while the sender's caller holds its transaction", heard); got != payload {
			t.Fatalf("%s: task B's handler heard %q, want %q", when, got, payload)
		}
	}
	send("the first send", "first")

	senderName := roomSyncSenderApplicationPrefix + taskA.processID
	var terminated int
	if err := tx.QueryRow(ctx, `
		select count(*) from (
			select pg_terminate_backend(pid) from pg_stat_activity
			where datname = current_database() and application_name = $1
		) killed
	`, senderName).Scan(&terminated); err != nil {
		t.Fatalf("terminate the sender's connection: %v", err)
	}
	if terminated != 1 {
		t.Fatalf("terminated %d connections named %q, want the sender's one", terminated, senderName)
	}
	testwait.Until(t, "the sender's terminated connection to leave pg_stat_activity", func() (string, bool) {
		var alive bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from pg_stat_activity where datname = current_database() and application_name = $1)
		`, senderName).Scan(&alive); err != nil {
			t.Fatalf("read the sender's connection: %v", err)
		}
		return fmt.Sprintf("a connection named %s is alive: %t", senderName, alive), !alive
	})
	send("the send after the sender's connection died", "second")

	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the request's transaction: %v", err)
	}
}
