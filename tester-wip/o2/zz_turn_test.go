//go:build testhooks

package closes_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type zzSent struct {
	from, to time.Time
	pid      uint32
	sql      string
	batch    []string
}

type zzTrace struct {
	mu   sync.Mutex
	on   bool
	sent []*zzSent
}

type zzKey struct{}

func (z *zzTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	z.mu.Lock()
	defer z.mu.Unlock()
	if !z.on {
		return ctx
	}
	one := &zzSent{from: time.Now(), pid: conn.PgConn().PID(), sql: strings.Join(strings.Fields(data.SQL), " ")}
	z.sent = append(z.sent, one)
	return context.WithValue(ctx, zzKey{}, one)
}

func (z *zzTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if one, ok := ctx.Value(zzKey{}).(*zzSent); ok {
		z.mu.Lock()
		one.to = time.Now()
		z.mu.Unlock()
	}
}

func (z *zzTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	z.mu.Lock()
	defer z.mu.Unlock()
	if !z.on {
		return ctx
	}
	texts := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, one := range data.Batch.QueuedQueries {
		texts = append(texts, strings.Join(strings.Fields(one.SQL), " "))
	}
	all := &zzSent{from: time.Now(), pid: conn.PgConn().PID(), sql: "BATCH " + strings.Join(texts, " ;; "), batch: texts}
	z.sent = append(z.sent, all)
	return context.WithValue(ctx, zzKey{}, all)
}

