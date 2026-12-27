package legion

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.RunEager(func() int { return testnats.Main(m) }))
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

func seedProject(t *testing.T, database *store.Store, project string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
}

func seedLegionProject(t *testing.T, database *store.Store, project, daemonURL string) {
	t.Helper()
	seedProject(t, database, project)
	if _, err := PutSettings(context.Background(), database.Pool, project, daemonURL,
		model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("set the Legion setting of %s: %v", project, err)
	}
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
	return func(what string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		notification, err := listener.Conn().WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("%s: no announcement on %s within 10s (%v): an open board would never hear it", what, StateChannel, err)
		}
		if notification.Payload != project {
			t.Errorf("%s: announced %q, want the project %s", what, notification.Payload, project)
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

func TestPruneReadsDropsTheReadsPastTheirRetention(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	seedProject(t, database, "LINUX")
	aged := func(project, kind string, age time.Duration) {
		t.Helper()
		var reason *string
		if kind == readKindRead {
			r := ReadReasonStart
			reason = &r
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into legion_reads (project, read_at, ok, bytes, kind, reason) values ($1, $2, true, 2048, $3, $4)
		`, project, time.Now().UTC().Add(-age), kind, reason); err != nil {
			t.Fatalf("record a %s of %s: %v", kind, project, err)
		}
	}
	for _, age := range []time.Duration{ReadRetention + time.Hour, ReadRetention + time.Minute, ReadRetention - time.Hour} {
		aged("INFRA", readKindRead, age)
	}
	aged("LINUX", readKindRead, 31*24*time.Hour)
	aged("LINUX", readKindRead, 30*24*time.Hour)
	aged("LINUX", readKindEvents, 10*24*time.Hour)
	aged("LINUX", readKindEvents, time.Hour)

	readDaemon(t, database, setting)
	if pruned, err := PruneReads(t.Context(), database.Pool); err != nil || pruned != 4 {
		t.Fatalf("the prune deleted %d (err %v), want INFRA's two old reads plus LINUX's older read and older event", pruned, err)
	}

	if rows := readRecords(t, database, "INFRA"); len(rows) != 2 {
		t.Errorf("INFRA's reads = %v, want the whole read's own and the one inside the retention", rows)
	}
	linuxRows := readRecords(t, database, "LINUX")
	if len(linuxRows) != 2 || linuxRows[0].kind != readKindRead || linuxRows[1].kind != readKindEvents {
		t.Errorf("LINUX's reads = %v, want its newest old whole read kept beside its newest events row", linuxRows)
	}

	if pruned, err := PruneReads(t.Context(), database.Pool); err != nil || pruned != 0 {
		t.Errorf("a second prune deleted %d (err %v), want none", pruned, err)
	}
}

func TestPruneReadsKeepsTheNewestBatchOfEachSetOfProjects(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedProject(t, database, "LINUX")
	batch := func(age time.Duration, projects []string) time.Time {
		t.Helper()
		at := time.Now().UTC().Add(-age).Truncate(time.Microsecond)
		if _, err := database.Pool.Exec(t.Context(), insertRead, "LINUX", at, true, nil, 512, readKindEvents, nil, projects); err != nil {
			t.Fatalf("record a batch of %v: %v", projects, err)
		}
		return at
	}
	day := 24 * time.Hour
	batch(12*day, []string{"LINUX"})
	want := []time.Time{
		batch(11*day, []string{"LINUX"}), batch(10*day, []string{"INFRA", "LINUX"}), batch(9*day, nil), batch(time.Hour, []string{"INFRA"}),
	}
	if pruned, err := PruneReads(t.Context(), database.Pool); err != nil || pruned != 1 {
		t.Fatalf("the prune deleted %d (err %v), want the older batch of LINUX alone", pruned, err)
	}
	rows := readRecords(t, database, "LINUX")
	if !slices.EqualFunc(rows, want, func(row readRecord, at time.Time) bool { return row.readAt.Equal(at) }) {
		t.Errorf("the prune left %v, want the batches at %v", rows, want)
	}
}

func TestABatchIsAboutTheProjectOfEveryIssueItNames(t *testing.T) {
	t.Parallel()
	const blocked = `{"cap":2,"active":["LEGION-1"],"waiting":[],"blocked":[{"issue":"LEGION-2","blockedBy":["VAULT-9"]}]}`
	for _, tc := range []struct {
		name, events, admission string
		want                    []string
	}{
		{name: "a change of one issue", events: `{"kind":"change","issue":"LEGION-1","changes":[{"field":"phase","old":"planning","new":"testing"}]}`, want: []string{"LEGION"}},
		{name: "changes of two projects' issues", events: `{"kind":"change","issue":"VAULT-1","changes":[]},{"kind":"change","issue":"LEGION-1","changes":[]}`, want: []string{"LEGION", "VAULT"}},
		{name: "a tree that left another project's root", events: `{"kind":"change","issue":"LEGION-1","changes":[{"field":"tree","old":"VAULT-1","new":"LEGION-1"}]}`, want: []string{"LEGION", "VAULT"}},
		{name: "a wait on an ask", events: `{"kind":"change","issue":"LEGION-1","changes":[{"field":"waitingOn","old":null,"new":{"kind":"ask","ask":"5a660655-04ad-4ce0-8a9b-93dd03c412b7"}}]}`, want: []string{"LEGION"}},
		{name: "a field of a later daemon that names an issue", events: `{"kind":"change","issue":"LEGION-1","changes":[{"field":"successor","old":null,"new":{"key":"VAULT-1"}}]}`, want: []string{"LEGION", "VAULT"}},
		{name: "an admission block with another project's blocker", events: `{"kind":"admission","admission":` + blocked + `}`, want: []string{"LEGION", "VAULT"}},
		{name: "an admission block that the blocker left", events: `{"kind":"admission","admission":{"cap":2,"active":["LEGION-1"]}}`, admission: blocked, want: []string{"LEGION", "VAULT"}},
		{name: "an admission block that names no issue", events: `{"kind":"admission","admission":{"cap":3}}`, want: []string{"LEGION"}},
		{name: "a boot", events: `{"kind":"boot","settings":{"note":"SHA-256"},"schemaVersion":7}`, want: []string{"LEGION"}},
		{name: "an issue key that names no project", events: `{"kind":"change","issue":"legion-1","changes":[]}`},
		{name: "a tree whose root cannot be read", events: `{"kind":"change","issue":"LEGION-1","changes":[{"field":"tree","old":"the old root","new":"LEGION-1"}]}`},
		{name: "an event of a later daemon", events: `{"kind":"change","issue":"LEGION-1","changes":[]},{"kind":"retired"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events, err := decodeEvents([]byte("[" + tc.events + "]"))
			if err != nil {
				t.Fatal(err)
			}
			if got := eventProjects("LEGION", events, []byte(tc.admission)); !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Errorf("the batch is about %v, want %v", got, tc.want)
			}
		})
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
