//go:build testhooks

package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRetainedWaitReaderSeparatesEmptyFromUnavailable(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body string
		supports   bool
		bound      bool
		want       string
	}{
		{"standing", `{"key":"DSP-4","waits":[{"id":"retained-17","attempt":3}]}`, true, true, "retained-17"},
		{"empty", `{"key":"DSP-4"}`, true, true, ""},
		{"old daemon", `{"key":"DSP-4"}`, false, true, ""},
		{"wrong issue", `{"key":"DSP-5"}`, true, true, ""},
		{"unbound", `{"key":"DSP-4"}`, true, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			called := make(chan struct{}, 1)
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called <- struct{}{}
				if r.Method != http.MethodGet || r.URL.Path != "/legion/v1/issues/DSP-4/record" ||
					r.URL.Query().Get("view") != "retained-waits" || r.Header.Get("Authorization") != "Bearer example-reader" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if test.supports {
					w.Header().Set("Legion-State-View", "retained-waits")
				}
				fmt.Fprint(w, test.body)
			}))
			defer daemon.Close()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "DSP"), []byte("example-reader\n"), 0600); err != nil {
				t.Fatal(err)
			}
			reader := StateReaders{TokenDir: dir, URLs: map[string]string{}}
			if test.bound {
				reader.URLs["DSP"] = daemon.URL
			}
			read, err := reader.RetainedWaits(t.Context(), Settings{Project: "DSP", StateURL: daemon.URL}, "DSP-4")
			got := read.Waits
			if test.name == "standing" || test.name == "empty" {
				if err != nil || got == nil {
					t.Fatalf("known waits: %v, %v", got, err)
				}
				if test.want == "" && len(got) != 0 || test.want != "" &&
					(len(got) != 1 || got[0].ID != test.want || got[0].Attempt != 3) {
					t.Fatalf("waits = %v, want %q", got, test.want)
				}
			} else if !errors.Is(err, ErrUnavailable) || got != nil {
				t.Fatalf("unavailable read: %v, %v", got, err)
			}
			if !test.bound && len(called) != 0 {
				t.Fatal("an unbound address received a request")
			}
		})
	}
}

type fakeDaemon struct {
	*httptest.Server
	mu            sync.Mutex
	body          string
	status        int
	reads         int
	delay         time.Duration
	held          chan struct{}
	refusals      int
	refusalStatus int
	stall         func()
	lag           func()
}

const refusalBody = `{"error":"the daemon is restarting"}`

func newFakeDaemon(t *testing.T, body string) *fakeDaemon {
	t.Helper()
	daemon := &fakeDaemon{body: body, status: http.StatusOK}
	daemon.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != StatePath {
			http.NotFound(w, r)
			return
		}
		daemon.mu.Lock()
		body, status, delay, held, stall, lag := daemon.body, daemon.status, daemon.delay, daemon.held, daemon.stall, daemon.lag
		if daemon.refusals > 0 {
			daemon.refusals--
			body, status = refusalBody, daemon.refusalStatus
		}
		daemon.reads++
		daemon.lag = nil
		daemon.mu.Unlock()
		if lag != nil {
			lag()
		}
		if stall != nil {
			stall()
			panic(http.ErrAbortHandler)
		}
		if held != nil {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	daemon.Config.SetKeepAlivesEnabled(false)
	daemon.Start()
	t.Cleanup(daemon.Close)
	return daemon
}

func (d *fakeDaemon) serves(body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.body, d.status = body, http.StatusOK
}

func (d *fakeDaemon) refuses(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.body, d.status = refusalBody, status
}

func (d *fakeDaemon) refusesFor(reads, status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refusals, d.refusalStatus = reads, status
}

func (d *fakeDaemon) served() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

func (d *fakeDaemon) awaitServed(t *testing.T, what string, n int) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		served := d.served()
		return served, served >= n
	})
}

func (d *fakeDaemon) slows(delay time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.delay = delay
}

func (d *fakeDaemon) stalls(stall func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stall = stall
}

func (d *fakeDaemon) lagsNext(lag func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lag = lag
}

func (d *fakeDaemon) holds(t *testing.T) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	d.mu.Lock()
	d.held = gate
	d.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return release
}

func stateOf(phase, role string) string {
	return fmt.Sprintf(`{"daemon":{"project":"INFRA","stateSeq":1,"stateId":%q},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{"INFRA-1":{"key":"INFRA-1","phase":%q,"status":"doing",
		"slot":{"index":0,"admittedAt":"2026-11-03T10:00:00Z"},
		"workers":{%q:{"claim":{"session":"s-1","state":"working"},"rounds":1}}}}}`, rigStateID, phase, role)
}

