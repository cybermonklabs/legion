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

// zzWrites says whether a statement changes a row that outlives the request.
func zzWrites(one *zzSent) string {
	for _, text := range append([]string{one.sql}, one.batch...) {
		head := text[:min(400, len(text))]
		for _, verb := range []string{"insert into ", "update ", "delete from "} {
			if at := strings.Index(head, verb); at >= 0 && !strings.Contains(head[:at], "for ") && !strings.HasPrefix(head, "BATCH") {
				return head[at:min(len(head), at+80)]
			}
		}
	}
	return ""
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

// TestZZACloseBesideASlowReopen closes small issues of other trees, one after another, while an issue
// with many documents that copy its open question is closed and reopened.
func TestZZACloseBesideASlowReopen(t *testing.T) {
	documents, copied, blocks, small := zzEnv(t, "ZZ_DOCS"), zzEnv(t, "ZZ_COPIES"), zzEnv(t, "ZZ_BLOCKS"), zzEnv(t, "ZZ_SMALL")
	questions, _ := strconv.Atoi(os.Getenv("ZZ_QUESTIONS"))
	ctx := context.Background()
	var first *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		first = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), first) })
		return first
	})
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
				} else if i < copied+questions {
					own := strings.ReplaceAll(apitest.CloseDecision, "close-decision", fmt.Sprintf("close-decision-%d", i))
					text = strings.ReplaceAll(own, "Ship it?", fmt.Sprintf("Ship part %d?", i)) + "\n" + text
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
	open := func() (n int) {
		if err := database.Pool.QueryRow(ctx, `select count(*) from asks where issue_key = $1 and state = 'open'`, large).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}
	if got := open(); got != questions+1 {
		t.Fatalf("%d open questions on the large issue, want %d", got, questions+1)
	}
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
	beside := func(what string, route closeRoute, status string) {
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
						fmt.Printf("\nZZOUT of small issues in %s\n", project)
						return
					}
					key := keys[*at]
					*at++
					one := zzWait{from: time.Now(), key: key}
					one.code = route.send(t, server, key, "done").Code
					one.to = time.Now()
					*list = append(*list, one)
					time.Sleep(max(0, 50*time.Millisecond-one.to.Sub(one.from)))
				}
			})
		}
		blocked := map[string]int{}
		running.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
				}
				rows, err := database.Pool.Query(ctx, `select w.wait_event_type||'/'||w.wait_event||' | '||left(regexp_replace(w.query,'\s+',' ','g'),110)||' | held by: '||left(regexp_replace(coalesce(h.query,''),'\s+',' ','g'),60)
					from pg_stat_activity w cross join lateral unnest(pg_blocking_pids(w.pid)) b(pid) left join pg_stat_activity h on h.pid = b.pid where w.datname = current_database() and w.wait_event_type = 'Lock'`)
				if err != nil {
					t.Error(err)
					return
				}
				for rows.Next() {
					var text string
					if err := rows.Scan(&text); err != nil {
						t.Error(err)
					}
					blocked[text]++
				}
				rows.Close()
			}
		})
		time.Sleep(1500 * time.Millisecond)
		from := time.Now()
		answer := route.send(t, server, large, status)
		to := time.Now()
		if answer.Code != http.StatusOK {
			t.Errorf("%s: %d %s", what, answer.Code, answer.Body)
		}
		fmt.Printf("\nZZOPEN after %s: %d open questions\n", what, open())
		after := settled(90 * time.Second)
		time.Sleep(3 * time.Second)
		close(stop)
		running.Wait()
		for _, project := range []string{"LARGE", "OTHER"} {
			var during, later, before time.Duration
			count, over, failed := 0, 0, 0
			for _, one := range *waits[project] {
				took := one.to.Sub(one.from)
				if one.code != http.StatusOK {
					failed++
				}
				switch {
				case one.to.Before(from):
					before = max(before, took)
				case one.from.Before(to):
					count++
					during = max(during, took)
					if took > 2*time.Second {
						over++
					}
				default:
					later = max(later, took)
					if took > 2*time.Second {
						over++
					}
				}
			}
			where := map[string]string{"LARGE": "same project", "OTHER": "another project"}[project]
			fmt.Printf("\nZZBESIDE %s took %.0f ms, settled after %.1f s | closes in %s: longest wait before %.0f ms, during %.0f ms (%d closes), until settled %.0f ms; over 2 s: %d, refused: %d\n",
				what, ms(to.Sub(from)), after.Seconds(), where, ms(before), ms(during), count, ms(later), over, failed)
		}
		names := make([]string, 0, len(blocked))
		for name := range blocked {
			names = append(names, name)
		}
		slices.SortFunc(names, func(a, b string) int { return blocked[b] - blocked[a] })
		for _, name := range names[:min(6, len(names))] {
			fmt.Printf("\nZZBLOCKED %s %d looks | %s\n", what, blocked[name], name)
		}
	}
	alone := func(what string, route closeRoute, status string) {
		stop := make(chan struct{})
		type look struct {
			at            time.Time
			project, head bool
		}
		var looks []look
		var running sync.WaitGroup
		probe, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Close(ctx)
		running.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
				}
				one := look{at: time.Now()}
				var free int
				if err := probe.QueryRow(ctx, `select count(*) from (select 1 from projects where key = 'LARGE' for no key update skip locked) free`).Scan(&free); err != nil {
					t.Error(err)
					return
				}
				one.project = free == 0
				looks = append(looks, one)
			}
		})
		time.Sleep(200 * time.Millisecond)
		trace.set(true)
		from := time.Now()
		answer := route.send(t, server, large, status)
		to := time.Now()
		sent := trace.set(false)
		close(stop)
		running.Wait()
		if answer.Code != http.StatusOK {
			t.Errorf("%s: %d %s", what, answer.Code, answer.Body)
		}
		var held, lockedFrom time.Duration = 0, -1
		for i, one := range looks {
			if one.project && one.at.After(from) && one.at.Before(to) {
				if lockedFrom < 0 {
					lockedFrom = one.at.Sub(from)
				}
				if i > 0 {
					held += one.at.Sub(looks[i-1].at)
				}
			}
		}
		fmt.Printf("\nZZALONE %s took %.0f ms; the project's row was locked first at %.0f ms, in all %.0f ms; %d statements\n", what, ms(to.Sub(from)), ms(lockedFrom), ms(held), len(sent))
		lock := 0
		for _, one := range sent {
			if strings.Contains(one.sql, "'exclusive'") || strings.Contains(one.sql, "pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock") || strings.Contains(one.sql, "from projects p where") || strings.Contains(one.sql, "delivery_rank_project_revisions") {
				if lock++; lock <= 14 {
					fmt.Printf("\nZZLOCK %s at %.0f ms, %.1f ms, pid %d | %s\n", what, ms(one.from.Sub(from)), ms(one.to.Sub(one.from)), one.pid, one.sql[:min(330, len(one.sql))])
				}
			}
		}
		zzGroups(what, sent)
		slowest := slices.Clone(sent)
		slices.SortFunc(slowest, func(a, b *zzSent) int { return int(b.to.Sub(b.from) - a.to.Sub(a.from)) })
		for _, one := range slowest[:min(8, len(slowest))] {
			fmt.Printf("\nZZSLOW %s at %.0f ms, %.0f ms, pid %d | %s\n", what, ms(one.from.Sub(from)), ms(one.to.Sub(one.from)), one.pid, one.sql[:min(150, len(one.sql))])
		}
		for i := 1; i < len(sent); i++ {
			if gap := sent[i].from.Sub(sent[i-1].to); gap > 100*time.Millisecond {
				fmt.Printf("\nZZGAP %s at %.0f ms, %.0f ms before | %s\n", what, ms(sent[i-1].to.Sub(from)), ms(gap), sent[i].sql[:min(120, len(sent[i].sql))])
			}
		}
		for _, one := range sent {
			if text := zzWrites(one); text != "" {
				fmt.Printf("\nZZFIRSTCHANGE %s at %.0f ms, %.0f ms before the answer | %s\n", what, ms(one.from.Sub(from)), ms(to.Sub(one.from)), text)
				break
			}
		}
		if begins := slices.IndexFunc(sent, func(one *zzSent) bool { return strings.Contains(one.sql, "update issues set status") }); begins >= 0 {
			fmt.Printf("\nZZSTATUSCHANGE %s at %.0f ms, %.0f ms before the answer\n", what, ms(sent[begins].from.Sub(from)), ms(to.Sub(sent[begins].from)))
		}
		settled(90 * time.Second)
	}
	beside("PATCH close", patchRoute, "done")
	beside("PATCH reopen", patchRoute, "in_progress")
	if os.Getenv("ZZ_ONLY_PATCH") != "" {
		alone("PATCH close", patchRoute, "done")
		alone("PATCH reopen", patchRoute, "in_progress")
		return
	}
	beside("state close", stateRoute, "done")
	beside("state reopen", stateRoute, "in_progress")
	alone("PATCH close", patchRoute, "done")
	alone("PATCH reopen", patchRoute, "in_progress")
	alone("state close", stateRoute, "done")
	alone("state reopen", stateRoute, "in_progress")
}

// zzGroups prints what the connection with the most statements sent, by statement: how often, and how long in all.
func zzGroups(what string, sent []*zzSent) {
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
	type group struct {
		text  string
		count int
		took  time.Duration
	}
	groups := map[string]*group{}
	var all group
	for _, one := range sent {
		if one.pid != busiest {
			continue
		}
		text := one.sql[:min(140, len(one.sql))]
		if groups[text] == nil {
			groups[text] = &group{text: text}
		}
		groups[text].count++
		groups[text].took += one.to.Sub(one.from)
		all.count++
		all.took += one.to.Sub(one.from)
	}
	fmt.Printf("\nZZPIDS %s: %d connections; the busiest sent %d of %d, %.0f ms in all\n", what, len(byPid), all.count, len(sent), ms(all.took))
	list := make([]*group, 0, len(groups))
	for _, one := range groups {
		list = append(list, one)
	}
	slices.SortFunc(list, func(a, b *group) int { return int(b.took - a.took) })
	for _, one := range list[:min(25, len(list))] {
		fmt.Printf("\nZZGROUP %s %5d times %6.0f ms | %s\n", what, one.count, ms(one.took), one.text)
	}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
