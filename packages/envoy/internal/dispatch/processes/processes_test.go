package processes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.MainEagerBuilt, which makes both upgraded-from-main templates, and the shared prefix
// they copy, before the tests.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEagerBuilt(m, upgradedFromMain8684184eTemplate, upgradedFromMain8e961bebTemplate))
}

// fingerprints is the fingerprint list a process holding setting (DISPATCH_SIGNING_KEY's form)
// registers with.
func fingerprints(t *testing.T, setting string) []string {
	t.Helper()
	keys, err := auth.ParseSigningKeys(setting)
	if err != nil {
		t.Fatalf("parse %q: %v", setting, err)
	}
	return keys.Fingerprints()
}

// setInterval sets one of the package's intervals for the test and puts it back after.
func setInterval(t *testing.T, interval *time.Duration, value time.Duration) {
	t.Helper()
	previous := *interval
	*interval = value
	t.Cleanup(func() { *interval = previous })
}

// instanceHolding is what a process holding setting registers, its registry's timers on clk, or on
// the real clock where clk is nil.
func instanceHolding(t *testing.T, commit, setting string, clk clock.Clock) Instance {
	t.Helper()
	return Instance{Commit: commit, DashboardBuild: "build-" + commit, SigningKeys: fingerprints(t, setting), Clock: clk}
}

// registerInstance registers instance and deregisters it when the test ends, unless the test has.
// Of t it calls Cleanup alone, so it may run off the test goroutine (startRegister).
func registerInstance(t *testing.T, database *store.Store, instance Instance) (*Registration, error) {
	// Registration needs the build's assets published (tryRegister), so publish the row it reads.
	if instance.DashboardBuild != "" {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, '', $2)
			on conflict do nothing`, instance.DashboardBuild, store.OwnerLockProtocol); err != nil {
			return nil, fmt.Errorf("publish test build %s: %w", instance.DashboardBuild, err)
		}
	}
	registration, err := Register(context.Background(), database.Pool, instance, nil)
	if err == nil {
		t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	}
	return registration, err
}

// registered is what one Register returned.
type registered struct {
	registration *Registration
	err          error
}

type admissionClock struct {
	*clocktest.Fake
	retrying chan struct{}
}

func newAdmissionClock() *admissionClock {
	return &admissionClock{Fake: clocktest.New(time.Now()), retrying: make(chan struct{}, 1)}
}

func (c *admissionClock) Sleep(ctx context.Context, delay time.Duration) error {
	timer := c.NewTimer(delay)
	defer timer.Stop()
	select {
	case c.retrying <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// startRegister runs Register for a process holding setting on a goroutine of its own, its
// registry's timers on fake, and sends what Register returned on results. A process it admits is
// deregistered when the test ends.
func startRegister(t *testing.T, database *store.Store, fake *admissionClock, commit, setting string, results chan<- registered) {
	t.Helper()
	instance := instanceHolding(t, commit, setting, fake)
	go func() {
		registration, err := registerInstance(t, database, instance)
		results <- registered{registration, err}
	}()
}

// awaitTry waits for Register to return or to arm its next retry.
// Heartbeats on the same clock arm timers but never call Sleep.
func awaitTry(t *testing.T, fake *admissionClock, results <-chan registered) (registered, bool) {
	t.Helper()
	ctx := testwait.Context(t)
	select {
	case got := <-results:
		return got, true
	case <-fake.retrying:
		return registered{}, false
	case <-ctx.Done():
		t.Fatalf("Register neither returned nor armed its next try: %v", ctx.Err())
		return registered{}, false
	}
}

// driveRegister moves the fake one HeartbeatInterval at a time, after each
// retry is armed, until Register returns. The refusing peer stays live by
// the database's clock regardless of how far the fake moves.
func driveRegister(t *testing.T, fake *admissionClock, beside int, results <-chan registered) registered {
	t.Helper()
	for {
		if got, returned := awaitTry(t, fake, results); returned {
			return got
		}
		if beside > 0 {
			fake.AwaitArmed(t, "the admission retry and the other registration's heartbeat", beside+1)
		}
		fake.Advance(HeartbeatInterval)
	}
}

// mustRegister registers a process holding setting, which must be accepted, with its registry's
// timers on the real clock, and deregisters it when the test ends.
func mustRegister(t *testing.T, database *store.Store, commit, setting string) *Registration {
	t.Helper()
	return mustRegisterHolding(t, database, commit, setting, nil)
}

// mustRegisterHolding is mustRegister with the registry's timers on clk, or on the real clock where
// clk is nil (instanceHolding).
func mustRegisterHolding(t *testing.T, database *store.Store, commit, setting string, clk clock.Clock) *Registration {
	t.Helper()
	registration, err := registerInstance(t, database, instanceHolding(t, commit, setting, clk))
	if err != nil {
		t.Fatalf("register a process holding %q: %v", setting, err)
	}
	return registration
}

// ageHeartbeat sets the row's heartbeat to age before the database's now(), the clock the
// registry measures by.
func ageHeartbeat(t *testing.T, database *store.Store, id string, age time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`, id, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age process %s's heartbeat by %v: %v (%d rows)", id, age, err, tag.RowsAffected())
	}
}

// heartbeatADayAhead dates the row's heartbeat a day after the database's now(), so the row is
// live by that clock (selectLive) for the whole test, until a heartbeat stamps it at now() again.
func heartbeatADayAhead(t *testing.T, database *store.Store, id string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() + interval '1 day' where instance = $1`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date process %s's heartbeat a day ahead: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

// liveIDs is the instance id of every live process.
func liveIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	live, err := Live(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live processes: %v", err)
	}
	ids := make([]string, 0, len(live))
	for _, p := range live {
		ids = append(ids, p.ID)
	}
	return ids
}

func heartbeatAt(t *testing.T, database *store.Store, id string) time.Time {
	t.Helper()
	at := readHeartbeat(context.Background(), database, id)
	if at.Err != nil {
		t.Fatal(at.Err)
	}
	return at.At
}

type heartbeatRead struct {
	At  time.Time
	Err error
}

func readHeartbeat(ctx context.Context, database *store.Store, id string) heartbeatRead {
	var read heartbeatRead
	if err := database.Pool.QueryRow(ctx,
		`select heartbeat_at from server_processes where instance = $1`, id).Scan(&read.At); err != nil {
		read.Err = fmt.Errorf("read process %s's heartbeat: %w", id, err)
	}
	return read
}

func liveAt(t *testing.T, database *store.Store, at time.Time) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select instance::text from server_processes
		where heartbeat_at > $1::timestamptz - make_interval(secs => $2)
		order by started_at, instance`, at, LiveWindow.Seconds())
	if err != nil {
		t.Fatalf("read the processes live at %v: %v", at, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the processes live at %v: %v", at, err)
	}
	return ids
}

// rowExists reports whether the registry holds a row for id, live or not.
func rowExists(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from server_processes where instance = $1)`, id).Scan(&exists); err != nil {
		t.Fatalf("read process %s's row: %v", id, err)
	}
	return exists
}

func searchUpkeepRowExists(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select from server_process_search_upkeep where instance = $1)`, id).Scan(&exists); err != nil {
		t.Fatalf("read process %s's row of server_process_search_upkeep: %v", id, err)
	}
	return exists
}

func versionFormsRow(t *testing.T, database *store.Store, id string) (forms int, registered bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(),
		`select version_forms from server_process_version_forms where instance = $1`, id).Scan(&forms)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read process %s's row in server_process_version_forms: %v", id, err)
	}
	return forms, true
}

