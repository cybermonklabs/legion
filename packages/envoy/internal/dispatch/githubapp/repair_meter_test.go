package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	meterBuild        = "build-a"
	meterToken        = "ghs_meter"
	meterInstallation = int64(4242)
	meterPath         = "/repos/o/r/check-runs/1"
)

// meterGitHub is a fake GitHub that counts the requests that reach it by path and by connection,
// answers an installation lookup and a token mint as GitHub does, and every other path 200 with
// an empty object, unless answer answers it first.
type meterGitHub struct {
	mu       sync.Mutex
	arrivals map[string]int
	remotes  map[string]int
	answer   func(w http.ResponseWriter, r *http.Request, arrival int) bool
}

func newMeterGitHub() *meterGitHub {
	return &meterGitHub{arrivals: map[string]int{}, remotes: map[string]int{}}
}

func (g *meterGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.arrivals[r.URL.Path]++
	arrival := g.arrivals[r.URL.Path]
	g.remotes[r.RemoteAddr]++
	answer := g.answer
	g.mu.Unlock()
	if answer != nil && answer(w, r, arrival) {
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		id := strings.TrimPrefix(r.URL.Path, "/app/installations/")
		fmt.Fprintf(w, `{"id":%s,"app_slug":"dispatch-test","permissions":{"contents":"read","checks":"read"}}`, id)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_minted_%d","expires_at":%q}`, arrival, time.Now().Add(time.Hour).Format(time.RFC3339))
	default:
		_, _ = io.WriteString(w, `{}`)
	}
}

func (g *meterGitHub) count(path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.arrivals[path]
}

func (g *meterGitHub) total() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, arrivals := range g.arrivals {
		n += arrivals
	}
	return n
}

func (g *meterGitHub) connections() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.remotes)
}

// meterRig is one process's CI repair meter over its own database, whose fence opened 70 minutes
// ago with meterBuild its one metered build, with the process's own live row in the registry, and
// a client of a fake GitHub that counts through the meter, with meterToken registered as
// meterInstallation's.
type meterRig struct {
	db     *store.Store
	meter  *RepairMeter
	id     string
	github *meterGitHub
	base   string
	client *Client
}

func newMeterRig(t *testing.T, options ...RepairMeterOption) *meterRig {
	t.Helper()
	db := storetest.Open(t)
	openFenceAgo(t, db, 70*time.Minute, meterBuild)
	meter, id := newRowMeter(t, db, options...)
	github := newMeterGitHub()
	base := githubtest.Server(t, githubtest.Spec{Handle: github.handle})
	return &meterRig{db: db, meter: meter, id: id, github: github, base: base, client: meterClient(t, base, meter)}
}

// newRowMeter is a meter of meterBuild whose process has a live row of its own in db's registry,
// and that row's instance.
func newRowMeter(t *testing.T, db *store.Store, options ...RepairMeterOption) (*RepairMeter, string) {
	t.Helper()
	id := liveRow(t, db, meterBuild)
	options = append([]RepairMeterOption{WithRegistration(id, func() error { return nil })}, options...)
	return NewRepairMeter(db.Pool, "holder-"+id[:8], meterBuild, options...), id
}

func meterClient(t *testing.T, base string, meter *RepairMeter, options ...Option) *Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	options = append([]Option{WithRepairMeter(meter), WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}, options...)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.meter", PEM: pemText}, base, options...)
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	client.RegisterInstallationToken(meterToken, meterInstallation, time.Now().Add(time.Hour))
	return client
}