const settingsObserved = `/settings={"dispatch_url": "http://dispatch.internal.example"}`

func configured(t *testing.T, daemonURL string) (*store.Store, Settings) {
	t.Helper()
	database := storetest.Open(t)
	seedLegionProject(t, database, "INFRA", daemonURL)
	return database, Settings{Project: "INFRA", StateURL: daemonURL}
}

func announcements(t *testing.T, database *store.Store, project string) func(what string) {
	t.Helper()
	listener, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection to listen on: %v", err)
	}
	t.Cleanup(listener.Release)
	if _, err := listener.Exec(t.Context(), "listen "+StateChannel); err != nil {
		t.Fatalf("listen on %s: %v", StateChannel, err)
	}
	var last int64
	return func(what string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		notification, err := listener.Conn().WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("%s: no announcement on %s within 10s (%v): an open board would never hear it", what, StateChannel, err)
		}
		number, err := strconv.ParseInt(notification.Payload, 10, 64)
		if err != nil || number <= last {
			t.Errorf("%s: announced %q, want the number of a new row, above %d", what, notification.Payload, last)
		}
		last = number
		if projects, every, err := ProjectsOfSignals(ctx, database.Pool, []string{notification.Payload}); err != nil || every || !slices.Equal(projects, []string{project}) {
			t.Errorf("%s: the announced number %q stands for %v, every project %t (%v), want the project %s alone", what, notification.Payload, projects, every, err, project)
		}
	}
}

func readDaemon(t *testing.T, database *store.Store, setting Settings) {
	t.Helper()
	if err := ReadWhole(t.Context(), database.Pool, setting, ReadReasonStart); err != nil {
		t.Fatalf("read the daemon of %s whole: %v", setting.Project, err)
	}
}