func fenceRegistration(t *testing.T, database *store.Store, id string) (exists bool, protocol int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from server_process_fence_protocols where instance = $1),
			coalesce((select fence_protocol from server_process_fence_protocols where instance = $1), 0)`,
		id).Scan(&exists, &protocol); err != nil {
		t.Fatalf("read process %s's fence registration: %v", id, err)
	}
	return exists, protocol
}

// A registered process is live and reads back as it registered: its build, its dashboard and its
// key fingerprints, current first.
func TestRegisterRecordsTheProcessAsLive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registration := mustRegister(t, database, "c1", "K1 K0")

	live, err := Live(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live processes: %v", err)
	}
	if len(live) != 1 {
		t.Fatalf("live processes = %+v, want the one registered", live)
	}
	got := live[0]
	if got.ID != registration.ID || got.Commit != "c1" || got.DashboardBuild != "build-c1" ||
		!slices.Equal(got.SigningKeys, fingerprints(t, "K1 K0")) {
		t.Errorf("live process = %+v, want id %s, commit c1, dashboard build-c1 and the fingerprints of K1 then K0", got, registration.ID)
	}
	if got.StartedAt.IsZero() || got.HeartbeatAt.Before(got.StartedAt) {
		t.Errorf("live process started %v with heartbeat %v, want both set by the database", got.StartedAt, got.HeartbeatAt)
	}
}

func TestRegistrationWritesNothingWhileItsPreconditionFails(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	peer := mustRegisterHolding(t, db, "peer", "K1", clocktest.New(time.Now()))
	seedEarlierDashboard(t, db, "candidate")
	first, last := dashboardStarts(t, db, "candidate")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	calls := 0
	check := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		calls++
		// The callback runs under the registry lock and before even an uncommitted insert.
		var held, unregistered bool
		if err := tx.QueryRow(ctx, `select
			exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted),
			not exists (select from server_processes where dashboard_build = 'candidate')`).Scan(&held, &unregistered); err != nil {
			return false, err
		}
		if !held || !unregistered {
			t.Errorf("precondition held registry lock = %t, no candidate row = %t", held, unregistered)
		}
		return false, nil
	}
	r, err := Register(ctx, db.Pool, Instance{DashboardBuild: "candidate", SigningKeys: fingerprints(t, "K0")}, check)
	if r != nil {
		t.Cleanup(func() { _ = r.Deregister(context.Background()) })
	}
	if r != nil || !errors.Is(err, ErrNotYet) || calls != 1 {
		t.Fatalf("Register = %v, %v after %d precondition calls; want ErrNotYet immediately", r, err, calls)
	}
	if ids := liveIDs(t, db); !slices.Equal(ids, []string{peer.ID}) {
		t.Errorf("live processes = %v; want the existing peer alone", ids)
	}
	if gotFirst, gotLast := dashboardStarts(t, db, "candidate"); !gotFirst.Equal(first) || !gotLast.Equal(last) {
		t.Errorf("a refused registration changed the serving clocks to %s, %s", gotFirst, gotLast)
	}
}

func TestRegistrationRenewsItsBuildsServingStart(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const build = "previously-served"
	seedEarlierDashboard(t, db, build)
	if _, err := db.Pool.Exec(t.Context(), `
		update dashboard_builds set last_live_at = now() - interval '3 hours' where build = $1`, build); err != nil {
		t.Fatal(err)
	}
	firstBefore, lastBefore := dashboardStarts(t, db, build)
	started := liveProcess(t, db, registerDashboard(t, db, build).ID).StartedAt
	first, last := dashboardStarts(t, db, build)
	if !first.Equal(firstBefore) || !last.Equal(started) || !last.After(lastBefore) {
		t.Fatalf("serving times = %s, %s; want first %s preserved and last %s", first, last, firstBefore, started)
	}
}

func TestTwoRegistrationsAtOnceStampTheFirstServingTimeOnce(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const build = "published-but-unserved"
	seedEarlierDashboard(t, db, build)
	publication, _ := dashboardStarts(t, db, build)
	ctx := testwait.Context(t)
	var began time.Time
	if err := db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		registration *Registration
		err          error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			r, err := Register(ctx, db.Pool, Instance{DashboardBuild: build, SigningKeys: []string{"shared-key"}}, nil)
			done <- result{r, err}
		}()
	}
	close(start)
	var registrations []*Registration
	for range 2 {
		got := testwait.Receive(t, "concurrent dashboard registration to finish", done)
		if got.err != nil {
			t.Error(got.err)
			continue
		}
		t.Cleanup(func() { _ = got.registration.Deregister(context.Background()) })
		registrations = append(registrations, got.registration)
	}
	if t.Failed() {
		return
	}
	peers, err := Live(ctx, db.Pool)
	if err != nil || len(peers) != 2 {
		t.Fatalf("live processes = %+v, %v; want both registrations", peers, err)
	}
	first, last := dashboardStarts(t, db, build)
	// Transaction timestamps need not order the two transactions as the registry lock did.
	a, b := peers[0].StartedAt, peers[1].StartedAt
	if first.Before(began) || !first.After(publication) ||
		(!first.Equal(a) || !last.Equal(b)) && (!first.Equal(b) || !last.Equal(a)) {
		t.Fatalf("serving times = %s, %s, want the two registration starts %s, %s (published at %s)",
			first, last, peers[0].StartedAt, peers[1].StartedAt, publication)
	}
	// A lapsed heartbeat runs admit again. It must update the registry, not either build clock.
	ageHeartbeat(t, db, registrations[0].ID, 2*LiveWindow)
	if refusal, err := registrations[0].renew(ctx); refusal != nil || err != nil {
		t.Fatalf("renewing the lapsed registration: refusal %v, error %v", refusal, err)
	}
	if gotFirst, gotLast := dashboardStarts(t, db, build); !gotFirst.Equal(first) || !gotLast.Equal(last) {
		t.Fatalf("times after heartbeat = %s, %s, want %s, %s", gotFirst, gotLast, first, last)
	}
}

func seedEarlierDashboard(t *testing.T, db *store.Store, build string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `
		insert into dashboard_builds (build, entry, first_started_at, last_started_at, owner_lock_protocol)
		values ($1, '', now() - interval '5 hours', now() - interval '5 hours', $2)`, build, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
}

func dashboardStarts(t *testing.T, db *store.Store, build string) (first, last time.Time) {
	t.Helper()
	if err := db.Pool.QueryRow(t.Context(), `
		select first_started_at, last_started_at from dashboard_builds where build = $1`, build).Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	return first, last
}

func registerDashboard(t *testing.T, db *store.Store, build string) *Registration {
	t.Helper()
	r, err := Register(t.Context(), db.Pool, Instance{Commit: "current-server", DashboardBuild: build, SigningKeys: []string{"shared-key"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Deregister(context.Background()) })
	return r
}

// liveProcess is id's row as Live reads it.
func liveProcess(t *testing.T, database *store.Store, id string) Process {
	t.Helper()
	live, err := Live(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live processes: %v", err)
	}
	for _, p := range live {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("process %s is not live; live = %+v", id, live)
	return Process{}
}

// The fleet columns - the schema version and creatable version the process's documents read and
// write, its embedder's identity, whether it stores files in a bucket and whether it reads the
// excerpts a document owes from the document's owed row - read back as the process registered
// them, and again after a heartbeat writes a pruned row back.
func TestTheFleetColumnsRoundTripThroughRegisterAndLive(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	seedEarlierDashboard(t, database, "build-c1")
	registration, err := Register(context.Background(), database.Pool, Instance{
		Commit: "c1", DashboardBuild: "build-c1", SigningKeys: fingerprints(t, "K0"),
		SchemaVersion: 3, SchemaCreatable: 2, EmbedderIdentity: "azure:example.openai.azure.com/embed", FileStore: true, Clock: fake,
	}, nil)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	want := func(what string, got Process) {
		t.Helper()
		if got.SchemaVersion != 3 || got.SchemaCreatable != 2 || got.EmbedderIdentity != "azure:example.openai.azure.com/embed" ||
			!got.FileStore || !got.ExcerptsOwedByDocument || got.KeywordSpecVectors != KeywordSpecVectors || got.PredatesFleetColumns() ||
			!got.SearchUpkeep {
			t.Errorf("%s = %+v, want schema version 3, creatable 2, the Azure identity, a file store, excerpts owed by document, keyword spec vectors %d and search upkeep", what, got, KeywordSpecVectors)
		}
	}
	want("the registered row", liveProcess(t, database, registration.ID))

	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, registration.ID) })
	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a process whose row was pruned")
	want("the row written again after a prune", liveProcess(t, database, registration.ID))

	earlier := insertEarlierBuildProcess(t, database, 0)
	if liveProcess(t, database, earlier).SearchUpkeep {
		t.Error("a process the release before registered, with no row of server_process_search_upkeep, reads search upkeep, want none")
	}
}

// A refresh writes the schema numbers the process serves now into its row, where every process's
// socket admission reads them, and a row written again after a prune carries the refreshed numbers
// rather than the ones the process registered with. A refresh to the numbers it last wrote writes
// nothing: the process's own record of its row is what it compares with, not the row.
func TestARefreshWritesTheSchemaNumbersTheProcessServesNow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	ctx := context.Background()
	registration, err := Register(ctx, database.Pool, Instance{
		Commit: "c1", SigningKeys: fingerprints(t, "K0"), SchemaVersion: 3, SchemaCreatable: 3, Clock: fake,
	}, nil)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	numbers := func(what string, version, creatable int) {
		t.Helper()
		if got := liveProcess(t, database, registration.ID); got.SchemaVersion != version || got.SchemaCreatable != creatable {
			t.Errorf("%s holds schema version %d and creatable %d, want %d and %d", what, got.SchemaVersion, got.SchemaCreatable, version, creatable)
		}
	}

	if err := registration.RefreshSchema(ctx, func() (int, int) { return 4, 3 }); err != nil {
		t.Fatalf("refresh the schema numbers: %v", err)
	}
	numbers("the row after a refresh to version 4", 4, 3)

	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, registration.ID) })
	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a process whose row was pruned after a refresh")
	numbers("the row written again after a prune", 4, 3)

	// A refresh to the numbers it last wrote writes nothing, so a row changed behind the
	// registration keeps what it was changed to.
	underRegistryLock(t, database, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `update server_processes set schema_version = 9 where instance = $1`, registration.ID); err != nil {
			t.Fatalf("change the row behind the registration: %v", err)
		}
	})
	if err := registration.RefreshSchema(ctx, func() (int, int) { return 4, 3 }); err != nil {
		t.Fatalf("refresh the schema numbers again: %v", err)
	}
	numbers("the row a refresh to the numbers it last wrote leaves alone", 9, 3)
}

// A row written by a build that predates the fleet columns carries none of them, so each holds its
// default: it reads as a process that predates them, with no schema numbers, no embedder identity,
// no file store and no owed row of a document's excerpts. The fixture still names the supported
// owner lock protocol.
func TestARowAtTheDefaultsPredatesTheFleetColumns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, $2)
		returning instance::text`, fingerprints(t, "K0"), store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatalf("insert a row as a build that predates the fleet columns writes it: %v", err)
	}
	got := liveProcess(t, database, id)
	if !got.PredatesFleetColumns() || got.SchemaVersion != 0 || got.SchemaCreatable != 0 || got.EmbedderIdentity != "" || got.FileStore ||
		got.ExcerptsOwedByDocument {
		t.Errorf("a row at the defaults = %+v, want one that predates the fleet columns: 0, 0, no identity, no file store, no excerpts owed by document", got)
	}
}

