//go:build unix

package privateprojects

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type wait struct {
	visibility       string
	unlisted, unheld bool
}

var (
	confirmed   = wait{visibility: "private"}
	foundPublic = wait{visibility: "public"}
	notListed   = wait{visibility: "private", unlisted: true}
	notHeld     = wait{visibility: "private", unheld: true}
	neither     = wait{visibility: "private", unlisted: true, unheld: true}
)

func (c Confirmations) ends(ctx context.Context, project string, until time.Time) wait {
	visibility, unlisted, unheld := c.Await(ctx, project, until)
	return wait{visibility, errors.Is(unlisted, errNotListed), errors.Is(unheld, errNotHeld)}
}

func await(t *testing.T, waits Confirmations, project string) <-chan wait {
	return awaitUntil(t, waits, project, time.Now().Add(time.Hour))
}

func awaitUntil(t *testing.T, waits Confirmations, project string, until time.Time) <-chan wait {
	ended := make(chan wait, 1)
	go func() { ended <- waits.ends(t.Context(), project, until) }()
	return ended
}

func awaitGoingOn(t *testing.T, what string, ended <-chan wait) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what, "the wait", ended, func() ([]string, bool) {
		parked := goroutinetest.AllParkedAt("select", "privateprojects.Confirmations.Await(")
		return parked, len(parked) > 0
	})
}

var errDatabase = errors.New("the database is away")

type world struct {
	store.Queryer
	writer                *Writer
	mu                    sync.Mutex
	newest, acked         int64
	public, fails, silent bool
}

func (w *world) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	w.mu.Lock()
	silent := w.silent
	w.mu.Unlock()
	if silent {
		<-ctx.Done()
	}
	return look{w, ctx}
}

func (w *world) changes(do func(*world)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	do(w)
}

func (w *world) lists(revision int64) { w.writer.tellListed(map[string]int64{"PRIV": revision}) }

type look struct {
	world *world
	ctx   context.Context
}

func (l look) Scan(into ...any) error {
	w := l.world
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case l.ctx.Err() != nil:
		return l.ctx.Err()
	case w.fails:
		return errDatabase
	}
	*into[0].(*int64), *into[1].(*bool), *into[2].(*bool) = w.newest, !w.public, w.acked == w.newest
	return nil
}

