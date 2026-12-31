package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAShortGraphQLReadWaitsForOneWindowQuery(t *testing.T) {
	for _, queries := range []int{17, 22, 55} {
		t.Run(fmt.Sprint(queries), func(t *testing.T) {
			gate := newGraphQLSlotRig(t, false)
			windowDone := make(chan error, 1)
			go func() {
				for range queries {
					if err := gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }"); err != nil {
						windowDone <- err
						return
					}
				}
				windowDone <- nil
			}()
			testwait.Receive(t, "the window query arriving at GitHub", gate.windowArrived)
			asked := gate.clock.Now()
			shortDone := gate.shortQuery(gate.ctx)
			gate.awaitQueue(t)
			gate.release()
			arrived := testwait.Receive(t, "the short read arriving at GitHub", gate.shortArrived)
			if err := testwait.Receive(t, "the short read ending", shortDone); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the window finishing its queries", windowDone); err != nil {
				t.Fatal(err)
			}
			if took := arrived.Sub(asked); took != windowSlotQueryTime || took >= 30*time.Second {
				t.Fatalf("the short read waited %s behind a %d-query pass, want one query's %s, under 30s", took, queries, windowSlotQueryTime)
			}
			t.Logf("the short read waited %s behind %d window queries", arrived.Sub(asked), queries)
		})
	}
}

func TestATargetedGraphQLReadFinishesWhileABulkReadIsStalled(t *testing.T) {
	gate := newGraphQLSlotRig(t, false)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.queryLane(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }", GraphQLBulk)
	}()
	testwait.Receive(t, "the bulk query reaching GitHub", gate.windowArrived)
	asked := gate.clock.Now()
	targetedDone := gate.shortQuery(gate.ctx)
	arrived, queued := gate.nextShort(t)
	if queued {
		t.Fatal("a targeted query queued behind a stalled bulk query on the same installation")
	}
	if wait := arrived.Sub(asked); wait != 0 {
		t.Fatalf("the targeted read waited %s for a bulk read that was still stalled, want zero", wait)
	}
	if err := testwait.Receive(t, "the targeted read finishing while the bulk query is stalled", targetedDone); err != nil {
		t.Fatal(err)
	}
	nextBulk := make(chan error, 1)
	go func() {
		nextBulk <- gate.queryLane(gate.ctx, gate.short, gate.shortToken, "query Short { viewer { login } }", GraphQLBulk)
	}()
	gate.awaitQueue(t)
	gate.release()
	if err := testwait.Receive(t, "the first bulk query ending", windowDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the next bulk query ending", nextBulk); err != nil {
		t.Fatal(err)
	}
}

const takeSlotFrame = "store.(*Pool).TakeGraphQLSlot("