// ExcerptsOwedByRow answers whether a live process's build reads a document's owed excerpts from
// its refs rows alone: one that registers no row in server_process_excerpts_owed_by_document. A
// process of this build, which writes that row in admit, leaves it false, and so does a row of an
// earlier build whose heartbeat has lapsed; a live row of an earlier build makes it true.
//
// Negative control: with selectExcerptsOwedByRow omitting the not-exists check, this build's own
// live process makes it true; with it reading no heartbeat window, the lapsed row makes it true.
func TestExcerptsOwedByRowIsTrueOnlyWhileAProcessOfABuildBeforeTheOwedRowIsLive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	registration, err := Register(ctx, database.Pool, Instance{
		Commit: "this-build", SigningKeys: fingerprints(t, "K0"), SchemaVersion: 3, SchemaCreatable: 3,
	}, nil)
	if err != nil {
		t.Fatalf("register a process of this build: %v", err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	requireByRow := func(fleet string, want bool) {
		t.Helper()
		byRow, err := ExcerptsOwedByRow(ctx, database.Pool)
		if err != nil {
			t.Fatalf("read whether %s owes excerpts by row: %v", fleet, err)
		}
		if byRow != want {
			t.Errorf("ExcerptsOwedByRow with %s = %t, want %t", fleet, byRow, want)
		}
	}
	requireByRow("a process of this build alone", false)
	insertEarlierBuildProcess(t, database, time.Hour)
	requireByRow("a process of this build and a lapsed row of the release before", false)
	insertEarlierBuildProcess(t, database, 0)
	requireByRow("a live row of the release before as well", true)
}

// Live is measured on the database's clock: a heartbeat 14 seconds before the database's now() is
// live, one 16 seconds before it is not, whatever this process's clock says.
//
//nolint:paralleltest // the 14-second-old row has one real second to be read as live.
func TestLiveCountsAHeartbeatWithinFifteenSecondsOfTheDatabaseClock(t *testing.T) {
	database := storetest.Open(t)
	fake := clocktest.New(time.Now())
	fresh := mustRegisterHolding(t, database, "c1", "K0", fake)
	stale := mustRegisterHolding(t, database, "c1", "K0", fake)
	ageHeartbeat(t, database, fresh.ID, 14*time.Second)
	ageHeartbeat(t, database, stale.ID, 16*time.Second)

	if got := liveIDs(t, database); !slices.Equal(got, []string{fresh.ID}) {
		t.Errorf("live = %v, want only the process whose heartbeat is 14 s old (%s), not the 16 s one (%s)", got, fresh.ID, stale.ID)
	}
}

// The heartbeat keeps a registered process live: a row the database dates past the live window
// is live again within a heartbeat, since no live process disagrees with its key set.
func TestTheHeartbeatKeepsARegisteredProcessLive(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K0", fake)
	ageHeartbeat(t, database, registration.ID, time.Hour)

	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a registered process aged past the live window")
}

// Deregister deletes the row and the process's registration rows, its rows in
// server_process_version_forms and server_process_fence_protocols among them, and stops the
// heartbeat, so the process is neither live nor written again.
func TestDeregisterDeletesTheRow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K0", fake)
	if exists, _ := fenceRegistration(t, database, registration.ID); !exists {
		t.Fatal("the registered process has no row in server_process_fence_protocols")
	}
	if err := registration.Deregister(context.Background()); err != nil {
		t.Fatalf("deregister: %v", err)
	}
	select {
	case <-registration.stopped:
	default:
		t.Fatal("Deregister returned before the heartbeat stopped")
	}
	fake.Advance(4 * HeartbeatInterval)
	if rowExists(t, database, registration.ID) {
		t.Error("the deregistered process's row is still in the registry")
	}
	if processestest.ExcerptRegistrationExists(t, database, registration.ID) {
		t.Error("the deregistered process's registration row is still in server_process_excerpts_owed_by_document")
	}
	if searchUpkeepRowExists(t, database, registration.ID) {
		t.Error("the deregistered process's row is still in server_process_search_upkeep")
	}
	if _, registered := versionFormsRow(t, database, registration.ID); registered {
		t.Error("the deregistered process's row in server_process_version_forms is still there")
	}
	if exists, _ := fenceRegistration(t, database, registration.ID); exists {
		t.Error("the deregistered process's registration row is still in server_process_fence_protocols")
	}
	if got := liveIDs(t, database); len(got) != 0 {
		t.Errorf("live = %v after the only process deregistered, want none", got)
	}
}

// The prune loop deletes the rows whose heartbeat the database dates more than ten minutes ago,
// each with the process's registration rows, its row in server_process_version_forms among them,
// and keeps every newer one, live or not, with its rows there.
func TestPruneRemovesRowsOlderThanTenMinutesAndKeepsNewerOnes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := storetest.Leases(t, database.Pool)
	held := clocktest.New(time.Now())
	old := mustRegisterHolding(t, database, "c1", "K0", held)
	recent := mustRegisterHolding(t, database, "c1", "K0", held)
	live := mustRegisterHolding(t, database, "c1", "K0", held)
	ageHeartbeat(t, database, old.ID, 10*time.Minute+time.Second)
	ageHeartbeat(t, database, recent.ID, 9*time.Minute)

	fake := clocktest.New(time.Now())
	first := fake.Now().Add(PruneInterval)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runPruneOn(ctx, database.Pool, leases, fake, 0)
	}()
	defer func() {
		cancel()
		<-done
	}()
	wait := processWaitWithin(t, 10*time.Second)
	fake.AwaitArmedAt(wait, "the first prune pass", first)
	fake.Set(first)
	fake.AwaitArmedAt(wait, "the next prune tick after the first pass", first.Add(PruneInterval))
	if rowExists(t, database, old.ID) {
		t.Fatal("the prune loop did not delete a row whose heartbeat is ten minutes and a second old")
	}
	if processestest.ExcerptRegistrationExists(t, database, old.ID) {
		t.Error("the prune loop left the pruned process's row in server_process_excerpts_owed_by_document")
	}
	if searchUpkeepRowExists(t, database, old.ID) {
		t.Error("the prune loop left the pruned process's row in server_process_search_upkeep")
	}
	if _, registered := versionFormsRow(t, database, old.ID); registered {
		t.Error("the prune loop left the pruned process's row in server_process_version_forms")
	}
	if exists, _ := fenceRegistration(t, database, old.ID); exists {
		t.Error("the prune loop left the pruned process's row in server_process_fence_protocols")
	}
	if !rowExists(t, database, recent.ID) {
		t.Error("the prune loop deleted a row whose heartbeat is nine minutes old")
	}
	if !processestest.ExcerptRegistrationExists(t, database, recent.ID) {
		t.Error("the prune loop deleted the registration row of a process whose heartbeat is nine minutes old")
	}
	if !searchUpkeepRowExists(t, database, recent.ID) {
		t.Error("the prune loop deleted the server_process_search_upkeep row of a process whose heartbeat is nine minutes old")
	}
	if _, registered := versionFormsRow(t, database, recent.ID); !registered {
		t.Error("the prune loop deleted the row in server_process_version_forms of a process whose heartbeat is nine minutes old")
	}
	if exists, _ := fenceRegistration(t, database, recent.ID); !exists {
		t.Error("the prune loop deleted the fence registration of a process whose heartbeat is nine minutes old")
	}
	if !rowExists(t, database, live.ID) {
		t.Error("the prune loop deleted a live process's row")
	}
	if !processestest.ExcerptRegistrationExists(t, database, live.ID) {
		t.Error("the prune loop deleted a live process's registration row")
	}
	if !searchUpkeepRowExists(t, database, live.ID) {
		t.Error("the prune loop deleted a live process's row of server_process_search_upkeep")
	}
	if exists, _ := fenceRegistration(t, database, live.ID); !exists {
		t.Error("the prune loop deleted a live process's fence registration")
	}
	if _, registered := versionFormsRow(t, database, live.ID); !registered {
		t.Error("the prune loop deleted a live process's row in server_process_version_forms")
	}
}

func fleetReading(t *testing.T, database *store.Store) (map[string]bool, bool) {
	t.Helper()
	live, err := Live(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live processes: %v", err)
	}
	upkeep, older := map[string]bool{}, false
	for _, p := range live {
		upkeep[p.ID] = p.SearchUpkeep
		older = older || !p.SearchUpkeep
	}
	return upkeep, older
}

func TestARowOfAGoneProcessReadsAsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	heldClock := clocktest.New(time.Now())
	mine := mustRegisterHolding(t, database, "this-build", "K0", heldClock)
	ageHeartbeat(t, database, mine.ID, -time.Hour)
	for _, fleet := range []struct {
		name  string
		older bool
	}{
		{"this build's processes alone", false},
		{"a process of the release before as well", true},
	} {
		if fleet.older {
			insertEarlierBuildProcess(t, database, -time.Hour)
		}
		before, olderBefore := fleetReading(t, database)
		if olderBefore != fleet.older || !before[mine.ID] {
			t.Fatalf("%s: the fleet reads %v, a process of the release before %t; want this build's process doing search upkeep and %t",
				fleet.name, before, olderBefore, fleet.older)
		}
		gone := mustRegisterHolding(t, database, "this-build", "K0", heldClock)
		if _, err := database.Pool.Exec(context.Background(), `
			with removed as (
				delete from server_processes where instance = $1
				returning instance
			), keywords as (
				delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
			)
			delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`, gone.ID); err != nil {
			t.Fatalf("%s: deregister a process of this build as the release before does: %v", fleet.name, err)
		}
		if !searchUpkeepRowExists(t, database, gone.ID) {
			t.Fatalf("%s: the gone process's row of server_process_search_upkeep is not there, so the test reads no such row", fleet.name)
		}
		after, olderAfter := fleetReading(t, database)
		if _, listed := after[gone.ID]; listed {
			t.Errorf("%s: Live lists the gone process %s, whose only row is in server_process_search_upkeep", fleet.name, gone.ID)
		}
		if !maps.Equal(after, before) || olderAfter != olderBefore {
			t.Errorf("%s: with the gone process's row the fleet reads %v, a process of the release before %t; want %v and %t, as before it registered",
				fleet.name, after, olderAfter, before, olderBefore)
		}
	}
}

