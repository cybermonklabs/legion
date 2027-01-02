//go:build unix

package privateprojects

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person's switch to private is awaited until the store that closes the project's session database has acknowledged
// the newest switch, as it is at each look: an acknowledgement of an earlier one does not count, and neither does
// another store's. A switch back to public ends the wait. A project whose Legion daemon never signed in has no session
// database, so nothing is awaited for it.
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
		ended := make(chan wait, 1)
		until := time.Now().Add(limit)
		go func() {
			visibility, revision, err := AwaitHeld(t.Context(), database.Pool, project, until)
			ended <- wait{visibility, revision, err}
		}()
		return ended
	}
	const brief = 200 * time.Millisecond
	notHeld := wait{visibility: "private", err: errNotHeld}

	exec(`insert into projects (key, name, default_assignee) select key, key, 'alice' from unnest('{BARE,OWNED,NOBODYS}'::text[]) key`)
	require.NoError(t, pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := access.TieSessionIn(t.Context(), tx, contracts.LegionDaemonSessionPrefix+"OWNED", "alice@example.com", access.ProofHeld)
		return err
	}))
	_, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{Session: contracts.LegionDaemonSessionPrefix + "NOBODYS", Projects: []string{"NOBODYS"}, Broker: true})
	require.NoError(t, err)

	bare := switches("BARE", "private")
	require.Equal(t, listedPrivate.reads(bare), testwait.Receive(t, "the wait for a project with no daemon", awaitHeld("BARE", brief)))
	nobodys := switches("NOBODYS", "private")
	require.Equal(t, notHeld.reads(nobodys), testwait.Receive(t, "the wait for a project whose daemon signed in without a person", awaitHeld("NOBODYS", brief)))

	first := switches("OWNED", "private")
	acknowledges(SessionDatabases, "OWNED", "held", first)
	require.Equal(t, listedPrivate.reads(first), testwait.Receive(t, "the wait for a switch that is acknowledged already", awaitHeld("OWNED", 0)))
	second := switches("OWNED", "public", "private")
	acknowledges("archive", "OWNED", "held", second)
	require.Equal(t, notHeld.reads(second), testwait.Receive(t, "the wait with only the earlier switch and another store's acknowledgement", awaitHeld("OWNED", brief)))
	require.Equal(t, notHeld.reads(second), testwait.Receive(t, "the wait whose time was over a minute before it started", awaitHeld("OWNED", -time.Minute)))

	held := awaitHeld("OWNED", time.Minute)
	third := switches("OWNED", "public", "private")
	acknowledges(SessionDatabases, "OWNED", "held", second)
	parkedAt(t, "the wait to go on with the acknowledgement of the switch before the newest", "privateprojects.AwaitHeld(", held)
	acknowledges(SessionDatabases, "OWNED", "none", third)
	require.Equal(t, listedPrivate.reads(third), testwait.Receive(t, "the wait to end once the newest switch is acknowledged", held))

	switches("OWNED", "public", "private")
	held = awaitHeld("OWNED", time.Minute)
	parkedAt(t, "the wait to go on with no acknowledgement", "privateprojects.AwaitHeld(", held)
	madePublic := switches("OWNED", "public")
	require.Equal(t, foundPublic.reads(madePublic), testwait.Receive(t, "the wait to end once the project is public", held))

	database.Pool.Close()
	require.Error(t, testwait.Receive(t, "the wait on a closed database", awaitHeld("OWNED", time.Minute)).err)
}