// Each row is a wait of 20 seconds and what changes meanwhile. The time is virtual, so the moment at which each wait ends
// is exact. Looks fall on whole seconds until a pass of the list moves them.
func TestASwitchIsAwaitedUntilBothConfirmItOrTheirTimeIsOver(t *testing.T) {
	const second, half = time.Second, time.Second / 2
	type change struct {
		at time.Duration
		do func(*world)
	}
	lists := func(at time.Duration, revision int64) change {
		return change{at, func(w *world) { w.lists(revision) }}
	}
	acks := func(at time.Duration, revision int64) change {
		return change{at, func(w *world) { w.acked = revision }}
	}
	switches := func(at time.Duration, revision int64) change {
		return change{at, func(w *world) { w.newest, w.public = revision, false }}
	}
	fails := func(at time.Duration, fails bool) change {
		return change{at, func(w *world) { w.fails = fails }}
	}
	silent := func(at time.Duration, silent bool) change {
		return change{at, func(w *world) { w.silent = silent }}
	}
	madePublic := func(at time.Duration) change { return change{at, func(w *world) { w.public = true }} }
	var again []change
	for revision := range int64(40) {
		again = append(again, change{half + time.Duration(revision)*(second+half), func(w *world) {
			w.newest = revision + 2
			w.lists(w.newest)
		}})
	}
	const list, sessions, both = "the list", "the session database", "both"
	for _, row := range []struct {
		name    string
		awaits  string
		changes []change
		want    wait
		after   time.Duration
	}{
		{"a public project", both, []change{madePublic(0)}, foundPublic, 0},
		{"both confirm at once", both, []change{lists(0, 1), acks(0, 1)}, confirmed, 3 * second},
		{"the list alone is awaited and holds it", list, []change{lists(0, 1)}, confirmed, 3 * second},
		{"the list alone is awaited and never holds it", list, nil, notListed, 10 * second},
		{"the session database alone is awaited and confirms", sessions, []change{acks(3*second+half, 1)}, confirmed, 4 * second},
		{"the session database alone is awaited and confirms at the last look", sessions, []change{acks(19*second+half, 1)}, confirmed, 20 * second},
		{"the session database alone is awaited and never confirms", sessions, nil, notHeld, 20 * second},
		{"the list is missing", both, []change{acks(0, 1)}, notListed, 10 * second},
		{"the session database is missing", both, []change{lists(0, 1)}, notHeld, 20 * second},
		{"both are missing", both, nil, neither, 20 * second},
		{"made public during the wait", both, []change{madePublic(5*second + half)}, foundPublic, 6 * second},
		{"made public during the listeners' time", list, []change{lists(0, 1), madePublic(half)}, foundPublic, second},
		{"no switch is stored", list, []change{switches(0, 0)}, notListed, 10 * second},

		{"the list comes after its 10 seconds", both, []change{lists(12*second+half, 1), acks(16*second, 1)}, confirmed, 16*second + half},
		{"the list comes late and the session database never", both, []change{lists(15*second+half, 1)}, notHeld, 20 * second},
		{"the list comes at the end, and the session database in the listeners' time", both, []change{lists(18*second+half, 1), acks(20*second+half, 1)}, confirmed, 21*second + half},
		{"the key is lost in the listeners' time", list, []change{lists(0, 1), lists(second+half, 0), lists(2*second+half, 1)}, confirmed, 5*second + half},

		{"the list holds the switch before", list, []change{switches(0, 2), lists(0, 1)}, notListed, 10 * second},
		{"the session database confirmed the switch before", both, []change{switches(0, 2), lists(0, 2), acks(0, 1)}, notHeld, 20 * second},
		{"a newer switch that nobody confirms", both, []change{lists(0, 1), acks(0, 1), switches(half, 2)}, neither, 20 * second},
		{"a newer switch that only the session database confirms", both, []change{lists(0, 1), switches(5*second+half, 2), acks(6*second+half, 2)}, notListed, 16 * second},
		{"a newer switch that both confirm", both, []change{lists(0, 1), acks(0, 1), switches(half, 2), lists(4*second+half, 2), acks(5*second+half, 2)}, confirmed, 7*second + half},
		{"a newer switch once the list's time was over for the one before", both, []change{switches(11*second+half, 2), acks(12*second+half, 2), lists(16*second+half, 2)}, confirmed, 19*second + half},
		{"a newer switch in the listeners' time starts it again", list, []change{lists(0, 1), switches(2*second+half, 2), lists(2*second+half, 2)}, confirmed, 5*second + half},
		{"a newer switch in the listeners' time past the 20 seconds", both, []change{lists(18*second+half, 1), acks(19*second, 1), switches(20*second, 2)}, neither, 20*second + half},
		{"switched again and again", list, again, notListed, 24 * second},

		{"the database is away for a moment", both, []change{fails(4*second+half, true), fails(7*second+half, false), lists(8*second+half, 1), acks(8*second+half, 1)}, confirmed, 11*second + half},
		{"the database is away as the listeners' time ends", list, []change{lists(0, 1), fails(2*second+half, true), fails(4*second+half, false)}, confirmed, 5 * second},
		{"the key is lost and comes back while the database is away", list, []change{lists(0, 1), fails(half, true), lists(second+half, 0), lists(2*second+half, 1), fails(2*second+3*half/2, false)}, confirmed, 6*second + half},
		{"the database stays away in the listeners' time", both, []change{lists(0, 1), acks(0, 1), fails(half, true)}, notListed, 24 * second},
		{"the database stays away once the session database alone is missing", both, []change{lists(0, 1), fails(3*second+half, true), acks(4*second, 1)}, notHeld, 20 * second},
		{"the database stays away after a newer switch", both, []change{lists(0, 1), acks(0, 1), switches(half, 2), fails(second+half, true)}, neither, 20 * second},
		{"the database is away from the start", both, []change{fails(0, true), lists(0, 1), acks(0, 1)}, neither, 20 * second},
		{"the database is away from the start and the list alone is awaited", list, []change{fails(0, true), lists(0, 1)}, notListed, 10 * second},
		{"the database does not answer for a moment", list, []change{lists(0, 1), silent(half, true), silent(5*second+half, false)}, confirmed, 7 * second},
		{"the database stops answering in the listeners' time", both, []change{lists(0, 1), acks(0, 1), silent(half, true)}, notListed, 24 * second},
		{"the database never answers", both, []change{silent(0, true), lists(0, 1), acks(0, 1)}, neither, 21 * second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				found := &world{writer: &Writer{}, newest: 1}
				waits := Confirmations{DB: found, SessionDatabases: row.awaits != list}
				if row.awaits != sessions {
					waits.List = found.writer
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				changes := row.changes
				for len(changes) > 0 && changes[0].at == 0 {
					found.changes(changes[0].do)
					changes = changes[1:]
				}
				go func() {
					for _, change := range changes {
						select {
						case <-time.After(change.at - time.Since(start)):
							found.changes(change.do)
						case <-ctx.Done():
							return
						}
					}
				}()
				got := waits.ends(ctx, "PRIV", start.Add(20*second))
				require.Equal(t, fmt.Sprint(row.want, " after ", row.after), fmt.Sprint(got, " after ", time.Since(start)))
			})
		})
	}
}