// One pass of the prune loop (Prune) deletes each server_processes row whose heartbeat is older
// than PruneAge, each with the process's row in server_process_version_forms, keeps a newer
// process's two rows, and answers how many server_processes rows it deleted: a process of an
// earlier build, which has no row in server_process_version_forms, counts as one.
func TestPruneAnswersTheProcessRowsItDeletesWithTheirVersionFormsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	// insertProcess writes a process's row, its heartbeat age before the database's now(), and,
	// for a process of this build, its row in server_process_version_forms, as admit writes them.
	insertProcess := func(what string, age time.Duration, thisBuild bool) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake, heartbeat_at)
			values (gen_random_uuid(), 'c1', 'build-c1', $1, $2, $3, now() - make_interval(secs => $4))
			returning instance::text`,
			fingerprints(t, "K0"), store.OwnerLockProtocol, LegionStateIntake, age.Seconds()).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", what, err)
		}
		if thisBuild {
			if _, err := database.Pool.Exec(ctx,
				`insert into server_process_version_forms (instance, version_forms) values ($1, $2)`, id, VersionForms); err != nil {
				t.Fatalf("register the version forms of %s: %v", what, err)
			}
		}
		return id
	}
	old := insertProcess("a process of this build silent past PruneAge", PruneAge+time.Minute, true)
	earlier := insertProcess("a process of an earlier build silent past PruneAge", PruneAge+time.Minute, false)
	recent := insertProcess("a process of this build silent for less than PruneAge", PruneAge-time.Minute, true)

	pruned, err := Prune(ctx, database.Pool)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if pruned != 2 {
		t.Errorf("prune answered %d, want 2: the server_processes rows of the two processes silent past PruneAge, one of which has no row in server_process_version_forms", pruned)
	}
	if rowExists(t, database, old) || rowExists(t, database, earlier) {
		t.Error("prune kept a row whose heartbeat is older than PruneAge")
	}
	if _, registered := versionFormsRow(t, database, old); registered {
		t.Error("prune left the pruned process's row in server_process_version_forms")
	}
	if !rowExists(t, database, recent) {
		t.Error("prune deleted a row whose heartbeat is newer than PruneAge")
	}
	if forms, registered := versionFormsRow(t, database, recent); !registered || forms != VersionForms {
		t.Errorf("the row in server_process_version_forms of a process prune kept = (registered %t, version_forms %d), want (true, %d)",
			registered, forms, VersionForms)
	}
}

// The registry notifies MembershipChannel when a process joins it (Register's insert), when a
// process whose heartbeat had lapsed rejoins it (renew, whose upsert inserts no row), and when one
// leaves it (a prune's delete, as Deregister's), and not on the heartbeat of a live process, which
// changes no member: a loop that reads the members (the build announcer) is woken by a change of
// them alone. The registration's heartbeat runs on a fake clock no one moves, so each heartbeat is
// the test's own (renew), and a notification on a marker channel sent after it, which the test's
// one listener hub connection (hubtest.Wakes) delivers in commit order, says that the heartbeat's
// commit sent nothing.
func TestAJoinARejoinAndAPruneEachNotifyMembership(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	wakes := hubtest.Wakes(t, database, MembershipChannel, "processes_membership_test_marker")
	members, marker := wakes[0], wakes[1]
	testwait.Receive(t, "the membership wake once its LISTEN stands", members)
	testwait.Receive(t, "the marker wake once its LISTEN stands", marker)

	registration := mustRegisterHolding(t, database, "c1", "K0", clocktest.New(time.Now()))
	testwait.Receive(t, "the membership wake after a process joined", members)

	ctx := testwait.Context(t)
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("heartbeat: refusal=%v error=%v", refusal, err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify('processes_membership_test_marker', '')`); err != nil {
		t.Fatalf("notify the marker: %v", err)
	}
	testwait.Receive(t, "the marker after the heartbeat", marker)
	select {
	case <-members:
		t.Fatal("a live process's heartbeat signalled the membership wake, want no notification: it changes no member")
	default:
	}

	ageHeartbeat(t, database, registration.ID, LiveWindow+time.Second)
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("the heartbeat of the lapsed process: refusal=%v error=%v", refusal, err)
	}
	testwait.Receive(t, "the membership wake after the lapsed process rejoined", members)

	ageHeartbeat(t, database, registration.ID, PruneAge+time.Minute)
	if pruned, err := Prune(ctx, database.Pool); err != nil || pruned != 1 {
		t.Fatalf("Prune = %d, %v; want the one aged row", pruned, err)
	}
	testwait.Receive(t, "the membership wake after a prune", members)
}

// A live process refuses a newcomer whose key set does not share its own both ways, each way on
// its own, and the refusal records nothing and says what to do. Key sets that overlap with the
// current keys swapped, which is the middle of a rotation, are accepted, and so is a key set no
// live process shares when the only other row is a process gone. A peer that refuses stays live
// through Register's wait for it to lapse. That wait runs on a fake clock which each row moves one
// try at a time (driveRegister), so a refusal costs the row Register's tries and no span of its
// own. Each try judges the peer by the database's now(), a real clock, so the test sets LiveWindow
// to a day and HeartbeatInterval to six hours: the stamp the peer's registration wrote keeps it
// live through any run, where a run that took LiveWindow of real time after the peer's last beat
// would admit the newcomer beside it.
//
//nolint:paralleltest // it writes the package variables LiveWindow and HeartbeatInterval (setInterval), which every registration reads. Its rows run beside each other.
func TestRegisterRefusesAKeySetALivePeerDoesNotShare(t *testing.T) {
	setInterval(t, &LiveWindow, 24*time.Hour)
	setInterval(t, &HeartbeatInterval, 6*time.Hour)
	for _, c := range []struct {
		name, peer, mine string
		stale            bool
		refused          bool
		says             string
	}{
		{name: "the peer's current key is not one of mine", peer: "K0 K1", mine: "K1", refused: true,
			says: "signs its cookies with a key this process does not hold"},
		{name: "my current key is not one of the peer's", peer: "K0", mine: "K1 K0", refused: true,
			says: "does not hold the key this process would sign its cookies with"},
		{name: "keys of their own", peer: "K0", mine: "K9", refused: true,
			says: "signs its cookies with a key this process does not hold"},
		{name: "the rotation's middle: K1 K0 beside K0 K1", peer: "K1 K0", mine: "K0 K1"},
		{name: "one key set", peer: "K0", mine: "K0"},
		{name: "another key, but the peer is gone", peer: "K0", mine: "K9", stale: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			peer := mustRegister(t, database, "c1", c.peer)
			if c.stale {
				ageHeartbeat(t, database, peer.ID, LiveWindow+time.Second)
			}
			fake := newAdmissionClock()
			results := make(chan registered, 1)
			startRegister(t, database, fake, "c2", c.mine, results)
			got := driveRegister(t, fake, 0, results)
			registration, err := got.registration, got.err
			if !c.refused {
				if err != nil {
					t.Fatalf("a process holding %q beside a peer holding %q was refused: %v", c.mine, c.peer, err)
				}
				if !rowExists(t, database, registration.ID) {
					t.Errorf("the accepted process has no row")
				}
				return
			}
			if !errors.Is(err, ErrKeySetMismatch) {
				t.Fatalf("a process holding %q beside a live peer holding %q registered with %v, want ErrKeySetMismatch", c.mine, c.peer, err)
			}
			for _, part := range []string{peer.ID, "commit c1", c.says, "DISPATCH_SIGNING_KEY", "add the new key second"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("the refusal %q does not say %q", err, part)
				}
			}
			var rows int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from server_processes`).Scan(&rows); err != nil {
				t.Fatalf("count the registry's rows: %v", err)
			}
			if rows != 1 {
				t.Errorf("the registry holds %d rows after the refusal, want the peer's alone", rows)
			}
		})
	}
}

// Two processes with keys of their own booting at once are serialised: the second reads the
// first's row and is refused, so exactly one of them registers; the first's heartbeat keeps it
// live through the second's wait. Both are held at their first read of the registry by a lock
// this test takes on the table, and released together, which is the moment two reads without the
// registry's own lock would both find the registry empty. The second's tries run on a fake clock
// the test moves, but each judges the admitted row by the database's now(), a real clock, so the
// test sets LiveWindow to a day and HeartbeatInterval to six hours: no real time a run takes
// between the admitted row's beat and a try lapses that row. The last read judges the registry as
// of the admitted row's own heartbeat, so no real time the test takes after the wait moves the
// result.
//
//nolint:paralleltest // it writes the package variables LiveWindow and HeartbeatInterval (setInterval), which every registration reads.
func TestTwoRegistrationsAtOnceWithKeysOfTheirOwnAreSerialised(t *testing.T) {
	setInterval(t, &LiveWindow, 24*time.Hour)
	setInterval(t, &HeartbeatInterval, 6*time.Hour)
	database := storetest.Open(t)
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding the registry: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(context.Background(), `lock table server_processes in access exclusive mode`); err != nil {
		t.Fatalf("hold the registry: %v", err)
	}

	fake := newAdmissionClock()
	pending := make(chan registered, 2)
	for _, setting := range []string{"K0", "K1"} {
		startRegister(t, database, fake, "c1", setting, pending)
	}
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release the registry: %v", err)
	}
	// Neither registration can return a refusal before the fake passes Register's give-up, so
	// the first to return is one the registry admitted, or one that failed. The other is moved
	// through its tries beside the admitted one's heartbeat, which ticks on the same fake: each
	// move fires its tick too, and that beat keeps the admitted row live.
	first := testwait.Receive(t, "the first of the two registrations to return", pending)
	beside := 0
	if first.err == nil {
		beside = 1
	}
	second := driveRegister(t, fake, beside, pending)

	refused := 0
	var admitted *Registration
	for _, got := range []registered{first, second} {
		switch {
		case got.err == nil:
			admitted = got.registration
		case errors.Is(got.err, ErrKeySetMismatch):
			refused++
		default:
			t.Fatalf("a registration failed with %v, want acceptance or ErrKeySetMismatch", got.err)
		}
	}
	if refused != 1 {
		t.Fatalf("%d of two registrations with keys of their own were refused, want exactly one: %v and %v", refused, first.err, second.err)
	}
	if got := liveAt(t, database, heartbeatAt(t, database, admitted.ID)); !slices.Equal(got, []string{admitted.ID}) {
		t.Errorf("live as of the admitted process's last beat = %v, want the one registration accepted, %s, alone", got, admitted.ID)
	}
}

// A process killed without deregistering leaves a row that counts as live until LiveWindow after
// its last heartbeat, and a newcomer whose key set it does not share - a dev sign-in server
// restarted after a kill, whose key is minted per process - is refused beside it at first.
// Register waits for the row to lapse instead of refusing at once, and admits the newcomer then.
// The row ages with Register's clock, a fake the test moves one try at a time: before each move
// the test dates the row, from the database's now(), as far back as the fake will stand past the
// row's last beat, and the try the move fires judges it at that try's own now(), so the real time
// between the two adds to its age. The test sets LiveWindow to a day and HeartbeatInterval to six
// hours, and no run takes a HeartbeatInterval of real time there, so the row lapses at the try at
// which that clock has reached LiveWindow since the row's last beat: after one HeartbeatInterval,
// where a wait that gave up too soon would already have refused, and before Register's give-up,
// LiveWindow and one HeartbeatInterval after the first refusal. The last read judges both rows as
// of the admission, so no real time the test takes after it moves the result.
//
//nolint:paralleltest // it writes the package variables LiveWindow and HeartbeatInterval (setInterval), which every registration reads.
func TestARefusalBesideARowThatStopsHeartbeatingIsAdmittedOnceTheRowLapses(t *testing.T) {
	setInterval(t, &LiveWindow, 24*time.Hour)
	setInterval(t, &HeartbeatInterval, 6*time.Hour)
	database := storetest.Open(t)
	var dead string
	underRegistryLock(t, database, func(tx pgx.Tx) { dead = livePeer(t, tx, "K9") })

	fake := newAdmissionClock()
	// The row was written at the database's now() just before, so its last beat stands where
	// Register's clock starts.
	lastBeat := fake.Now()
	// admittedBeside reads whether the registry holds a row beside the dead one. A refused try
	// records nothing, so a try after which Register armed another, with the
	// dead row alone in the registry, was refused.
	admittedBeside := func() bool {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from server_processes where instance <> $1`, dead).Scan(&rows); err != nil {
			t.Fatalf("count the registry's rows beside the dead one: %v", err)
		}
		return rows > 0
	}
	results := make(chan registered, 1)
	startRegister(t, database, fake, "c2", "K0", results)
	if got, returned := awaitTry(t, fake, results); returned {
		t.Fatalf("a process beside a row still live returned %v from its first try; want it refused, and waiting for the row to lapse", got.err)
	}
	if admittedBeside() {
		t.Fatalf("a process beside a row still live was admitted at its first try; want it refused, and waiting for the row to lapse")
	}
	refused := 1
	var got registered
	for {
		// The row stops heartbeating, and ages as Register's clock moves: it is dated, by the
		// database's now(), as far back as the fake will stand past the row's last beat once the
		// move below is made. It is dated before the move, since the move fires Register's next try
		// at once, so that try reads the row at the age it has on Register's clock: live while
		// that clock is short of LiveWindow, and lapsed from the try at LiveWindow on.
		ageHeartbeat(t, database, dead, fake.Now().Add(HeartbeatInterval).Sub(lastBeat))
		fake.Advance(HeartbeatInterval)
		next, returned := awaitTry(t, fake, results)
		if returned {
			got = next
			break
		}
		if !admittedBeside() {
			refused++
		}
	}
	registration, err := got.registration, got.err
	if err != nil {
		t.Fatalf("a process beside a row that stopped heartbeating was refused: %v", err)
	}
	// The row stays live until Register's clock reaches LiveWindow, which is what makes a wait
	// that gives up one HeartbeatInterval after the first refusal refuse here: a row that lapsed
	// by the second try would admit the newcomer whatever the give-up.
	if refused < 2 {
		t.Errorf("Register's tries beside the dead row were refused %d times before it was admitted, want the first and at least one after it, while Register's clock was short of LiveWindow (%v) since the row's last beat",
			refused, LiveWindow)
	}
	if got := liveAt(t, database, heartbeatAt(t, database, registration.ID)); !slices.Equal(got, []string{registration.ID}) {
		t.Errorf("live as of the admission = %v, want the admitted process %s alone, the dead row %s lapsed", got, registration.ID, dead)
	}
}