func meterExec(t testing.TB, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// liveRow inserts a registry row of commit whose heartbeat is an hour ahead, and answers its
// instance.
func liveRow(t testing.TB, db *store.Store, commit string) string {
	t.Helper()
	var id string
	if err := db.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', now() + interval '1 hour', $2)
		returning instance::text`, commit, store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatalf("insert a registry row of %q: %v", commit, err)
	}
	return id
}

// openFenceAgo opens the fence ago before the database's clock, with builds its metered builds.
func openFenceAgo(t testing.TB, db *store.Store, ago time.Duration, builds ...string) {
	t.Helper()
	meterExec(t, db, `update ci_repair_open set opened_at = clock_timestamp() - make_interval(secs => $1),
		opened_by = 'test', builds = $2`, ago.Seconds(), append([]string{}, builds...))
}

func fenceOpenedAt(t testing.TB, db *store.Store) *time.Time {
	t.Helper()
	var opened *time.Time
	if err := db.Pool.QueryRow(context.Background(), `select opened_at from ci_repair_open`).Scan(&opened); err != nil {
		t.Fatalf("read the fence: %v", err)
	}
	return opened
}

func setAllowance(t testing.TB, db *store.Store, installation int64, calls int) {
	t.Helper()
	meterExec(t, db, `insert into ci_repair_allowances (installation_id, calls, set_at, reason)
		values ($1, $2, now(), 'test') on conflict (installation_id) do update set calls = excluded.calls, set_at = excluded.set_at`,
		installation, calls)
}

// seedCalls stores calls in installation's minute row minutes from the database's current minute.
func seedCalls(t testing.TB, db *store.Store, installation int64, minutes, calls int) {
	t.Helper()
	meterExec(t, db, `insert into ci_repair_calls (installation_id, minute, calls)
		values ($1, date_trunc('minute', clock_timestamp()) + make_interval(mins => $2), $3)
		on conflict (installation_id, minute) do update set calls = excluded.calls`, installation, minutes, calls)
}

// repairCalls is each key's count over every row of ci_repair_calls.
func repairCalls(t testing.TB, db *store.Store) map[int64]int {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select installation_id, sum(calls)::int from ci_repair_calls group by 1`)
	if err != nil {
		t.Fatalf("read ci_repair_calls: %v", err)
	}
	defer rows.Close()
	calls := map[int64]int{}
	for rows.Next() {
		var key int64
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			t.Fatalf("read ci_repair_calls: %v", err)
		}
		calls[key] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ci_repair_calls: %v", err)
	}
	return calls
}

// awaitEarlyMinute returns within the first 45 s of a database minute, so the next few seconds'
// requests count against the same current minute row as the rows seeded around it.
func awaitEarlyMinute(t testing.TB, db *store.Store) {
	t.Helper()
	for range 3 {
		var second float64
		if err := db.Pool.QueryRow(context.Background(), `select extract(second from clock_timestamp())::float8`).Scan(&second); err != nil {
			t.Fatalf("read the database clock: %v", err)
		}
		if second < 45 {
			return
		}
		time.Sleep(time.Duration((60.5 - second) * float64(time.Second)))
	}
	t.Fatal("the database clock never read a second under 45")
}

// refusalsOf is the reasons of the register's refusals, in order.
func refusalsOf(stops *githubreads.Stops) []string {
	var reasons []string
	for _, r := range stops.Refusals() {
		reasons = append(reasons, r.Reason)
	}
	return reasons
}

func (r *meterRig) read(ctx context.Context) error {
	_, _, _, err := r.client.Read(ctx, meterToken, meterPath)
	return err
}

// Two processes' meters that count one installation at once admit no more requests between them
// than its allowance: the key's lock holds each count from its sum to its commit.
func TestTwoMetersAdmitNoMoreThanTheAllowanceBetweenThem(t *testing.T) {
	rig := newMeterRig(t)
	setAllowance(t, rig.db, meterInstallation, 5)
	second, _ := newRowMeter(t, rig.db)
	for _, meter := range []*RepairMeter{rig.meter, second} {
		meter.hooks.afterSum = func(context.Context, int64) { time.Sleep(100 * time.Millisecond) }
	}
	clients := []*Client{rig.client, meterClient(t, rig.base, second)}
	burst := func() {
		var wg sync.WaitGroup
		for _, client := range clients {
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, _, _, _ = client.Read(t.Context(), meterToken, meterPath)
				}()
			}
		}
		wg.Wait()
	}
	burst()
	if arrivals, sum := rig.github.total(), repairCalls(t, rig.db)[meterInstallation]; arrivals != 5 || sum != 5 {
		t.Fatalf("16 requests through two meters at allowance 5 made %d arrivals and counted %d; want 5 and 5", arrivals, sum)
	}
	setAllowance(t, rig.db, meterInstallation, 21)
	burst()
	if arrivals, sum := rig.github.total(), repairCalls(t, rig.db)[meterInstallation]; arrivals != 21 || sum != 21 {
		t.Fatalf("control: 16 more requests at allowance 21 made %d arrivals in all and counted %d; want 21 and 21", arrivals, sum)
	}
}