func TestGraphQLWaitersOnOneInstallationDoNotFillItsLanePool(t *testing.T) {
	gate := newGraphQLSlotRig(t, false)
	otherToken, err := gate.short.Token(gate.ctx, 8)
	if err != nil {
		t.Fatal(err)
	}
	holder := make(chan error, 1)
	go func() {
		holder <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the first installation's holder reaching GitHub", gate.windowArrived)
	aCtx, stopA := context.WithCancel(gate.ctx)
	defer stopA()
	first := gate.shortQuery(aCtx)
	gate.awaitQueue(t)
	second := gate.shortQuery(aCtx)

	queuedInPostgres := func() (waiting int) {
		if err := gate.pool.QueryRow(gate.ctx, `select count(*) from pg_locks
			where not granted and locktype = 'advisory'
			and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}
	testwait.Until(t, "the second A reader to wait at this process's guard, or to queue in Postgres", func() (int, bool) {
		waiting := queuedInPostgres()
		return waiting, waiting == 2 || slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
			header, stack, _ := strings.Cut(trace, "\n")
			frame, _, _ := strings.Cut(stack, "\n")
			return strings.Contains(header, "[select") && strings.Contains(frame, takeSlotFrame)
		})
	})
	waiting := queuedInPostgres()
	bCtx, stopB := context.WithTimeout(gate.ctx, 2*time.Second)
	defer stopB()
	if err := gate.query(bCtx, gate.short, otherToken, "query Short { viewer { login } }"); err != nil {
		t.Errorf("installation B could not reach GitHub while %d A reads occupied Postgres: %v", waiting, err)
	}
	if waiting != 1 {
		t.Errorf("installation A occupied %d connections while queued, want one", waiting)
	}
	stopA()
	for _, done := range []<-chan error{first, second} {
		if err := testwait.Receive(t, "a canceled waiter ending", done); !errors.Is(err, context.Canceled) {
			t.Errorf("cancel installation A's waiting reader: %v", err)
		}
	}
	gate.release()
	if err := testwait.Receive(t, "the holder ending", holder); err != nil {
		t.Fatal(err)
	}
}

func TestReadForThirdInstallationDoesNotWaitForOtherInstallations(t *testing.T) {
	for _, lane := range []GraphQLLane{GraphQLTargeted, GraphQLBulk} {
		t.Run(fmt.Sprintf("bulk=%t", bool(lane)), func(t *testing.T) {
			ctx := testwait.Context(t)
			a, b, finish := holdInstallations(t, ctx, lane, 2, nil)
			for _, row := range []struct {
				process string
				client  *Client
			}{{"a second process", b}, {"the process holding both other installations' queries", a}} {
				token, err := row.client.Token(ctx, 9)
				if err != nil {
					t.Fatal(err)
				}
				short, cancel := context.WithTimeout(ctx, 3*time.Second)
				_, status, _, times, err := row.client.GraphQLTimed(short, token, "query Other { viewer { login } }", nil, lane)
				cancel()
				if err != nil || status != http.StatusOK || !times.Sent {
					t.Errorf("installation 9 on %s: GitHub status %d, sent %t, slot wait %s, err %v", row.process, status, times.Sent, times.Wait, err)
				} else {
					t.Logf("installation 9 reached GitHub from %s after slot wait %s", row.process, times.Wait)
				}
			}
			finish()
		})
	}
}

func awaitFullLane[A any](t *testing.T, logs *logtest.Buffer, call string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "it waited for a connection of its full lane", call, answered, func() (string, bool) {
		logged := logs.String()
		return logged, strings.Contains(logged, "dispatch: GitHub GraphQL lane is full") &&
			len(goroutinetest.ParkedIn("select", "pgxpool.(*Pool).Acquire(", takeSlotFrame)) > 0
	})
}

func TestFullGraphQLLaneReportsOnlyTheWaitingInstallation(t *testing.T) {
	for _, row := range []struct {
		lane GraphQLLane
		name string
	}{{GraphQLTargeted, "targeted"}, {GraphQLBulk, "bulk"}} {
		t.Run(row.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
			registry := metrics.New()
			ctx := testwait.Context(t)
			client, _, finish := holdInstallations(t, ctx, row.lane, 4, registry)
			token, err := client.Token(ctx, 11)
			if err != nil {
				t.Fatal(err)
			}
			fake := clocktest.New(time.Now())
			short, cancel := fake.WithTimeout(ctx, time.Hour)
			defer cancel()
			type answer struct {
				sent bool
				err  error
			}
			answered := make(chan answer, 1)
			go func() {
				_, _, _, times, err := client.GraphQLTimed(short, token, "query Other { viewer { login } }", nil, row.lane)
				answered <- answer{times.Sent, err}
			}()
			awaitFullLane(t, &logs, "the fifth installation's read", answered)
			fake.Advance(time.Hour)
			if got := testwait.Receive(t, "the read ending at its deadline", answered); !errors.Is(got.err, context.DeadlineExceeded) || got.sent {
				t.Fatalf("fifth installation: sent=%t, error=%v; want a local wait ending at the deadline", got.sent, got.err)
			}
			finish()
			if _, status, _, _, err := client.GraphQLTimed(ctx, token, "query Other { viewer { login } }", nil, row.lane); err != nil || status != http.StatusOK {
				t.Fatalf("fifth installation after release: status %d, error %v", status, err)
			}
			var full []map[string]any
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == "dispatch: GitHub GraphQL lane is full" {
					full = append(full, line)
				}
			}
			if len(full) != 1 || full[0]["lane"] != row.name || full[0]["installation"] != float64(11) ||
				fmt.Sprint(full[0]["holding_installations"]) != "[7 8 9 10]" {
				t.Errorf("lane wait logs %v; want one %s event for installation 11 held by 7, 8, 9 and 10", full, row.name)
			}
			scrape := httptest.NewRecorder()
			registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			want := fmt.Sprintf("envoy_dispatch_github_graphql_pool_waits_total{lane=%q} 1\n", row.name)
			if !strings.Contains(scrape.Body.String(), want) {
				t.Errorf("metrics did not report %q: %s", want, scrape.Body)
			}
		})
	}
}

func TestFullGraphQLLaneReportsWhileOneHolderIsUnlocking(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	registry := metrics.New()
	gate := storetest.NewStatementGate()
	database := storetest.TracedStore(t, storetest.Open(t), gate)
	pool := database.Pool
	pool.RegisterGitHubGraphQLMetrics(registry)
	ctx := testwait.Context(t)

	var releaseFourth func()
	for _, installation := range []int64{7, 8, 9, 10} {
		release, err := pool.TakeGraphQLSlot(ctx, installation, false)
		if err != nil {
			t.Fatal(err)
		}
		releaseOnce := sync.OnceFunc(release)
		t.Cleanup(releaseOnce)
		releaseFourth = releaseOnce
	}
	unlocking, resume := make(chan struct{}), make(chan struct{})
	resumeUnlock := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(resumeUnlock)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.HasPrefix(data.SQL, "select pg_advisory_unlock(")
	}, func(context.Context, *pgx.Conn) {
		close(unlocking)
		<-resume
	})
	released := make(chan struct{})
	go func() {
		releaseFourth()
		close(released)
	}()
	testwait.Receive(t, "the fourth connection waiting to send its unlock", unlocking)

	fake := clocktest.New(time.Now())
	short, cancel := fake.WithTimeout(ctx, time.Hour)
	defer cancel()
	taken := make(chan error, 1)
	go func() {
		release, err := pool.TakeGraphQLSlot(short, 11, false)
		if release != nil {
			release()
		}
		taken <- err
	}()
	awaitFullLane(t, &logs, "the fifth installation's take while the fourth connection is unlocking", taken)
	fake.Advance(time.Hour)
	if err := testwait.Receive(t, "the take ending at its deadline", taken); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fifth installation while the fourth connection is unlocking: %v; want a local wait", err)
	}
	resumeUnlock()
	testwait.Receive(t, "the fourth connection returning to the lane pool", released)
	if release, err := pool.TakeGraphQLSlot(ctx, 11, false); err != nil {
		t.Fatalf("fifth installation after the unlock: %v", err)
	} else {
		release()
	}

	var full []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch: GitHub GraphQL lane is full" {
			full = append(full, line)
		}
	}
	if len(full) != 1 || full[0]["lane"] != "targeted" || full[0]["installation"] != float64(11) ||
		fmt.Sprint(full[0]["holding_installations"]) != "[7 8 9]" {
		t.Errorf("lane wait logs %v; want one targeted wait for installation 11 with tracked holders 7, 8 and 9", full)
	}
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := "envoy_dispatch_github_graphql_pool_waits_total{lane=\"targeted\"} 1\n"; !strings.Contains(scrape.Body.String(), want) {
		t.Errorf("metrics did not report %q: %s", want, scrape.Body)
	}
}

func holdInstallations(t *testing.T, ctx context.Context, lane GraphQLLane, count int, registry *metrics.Registry) (*Client, *Client, func()) {
	t.Helper()
	fake := &limitGitHub{installationID: 7}
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	held := make(chan struct{}, count)
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			fake.serve(w, r)
			return
		}
		var request struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if strings.HasPrefix(request.Query, "query Hold") {
			held <- struct{}{}
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"dispatch"}}}`)
	}})
	database, a, b := twoProcesses(t, fake)
	t.Cleanup(release)
	if registry != nil {
		database.Pool.RegisterGitHubGraphQLMetrics(registry)
	}
	done := make(chan error, count)
	for i := range count {
		token, err := a.Token(ctx, int64(7+i))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _, _, _, err := a.GraphQLTimed(ctx, token, "query Hold { viewer { login } }", nil, lane)
			done <- err
		}()
		select {
		case <-held:
		case err := <-done:
			t.Fatalf("holding installation %d did not reach GitHub: %v", 7+i, err)
		case <-ctx.Done():
			t.Fatalf("holding installation %d did not reach GitHub before the test's deadline", 7+i)
		}
	}
	return a, b, func() {
		release()
		for range count {
			if err := testwait.Receive(t, "a held query ending", done); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestGraphQLSlotFailureIsReportedWithoutCountingASend(t *testing.T) {
	fake := startLimitGitHub(t)
	client := fake.newClient(t, WithLimits(&failedGraphQLSlot{}))
	token, err := client.Token(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	// Count the GraphQL attempt, not the token mint.
	ctx, attempt := githubreads.Begin(t.Context(), githubreads.CIReconcile)
	_, _, _, times, err := client.GraphQLTimed(ctx, token, "query { viewer { login } }", nil, GraphQLBulk)
	if !errors.Is(err, context.DeadlineExceeded) || times.Sent || fake.count("POST /graphql") != 0 {
		t.Fatalf("want a slot deadline without an HTTP request; sent %t, error %v", times.Sent, err)
	}
	if sent, failed, cause := attempt.Outcome(); sent || !failed || !strings.Contains(cause, "wait for installation 7's GraphQL slot") {
		t.Fatalf("attempt sent=%t failed=%t cause=%q; want the local slot error and no send", sent, failed, cause)
	}
}

type failedGraphQLSlot struct{ holdingLimits }

func (*failedGraphQLSlot) TakeGraphQLSlot(context.Context, int64, bool) (func(), error) {
	return nil, context.DeadlineExceeded
}

func TestAQueuedGraphQLReadSeesTheSecondaryLimitThatTheSlotHolderRecorded(t *testing.T) {
	gate := newGraphQLSlotRig(t, true)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the first query holding the installation slot", gate.windowArrived)
	shortDone := gate.shortQuery(gate.ctx)
	gate.awaitQueue(t)
	gate.release()
	if limit, ok := AsRateLimit(testwait.Receive(t, "the first query's secondary limit", windowDone)); !ok || limit.Held || limit.Status != http.StatusOK {
		t.Errorf("the first query got %v, want GitHub's HTTP 200 limit", limit)
	}
	if limit, ok := AsRateLimit(testwait.Receive(t, "the queued read seeing the recorded cooldown", shortDone)); !ok || !limit.Held {
		t.Errorf("the queued query got %v, want a held limit", limit)
	}
	select {
	case <-gate.shortArrived:
		t.Fatal("the queued query reached GitHub after the holder recorded a secondary limit")
	default:
	}
}

func TestAQueuedGraphQLReadRechecksTheAppCooldown(t *testing.T) {
	gate := newGraphQLSlotRig(t, false)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the first query holding the installation slot", gate.windowArrived)
	shortDone := gate.shortQuery(gate.ctx)
	gate.awaitQueue(t)
	// Another installation met a secondary limit. The wait on this installation's
	// GraphQL scope must be checked again. Its ordinary REST scope remains free.
	if _, err := ratelimit.New(gate.pool).Record(gate.ctx, GraphQLScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatal(err)
	}
	gate.release()
	if err := testwait.Receive(t, "the first query ending", windowDone); err != nil {
		t.Fatal(err)
	}
	if limit, ok := AsRateLimit(testwait.Receive(t, "the queued read seeing the App cooldown", shortDone)); !ok || !limit.Held || limit.Scope != GraphQLScope {
		t.Errorf("the queued query got %v, want the App's held GraphQL limit", limit)
	}
	select {
	case <-gate.shortArrived:
		t.Fatal("the queued query reached GitHub after the App-wide GraphQL cooldown was recorded")
	default:
	}
}

func TestCancelingAnInstallationSlotWaitDoesNotReleaseTheHolder(t *testing.T) {
	gate := newGraphQLSlotRig(t, false)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the window taking the installation slot", gate.windowArrived)
	ctx, cancel := context.WithCancel(gate.ctx)
	defer cancel()
	shortDone := gate.shortQuery(ctx)
	gate.awaitQueue(t)
	cancel()
	if err := testwait.Receive(t, "the canceled slot waiter ending", shortDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter: %v", err)
	}
	nextDone := gate.shortQuery(gate.ctx)
	gate.awaitQueue(t)
	gate.release()
	if err := testwait.Receive(t, "the window query ending", windowDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the next reader taking the released slot", nextDone); err != nil {
		t.Fatal(err)
	}
}

func TestGraphQLSlotReturnsWhenTheHTTPTransportFails(t *testing.T) {
	for _, panicTransport := range []bool{false, true} {
		t.Run(fmt.Sprintf("panic=%t", panicTransport), func(t *testing.T) {
			gate := newGraphQLSlotRig(t, false)
			failure := errors.New("the HTTP transport failed")
			gate.window.http = &http.Client{Transport: slotRoundTripper(func(*http.Request) (*http.Response, error) {
				gate.slotHolderPID(t)
				if panicTransport {
					panic(failure)
				}
				return nil, failure
			})}
			var panicValue any
			var err error
			func() {
				defer func() { panicValue = recover() }()
				err = gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
			}()
			if panicTransport {
				if panicValue != failure {
					t.Fatalf("recovered %v, want %v", panicValue, failure)
				}
			} else if !errors.Is(err, failure) {
				t.Fatalf("GraphQL returned %v, want %v", err, failure)
			}
			ctx, cancel := context.WithTimeout(gate.ctx, 5*time.Second)
			defer cancel()
			if err := testwait.Receive(t, "another process taking the released slot", gate.shortQuery(ctx)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGraphQLSlotReturnsWhenItsPostgresSessionEnds(t *testing.T) {
	gate := newGraphQLSlotRig(t, false)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the window holding the slot in an HTTP request", gate.windowArrived)
	holder := gate.slotHolderPID(t)
	var stopped bool
	if err := gate.pool.QueryRow(gate.ctx, `select pg_terminate_backend($1, 5000)`, holder).Scan(&stopped); err != nil || !stopped {
		t.Fatalf("terminate the slot's Postgres session: stopped=%t err=%v", stopped, err)
	}
	ctx, cancel := context.WithTimeout(gate.ctx, 5*time.Second)
	defer cancel()
	if err := testwait.Receive(t, "another process taking the slot of the dropped session", gate.shortQuery(ctx)); err != nil {
		t.Fatal(err)
	}
	gate.release()
	if err := testwait.Receive(t, "the first HTTP request finishing after the session loss", windowDone); err != nil {
		t.Fatal(err)
	}
}

type slotRoundTripper func(*http.Request) (*http.Response, error)

func (f slotRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// slotHolderPID names the one session our fixture is holding, not another test's backend.
func (g *graphQLSlotRig) slotHolderPID(t *testing.T) int32 {
	t.Helper()
	var count int
	var pid int32
	err := g.pool.QueryRow(g.ctx, `select count(*), coalesce(min(l.pid), 0)
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where a.datname = current_database() and a.application_name = 'dispatch-github-graphql-targeted'
		and l.locktype = 'advisory' and l.granted`).Scan(&count, &pid)
	if err != nil || count != 1 || pid == 0 {
		t.Fatalf("targeted slot holders in this fixture: count=%d pid=%d err=%v", count, pid, err)
	}
	return pid
}

const windowSlotQueryTime = 2800 * time.Millisecond

type graphQLSlotRig struct {
	ctx         context.Context
	pool        *store.Pool
	clock       *clocktest.Fake
	window      *Client
	short       *Client
	windowToken string
	shortToken  string

	windowArrived chan struct{}
	shortArrived  chan time.Time
	release       func()
}

func newGraphQLSlotRig(t *testing.T, secondaryLimit bool) *graphQLSlotRig {
	t.Helper()
	gate := &graphQLSlotRig{ctx: testwait.Context(t), clock: clocktest.New(time.Unix(0, 0)),
		windowArrived: make(chan struct{}), shortArrived: make(chan time.Time, 2)}
	unblock := make(chan struct{})
	gate.release = sync.OnceFunc(func() { close(unblock) })
	var windowQueries atomic.Int64
	fake := &limitGitHub{installationID: 7}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			fake.serve(w, r)
			return
		}
		var request struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Query == "query Short { viewer { login } }" {
			gate.shortArrived <- gate.clock.Now()
		} else {
			if windowQueries.Add(1) == 1 {
				close(gate.windowArrived)
				select {
				case <-unblock:
				case <-r.Context().Done():
					return
				}
			}
			gate.clock.Advance(windowSlotQueryTime)
			if secondaryLimit {
				w.Header().Set("Retry-After", "60")
				_, _ = fmt.Fprint(w, `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`)
				return
			}
		}
		_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"dispatch"}}}`)
	}})
	database, a, b := twoProcesses(t, fake, WithRateLimitClock(gate.clock))
	t.Cleanup(gate.release)
	gate.pool, gate.window, gate.short = database.Pool, a, b
	var err error
	gate.windowToken, err = a.Token(gate.ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	gate.shortToken, err = b.Token(gate.ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if gate.windowToken == gate.shortToken {
		t.Fatal("the two processes must use distinct tokens for the same installation")
	}
	return gate
}

func (g *graphQLSlotRig) query(ctx context.Context, client *Client, token, query string) error {
	return g.queryLane(ctx, client, token, query, GraphQLTargeted)
}

func (g *graphQLSlotRig) queryLane(ctx context.Context, client *Client, token, query string, lane GraphQLLane) error {
	_, status, header, _, err := client.GraphQLTimed(ctx, token, query, nil, lane)
	if err != nil {
		return err
	}
	return CheckResponse(status, header, nil)
}

func (g *graphQLSlotRig) shortQuery(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- g.query(ctx, g.short, g.shortToken, "query Short { viewer { login } }") }()
	return done
}

// awaitQueue distinguishes a request waiting in Postgres from one already sent to GitHub.
func (g *graphQLSlotRig) awaitQueue(t *testing.T) {
	t.Helper()
	if _, queued := g.nextShort(t); !queued {
		t.Fatal("a read using the same lane reached GitHub while the holder was still in flight")
	}
}

func (g *graphQLSlotRig) nextShort(t *testing.T) (time.Time, bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case at := <-g.shortArrived:
			return at, false
		default:
		}
		var queued bool
		err := g.pool.QueryRow(g.ctx, `select exists (select from pg_locks
			where not granted and locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()))`).Scan(&queued)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			return time.Time{}, true
		}
		select {
		case at := <-g.shortArrived:
			return at, false
		case <-tick.C:
		case <-g.ctx.Done():
			t.Fatal("the short read neither queued on the installation nor reached GitHub")
		}
	}
}