func observations(t *testing.T, database *store.Store, project string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select issue_key, field, value::text from legion_observations where project = $1 order by observed_at, field
	`, project)
	if err != nil {
		t.Fatalf("read the observations: %v", err)
	}
	defer rows.Close()
	var listed []string
	for rows.Next() {
		var issue, field, value string
		if err := rows.Scan(&issue, &field, &value); err != nil {
			t.Fatalf("scan an observation: %v", err)
		}
		listed = append(listed, issue+"/"+field+"="+value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the observations: %v", err)
	}
	return listed
}

func TestAChangedValueWritesOneRowAndAnUnchangedValueWritesNone(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)

	readDaemon(t, database, setting)
	first := observations(t, database, "INFRA")
	want := []string{
		`INFRA-1/claim.planner="working"`,
		`INFRA-1/phase="planning"`,
		settingsObserved,
		`INFRA-1/slot=0`,
	}
	if !slices.Equal(first, want) {
		t.Fatalf("the first read wrote %v, want %v: a field the issue carries none of writes no first row", first, want)
	}

	readDaemon(t, database, setting)
	if again := observations(t, database, "INFRA"); len(again) != len(first) {
		t.Fatalf("a read of an unchanged state wrote %d more rows: %v", len(again)-len(first), again)
	}

	daemon.serves(stateOf("implementing", "implementer"))
	readDaemon(t, database, setting)
	moved := observations(t, database, "INFRA")[len(first):]
	wantMoved := []string{
		`INFRA-1/claim.implementer="working"`,
		`INFRA-1/claim.planner=null`,
		`INFRA-1/phase="implementing"`,
	}
	if !slices.Equal(moved, wantMoved) {
		t.Errorf("the third read wrote %v, want %v", moved, wantMoved)
	}

	served := readRecords(t, database, "INFRA")
	if len(served) != 3 {
		t.Fatalf("legion_reads = %v, want one row per read", served)
	}
	for index, row := range served {
		requireWholeRead(t, row, ReadReasonStart, true)
		if row.error != nil || row.bytes == 0 {
			t.Errorf("read %d = %s, want a successful read with its bytes", index, row)
		}
	}
	if current := cursorOf(t, database, "INFRA"); current.readOwed {
		t.Errorf("the cursor after three good reads = %+v, want no read owed", current)
	}
	requireLastSeq(t, database, "INFRA", 1)
}

func TestAFailedReadRecordsTheFailureAndLeavesTheObservationsAlone(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)

	readDaemon(t, database, setting)
	good := observations(t, database, "INFRA")
	if len(good) == 0 {
		t.Fatal("the first read wrote nothing")
	}

	daemon.refuses(http.StatusServiceUnavailable)
	readDaemon(t, database, setting)
	daemon.serves(`{"issues": {`)
	readDaemon(t, database, setting)

	if after := observations(t, database, "INFRA"); len(after) != len(good) {
		t.Fatalf("a failed read changed the observations: %v, want the %d the good read left", after, len(good))
	}
	served := readRecords(t, database, "INFRA")
	if len(served) != 3 {
		t.Fatalf("legion_reads = %v, want one row per read, failures included", served)
	}
	for index, row := range served[1:] {
		requireWholeRead(t, row, ReadReasonStart, false)
		if row.error == nil || *row.error == "" {
			t.Errorf("failed read %d = %s, want the failure named", index+1, row)
		}
	}
	if served[2].bytes == 0 {
		t.Errorf("the unparseable read's bytes = 0, want what the daemon sent")
	}
	if current := cursorOf(t, database, "INFRA"); !current.readOwed {
		t.Errorf("the cursor after a failed read = %+v, want the read owed", current)
	}
	requireLastSeq(t, database, "INFRA", 1)
}

func TestAWholeReadOverTheCapRecordsItsSize(t *testing.T) {
	t.Parallel()
	for _, over := range []struct {
		name     string
		size     int
		declared bool
		failure  string
		bytes    int
	}{
		{"with its Content-Length", 70_000_000, true, "the answer of 70000000 bytes is over the 67108864-byte cap", 70_000_000},
		{"chunked", 70_000_000, false, "the answer is over the 67108864-byte cap: it declares no Content-Length, and the read stopped at 67108865 bytes", ResponseLimit + 1},
		{"with a Content-Length past what bytes holds", 3_000_000_000, true, "the answer of 3000000000 bytes is over the 67108864-byte cap", math.MaxInt32},
	} {
		t.Run(over.name, func(t *testing.T) {
			t.Parallel()
			if !over.declared {
				capSizedReads.Lock()
				defer capSizedReads.Unlock()
			}
			daemon, _ := streamedState(t, over.size, over.declared)
			database, setting := configured(t, daemon.URL)

			readDaemon(t, database, setting)

			rows := readRecords(t, database, "INFRA")
			if len(rows) != 1 {
				t.Fatalf("legion_reads = %v, want the one read", rows)
			}
			requireWholeRead(t, rows[0], ReadReasonStart, false)
			if rows[0].error == nil || !strings.Contains(*rows[0].error, over.failure) {
				t.Errorf("the read's row = %s, want its error to name the size and the cap: %q", rows[0], over.failure)
			}
			if rows[0].bytes != over.bytes {
				t.Errorf("the read's bytes = %d, want %d", rows[0].bytes, over.bytes)
			}
		})
	}
}

func TestANULInAStringDoesNotLoseTheRead(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)

	daemon.serves(`{"daemon":{"project":"INFRA","stateSeq":2,"stateId":"` + rigStateID + `"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{"INFRA-1":{"key":"INFRA-1","phase":"awaiting_person",
		"slot":{"index":0},
		"waitingOn":{"kind":"ask","detail":"a\u0000b","path":"c\\u0000d"},
		"workers":{"planner":{"claim":{"state":"working"}}}}}}`)
	readDaemon(t, database, setting)

	served := readRecords(t, database, "INFRA")
	if len(served) != 2 || !served[1].ok || served[1].error != nil {
		t.Fatalf("legion_reads = %v, want the second read stored as a good read", served)
	}
	newest := func(field string, path ...string) string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(t.Context(), `
			select value #>> $2::text[]
			from legion_observations
			where project = 'INFRA' and issue_key = 'INFRA-1' and field = $1
			order by observed_at desc
			limit 1
		`, field, append([]string{}, path...)).Scan(&value); err != nil {
			t.Fatalf("read the newest %s: %v", field, err)
		}
		return value
	}
	if phase := newest(FieldPhase); phase != PhaseAwaitingPerson {
		t.Errorf("the newest phase = %q, want %q: the read's other observations are stored beside the NUL", phase, PhaseAwaitingPerson)
	}
	if detail := newest(FieldWaitingOn, "detail"); detail != "a\uFFFDb" {
		t.Errorf("the wait's detail = %q, want the NUL stored as U+FFFD", detail)
	}
	if path := newest(FieldWaitingOn, "path"); path != `c\u0000d` {
		t.Errorf("the wait's path = %q, want the escaped backslash's text as the daemon sent it", path)
	}
}

func TestAReadOfADaemonNoSettingNamesRecordsNothing(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)

	readDaemon(t, database, setting)
	before := observations(t, database, "INFRA")

	daemon.serves(stateOf("implementing", "implementer"))
	deleted, err := DeleteSettings(t.Context(), database.Pool, "INFRA")
	if err != nil || !deleted {
		t.Fatalf("delete the setting: deleted=%v err=%v", deleted, err)
	}
	readDaemon(t, database, setting)
	other := newFakeDaemon(t, stateOf("testing", "tester"))
	seedLegionProject(t, database, "INFRA", other.URL)
	readDaemon(t, database, setting)

	if after := observations(t, database, "INFRA"); !slices.Equal(after, before) {
		t.Errorf("observations = %v, want the %v the configured read left", after, before)
	}
	if rows := readRecords(t, database, "INFRA"); len(rows) != 1 {
		t.Errorf("legion_reads = %v, want the one read made while the setting named the daemon", rows)
	}
}

func underTheIntakesHold(t *testing.T, pool *store.Pool) context.Context {
	t.Helper()
	fence, err := duty.AdvanceGeneration(t.Context(), pool, "delivery-intake-legion-state-events")
	if err != nil {
		t.Fatalf("advance the intake's hold: %v", err)
	}
	handling, end := duty.WithFence(t.Context(), fence)
	t.Cleanup(end)
	return handling
}

// The start of a whole read that a former holder of the intake's hold records late leaves the
// sequences its successor's cursor skipped, and the successor's start empties them.
func TestAReadStartOfAnIntakeThatLostItsHoldWritesNothing(t *testing.T) {
	t.Parallel()
	database, setting := configured(t, newFakeDaemon(t, stateOf("planning", "planner")).URL)
	pool := database.Pool
	former, successor := underTheIntakesHold(t, pool), underTheIntakesHold(t, pool)
	if _, err := pool.Exec(t.Context(), `
		insert into legion_event_cursors (project, state_url, skipped_state_ids, skipped_seqs) values ($1, '', '{skipped}', '{4}')
		on conflict (project) do update set skipped_state_ids = excluded.skipped_state_ids, skipped_seqs = excluded.skipped_seqs`, setting.Project); err != nil {
		t.Fatal(err)
	}
	skipped := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), `select cardinality(skipped_seqs) from legion_event_cursors where project = $1`, setting.Project).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := writeReadStart(former, pool, setting.Project, time.Now()); !errors.Is(err, duty.ErrFenced) {
		t.Errorf("the former holder's read start answered %v, want %v", err, duty.ErrFenced)
	}
	if n := skipped(); n != 1 {
		t.Errorf("the cursor holds %d skipped sequences after the former holder's read start, want 1", n)
	}
	if err := writeReadStart(successor, pool, setting.Project, time.Now()); err != nil {
		t.Fatalf("the successor's read start: %v", err)
	}
	if n := skipped(); n != 0 {
		t.Errorf("the cursor holds %d skipped sequences after the successor's read start, want none", n)
	}
}

func TestAWholeReadOfAnIntakeThatLostItsHoldRecordsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	pool := database.Pool
	previous, previousHandling := NewIntake(nil, pool, nil, nil, StateReaders{}), underTheIntakesHold(t, pool)
	oldRead := fetchWhole(ctx, setting, StateReaders{}, time.Now(), time.Now)
	if oldRead.failure != nil {
		t.Fatalf("fetch the former holder's read: %v", oldRead.failure)
	}
	successor, successorHandling := NewIntake(nil, pool, nil, nil, StateReaders{}), underTheIntakesHold(t, pool)
	daemon.serves(daemonState("INFRA", 10, planning("INFRA")))
	newRead := fetchWhole(ctx, setting, StateReaders{}, time.Now(), time.Now)
	owed := readOf(setting, ReadReasonStart)
	if recorded, err := successor.finishWhole(successorHandling, owed, newRead); err != nil || recorded == nil || recorded.failure != nil {
		t.Fatalf("record the successor's read: %+v, %v", recorded, err)
	}
	requireLastSeq(t, database, "INFRA", 10)
	before := observations(t, database, "INFRA")

	if recorded, err := previous.finishWhole(previousHandling, owed, oldRead); recorded != nil || !errors.Is(err, duty.ErrFenced) {
		t.Errorf("record the former holder's read: %+v, %v; want %v", recorded, err, duty.ErrFenced)
	}
	if cause := context.Cause(previousHandling); !errors.Is(cause, duty.ErrFenced) {
		t.Errorf("the former holder's handling goes on after its refused record (cause %v), want it ended by %v", cause, duty.ErrFenced)
	}
	if after := observations(t, database, "INFRA"); !slices.Equal(after, before) {
		t.Errorf("observations after the former holder wrote = %v, want %v", after, before)
	}
	if rows := readRecords(t, database, "INFRA"); len(rows) != 1 {
		t.Errorf("legion_reads = %v, want only the successor's read", rows)
	}
	requireLastSeq(t, database, "INFRA", 10)
}

func TestAnIntakeThatLostItsHoldRecordsNoOwedRead(t *testing.T) {
	t.Parallel()
	const handedBack = "legion intake: the intake stopped before a state message was applied; handing it back"
	const (
		batchWrite = iota
		crowdedWrite
		refusedWrite
	)
	type owed struct {
		reasons string
		holder  int64
		holds   int
	}
	for _, tc := range []struct {
		name  string
		write int
		holds int
	}{
		{"the batch of a message its successor holds", batchWrite, 2},
		{"the batch of a holder at its hand-back limit", batchWrite, stateMaxHolds},
		{"the first message past the cap during a whole read", crowdedWrite, 2},
		{"the read a refused message owes", refusedWrite, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newIntakeRig(t)
			pool := rig.database.Pool
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			gate := storetest.NewStatementGate()
			traced := storetest.Traced(t, pool, gate, nil)
			rig.startWith(func(in *Intake) { in.pool = traced })
			rig.awaitWholeReads(1)
			rig.drained("INFRA")

			messageSeq := 11
			var finishRead func()
			if tc.write == crowdedWrite {
				rig.clock.advance(ReadRetryAfter + time.Second)
				finishRead = daemon.holds(t)
				daemon.serves(daemonState("INFRA", 30, inPhase("implementing")))
				rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
				daemon.awaitServed(t, "the former holder's whole read to be in flight", 2)
				letCrowdedRun := rig.holdRunner(crowdedKey("INFRA"))
				for seq := 13; seq <= 27; seq++ {
					rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
				}
				awaitWaiting(t, rig, "INFRA", stateMaxWaiting)
				letCrowdedRun()
				messageSeq = 31
			}
			streamSeq := int64(rig.lastStreamSeq() + 1)

			type pausedWrite struct {
				handling context.Context
				txStatus byte
			}
			paused := make(chan pausedWrite, 1)
			released := make(chan struct{})
			letWriteRun := sync.OnceFunc(func() { close(released) })
			t.Cleanup(letWriteRun)
			pause := func(ctx context.Context, conn *pgx.Conn) {
				paused <- pausedWrite{ctx, conn.PgConn().TxStatus()}
				select {
				case <-released:
				case <-ctx.Done():
				}
			}
			beforeBegin := func(query pgx.TraceQueryStartData) bool { return query.SQL == "begin" }
			if tc.write == refusedWrite {
				gate.Arm(beforeBegin, func(context.Context, *pgx.Conn) {
					gate.Arm(beforeBegin, pause)
				})
			} else {
				gate.Arm(beforeBegin, pause)
			}
			changes := moved("phase", "implementing")
			if tc.write == refusedWrite {
				changes = moved("waitingOn", json.RawMessage(`{"kind":"ask","detail":"\ud800"}`))
			}
			rig.publish("INFRA", change(messageSeq, "INFRA-1", changes))
			stopped := testwait.Receive(t, "the former holder to reach the write's boundary", paused)
			if stopped.txStatus != 'I' {
				t.Fatalf("the write's boundary has transaction status %q, want idle with no generation share lock", stopped.txStatus)
			}
			if tc.write == refusedWrite {
				if err := testwait.Receive(t, "the message's batch to finish rolling back", gate.RolledBack()); err != nil {
					t.Fatalf("roll the message's batch back before the standalone write: %v", err)
				}
			}
			if tc.write == crowdedWrite && !rig.intake.readsNow("INFRA") {
				t.Fatal("the first message past the cap reached its boundary with no whole read in flight")
			}

			if _, err := duty.AdvanceGeneration(ctx, pool, "delivery-intake-legion-state-events"); err != nil {
				t.Fatalf("advance the intake's generation before the late write: %v", err)
			}
			successor, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = successor.Rollback(context.Background()) })
			var generation int64
			if err := successor.QueryRow(ctx, `
				select generation from duty_lease_generations
				where name = 'delivery-intake-legion-state-events' for share`).Scan(&generation); err != nil {
				t.Fatalf("hold the successor's generation: %v", err)
			}
			kept := owed{ReadReasonGap, streamSeq, tc.holds}
			if tc.write == crowdedWrite {
				kept.reasons, kept.holder = ReadReasonRetry, streamSeq-1
			}
			if _, err := pool.Exec(ctx, `
				update legion_event_cursors
				set read_reasons = $1, read_holder = $2, read_holds = $3, last_read_started_at = $4
				where project = 'INFRA'`,
				[]string{kept.reasons}, kept.holder, kept.holds, rig.clock.Now()); err != nil {
				t.Fatalf("write the successor's cursor: %v", err)
			}
			standing := func() owed {
				t.Helper()
				row := cursorOf(t, rig.database, "INFRA")
				var holder int64
				if row.readHolder != nil {
					holder = *row.readHolder
				}
				return owed{strings.Join(row.readReasons, ","), holder, row.readHolds}
			}
			cursorState := func() string {
				t.Helper()
				var state string
				if err := pool.QueryRow(ctx, `
					select to_jsonb(c)::text from legion_event_cursors c where project = 'INFRA'`).Scan(&state); err != nil {
					t.Fatalf("read every column of the successor's cursor: %v", err)
				}
				return state
			}
			before := cursorState()
			values := currentValues(t, rig.database, "INFRA")
			observed := observations(t, rig.database, "INFRA")
			reads := readRecords(t, rig.database, "INFRA")
			handedMessageBack := func() bool {
				return slices.ContainsFunc(rig.logRecords(handedBack), func(line map[string]any) bool {
					return line["project"] == "INFRA" && line["seq"] == float64(messageSeq)
				})
			}

			letWriteRun()
			testwait.Eventually(t, "the former holder to hand the message back or change its successor's cursor", func() bool {
				return handedMessageBack() || cursorState() != before
			})
			if got := standing(); got != kept {
				t.Errorf("INFRA's owed read after the former holder's late write = %+v, want the successor's %+v", got, kept)
			}
			if after := cursorState(); after != before {
				t.Errorf("the former holder changed its successor's cursor:\n got %s\nwant %s", after, before)
			}
			if after := currentValues(t, rig.database, "INFRA"); !maps.Equal(after, values) {
				t.Errorf("the former holder changed current values to %v, want %v", after, values)
			}
			if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, observed) {
				t.Errorf("the former holder wrote observations %v, want %v", after, observed)
			}
			if after := readRecords(t, rig.database, "INFRA"); len(after) != len(reads) {
				t.Errorf("the former holder left %d read records, want %d", len(after), len(reads))
			}
			if cause := context.Cause(stopped.handling); !errors.Is(cause, duty.ErrFenced) {
				t.Errorf("the former holder's handling ended with %v, want %v", cause, duty.ErrFenced)
			}
			if !handedMessageBack() {
				t.Error("the former holder did not hand the actual state message back to NATS")
			}
			if t.Failed() {
				return
			}

			if tc.write == crowdedWrite {
				daemon.serves(daemonState("INFRA", messageSeq, inPhase("reviewing")))
				finishRead()
				rig.clock.advance(ReadRetryAfter + time.Second)
			}
			if err := successor.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			then := owed{ReadReasonGap, streamSeq, tc.holds + 1}
			switch tc.write {
			case crowdedWrite:
				if !rig.runUntil(func() bool {
					info := rig.consumerInfo()
					return info.AckFloor.Stream >= uint64(streamSeq) && info.NumAckPending == 0 && info.NumPending == 0
				}, 2*ReadRetryAfter) {
					t.Fatalf("the messages returned to NATS were not handled by the later generation: %+v", rig.consumerInfo())
				}
				then = owed{}
				requireLastSeq(t, rig.database, "INFRA", int64(messageSeq))
				if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"reviewing"` {
					t.Errorf("the later generation left INFRA-1's phase at %s, want reviewing", phase)
				}
			case refusedWrite:
				rig.settledHolding(1)
				then.reasons += "," + ReadReasonRefused
				if holds := rig.heldValues(uint64(streamSeq), "handBack"); !slices.Equal(holds, []any{float64(3)}) {
					t.Errorf("the returned message's hand-backs = %v, want its successor's third hand-back", holds)
				}
			case batchWrite:
				if tc.holds == stateMaxHolds {
					rig.settled()
					then.holder, then.holds = 0, 0
				} else {
					rig.settledHolding(1)
				}
				requireLastSeq(t, rig.database, "INFRA", int64(messageSeq))
				if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"implementing"` {
					t.Errorf("the later generation left INFRA-1's phase at %s, want implementing", phase)
				}
			}
			if got := standing(); got != then {
				t.Errorf("INFRA's owed read once the message came back under a new generation = %+v, want %+v", got, then)
			}
			var later int64
			if err := pool.QueryRow(ctx, `
				select generation from duty_lease_generations
				where name = 'delivery-intake-legion-state-events'`).Scan(&later); err != nil {
				t.Fatal(err)
			}
			if later <= generation {
				t.Errorf("the returned message was handled at generation %d, want one after the successor's %d", later, generation)
			}
		})
	}
}

func TestPruneReadsDropsTheReadsPastTheirRetention(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	seedProject(t, database, "LINUX")
	aged := func(project string, age time.Duration) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `
			insert into legion_reads (project, read_at, ok, bytes, kind, reason) values ($1, $2, true, 2048, $3, $4)
		`, project, time.Now().UTC().Add(-age), readKindRead, ReadReasonStart); err != nil {
			t.Fatalf("record a read of %s: %v", project, err)
		}
	}
	for _, age := range []time.Duration{ReadRetention + time.Hour, ReadRetention + time.Minute, ReadRetention - time.Hour} {
		aged("INFRA", age)
	}
	aged("LINUX", 30*24*time.Hour)

	readDaemon(t, database, setting)
	if pruned, err := PruneReads(t.Context(), database.Pool); err != nil || pruned != 2 {
		t.Fatalf("the prune deleted %d (err %v), want INFRA's two reads past the retention", pruned, err)
	}

	if rows := readRecords(t, database, "INFRA"); len(rows) != 2 {
		t.Errorf("INFRA's reads = %v, want the whole read's own and the one inside the retention", rows)
	}
	if rows := readRecords(t, database, "LINUX"); len(rows) != 1 {
		t.Errorf("LINUX's reads = %v, want the one it had, old as it is", rows)
	}

	if pruned, err := PruneReads(t.Context(), database.Pool); err != nil || pruned != 0 {
		t.Errorf("a second prune deleted %d (err %v), want none", pruned, err)
	}
}

// TestPruneReadsKeepsTheNewestReadOfEachReader ages a whole read and batches about different projects. What a newer read already
// tells everyone who sees them goes. The rest stays: the whole read, since no newer read is seen by all, and each batch that is the
// newest for whoever sees its projects alone.
func TestPruneReadsKeepsTheNewestReadOfEachReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedProject(t, database, "LINUX")
	var kept []time.Time
	for index, read := range []struct {
		kind     string
		projects []string
		stays    bool
	}{
		{kind: readKindEvents, projects: []string{"LINUX"}},
		{kind: readKindRead},
		{kind: readKindRead, stays: true},
		{kind: readKindEvents, projects: []string{"LINUX"}},
		{kind: readKindEvents, projects: []string{"INFRA", "LINUX"}},
		{kind: readKindEvents, projects: nil},
		{kind: readKindEvents, projects: []string{"LINUX"}, stays: true},
		{kind: readKindEvents, projects: []string{"INFRA", "LINUX", "VAULT"}},
		{kind: readKindEvents, projects: []string{"INFRA", "VAULT"}, stays: true},
	} {
		at := time.Now().UTC().Add(-ReadRetention - time.Duration(20-index)*time.Hour).Truncate(time.Microsecond)
		if _, err := database.Pool.Exec(t.Context(), insertRead, "LINUX", at, true, nil, 512, read.kind, nil, read.projects, StateChannel); err != nil {
			t.Fatalf("record read %d: %v", index, err)
		}
		if read.stays {
			kept = append(kept, at)
		}
	}
	if _, err := PruneReads(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	rows := readRecords(t, database, "LINUX")
	if !slices.EqualFunc(rows, kept, func(row readRecord, at time.Time) bool { return row.readAt.Equal(at) }) {
		t.Errorf("the prune left %v, want the reads at %v", rows, kept)
	}
}

func TestEachWholeReadIsAnnouncedToTheOpenBoards(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	announced := announcements(t, database, "INFRA")

	readDaemon(t, database, setting)
	announced("a read that moved the observations")

	daemon.refuses(http.StatusServiceUnavailable)
	readDaemon(t, database, setting)
	announced("a read that failed")
}

func TestAReadWhoseObservationsAreRefusedLeavesNoReadSayingItSucceeded(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	good := observations(t, database, "INFRA")

	daemon.serves(fmt.Sprintf(`{"daemon":{"project":"INFRA","stateSeq":2,"stateId":%q},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{"INFRA-1":{"key":"INFRA-1","phase":"awaiting_person","waitingOn":{"kind":"ask","detail":"\ud800"}}}}`, rigStateID))
	readDaemon(t, database, setting)

	reads := readRecords(t, database, "INFRA")
	if len(reads) != 2 || !reads[0].ok || reads[1].ok || reads[1].error == nil || !strings.HasPrefix(*reads[1].error, "record: ") {
		t.Errorf("legion_reads = %v, want the good read and then the refused one as a failed read naming the refusal", reads)
	}
	if after := observations(t, database, "INFRA"); !slices.Equal(after, good) {
		t.Errorf("observations after the refused read = %v, want the good read's %v alone", after, good)
	}
	if current := cursorOf(t, database, "INFRA"); !current.readOwed || current.lastSeq == nil || *current.lastSeq != 1 {
		t.Errorf("the cursor after the refused read is %+v, want the good read's sequence 1 and the read owed", current)
	}
}

func TestTheNewestReadsAnswerTheNewestGoodReadAndKeepAnIssueItDropped(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, `{"daemon":{"project":"INFRA","stateSeq":1,"stateId":"`+rigStateID+`"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","tree":"INFRA-1",
			"workers":{"implementer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"testing","tree":"INFRA-1"}}}`)
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	daemon.serves(`{"daemon":{"project":"INFRA","stateSeq":2,"stateId":"` + rigStateID + `"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{"INFRA-1":{"key":"INFRA-1","phase":"reviewing","tree":"INFRA-1"}},
		"admission":{"cap":2}}`)
	readDaemon(t, database, setting)

	state, err := ReadCurrent(t.Context(), database.Pool, "INFRA")
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}
	var cards []string
	for _, one := range state.Newest {
		cards = append(cards, one.IssueKey+"/"+one.Field+"="+string(one.Value))
	}
	slices.Sort(cards)
	if want := []string{`/admission={"cap": 2}`, settingsObserved, `INFRA-1/phase="reviewing"`, `INFRA-1/tree="INFRA-1"`}; !slices.Equal(cards, want) {
		t.Errorf("the newest observations are %v, want %v: the newest read carries nothing else", cards, want)
	}
	if want := map[string]string{"INFRA-1": "INFRA-1", "INFRA-2": ""}; !maps.Equal(state.Reported, want) {
		t.Errorf("the reported issues are %v, want %v: INFRA-2 left the daemon's state after Dispatch observed its phase, and its tree left with it", state.Reported, want)
	}

	rowsOf := func(query string) []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), query)
		if err != nil {
			t.Fatalf("read %s: %v", query, err)
		}
		listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", query, err)
		}
		return listed
	}
	current := rowsOf(`
		select issue_key || '/' || field || '=' || value::text || '@' || observed_at::text
		from legion_current where project = 'INFRA' order by issue_key, field`)
	history := rowsOf(`
		select issue_key || '/' || field || '=' || value::text || '@' || observed_at::text
		from (
			select distinct on (issue_key, field) issue_key, field, value, observed_at
			from legion_observations where project = 'INFRA'
			order by issue_key, field, observed_at desc
		) newest order by issue_key, field`)
	if !slices.Equal(current, history) {
		t.Errorf("legion_current holds %v, want the newest row of each field of the history, %v", current, history)
	}
}

func TestReportedNamesAnIssuesTreeWhateverOrderItsRowsComeBackIn(t *testing.T) {
	t.Parallel()
	state := func(issue string) string {
		return fmt.Sprintf(`{"daemon":{"project":"INFRA","stateSeq":1,"stateId":%q},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},"issues":{"INFRA-1":%s}}`, rigStateID, issue)
	}
	daemon := newFakeDaemon(t, state(`{"key":"INFRA-1","tree":"INFRA-1"}`))
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	daemon.serves(state(`{"key":"INFRA-1","phase":"planning","tree":"INFRA-1","slot":{"index":0}}`))
	readDaemon(t, database, setting)

	for _, order := range []string{"field", "field desc"} {
		current, err := ReadCurrent(t.Context(), inOrder{db: database.Pool, order: order}, "INFRA")
		if err != nil {
			t.Fatalf("read the current state ordered by %s: %v", order, err)
		}
		if want := map[string]string{"INFRA-1": "INFRA-1"}; !maps.Equal(current.Reported, want) {
			t.Errorf("with the rows ordered by %s, the reported issues are %v, want %v: the tree INFRA-1's own row names",
				order, current.Reported, want)
		}
	}
}

type inOrder struct {
	db    Queryer
	order string
}

func (q inOrder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.db.Query(ctx, "select * from ("+sql+") as unordered order by "+q.order, args...)
}