// Beside a peer that stays live, Register's wait ends in the refusal: the peer's row stays live
// past LiveWindow and one HeartbeatInterval after the first refusal, and nothing is recorded. The
// peer is live by its staged row, whose heartbeat is dated a day after the database's now()
// (heartbeatADayAhead), and nothing renews that row: the peer's heartbeat ticks on a fake clock
// nothing moves, so no beat stamps it back to now(). Register's wait runs on a fake clock of its
// own, which the test moves one HeartbeatInterval at a time, each once the wait has armed its next
// try there, until Register returns (driveRegister): the fake moves only while Register waits, so
// the time it shows at the refusal is how long Register waited. So neither the database's clock
// nor the machine's decides the row.
func TestARefusalBesideAPeerThatStaysLiveStandsAfterTheWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	peer := mustRegisterHolding(t, database, "c1", "K9", clocktest.New(time.Now()))
	heartbeatADayAhead(t, database, peer.ID)

	waits := newAdmissionClock()
	started := waits.Now()
	results := make(chan registered, 1)
	startRegister(t, database, waits, "c2", "K0", results)
	got := driveRegister(t, waits, 0, results)
	waited := waits.Now().Sub(started)
	if !errors.Is(got.err, ErrKeySetMismatch) || !strings.Contains(got.err.Error(), peer.ID) {
		t.Fatalf("a process beside a live peer with another key registered with %v, want ErrKeySetMismatch naming %s", got.err, peer.ID)
	}
	if bound := LiveWindow + HeartbeatInterval; waited < bound {
		t.Errorf("refused %v after Register began on its clock, want once it waited %v for the peer to lapse", waited, bound)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from server_processes`).Scan(&rows); err != nil {
		t.Fatalf("count the registry's rows: %v", err)
	}
	if rows != 1 {
		t.Errorf("the registry holds %d rows after the refusal, want the peer's alone", rows)
	}
	if got := liveIDs(t, database); !slices.Equal(got, []string{peer.ID}) {
		t.Errorf("live = %v after the refusal, want the peer %s alone", got, peer.ID)
	}
}

// Register's wait ends with its context: a process stopped (SIGTERM) while it waits for a refusing
// peer to lapse stops then, registered nowhere, not once the wait is over.
//
//nolint:paralleltest // it writes the package variable HeartbeatInterval (setInterval), which every registration's heartbeat reads.
func TestRegistersWaitEndsWithItsContext(t *testing.T) {
	setInterval(t, &HeartbeatInterval, 100*time.Millisecond)
	database := storetest.Open(t)
	peer := mustRegister(t, database, "c1", "K9")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := Register(ctx, database.Pool, Instance{Commit: "c2", SigningKeys: fingerprints(t, "K0")}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Register beside a refusing peer, its context ended, returned %v; want the context's error", err)
	}
	if waited := time.Since(started); waited > LiveWindow/2 {
		t.Errorf("Register returned %v after it began, want soon after its context ended at 300ms", waited)
	}
	if got := liveIDs(t, database); !slices.Equal(got, []string{peer.ID}) {
		t.Errorf("live = %v, want the peer %s alone", got, peer.ID)
	}
}

// underRegistryLock runs change in one transaction holding the registry's lock, so no heartbeat
// lands between its statements: a row aged and a peer added there are what the next heartbeat
// finds together.
func underRegistryLock(t *testing.T, database *store.Store, change func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding the registry's lock: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
		t.Fatalf("take the registry's lock: %v", err)
	}
	change(tx)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the registry change: %v", err)
	}
}

// holdsRegistryLock reads whether backend pid holds the registry's lock (registryLock), on
// database's own connection, which no link carries. It takes no *testing.T, since it runs on the
// goroutine of a rollback a storetest.StatementGate holds. A lock on one bigint key shows its high
// half as classid and its low half as objid, with objsubid 1.
func holdsRegistryLock(database *store.Store, pid uint32) (bool, error) {
	var locked bool
	err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select from pg_locks
			 where pid = $1 and locktype = 'advisory' and granted and objsubid = 1
			   and database = (select oid from pg_database where datname = current_database())
			   and ((classid::bigint << 32) | objid::bigint) = $2)`, int64(pid), registryLock).Scan(&locked)
	return locked, err
}

// registryRollback is what readRegistryRollback read at the entry of the rollback of a
// transaction under the registry's lock: conn, the connection the rollback is to be sent on; its
// backend; and whether that backend holds the registry's lock, with lockErr the read of it that
// failed.
type registryRollback struct {
	conn    *pgx.Conn
	backend storetest.Backend
	locked  bool
	lockErr error
}

// readRegistryRollback reads conn's backend (storetest.ReadBackend) and whether it holds the
// registry's lock (holdsRegistryLock), on database's own connection, which no link carries. It
// takes no *testing.T, since it runs on the goroutine of a rollback a storetest.StatementGate
// holds.
func readRegistryRollback(database *store.Store, conn *pgx.Conn) registryRollback {
	pid := conn.PgConn().PID()
	read := registryRollback{conn: conn, backend: storetest.ReadBackend(database, pid)}
	read.locked, read.lockErr = holdsRegistryLock(database, pid)
	return read
}

// require fails t unless the backend read at the rollback, whose names, was idle in transaction,
// holding the registry's lock.
func (r registryRollback) require(t *testing.T, whose string) {
	t.Helper()
	if !r.backend.IdleInTransaction() || r.lockErr != nil || !r.locked {
		t.Fatalf("at its rollback %s backend read %+v, the registry's lock held %t (%v); want it idle in transaction, holding the registry's lock", whose, r.backend, r.locked, r.lockErr)
	}
}

// lapse dates the row's heartbeat past the live window, as a process frozen or cut from the
// database for that long leaves it.
func lapse(t *testing.T, tx pgx.Tx, id string) {
	t.Helper()
	tag, err := tx.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`,
		id, (LiveWindow + time.Second).Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lapse process %s's heartbeat: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

func prunedRow(t *testing.T, tx pgx.Tx, id string) {
	t.Helper()
	tag, err := tx.Exec(context.Background(), deregisterStatement, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete process %s's rows: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

// livePeer writes the row of a live process holding setting straight into the registry, past
// Register's check, as a process registered while ours had dropped out of Live leaves it: with
// this build's owner lock protocol, as Register writes it.
func livePeer(t *testing.T, tx pgx.Tx, setting string) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'c9', 'build-c9', $1, $2)
		returning instance::text`, fingerprints(t, setting), store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatalf("add a live peer holding %q: %v", setting, err)
	}
	return id
}

type processWait struct {
	testing.TB
	end time.Time
}

func (w processWait) Deadline() (time.Time, bool) { return w.end, true }

func processWaitWithin(t *testing.T, span time.Duration) testing.TB {
	end := time.Now().Add(span)
	if cutoff, ok := testwait.GiveUpAt(t); ok && cutoff.Before(end) {
		end = cutoff
	}
	return processWait{TB: t, end: testwait.DeadlineGivingUpAt(end)}
}

func fireHeartbeat(t testing.TB, fake *clocktest.Fake) time.Time {
	t.Helper()
	tick := fake.Now().Add(HeartbeatInterval)
	fake.AwaitArmedAt(t, "the heartbeat's tick", tick)
	fake.Set(tick)
	return tick.Add(HeartbeatInterval)
}

func finishHeartbeat(t testing.TB, fake *clocktest.Fake) {
	t.Helper()
	next := fireHeartbeat(t, fake)
	fake.AwaitArmedAt(t, "the next tick after the heartbeat finished", next)
}