// A wait whose time is over as it starts still looks once, and a list that holds the switch gets the listeners' time.
// A caller that goes away ends the wait.
func TestAWaitWithNoTimeLeftLooksOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		found := &world{writer: &Writer{}, newest: 1}
		waits := Confirmations{DB: found, List: found.writer, SessionDatabases: true}
		ended := func(ctx context.Context, until time.Duration) string {
			start := time.Now()
			got := waits.ends(ctx, "PRIV", start.Add(until))
			return fmt.Sprint(got, " after ", time.Since(start))
		}
		require.Equal(t, fmt.Sprint(neither, " after 0s"), ended(t.Context(), -time.Minute))
		found.fails = true
		require.Equal(t, fmt.Sprint(neither, " after 0s"), ended(t.Context(), -time.Minute))
		_, unlisted, unheld := waits.Await(t.Context(), "PRIV", time.Now())
		require.ErrorIs(t, unlisted, errDatabase, "the reason in the log")
		require.ErrorIs(t, unheld, errDatabase, "the reason in the log")
		found.fails = false
		gone, leave := context.WithTimeout(t.Context(), 5*time.Second+time.Second/2)
		defer leave()
		require.Equal(t, fmt.Sprint(neither, " after 5.5s"), ended(gone, time.Minute))
		found.acked = 1
		found.lists(1)
		require.Equal(t, fmt.Sprint(confirmed, " after 3s"), ended(t.Context(), -time.Minute))
	})
}

// On a real database: an acknowledgement of an earlier switch does not count, and neither does another store's. A
// project whose Legion daemon never signed in has no session database, so nothing is awaited for it. A database that
// holds the read back gets no more than a second of each look.
func TestASwitchIsAwaitedUntilTheSessionDatabaseHoldsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec := func(statement string, arguments ...any) {
		t.Helper()
		_, err := database.Pool.Exec(t.Context(), statement, arguments...)
		require.NoError(t, err, statement)
	}
	switches := func(project string, visibilities ...string) (revision int64) {
		t.Helper()
		require.NoError(t, switchTo(t.Context(), database, project, visibilities...))
		require.NoError(t, database.Pool.QueryRow(t.Context(),
			`select max(revision) from project_privacy_preparations where project_key = $1`, project).Scan(&revision))
		return revision
	}
	acknowledges := func(storeName, project, held string, revision int64) {
		t.Helper()
		exec(`insert into project_privacy_acks (project_key, revision, store, held, acked_at) values ($1, $2, $3, $4, now())`, project, revision, storeName, held)
	}
	awaitHeld := func(project string, limit time.Duration) <-chan wait {
		return awaitUntil(t, Confirmations{DB: database.Pool, SessionDatabases: true}, project, time.Now().Add(limit))
	}
	const brief = 200 * time.Millisecond

	exec(`insert into projects (key, name, default_assignee) select key, key, 'alice' from unnest('{BARE,OWNED,NOBODYS}'::text[]) key`)
	require.NoError(t, pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := access.TieSessionIn(t.Context(), tx, contracts.LegionDaemonSessionPrefix+"OWNED", "alice@example.com", access.ProofHeld)
		return err
	}))
	_, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{Session: contracts.LegionDaemonSessionPrefix + "NOBODYS", Projects: []string{"NOBODYS"}, Broker: true})
	require.NoError(t, err)

	switches("BARE", "private")
	require.Equal(t, confirmed, testwait.Receive(t, "the wait for a project with no daemon", awaitHeld("BARE", brief)))
	switches("NOBODYS", "private")
	require.Equal(t, notHeld, testwait.Receive(t, "the wait for a project whose daemon signed in without a person", awaitHeld("NOBODYS", brief)))

	first := switches("OWNED", "private")
	acknowledges(SessionDatabases, "OWNED", "held", first)
	require.Equal(t, confirmed, testwait.Receive(t, "the wait for a switch that is acknowledged already", awaitHeld("OWNED", 0)))
	second := switches("OWNED", "public", "private")
	acknowledges("archive", "OWNED", "held", second)
	require.Equal(t, notHeld, testwait.Receive(t, "the wait with only the earlier switch and another store's acknowledgement", awaitHeld("OWNED", brief)))
	require.Equal(t, notHeld, testwait.Receive(t, "the wait whose time was over a minute before it started", awaitHeld("OWNED", -time.Minute)))

	held := awaitHeld("OWNED", time.Minute)
	third := switches("OWNED", "public", "private")
	acknowledges(SessionDatabases, "OWNED", "held", second)
	awaitGoingOn(t, "the wait to go on with the acknowledgement of the switch before the newest", held)
	acknowledges(SessionDatabases, "OWNED", "none", third)
	require.Equal(t, confirmed, testwait.Receive(t, "the wait to end once the newest switch is acknowledged", held))

	switches("OWNED", "public", "private")
	held = awaitHeld("OWNED", time.Minute)
	awaitGoingOn(t, "the wait to go on with no acknowledgement", held)
	switches("OWNED", "public")
	require.Equal(t, foundPublic, testwait.Receive(t, "the wait to end once the project is public", held))

	require.NoError(t, pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `lock table projects in access exclusive mode`)
		require.NoError(t, err)
		require.Equal(t, notHeld, testwait.Receive(t, "the wait on a database that does not answer", awaitHeld("BARE", 0)))
		return nil
	}))
	require.Equal(t, confirmed, testwait.Receive(t, "the wait once the database answers again", awaitHeld("BARE", 0)))
}