func (z *zzTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (z *zzTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	z.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func (z *zzTrace) set(on bool) []*zzSent {
	z.mu.Lock()
	defer z.mu.Unlock()
	kept := z.sent
	z.on, z.sent = on, nil
	return kept
}

type zzWait struct {
	from, to time.Time
	code     int
	key      string
}

func zzEnv(t *testing.T, name string) int {
	n, err := strconv.Atoi(os.Getenv(name))
	if err != nil {
		t.Skip("no " + name)
	}
	return n
}

// TestZZTwoBuildsReopenInTurn closes and reopens an issue with many documents that copy its open question,
// while small issues of other trees are closed. The same test of another build runs beside it on the same
// machine and the same PostgreSQL, and the two take turns.
func TestZZTwoBuildsReopenInTurn(t *testing.T) {
	documents, copied, blocks, small := zzEnv(t, "ZZ_DOCS"), zzEnv(t, "ZZ_COPIES"), zzEnv(t, "ZZ_BLOCKS"), zzEnv(t, "ZZ_SMALL")
	ctx := context.Background()
	var first *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		first = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), first) })
		return first
	})
	me, them := os.Getenv("ZZ_ME"), os.Getenv("ZZ_THEM")
	cycles := zzEnv(t, "ZZ_CYCLES")
	waitFor := func(what string, held func() bool) {
		for from := time.Now(); !held(); time.Sleep(50 * time.Millisecond) {
			if time.Since(from) > 40*time.Minute {
				t.Fatalf("%s: gave up waiting for %s", me, what)
			}
		}
	}
	began := time.Now()
	large := apitest.CreateInteractionIssue(t, handler, "LARGE", "Many copies", apitest.CloseDecision).Key
	apitest.CreateInteractionIssue(t, handler, "OTHER", "Another project", "A spec")
	if err := first.SettleIssueDocuments(ctx, large); err != nil {
		t.Fatal(err)
	}
	var body strings.Builder
	for p := range blocks {
		fmt.Fprintf(&body, "Paragraph %d holds a sentence of ordinary length about nothing.\n\n", p)
	}
	var makers sync.WaitGroup
	work := make(chan int)
	for range 6 {
		makers.Go(func() {
			for i := range work {
				text := fmt.Sprintf("Document %d.\n\n%s", i, body.String())
				if i < copied {
					text = apitest.CloseDecision + "\n" + text
				}
				apitest.UploadDocument(t, handler, "/api/v1/issues/"+large, fmt.Sprintf("doc-%d.md", i), text)
			}
		})
	}
	for i := range documents {
		work <- i
	}
	close(work)
	makers.Wait()
	if err := first.SettleIssueDocuments(ctx, large); err != nil {
		t.Fatal(err)
	}
	places := map[string][]string{}
	for _, project := range []string{"LARGE", "OTHER"} {
		for i := range small {
			made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{"project": project, "title": fmt.Sprintf("Small %d", i), "spec": "A spec"}, "alice")
			if made.Code != http.StatusCreated {
				t.Fatalf("make a small issue: %d %s", made.Code, made.Body)
			}
			places[project] = append(places[project], apitest.DecodeBody[struct {
				Key string `json:"key"`
			}](t, made).Key)
		}
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifacts where issue_key = $1`, large).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("\nZZSEEDED documents %d copies %d blocks %d small %d in %.0f s\n", kept, copied, blocks, small, time.Since(began).Seconds())
	trace := &zzTrace{}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 20
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
	})
	server, rooms := otherProcess(t, traced, docs.Deps{Settle: 2 * time.Second})
	apitest.RunDocumentRoomSync(t, traced, rooms)
	owing := func() (n int) {
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending p join artifacts a on a.id = p.artifact_id where a.issue_key = $1`, large).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}
	settled := func(limit time.Duration) time.Duration {
		from := time.Now()
		for time.Since(from) < limit && owing() > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		return time.Since(from)
	}
	next := map[string]*int{"LARGE": new(int), "OTHER": new(int)}
	total := map[string]*zzGroup{}
	measure := func(cycle int, what, status string) {
		stop := make(chan struct{})
		var running sync.WaitGroup
		waits := map[string]*[]zzWait{}
		for project, keys := range places {
			list, at := &[]zzWait{}, next[project]
			waits[project] = list
			running.Go(func() {
				for {
					select {
					case <-stop:
						return
					case <-time.After(200 * time.Millisecond):
					}
					if *at >= len(keys) {
						t.Errorf("out of small issues in %s", project)
						return
					}
					key := keys[*at]
					*at++
					one := zzWait{from: time.Now(), key: key}
					one.code = patchRoute.send(t, server, key, "done").Code
					one.to = time.Now()
					*list = append(*list, one)
				}
			})
		}
		time.Sleep(1500 * time.Millisecond)
		trace.set(true)
		from := time.Now()
		route := patchRoute
		if os.Getenv("ZZ_ROUTE") == "state" {
			route = stateRoute
		}
		answer := route.send(t, server, large, status)
		to := time.Now()
		sent := trace.set(false)
		if answer.Code != http.StatusOK {
			t.Errorf("%s: %d %s", what, answer.Code, answer.Body)
		}
		time.Sleep(time.Second)
		close(stop)
		running.Wait()
		longest := map[string]time.Duration{}
		count := map[string]int{}
		refused := 0
		for project, list := range waits {
			for _, one := range *list {
				if one.code != http.StatusOK {
					refused++
				}
				if one.to.After(from) && one.from.Before(to) {
					longest[project] = max(longest[project], one.to.Sub(one.from))
					count[project]++
				}
			}
		}
		after := settled(5 * time.Minute)
		sent = zzBusiest(sent)
		status0 := slices.IndexFunc(sent, func(one *zzSent) bool { return strings.Contains(one.sql, "update issues set status") })
		tail := -1.0
		if status0 >= 0 {
			tail = ms(to.Sub(sent[status0].from))
		}
		fmt.Printf("\nZZTURN %s cycle %d %s took %.0f ms | after its status change %.0f ms | longest close same project %.0f ms (%d), another project %.0f ms (%d), refused %d | settled after %.1f s, owing %d\n",
			me, cycle, what, ms(to.Sub(from)), tail, ms(longest["LARGE"]), count["LARGE"], ms(longest["OTHER"]), count["OTHER"], refused, after.Seconds(), owing())
		if what == "reopen" {
			zzAdd(total, sent)
		}
	}
	if err := os.WriteFile("/tmp/zz-seeded-"+me, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("the other build's documents", func() bool { _, err := os.Stat("/tmp/zz-seeded-" + them); return err == nil })
	for cycle := range cycles {
		waitFor("its turn", func() bool {
			turn, err := os.ReadFile("/tmp/zz-turn")
			return err == nil && strings.TrimSpace(string(turn)) == me
		})
		measure(cycle, "close", "done")
		measure(cycle, "reopen", "in_progress")
		if err := os.WriteFile("/tmp/zz-turn", []byte(them), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	zzPrint(me, cycles, total)
	if err := os.WriteFile("/tmp/zz-done-"+me, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("the other build's last turn", func() bool { _, err := os.Stat("/tmp/zz-done-" + them); return err == nil })
}

type zzGroup struct {
	text  string
	count int
	took  time.Duration
}

// zzBusiest keeps what the connection with the most statements sent: the one of the large issue's write.
func zzBusiest(sent []*zzSent) []*zzSent {
	byPid := map[uint32]int{}
	for _, one := range sent {
		byPid[one.pid]++
	}
	var busiest uint32
	for pid, count := range byPid {
		if count > byPid[busiest] {
			busiest = pid
		}
	}
	return slices.DeleteFunc(slices.Clone(sent), func(one *zzSent) bool { return one.pid != busiest })
}

func zzAdd(total map[string]*zzGroup, sent []*zzSent) {
	for _, one := range sent {
		text := one.sql[:min(170, len(one.sql))]
		if total[text] == nil {
			total[text] = &zzGroup{text: text}
		}
		total[text].count++
		total[text].took += one.to.Sub(one.from)
	}
}

func zzPrint(me string, cycles int, total map[string]*zzGroup) {
	list := make([]*zzGroup, 0, len(total))
	all := zzGroup{}
	for _, one := range total {
		list = append(list, one)
		all.count += one.count
		all.took += one.took
	}
	slices.SortFunc(list, func(a, b *zzGroup) int { return int(b.took - a.took) })
	fmt.Printf("\nZZALL %s: %d statements and %.0f ms in PostgreSQL for each reopen\n", me, all.count/cycles, ms(all.took)/float64(cycles))
	for _, one := range list[:min(40, len(list))] {
		fmt.Printf("\nZZGROUP %s %d times %.1f ms | %s\n", me, one.count/cycles, ms(one.took)/float64(cycles), one.text)
	}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