func requireLiveAfterHeartbeat(t *testing.T, database *store.Store, id string, fake *clocktest.Fake, what string) {
	t.Helper()
	finishHeartbeat(processWaitWithin(t, 10*time.Second), fake)
	if !slices.Contains(liveIDs(t, database), id) {
		t.Fatalf("%s was not live again after its heartbeat", what)
	}
}

// requireNotLost fails when the registration's heartbeat has reported a refusal.
func requireNotLost(t *testing.T, registration *Registration, what string) {
	t.Helper()
	select {
	case err := <-registration.Lost():
		t.Fatalf("%s reported a refusal: %v", what, err)
	default:
	}
}

// requireRefusal drives the next heartbeat and checks its refusal, its stop,
// and that nothing made the process live again five intervals later.
func requireRefusal(t *testing.T, database *store.Store, registration *Registration, fake *clocktest.Fake, peer, what string) {
	t.Helper()
	fireHeartbeat(t, fake)
	ctx := testwait.Context(t)
	var refusal error
	select {
	case refusal = <-registration.Lost():
	case <-ctx.Done():
		t.Fatalf("%s did not report a refusal from its heartbeat: %v; live = %v", what, ctx.Err(), liveIDs(t, database))
	}
	if !errors.Is(refusal, ErrKeySetMismatch) {
		t.Fatalf("%s reported %v, want ErrKeySetMismatch", what, refusal)
	}
	for _, part := range []string{peer, "commit c9", "DISPATCH_SIGNING_KEY", "add the new key second"} {
		if !strings.Contains(refusal.Error(), part) {
			t.Errorf("the refusal %q does not say %q", refusal, part)
		}
	}
	testwait.Receive(t, "the refused heartbeat loop to stop", registration.stopped)
	fake.Advance(5 * HeartbeatInterval)
	if got := liveIDs(t, database); slices.Contains(got, registration.ID) || !slices.Equal(got, []string{peer}) {
		t.Errorf("live = %v after %s was refused, want the peer %s alone", got, what, peer)
	}
}

// A process whose heartbeat lapsed beside a process registered meanwhile with a key set it does
// not share is refused by its next heartbeat, which reports it (Lost) and records nothing; beside a
// process that shares its keys it rejoins, and its row is the one it registered.
func TestALapsedHeartbeatChecksTheKeysAgainBeforeTheProcessCountsAsLive(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, peer string
		refused    bool
	}{
		{name: "beside a peer with a key of its own", peer: "K9", refused: true},
		{name: "beside a peer that does not hold my current key", peer: "K0", refused: true},
		{name: "beside a peer with the same key set", peer: "K1 K0"},
		{name: "beside a peer in the rotation's middle", peer: "K0 K1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			database := storetest.Open(t)
			registration := mustRegisterHolding(t, database, "c1", "K1 K0", fake)
			var peer string
			underRegistryLock(t, database, func(tx pgx.Tx) {
				lapse(t, tx, registration.ID)
				peer = livePeer(t, tx, c.peer)
			})
			if c.refused {
				requireRefusal(t, database, registration, fake, peer, "a lapsed process beside a peer holding "+c.peer)
				if !rowExists(t, database, registration.ID) {
					t.Error("the refused process's lapsed row is gone; the refusal must record nothing")
				}
				return
			}
			requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a lapsed process beside a peer holding "+c.peer)
			requireNotLost(t, registration, "a lapsed process beside a peer holding "+c.peer)
			live, err := Live(context.Background(), database.Pool)
			if err != nil {
				t.Fatalf("read the live processes: %v", err)
			}
			for _, p := range live {
				if p.ID == registration.ID && (p.Commit != "c1" || !slices.Equal(p.SigningKeys, fingerprints(t, "K1 K0"))) {
					t.Errorf("the rejoined row = %+v, want commit c1 and the fingerprints of K1 then K0", p)
				}
			}
		})
	}
}

// A process whose row was pruned is written again by its next heartbeat, as it registered, when no
// live process disagrees with its key set; beside one that does, the heartbeat reports the refusal
// and writes nothing.
func TestAPrunedRowIsWrittenAgainUnlessALivePeerDoesNotShareTheKeys(t *testing.T) {
	t.Parallel()
	t.Run("no live peer disagrees", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		database := storetest.Open(t)
		registration := mustRegisterHolding(t, database, "c1", "K1 K0", fake)
		underRegistryLock(t, database, func(tx pgx.Tx) {
			prunedRow(t, tx, registration.ID)
			livePeer(t, tx, "K0 K1")
		})
		requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a process whose row was pruned")
		requireNotLost(t, registration, "a process whose row was pruned")
		live, err := Live(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("read the live processes: %v", err)
		}
		for _, p := range live {
			if p.ID == registration.ID && (p.Commit != "c1" || p.DashboardBuild != "build-c1" ||
				!slices.Equal(p.SigningKeys, fingerprints(t, "K1 K0"))) {
				t.Errorf("the row written again = %+v, want commit c1, dashboard build-c1 and the fingerprints of K1 then K0", p)
			}
		}
	})
	t.Run("a live peer does not share the keys", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		database := storetest.Open(t)
		registration := mustRegisterHolding(t, database, "c1", "K1 K0", fake)
		var peer string
		underRegistryLock(t, database, func(tx pgx.Tx) {
			prunedRow(t, tx, registration.ID)
			peer = livePeer(t, tx, "K9")
		})
		requireRefusal(t, database, registration, fake, peer, "a process whose row was pruned, beside a peer with a key of its own")
		if rowExists(t, database, registration.ID) {
			t.Error("the refused process's row was written again")
		}
		if _, registered := versionFormsRow(t, database, registration.ID); registered {
			t.Error("the refused process's row in server_process_version_forms was written again")
		}
		if exists, _ := fenceRegistration(t, database, registration.ID); exists {
			t.Error("the refused process's fence registration was written again")
		}
	})
}

// A live row's heartbeat stamps it and checks nothing: the keys were checked when the process
// registered, and every process registered since checked its own against them. A peer that
// disagrees, written past Register's check, refuses nothing while this process's row stays live.
// Each beat judges the row by the database's now(), a real clock, so the test sets LiveWindow to a
// day: a beat that came LiveWindow of real time after the one before would find the row lapsed,
// and its rejoin would check the peer and be refused.
//
//nolint:paralleltest // it writes the package variable LiveWindow (setInterval), which every registration's heartbeat reads.
func TestALiveRowsHeartbeatChecksNoPeer(t *testing.T) {
	setInterval(t, &LiveWindow, 24*time.Hour)
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K1 K0", fake)
	underRegistryLock(t, database, func(tx pgx.Tx) { livePeer(t, tx, "K9") })

	last := heartbeatAt(t, database, registration.ID)
	wait := processWaitWithin(t, 10*time.Second)
	for stamped := range 3 {
		finishHeartbeat(wait, fake)
		at := heartbeatAt(t, database, registration.ID)
		if !at.After(last) {
			t.Fatalf("the live process's heartbeat stamped its row %d times, want 3: heartbeat %v is not after %v", stamped, at, last)
		}
		last = at
	}
	requireNotLost(t, registration, "a live process beside a disagreeing peer")
}

// A schema refresh and a heartbeat that has to rejoin, running at once, both finish. The two
// want the same two things: the registry pool's one connection and the registration's lock.
// renew takes the connection for its transaction and then the lock to read the instance it
// rejoins with, so a refresh that held the lock while it waited for the connection would wait
// on the heartbeat that waits on it, and neither would move until the refresh's own context ran
// out - with the heartbeat sitting on the registry's advisory lock all the while, so every
// other process misses a beat.
//
// The interleaving is arranged, not raced for: the refresh is held inside the function that
// reads the numbers, which it calls under the lock, and the heartbeat is started and given the
// pool's connection before the refresh is let go.
func TestARefreshAndALapsedHeartbeatAtOnceBothFinish(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, gate, nil)}
	registration := mustRegisterHolding(t, traced, "c1", "K0", clocktest.New(time.Now()))
	// The heartbeat's own goroutine is stopped, so the two runs below are the only callers of
	// the registry's pool and the test drives renew itself. Deregister stops it again, which
	// costs nothing, and closes the pool.
	registration.stop()
	<-registration.stopped
	// A row still live is stamped and nothing else is read: the heartbeat reads the instance
	// only where its row dropped out of Live and it has to rejoin (renew).
	ageHeartbeat(t, database, registration.ID, LiveWindow+time.Second)

	// Each call is bounded, so the pair that waits on each other ends rather than hanging the
	// test; the bound is far above what either takes.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reading, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	refreshed := make(chan error, 1)
	go func() {
		refreshed <- registration.RefreshSchema(ctx, func() (int, int) {
			close(reading)
			<-release
			return 7, 7
		})
	}()
	select {
	case <-reading:
	case err := <-refreshed:
		t.Fatalf("the refresh returned %v before reading the schema numbers", err)
	case <-ctx.Done():
		t.Fatalf("the refresh did not reach the schema numbers: %v", ctx.Err())
	}
	beganRenewal := make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "begin" }, func(context.Context, *pgx.Conn) {
		close(beganRenewal)
	})
	renewed := make(chan error, 1)
	go func() {
		refusal, err := registration.renew(ctx)
		renewed <- errors.Join(refusal, err)
	}()
	// If the refresh doesn't already hold the connection, wait until the
	// heartbeat takes it to begin its transaction before releasing the refresh.
	if registration.pool.Stat().AcquiredConns() == 0 {
		select {
		case <-beganRenewal:
		case <-ctx.Done():
			t.Fatal("the registry's one connection was taken by neither run within five seconds")
		}
	}
	letGo()

	started := time.Now()
	bound := time.NewTimer(time.Second)
	defer bound.Stop()
	for _, run := range []struct {
		name   string
		result <-chan error
	}{{"the refresh", refreshed}, {"the heartbeat", renewed}} {
		select {
		case err := <-run.result:
			if err != nil {
				t.Fatalf("%s run beside the other: %v", run.name, err)
			}
		case <-bound.C:
			t.Fatalf("%s had not finished a second after the two were let go (%v): the refresh and the heartbeat take the registry's connection and the registration's lock in two orders",
				run.name, time.Since(started))
		}
	}
	if got := liveProcess(t, database, registration.ID); got.SchemaVersion != 7 || got.SchemaCreatable != 7 {
		t.Errorf("the row after both ran holds schema version %d and creatable %d, want 7 and 7", got.SchemaVersion, got.SchemaCreatable)
	}
}