// The count is the key's current minute row and the 62 before it, 63 rows, with any row after
// the current one; the admission's own row is the minute of the one database sample it checked.
func TestTheCountReadsTheCurrentMinuteAndTheSixtyTwoBefore(t *testing.T) {
	rig := newMeterRig(t)
	setAllowance(t, rig.db, meterInstallation, 10)
	shifted, _ := newRowMeter(t, rig.db)
	shifted.dbShift = -2 * time.Minute
	shifted.hostNow = func() time.Time { return time.Now().Add(-2 * time.Minute) }
	shiftedClient := meterClient(t, rig.base, shifted)
	awaitEarlyMinute(t, rig.db)
	cases := []struct {
		name     string
		minutes  int
		seeded   bool
		admitted bool
	}{
		{name: "an empty table", admitted: true},
		{name: "a full row 62 minutes before the current one", minutes: -62, seeded: true},
		{name: "a full row 63 minutes before the current one", minutes: -63, seeded: true, admitted: true},
		{name: "a full row 5 minutes after the current one", minutes: 5, seeded: true},
	}
	for _, c := range cases {
		meterExec(t, rig.db, `delete from ci_repair_calls`)
		if c.seeded {
			seedCalls(t, rig.db, meterInstallation, c.minutes, 10)
		}
		before := rig.github.total()
		_ = rig.read(t.Context())
		if admitted := rig.github.total() == before+1; admitted != c.admitted {
			t.Errorf("with %s the request was admitted: %v; want %v", c.name, admitted, c.admitted)
		}
	}
	meterExec(t, rig.db, `delete from ci_repair_calls`)
	if _, _, _, err := shiftedClient.Read(t.Context(), meterToken, meterPath); err != nil {
		t.Fatalf("a read through a meter whose database sample is 2 minutes behind: %v", err)
	}
	var atSample, all int
	if err := rig.db.Pool.QueryRow(t.Context(), `select
		count(*) filter (where minute = date_trunc('minute', clock_timestamp() - interval '2 minutes')), count(*)
		from ci_repair_calls`).Scan(&atSample, &all); err != nil {
		t.Fatal(err)
	}
	if atSample != 1 || all != 1 {
		t.Fatalf("the admission stored %d rows, %d of them at its checked sample's minute; want its one row there", all, atSample)
	}
}

// unreadLimits is the shared ledger whose holds cannot be read.
type unreadLimits struct{ *holdingLimits }

func (unreadLimits) Wait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, errors.New("the holds table is unreachable")
}

func (unreadLimits) SharedWait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, errors.New("the holds table is unreachable")
}

// A meter that cannot count, or a hold that cannot be read, sends nothing and stops the pass.
func TestTheMeterFailsClosed(t *testing.T) {
	requireStop := func(t *testing.T, rig *meterRig, stops *githubreads.Stops, reason string, path string) {
		t.Helper()
		if n := rig.github.count(path); n != 0 {
			t.Errorf("GitHub saw %d requests, want none", n)
		}
		if stop, ok := stops.PassStop(); !ok || stop.Reason != reason {
			t.Fatalf("the register's refusals are %v; want a pass stop %q", refusalsOf(stops), reason)
		}
	}
	t.Run("pool closed", func(t *testing.T) {
		rig := newMeterRig(t)
		closed := storetest.SecondProcess(t, rig.db)
		meter := NewRepairMeter(closed.Pool, "holder", meterBuild, WithRegistration(rig.id, func() error { return nil }))
		closed.Pool.Close()
		client := meterClient(t, rig.base, meter)
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.Read(ctx, meterToken, meterPath)
		requireStop(t, rig, stops, githubreads.ReasonCountUnavailable, meterPath)
	})
	t.Run("held read failed REST", func(t *testing.T) {
		rig := newMeterRig(t)
		client := meterClient(t, rig.base, rig.meter, WithLimits(unreadLimits{&holdingLimits{}}))
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.Read(ctx, meterToken, meterPath)
		requireStop(t, rig, stops, githubreads.ReasonHeldReadFailed, meterPath)
	})
	t.Run("held read failed GraphQL", func(t *testing.T) {
		rig := newMeterRig(t)
		client := meterClient(t, rig.base, rig.meter, WithLimits(unreadLimits{&holdingLimits{}}))
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		requireStop(t, rig, stops, githubreads.ReasonHeldReadFailed, "/graphql")
	})
	t.Run("lock held by another session", func(t *testing.T) {
		rig := newMeterRig(t)
		holder, err := rig.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(t.Context(), repairCountLock, "4242"); err != nil {
			t.Fatalf("take the key's count lock: %v", err)
		}
		release := time.AfterFunc(3*time.Second, func() { _ = holder.Rollback(context.Background()) })
		defer release.Stop()
		ctx, stops := githubreads.WithStops(t.Context())
		_ = rig.read(ctx)
		requireStop(t, rig, stops, githubreads.ReasonLockTimeout, meterPath)
	})
	t.Run("abort after the insert", func(t *testing.T) {
		rig := newMeterRig(t)
		rig.meter.hooks.afterInsert = func(context.Context, pgx.Tx) error { return errors.New("the count's transaction ended") }
		ctx, stops := githubreads.WithStops(t.Context())
		_ = rig.read(ctx)
		requireStop(t, rig, stops, githubreads.ReasonCountUnavailable, meterPath)
		if calls := repairCalls(t, rig.db); len(calls) != 0 {
			t.Fatalf("an aborted count left rows %v, want none", calls)
		}
	})
}

