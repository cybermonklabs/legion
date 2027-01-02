//go:build testhooks

package closeprobe_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func spread(took []time.Duration) string {
	if len(took) == 0 {
		return "n=0"
	}
	slices.Sort(took)
	at := func(p int) int64 { return took[min(len(took)-1, len(took)*p/100)].Milliseconds() }
	return fmt.Sprintf("n=%d p50=%d p95=%d p99=%d max=%d ms", len(took), at(50), at(95), at(99), took[len(took)-1].Milliseconds())
}

// TestOrderProbe closes issues of the project INFRA of the database that ORDER_DB names, alone and beside other status changes.
func TestOrderProbe(t *testing.T) {
	name := os.Getenv("ORDER_DB")
	if name == "" {
		t.Skip("ORDER_DB is unset")
	}
	ctx := context.Background()
	l := newLarge(t)
	var publisherReads orderReads
	database := storetest.Reopened(t, l.database, func(config *pgxpool.Config) {
		config.ConnConfig.Database = name
		publisherReads.trace(config)
	})
	if err := storetest.MigrateOlderEvents(ctx, database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatal(err)
	}
	apitest.SeedPeople(t, database, "alice", "bob")
	service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, ctx, service) })
	deps, err := api.NewDeps(api.DepsInput{Store: database, Identity: apitest.HeaderIdentity(database), AgentTokens: apitest.SharedAgentTokens(t, "agent-token"), Docs: service, ServerURL: "https://dispatch.example"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, api.ServerWaitBackgroundFuncForTest(served))
	publishers, _ := strconv.Atoi(os.Getenv("PUBLISHERS"))
	running, stopPublishers := context.WithCancel(ctx)
	var publishing sync.WaitGroup
	testcleanup.Add(t, func() { stopPublishers(); publishing.Wait() })
	for range publishers {
		wake := make(chan struct{}, 1)
		listener, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := listener.Exec(ctx, "listen dispatch_rank_orders"); err != nil {
			t.Fatal(err)
		}
		publishing.Go(func() { api.ServerRunRankOrdersFuncForTest(served)(running, wake) })
		publishing.Go(func() {
			defer listener.Close(ctx)
			for {
				if _, err := listener.WaitForNotification(running); err != nil {
					return
				}
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		})
	}
	published := func() (n int) {
		if err := database.Pool.QueryRow(ctx, `select count(*) from events where project_key = 'INFRA' and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	lag := func(keys []string) string {
		for deadline := time.Now().Add(30 * time.Second); publishers > 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var left int
			if err := database.Pool.QueryRow(ctx, `select count(*) from delivery_rank_order_wakes`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left == 0 {
				break
			}
		}
		rows, err := database.Pool.Query(ctx, `select coalesce((select extract(epoch from min(e.created_at) - i.closed_at)::float8 from events e
			where e.project_key = 'INFRA' and e.type = 'project.updated' and jsonb_typeof(e.payload->'rank_order') = 'object'
			  and e.created_at > i.closed_at and not (e.payload #> '{rank_order,keys}') ? i.key), -1) from issues i where i.key = any($1)`, keys)
		if err != nil {
			t.Fatal(err)
		}
		seconds, err := pgx.CollectRows(rows, pgx.RowTo[float64])
		if err != nil {
			t.Fatal(err)
		}
		lags := make([]time.Duration, 0, len(seconds))
		never := 0
		for _, second := range seconds {
			if second < 0 {
				never++
				continue
			}
			lags = append(lags, time.Duration(second*float64(time.Second)))
		}
		return fmt.Sprintf("%s never=%d", spread(lags), never)
	}

	var took []time.Duration
	keys := 0
	for range 7 {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			start := time.Now()
			order, err := deliveryrank.ReadProjectOrder(store.WithSystemWork(ctx), tx, "INFRA")
			took = append(took, time.Since(start))
			keys = len(order.Keys)
			if order.Unread != nil {
				fmt.Println("ORDER unread", order.Unread)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Printf("ORDER %s keys=%d read %s\n", name, keys, spread(took))
	status := func(key, to string) time.Duration {
		start := time.Now()
		response := apitest.DispatchRequest(t, mux, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": to}, "alice")
		took := time.Since(start)
		if response.Code != http.StatusOK {
			t.Errorf("set %s %s: %d %s", key, to, response.Code, response.Body.String())
		}
		return took
	}
	read := func() time.Duration {
		start := time.Now()
		response := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v2/projects/INFRA/rank-order", nil, "alice")
		took := time.Since(start)
		if response.Code != http.StatusOK {
			t.Errorf("read the order: %d %s", response.Code, response.Body.String())
		}
		return took
	}
	took = nil
	for range 20 {
		took = append(took, read())
	}
	fmt.Printf("ALONE %s rank-order reads %s\n", name, spread(took))
	closes, _ := strconv.Atoi(os.Getenv("CLOSES"))
	if closes == 0 {
		closes = 20
	}
	others, _ := strconv.ParseFloat(os.Getenv("RATE"), 64)
	make1 := func(n int) []string {
		keys := make([]string, n)
		for i := range keys {
			keys[i] = apitest.CreateIssue(t, mux, map[string]string{"project": "INFRA", "title": fmt.Sprintf("Probe %d %d", i, rand.Int()), "spec": "A spec"}, "alice").Key
			status(keys[i], "in_progress")
		}
		return keys
	}
	took = nil
	lone := make1(closes)
	_ = lag(lone)
	_ = publisherReads.take()
	start := published()
	for _, key := range lone {
		took = append(took, status(key, "done"))
	}
	fmt.Printf("ALONE %s closes %s\n", name, spread(took))
	lagged := lag(lone)
	fmt.Printf("ALONE %s lag %s events=%d\n", name, lagged, published()-start)
	fmt.Printf("ALONE %s publisher's reads %s\n", name, publisherReads.take())
	if others == 0 {
		return
	}
	// Other saves arrive at random times at RATE each second; each is a move between two statuses of the order.
	targets, rest := make1(closes), make1(40)
	stop := make(chan struct{})
	var wait, closing sync.WaitGroup
	var mu sync.Mutex
	var moved []time.Duration
	wait.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(rand.ExpFloat64() / others * float64(time.Second))):
			}
			wait.Go(func() {
				d := status(rest[i%len(rest)], []string{"todo", "in_progress"}[(i/len(rest))%2])
				mu.Lock()
				moved = append(moved, d)
				mu.Unlock()
			})
		}
	})
	var reads []time.Duration
	wait.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Second):
			}
			d := read()
			mu.Lock()
			reads = append(reads, d)
			mu.Unlock()
		}
	})
	_ = lag(targets)
	_ = publisherReads.take()
	start = published()
	time.Sleep(time.Second)
	opened, already := time.Now(), 0
	mu.Lock()
	already = len(moved)
	mu.Unlock()
	took = nil
	for _, key := range targets {
		closing.Go(func() {
			d := status(key, "done")
			mu.Lock()
			took = append(took, d)
			mu.Unlock()
		})
		time.Sleep(time.Duration(1000/others) * time.Millisecond)
	}
	offered := time.Since(opened)
	closing.Wait()
	answered := time.Since(opened)
	close(stop)
	wait.Wait()
	fmt.Printf("BESIDE %s rate=%.1f/s closes %s\n", name, others, spread(took))
	fmt.Printf("BESIDE %s rate=%.1f/s others %s\n", name, others, spread(moved))
	fmt.Printf("BESIDE %s rate=%.1f/s rank-order reads %s\n", name, others, spread(reads))
	fmt.Printf("BESIDE %s closes started in %.1f s, the last answered after %.1f s, other saves before them %d\n", name, offered.Seconds(), answered.Seconds(), already)
	lagged = lag(targets)
	fmt.Printf("BESIDE %s lag %s events=%d saves=%d\n", name, lagged, published()-start, len(took)+len(moved))
	fmt.Printf("BESIDE %s publisher's reads %s\n", name, publisherReads.take())
}