// EarlierLegionIntake uses the prune age to count a process until its row can be pruned.
// The store cannot import this package, so the two declarations must agree.
func TestTheOwnerLockLegacyWindowIsThePruneAge(t *testing.T) {
	t.Parallel()
	if store.OwnerLockLegacyWindow != PruneAge {
		t.Errorf("store.OwnerLockLegacyWindow is %s and PruneAge %s; want them equal", store.OwnerLockLegacyWindow, PruneAge)
	}
}

// A process registers at this build's Legion state intake (LegionStateIntake), which no Instance
// carries, so a fleet of this build alone holds no earlier one. A row of a build before it names
// no legion_state_intake and reads the column's default, 0: EarlierLegionIntake counts it while its
// heartbeat is within store.OwnerLockLegacyWindow of the database's now(), not once it is older.
func TestEarlierLegionIntakeCountsARowOfAnEarlierBuildUntilItIsPruned(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registration := mustRegister(t, database, "c1", "K0")
	earlier := func(what string) bool {
		t.Helper()
		found, err := EarlierLegionIntake(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("%s: read the fleet's Legion intakes: %v", what, err)
		}
		return found
	}
	var intake int
	if err := database.Pool.QueryRow(context.Background(),
		`select legion_state_intake from server_processes where instance = $1`, registration.ID).Scan(&intake); err != nil {
		t.Fatalf("read the registered row's Legion state intake: %v", err)
	}
	if intake != LegionStateIntake {
		t.Errorf("the registered row's legion_state_intake is %d, want this build's %d", intake, LegionStateIntake)
	}
	if earlier("a fleet of this build alone") {
		t.Error("a fleet of this build alone holds an earlier Legion intake, want none")
	}

	// A process of the build before this one: it writes the owner lock protocol, and no Legion
	// state intake.
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1)
		returning instance::text`, fingerprints(t, "K0")).Scan(&id); err != nil {
		t.Fatalf("insert a row as the build before this one writes it: %v", err)
	}
	if !earlier("a live row of an earlier build") {
		t.Error("a live row of an earlier build is not an earlier Legion intake, want it to be")
	}
	ageHeartbeat(t, database, id, store.OwnerLockLegacyWindow-time.Minute)
	if !earlier("a row of an earlier build that stopped heartbeating inside the window") {
		t.Errorf("a row of an earlier build silent for %s is not an earlier Legion intake, want it counted until %s", store.OwnerLockLegacyWindow-time.Minute, store.OwnerLockLegacyWindow)
	}
	ageHeartbeat(t, database, id, store.OwnerLockLegacyWindow+time.Minute)
	if earlier("a row of an earlier build silent past the window") {
		t.Errorf("a row of an earlier build silent for %s is an earlier Legion intake, want none past %s", store.OwnerLockLegacyWindow+time.Minute, store.OwnerLockLegacyWindow)
	}
}

// A process registers this build's VersionForms (2) in a row of its own in
// server_process_version_forms, and registers it again each time it is admitted again: after its
// heartbeat lapsed, over the row that is there, and after a prune, which deleted that row. A
// process of an earlier build, whose registration names no such table, has no row there.
func TestAProcessRecordsThatItReadsDeltaRows(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K0", fake)
	requireRegistered := func(what string) {
		t.Helper()
		if forms, registered := versionFormsRow(t, database, registration.ID); !registered || forms != VersionForms {
			t.Errorf("%s: its row in server_process_version_forms = (registered %t, version_forms %d), want (true, %d)",
				what, registered, forms, VersionForms)
		}
	}
	requireRegistered("the registered process")

	// A lapsed heartbeat whose row in server_process_version_forms holds 0: Registration.renew
	// admits the process again (admit), which writes VersionForms over it.
	underRegistryLock(t, database, func(tx pgx.Tx) {
		lapse(t, tx, registration.ID)
		if _, err := tx.Exec(context.Background(),
			`update server_process_version_forms set version_forms = 0 where instance = $1`, registration.ID); err != nil {
			t.Fatalf("set the lapsed process's version_forms to 0: %v", err)
		}
	})
	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a lapsed process re-admitted")
	requireNotLost(t, registration, "a lapsed process re-admitted")
	requireRegistered("the process admitted again after its heartbeat lapsed")

	// A pruned process, every row of which prunedRow deletes: Registration.renew admits it again
	// (admit), which writes them again.
	underRegistryLock(t, database, func(tx pgx.Tx) {
		prunedRow(t, tx, registration.ID)
	})
	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a pruned process re-admitted")
	requireNotLost(t, registration, "a pruned process re-admitted")
	requireRegistered("the process admitted again after a prune")

	// An earlier build's registration names its own columns of server_processes and no other
	// table, so its process has no row in server_process_version_forms.
	var earlierID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)
		returning instance::text`, fingerprints(t, "K0")).Scan(&earlierID); err != nil {
		t.Fatalf("insert an earlier build's process row: %v", err)
	}
	if forms, registered := versionFormsRow(t, database, earlierID); registered {
		t.Errorf("an earlier build's process has a row in server_process_version_forms at version_forms %d, want none", forms)
	}
}

// A process registers at this build's reading of the keyword table's issue versions
// (KeywordSpecVectors), which no Instance carries, so a fleet of this build alone holds no earlier
// one. A process of an earlier build writes no keyword registration row, so its reading is 0:
// EarlierKeywordSpecVectors counts it while its heartbeat is within store.OwnerLockLegacyWindow of
// the database's now(), the window the owner lock counts an earlier build's row in, and not once
// its heartbeat is older.
func TestEarlierKeywordSpecVectorsCountsARowOfAnEarlierBuildUntilItIsPruned(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registration := mustRegister(t, database, "c1", "K0")
	earlier := func(what string) bool {
		t.Helper()
		found, err := EarlierKeywordSpecVectors(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("%s: read the fleet's readings of the keyword versions: %v", what, err)
		}
		return found
	}
	if exists, vectors := processestest.KeywordRegistration(t, database, registration.ID); !exists || vectors != KeywordSpecVectors {
		t.Fatalf("the registered process's keyword registration = (%t, %d), want (true, %d)", exists, vectors, KeywordSpecVectors)
	}
	if earlier("a fleet of this build alone") {
		t.Error("a fleet of this build alone holds a build that reads no narrowed keyword version, want none")
	}

	// A process of the build before this one: it writes the owner lock protocol and the Legion
	// state intake, and no keyword registration row.
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)
		returning instance::text`, fingerprints(t, "K0")).Scan(&id); err != nil {
		t.Fatalf("insert a row as the build before this one writes it: %v", err)
	}
	if !earlier("a live row of an earlier build") {
		t.Error("a live row of an earlier build does not count as one that reads no narrowed keyword version, want it to")
	}
	ageHeartbeat(t, database, id, store.OwnerLockLegacyWindow-time.Minute)
	if !earlier("a row of an earlier build that stopped heartbeating inside the window") {
		t.Errorf("a row of an earlier build silent for %s does not count, want it counted until %s", store.OwnerLockLegacyWindow-time.Minute, store.OwnerLockLegacyWindow)
	}
	ageHeartbeat(t, database, id, store.OwnerLockLegacyWindow+time.Minute)
	if earlier("a row of an earlier build silent past the window") {
		t.Errorf("a row of an earlier build silent for %s counts, want none past %s", store.OwnerLockLegacyWindow+time.Minute, store.OwnerLockLegacyWindow)
	}
}

// Live reads each process's keyword registration: KeywordSpecVectors for this build, and 0
// for a registered row at 0. NarrowingKeywordVersions names the live processes at
// KeywordSpecVectors alone: neither the live earlier process nor a registered process whose
// heartbeat is older than LiveWindow.
func TestNarrowingKeywordVersionsNamesTheLiveProcessesOfThisBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	registration := mustRegister(t, database, "c1", "K0")
	insert := func(what string, vectors int) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			with registered as (
				insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
				values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)
				returning instance
			), keywords as (
				insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
				select instance, $2::integer from registered
			)
			select instance::text from registered`, fingerprints(t, "K0"), vectors).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", what, err)
		}
		return id
	}
	earlier := insert("a row of a build before this one, at keyword_spec_vectors 0", 0)
	lapsed := insert("a row of this build", KeywordSpecVectors)
	ageHeartbeat(t, database, lapsed, LiveWindow+time.Second)

	if got := liveProcess(t, database, registration.ID).KeywordSpecVectors; got != KeywordSpecVectors {
		t.Errorf("the registered process reads keyword_spec_vectors %d, want this build's %d", got, KeywordSpecVectors)
	}
	if got := liveProcess(t, database, earlier).KeywordSpecVectors; got != 0 {
		t.Errorf("the row of the earlier build reads keyword_spec_vectors %d, want its registration's 0", got)
	}
	narrowing, err := NarrowingKeywordVersions(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the live processes that narrow keyword versions: %v", err)
	}
	var ids []string
	for _, process := range narrowing {
		ids = append(ids, process.ID)
	}
	if !slices.Equal(ids, []string{registration.ID}) {
		t.Errorf("NarrowingKeywordVersions = %v, want only the registered process %s: not the earlier build's %s, nor %s, silent past LiveWindow",
			ids, registration.ID, earlier, lapsed)
	}
}