// A count whose commit answers an error may stand, and its request is not sent.
func TestAnAmbiguousCommitSendsNothing(t *testing.T) {
	rig := newMeterRig(t)
	rig.meter.hooks.commit = func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return errors.New("the commit's answer was lost")
	}
	ctx, stops := githubreads.WithStops(t.Context())
	_ = rig.read(ctx)
	if arrivals, rows := rig.github.total(), repairCalls(t, rig.db)[meterInstallation]; arrivals != 0 || rows != 1 {
		t.Fatalf("an ambiguous commit made %d arrivals and left %d counted; want 0 and 1", arrivals, rows)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonAmbiguousCommit {
		t.Fatalf("the register's refusals are %v; want a pass stop %q", refusalsOf(stops), githubreads.ReasonAmbiguousCommit)
	}
}

// Every App-signed request is counted under key 0 against the lookup allowance, and its refusal
// stops the pass.
func TestEveryAppSignedRequestIsCountedUnderKeyZero(t *testing.T) {
	rig := newMeterRig(t, WithLookupAllowance(3))
	ctx, stops := githubreads.WithStops(t.Context())
	if _, err := rig.client.Token(ctx, 7); err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	if calls := repairCalls(t, rig.db); calls[githubreads.AppKey] != 2 || len(calls) != 1 {
		t.Fatalf("a cold mint counted %v, want {0: 2}: its grant read and its mint", calls)
	}
	_, _ = rig.client.Token(ctx, 8)
	if n := rig.github.count("/app/installations/8/access_tokens"); n != 0 {
		t.Fatalf("GitHub saw %d mints for installation 8 past the lookup allowance, want none", n)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonAllowance || stop.Key != githubreads.AppKey {
		t.Fatalf("the register's refusals are %v; want a pass stop %q under key 0", stops.Refusals(), githubreads.ReasonAllowance)
	}
}

// The census is each key's count over the current minute row and the 62 before it, with any row
// after it, as an admission counts.
func TestTheCensusIsEachKeysSumOverTheSixtyThreeRows(t *testing.T) {
	db := storetest.Open(t)
	awaitEarlyMinute(t, db)
	seedCalls(t, db, meterInstallation, -63, 100)
	seedCalls(t, db, meterInstallation, -62, 7)
	seedCalls(t, db, meterInstallation, 0, 3)
	seedCalls(t, db, 777, -10, 5)
	seedCalls(t, db, 777, 3, 2)
	census, err := RepairCensus(t.Context(), db.Pool)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	want := map[int64]int{meterInstallation: 10, 777: 7}
	if len(census) != len(want) || census[meterInstallation] != 10 || census[777] != 7 {
		t.Fatalf("census %v, want %v", census, want)
	}
}

// The clock check admits a database sample t taken between host readings w0 and w1 only when
// w1 - 5 s <= t <= w0 + 5 s, so the 5 s bound holds at both ends of the sampling interval.
func TestTheClockCheckBoundsTheSampleAtBothEnds(t *testing.T) {
	at := func(seconds float64) time.Time {
		return time.Unix(0, 0).Add(time.Duration(seconds * float64(time.Second)))
	}
	cases := []struct {
		w0, t, w1 float64
		admitted  bool
	}{
		{w0: 64.999, t: 59.999, w1: 65.001},
		{w0: 3714.998, t: 3720.001, w1: 3715.001},
		{w0: 65, t: 60, w1: 65, admitted: true},
		{w0: 3715, t: 3720, w1: 3715.001, admitted: true},
	}
	for _, c := range cases {
		if got := repairClockAdmits(at(c.w0), at(c.t), at(c.w1)); got != c.admitted {
			t.Errorf("repairClockAdmits(w0 %.3f, t %.3f, w1 %.3f) = %v, want %v", c.w0, c.t, c.w1, got, c.admitted)
		}
	}
}

// A database sample more than 5 s from the host's readings charges the key's largest allowance in
// its minute before it refuses, so the rows the window misses while the clocks disagree are paid
// for; only a checked sample prunes.
func TestADatabaseClockOutsideTheHostsChargesTheLargestAllowance(t *testing.T) {
	rig := newMeterRig(t)
	ctx, stops := githubreads.WithStops(t.Context())
	rig.meter.dbShift = 4500 * time.Millisecond
	_ = rig.read(ctx)
	rig.meter.dbShift = -4500 * time.Millisecond
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 2 {
		t.Fatalf("control: samples 4.5 s ahead and behind made %d arrivals, want 2 (register %v)", n, refusalsOf(stops))
	}
	rig.meter.dbShift = 10 * time.Second
	_ = rig.read(ctx)
	if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonClock {
		t.Fatalf("a sample 10 s ahead: the register's refusals are %v; want a pass stop %q", refusalsOf(stops), githubreads.ReasonClock)
	}
	if n := rig.github.total(); n != 2 {
		t.Fatalf("a sample 10 s ahead was sent: %d arrivals, want 2", n)
	}
	if calls := repairCalls(t, rig.db)[meterInstallation]; calls < RepairAllowanceCap {
		t.Fatalf("a sample 10 s ahead counted %d, want at least the cap %d charged", calls, RepairAllowanceCap)
	}
	rig.meter.dbShift = 0
	setAllowance(t, rig.db, meterInstallation, RepairAllowanceCap)
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 2 {
		t.Fatalf("once the clocks agree, at the cap allowance, a request after the charge was sent: %d arrivals, want 2", n)
	}
	meterExec(t, rig.db, `delete from ci_repair_calls`)
	seedCalls(t, rig.db, meterInstallation, -30, 7)
	seedCalls(t, rig.db, meterInstallation, -180, 7)
	rig.meter.dbShift = 3 * time.Hour
	_ = rig.read(ctx)
	var recent int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from ci_repair_calls
		where minute = date_trunc('minute', clock_timestamp()) - interval '30 minutes'`).Scan(&recent); err != nil {
		t.Fatal(err)
	}
	if recent != 1 {
		t.Fatal("a sample 3 hours ahead pruned the row of 30 minutes ago")
	}
	rig.meter.dbShift = 0
	meterExec(t, rig.db, `delete from ci_repair_calls where minute > clock_timestamp()`)
	_ = rig.read(ctx)
	var old int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from ci_repair_calls
		where minute < date_trunc('minute', clock_timestamp()) - interval '2 hours'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if old != 0 {
		t.Fatal("control: a checked sample left the row of 3 hours ago")
	}
}

// The meter admits nothing while the fence is closed.
func TestTheFenceAdmitsNothingWhileClosed(t *testing.T) {
	rig := newMeterRig(t)
	meterExec(t, rig.db, `update ci_repair_open set opened_at = null`)
	ctx, stops := githubreads.WithStops(t.Context())
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 0 {
		t.Fatalf("a closed fence let %d requests through, want none", n)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonClosed {
		t.Fatalf("the register's refusals are %v; want a pass stop %q", refusalsOf(stops), githubreads.ReasonClosed)
	}
	if fence := rig.meter.BeginPass(t.Context()); fence.Closed != FenceClosed {
		t.Fatalf("BeginPass answered fence %+v, want closed %q", fence, FenceClosed)
	}
}

// open refuses while the registry is empty, while any row's commit is blank or no metered
// build's, and on a database clock outside the host's; it stores the exact sample it checked, and
// an open fence keeps its first opening.
func TestOpenChecksTheRegistryAndStoresTheSampleItChecked(t *testing.T) {
	db := storetest.Open(t)
	meterExec(t, db, `delete from server_processes`)
	meterExec(t, db, `update ci_repair_open set opened_at = null, builds = '{build-a}'`)
	refused := func(what, contains string, hostNow func() time.Time) {
		t.Helper()
		_, err := openRepairFence(t.Context(), db.Pool, "operator", hostNow)
		if !errors.Is(err, ErrRepairFenceRefused) || !strings.Contains(err.Error(), contains) {
			t.Fatalf("open %s answered %v; want ErrRepairFenceRefused naming %q", what, err, contains)
		}
		if opened := fenceOpenedAt(t, db); opened != nil {
			t.Fatalf("open %s opened the fence at %v", what, *opened)
		}
	}
	refused("with an empty registry", "DISPATCH_MIGRATE_STEP", time.Now)
	liveRow(t, db, meterBuild)
	old := liveRow(t, db, "build-old")
	refused("while a row of an unmetered build is live", "build-old", time.Now)
	meterExec(t, db, `delete from server_processes where instance = $1::uuid`, old)
	blank := liveRow(t, db, "")
	refused("while a row with no commit is live", "commit", time.Now)
	meterExec(t, db, `delete from server_processes where instance = $1::uuid`, blank)
	refused("on a host clock an hour ahead", "clock", func() time.Time { return time.Now().Add(time.Hour) })
	sample, err := openRepairFence(t.Context(), db.Pool, "operator", time.Now)
	if err != nil {
		t.Fatalf("open with only metered builds live: %v", err)
	}
	opened := fenceOpenedAt(t, db)
	if opened == nil || !opened.Equal(sample) {
		t.Fatalf("open stored opened_at %v; want the sample it checked, %v", opened, sample)
	}
	if _, err := openRepairFence(t.Context(), db.Pool, "operator", time.Now); err != nil {
		t.Fatalf("open an open fence: %v", err)
	}
	if again := fenceOpenedAt(t, db); again == nil || !again.Equal(sample) {
		t.Fatalf("a second open moved opened_at from %v to %v", sample, again)
	}
}

// The meter admits nothing until 62 minutes after the fence opened.
func TestTheMeterWaitsSixtyTwoMinutesAfterTheOpen(t *testing.T) {
	rig := newMeterRig(t)
	openFenceAgo(t, rig.db, 61*time.Minute+50*time.Second, meterBuild)
	ctx, stops := githubreads.WithStops(t.Context())
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 0 {
		t.Fatalf("a fence opened 61 min 50 s ago let %d requests through, want none (register %v)", n, refusalsOf(stops))
	}
	openFenceAgo(t, rig.db, 62*time.Minute+10*time.Second, meterBuild)
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 1 {
		t.Fatalf("control: a fence opened 62 min 10 s ago let %d requests through, want 1", n)
	}
}

// A live row of a build the fence does not count as metered, seen at any admission, closes the
// fence; a metered build's row keeps it open.
func TestAnUnmeteredBuildSeenAtAnAdmissionClosesTheFence(t *testing.T) {
	rig := newMeterRig(t)
	openFenceAgo(t, rig.db, 70*time.Minute, meterBuild, "build-b")
	liveRow(t, rig.db, "build-b")
	ctx, stops := githubreads.WithStops(t.Context())
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 1 {
		t.Fatalf("control: with a metered build-b row live, %d requests went through, want 1 (register %v)", n, refusalsOf(stops))
	}
	liveRow(t, rig.db, "build-old")
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 1 {
		t.Fatalf("with an unmetered build's row live, the request was sent: %d arrivals, want 1", n)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonClosed {
		t.Fatalf("the register's refusals are %v; want a pass stop %q", refusalsOf(stops), githubreads.ReasonClosed)
	}
	if opened := fenceOpenedAt(t, rig.db); opened != nil {
		t.Fatalf("the admission that saw the unmetered build left the fence open at %v", *opened)
	}
}

// The meter admits only while it reads its own process's live row at the admission and the
// process's last heartbeat succeeded.
func TestTheMeterAdmitsOnlyWhileItSeesItsOwnLiveRow(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, rig *meterRig)
	}{
		{name: "own row absent", setup: func(t *testing.T, rig *meterRig) {
			meterExec(t, rig.db, `delete from server_processes where instance = $1::uuid`, rig.id)
		}},
		{name: "own row stale", setup: func(t *testing.T, rig *meterRig) {
			meterExec(t, rig.db, `update server_processes set heartbeat_at = now() - interval '1 minute' where instance = $1::uuid`, rig.id)
		}},
		{name: "own row absent beside a live sibling of the same build", setup: func(t *testing.T, rig *meterRig) {
			meterExec(t, rig.db, `delete from server_processes where instance = $1::uuid`, rig.id)
			liveRow(t, rig.db, meterBuild)
		}},
		{name: "last heartbeat failed", setup: func(t *testing.T, rig *meterRig) {
			rig.meter.registration = func() (string, error) {
				return rig.id, errors.New("the registry did not answer the heartbeat")
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newMeterRig(t)
			ctx, stops := githubreads.WithStops(t.Context())
			_ = rig.read(ctx)
			if n := rig.github.total(); n != 1 {
				t.Fatalf("control: with its own live row the meter let %d requests through, want 1 (register %v)", n, refusalsOf(stops))
			}
			c.setup(t, rig)
			_ = rig.read(ctx)
			if n := rig.github.total(); n != 1 {
				t.Fatalf("with %s the request was sent: %d arrivals, want 1", c.name, n)
			}
			if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonClosed {
				t.Fatalf("the register's refusals are %v; want a pass stop %q", refusalsOf(stops), githubreads.ReasonClosed)
			}
		})
	}
}

// Each installation's allowance is its ci_repair_allowances row, 1,500 where it has none, at most
// 2,000, and read at each admission. The counts are written out, not taken from the constants, so a
// constant that drifts from the design's 1,500 and 2,000 fails here.
func TestEachInstallationHasItsOwnAllowance(t *testing.T) {
	rig := newMeterRig(t)
	rig.client.RegisterInstallationToken("ghs_other", 777, time.Now().Add(time.Hour))
	ctx, stops := githubreads.WithStops(t.Context())
	awaitEarlyMinute(t, rig.db)
	seedCalls(t, rig.db, meterInstallation, 0, 1499)
	_ = rig.read(ctx)
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 1 {
		t.Fatalf("with no allowance row, calls 1,500 and 1,501 made %d arrivals, want 1 (register %v)", n, refusalsOf(stops))
	}
	if _, _, _, err := rig.client.Read(ctx, "ghs_other", meterPath); err != nil || rig.github.total() != 2 {
		t.Fatalf("another installation's read beside the refused one: %v, %d arrivals; want it sent", err, rig.github.total())
	}
	setAllowance(t, rig.db, meterInstallation, 2000)
	seedCalls(t, rig.db, meterInstallation, 0, 1999)
	_ = rig.read(ctx)
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 3 {
		t.Fatalf("at allowance 2,000, calls 2,000 and 2,001 made %d arrivals in all, want 3", n)
	}
	_, err := rig.db.Pool.Exec(t.Context(), `update ci_repair_allowances set calls = 2001 where installation_id = $1`, meterInstallation)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("an allowance of 2,001 answered %v, want the check's violation", err)
	}
	meterExec(t, rig.db, `delete from ci_repair_calls`)
	_ = rig.read(ctx)
	setAllowance(t, rig.db, meterInstallation, 1)
	_ = rig.read(ctx)
	if n := rig.github.total(); n != 4 {
		t.Fatalf("an allowance lowered to 1 after one call let the next through: %d arrivals, want 4", n)
	}
	reasons := refusalsOf(stops)
	if len(reasons) != 3 || slices.ContainsFunc(reasons, func(r string) bool { return r != githubreads.ReasonAllowance }) {
		t.Fatalf("the register's refusals are %v, want three %q", reasons, githubreads.ReasonAllowance)
	}
}

// AddRepairBuild adds a build to the fence's metered builds once.
func TestAddRepairBuildAddsEachBuildOnce(t *testing.T) {
	db := storetest.Open(t)
	meterExec(t, db, `update ci_repair_open set builds = '{build-a}'`)
	for range 2 {
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := AddRepairBuild(t.Context(), tx, "build-b"); err != nil {
			t.Fatalf("add build-b: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var builds []string
	if err := db.Pool.QueryRow(t.Context(), `select builds from ci_repair_open`).Scan(&builds); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(builds, []string{"build-a", "build-b"}) {
		t.Fatalf("builds %v, want [build-a build-b]", builds)
	}
}