// A process registers at this build's fence protocol (FenceProtocol), which no Instance carries, in
// its row of server_process_fence_protocols, so neither its registration nor the heartbeat that
// writes its pruned rows again reads as a build that does not check the Legion fence: the process
// has its fence row at 1 both times, and EarlierFenceBuilds lists neither. A process with no such
// row would hold every raise of a project's fence to a higher epoch at 503
// FENCE_NOT_CHECKED (legion.RaiseFence), and once a fence stands the database refuses its insert
// (the trigger of migration 20261208055908). A registration that records no process records no
// fence row either: one whose precondition answers false, which tryRegister asks before admit
// writes, one whose dashboard build is not published, whose admission rolls back, and one a live
// peer's key set refuses although its precondition passed, which answers ErrKeySetMismatch as one
// with no precondition does.
func TestAProcessRegistersTheFenceProtocol(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K0", fake)
	heartbeatADayAhead(t, database, registration.ID)
	checksTheFence := func(what string) {
		t.Helper()
		if exists, protocol := fenceRegistration(t, database, registration.ID); !exists || protocol != FenceProtocol {
			t.Errorf("%s: the fence registration = (%t, %d), want (true, this build's %d)", what, exists, protocol, FenceProtocol)
		}
		earlier, err := EarlierFenceBuilds(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("%s: read the processes of a build that does not check the fence: %v", what, err)
		}
		if len(earlier) != 0 {
			t.Errorf("%s: the processes of a build that does not check the fence are %+v, want none", what, earlier)
		}
	}
	checksTheFence("the registered row")

	fenceRows := func() int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from server_process_fence_protocols`).Scan(&rows); err != nil {
			t.Fatalf("count the fence registrations: %v", err)
		}
		return rows
	}
	before := fenceRows()
	passing := func(context.Context, pgx.Tx) (bool, error) { return true, nil }
	failing := func(context.Context, pgx.Tx) (bool, error) { return false, nil }
	for _, c := range []struct {
		what     string
		instance Instance
		check    Precondition
	}{
		{"a registration whose precondition answers false", Instance{Commit: "c1", SigningKeys: fingerprints(t, "K0")}, failing},
		{"a registration whose dashboard build is not published", Instance{Commit: "c1", DashboardBuild: "unpublished", SigningKeys: fingerprints(t, "K0")}, passing},
	} {
		other, err := Register(context.Background(), database.Pool, c.instance, c.check)
		if other != nil {
			t.Cleanup(func() { _ = other.Deregister(context.Background()) })
		}
		if other != nil || !errors.Is(err, ErrNotYet) {
			t.Errorf("%s: Register = %v, %v, want ErrNotYet", c.what, other, err)
		}
	}
	refusal, err := tryRegister(context.Background(), registration.pool, "00000000-0000-0000-0000-000000000003",
		Instance{Commit: "c2", SigningKeys: fingerprints(t, "K1")}, passing)
	if err != nil || !errors.Is(refusal, ErrKeySetMismatch) {
		t.Errorf("a registration beside a live peer whose key set it does not share, with a passing precondition: (%v, %v), want ErrKeySetMismatch", refusal, err)
	}
	if after := fenceRows(); after != before {
		t.Errorf("registrations that recorded no process left %d fence registrations, want the %d before them", after, before)
	}

	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, registration.ID) })
	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a process whose row was pruned")
	requireNotLost(t, registration, "a process whose row was pruned")
	checksTheFence("the row written again after a prune")
}

// A process of a build before this one writes no row in server_process_fence_protocols:
// EarlierFenceBuilds lists it, by its instance and its build, live or lapsed, for as long as its
// server_processes row is in the registry, and not once that row is gone (deregistered, or pruned
// after PruneAge). It lists no process of this build.
func TestEarlierFenceBuildsListsARowOfAnEarlierBuildUntilItIsGone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustRegister(t, database, "c1", "K0")
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)
		returning instance::text`, fingerprints(t, "K0")).Scan(&id); err != nil {
		t.Fatalf("insert a row as the build before this one writes it: %v", err)
	}
	earlier := func(what string) []Process {
		t.Helper()
		found, err := EarlierFenceBuilds(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("%s: read the processes of a build that does not check the fence: %v", what, err)
		}
		return found
	}
	for _, row := range []struct {
		what string
		age  time.Duration
	}{
		{"a live row of an earlier build", 0},
		{"a row of an earlier build silent past the live window", LiveWindow + time.Minute},
		{"a row of an earlier build silent past the prune age, not yet pruned", PruneAge + time.Minute},
	} {
		ageHeartbeat(t, database, id, row.age)
		if found := earlier(row.what); len(found) != 1 || found[0].ID != id || found[0].Build() != "commit c0" {
			t.Errorf("%s: the processes of a build that does not check the fence are %+v, want %s of commit c0 alone", row.what, found, id)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, id); err != nil {
		t.Fatalf("prune the earlier build's row: %v", err)
	}
	if found := earlier("a fleet whose earlier build's row is gone"); len(found) != 0 {
		t.Errorf("once the earlier build's row is gone, the processes of a build that does not check the fence are %+v, want none", found)
	}
}

func TestLiveGoingRunShapeSerializesWithRegistration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	shape := func(want int) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		got, err := LiveGoingRunShape(ctx, tx)
		if err != nil || got != want {
			t.Fatalf("live run shape = %d, %v, want %d", got, err, want)
		}
	}
	shape(0)
	keys := []string{"shared-key"}
	inactive, err := registerInstance(t, database, Instance{SigningKeys: keys, Clock: clocktest.Held()})
	if err != nil {
		t.Fatal(err)
	}
	var shapeless bool
	if err := database.Pool.QueryRow(ctx, `select going_run_shape is null from server_processes where instance = $1`, inactive.ID).Scan(&shapeless); err != nil || !shapeless {
		t.Fatalf("inactive registration has NULL run shape = %t, %v; want true", shapeless, err)
	}
	shape(0)

	insert := func(capability int, lapsed bool) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into server_processes (instance, signing_keys, owner_lock_protocol, going_run_shape, heartbeat_at)
			values (gen_random_uuid(), $1, $2, $3, now() + case when $4 then interval '-1 hour' else interval '1 hour' end)
		`, keys, store.OwnerLockProtocol, capability, lapsed); err != nil {
			t.Fatal(err)
		}
	}
	const older, newer = 2, 7
	insert(newer, true)
	shape(0)
	insert(older, false)
	shape(older)
	insert(newer, false)
	shape(newer)

	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
		t.Fatal(err)
	}
	instance := Instance{SigningKeys: keys, GoingRunShape: newer + 1}
	const gateInstance = "00000000-0000-0000-0000-000000000001"
	if refusal, err := admit(ctx, gate, gateInstance, instance); refusal != nil || err != nil {
		t.Fatalf("register a capable process under the gate: %v, %v", refusal, err)
	}
	if _, err := gate.Exec(ctx, `update server_processes set heartbeat_at = now() + interval '1 hour' where instance = $1`, gateInstance); err != nil {
		t.Fatal(err)
	}
	recovery, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recovery.Rollback(context.Background()) })
	type readResult struct {
		shape int
		err   error
	}
	read := make(chan readResult, 1)
	go func() {
		got, err := LiveGoingRunShape(ctx, recovery)
		read <- readResult{got, err}
	}()
	if result, returned := storetest.WaitForQueuedBehind(t, gate, recovery.Conn().PgConn().PID(), read); returned {
		t.Fatalf("capability read returned before registration released the gate: %+v", result)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "capability read after registration committed", read)
	if result.err != nil || result.shape != instance.GoingRunShape {
		t.Fatalf("capability read after registration = %+v, want shape %d", result, instance.GoingRunShape)
	}

	conn, err := inactive.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	registered := make(chan error, 1)
	go func() {
		refusal, err := tryRegister(ctx, inactive.pool, "00000000-0000-0000-0000-000000000002", instance, nil)
		registered <- errors.Join(refusal, err)
	}()
	if err, returned := storetest.WaitForQueuedBehind(t, recovery, pid, registered); returned {
		t.Fatalf("registration passed recovery's fleet decision before commit: %v", err)
	}
	if err := recovery.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "registration after recovery committed", registered); err != nil {
		t.Fatal(err)
	}

	registration, err := registerInstance(t, database, Instance{
		SigningKeys: keys, GoingRunShape: instance.GoingRunShape + 1, Clock: clocktest.Held(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ageHeartbeat(t, database, registration.ID, LiveWindow+time.Hour)
	decision, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = decision.Rollback(context.Background()) })
	if got, err := LiveGoingRunShape(ctx, decision); err != nil || got != instance.GoingRunShape {
		t.Fatalf("shape without the lapsed process = %d, %v", got, err)
	}
	held, err := registration.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid = held.Conn().PgConn().PID()
	held.Release()
	renewed := make(chan error, 1)
	go func() {
		refusal, err := registration.renew(ctx)
		renewed <- errors.Join(refusal, err)
	}()
	if err, returned := storetest.WaitForQueuedBehind(t, decision, pid, renewed); returned {
		t.Fatalf("renewal passed recovery's fleet decision before commit: %v", err)
	}
	if err := decision.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "renewal after recovery committed", renewed); err != nil {
		t.Fatal(err)
	}
	shape(instance.GoingRunShape + 1)
}

func TestMergeableBarrierFollowsRegistryAdmissionAndCleanup(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var since time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&since); err != nil {
		t.Fatal(err)
	}
	registration, err := Register(t.Context(), database.Pool, Instance{
		Commit: "print", SigningKeys: []string{"shared-test-key"}, MergeableReadSince: since,
		Clock: clocktest.Held(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	requireBarrier := func(want bool) {
		t.Helper()
		var count int
		var got *time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), max(read_since) from server_process_mergeable_barriers where instance = $1`,
			registration.ID).Scan(&count, &got); err != nil {
			t.Fatal(err)
		}
		if (count == 1) != want || want && (got == nil || !got.Equal(since)) {
			t.Fatalf("barrier rows=%d cutoff=%v; want present=%t cutoff=%v", count, got, want, since)
		}
	}
	requireBarrier(true)
	if _, err := database.Pool.Exec(t.Context(), `delete from server_process_mergeable_barriers where instance = $1`, registration.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update server_processes set heartbeat_at = clock_timestamp() - interval '1 hour' where instance = $1`, registration.ID); err != nil {
		t.Fatal(err)
	}
	if refusal, err := registration.renew(t.Context()); refusal != nil || err != nil {
		t.Fatalf("re-admission: refusal=%v error=%v", refusal, err)
	}
	requireBarrier(true)
	if err := registration.Deregister(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireBarrier(false)
	// An earlier prune knows no feature row. The live join ignores its orphan, and a new prune
	// removes it without requiring a foreign-key lock on the page-read registry.
	if _, err := database.Pool.Exec(t.Context(), `insert into server_process_mergeable_barriers (instance, read_since) values ($1, $2)`, registration.ID, since); err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	requireBarrier(false)
}
