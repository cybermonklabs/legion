package envoylogin_test

import (
	"bytes"
	"io/fs"
	"log/slog"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/envoylogin"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func open(t *testing.T, databaseURL string) *logindb.Database {
	t.Helper()
	login, err := logindb.Open(t.Context(), config.NATSLoginDatabaseVariable, databaseURL, time.Minute)
	require.NoError(t, err)
	t.Cleanup(login.Close)
	return login
}

func migrate(t *testing.T, databaseURL string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := envoylogin.Migrate(testwait.Context(t), func(name string) string {
		if name != config.NATSLoginDatabaseVariable {
			t.Errorf("the command reads the setting %s", name)
			return ""
		}
		return databaseURL
	}, &stdout)
	return stdout.String(), err
}

func requireID(t *testing.T, login *logindb.Database, printed string) {
	t.Helper()
	id, err := login.ID(t.Context())
	require.NoError(t, err)
	require.Equal(t, id+"\n", printed, "what the command printed")
}

func TestTheCommandMakesTheTables(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	login := open(t, databaseURL)
	made := func() []string {
		t.Helper()
		rows, err := login.Pool.Query(t.Context(), `select name || ' at ' || applied_at from nats_login_schema_migrations order by version`)
		require.NoError(t, err)
		changes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return changes
	}

	printed, err := migrate(t, databaseURL)
	require.NoError(t, err)
	requireID(t, login, printed)
	due, err := login.MigrationDue(t.Context())
	require.NoError(t, err)
	require.False(t, due, "a change is still missing after the command")

	first := made()
	printed, err = migrate(t, databaseURL)
	require.NoError(t, err)
	requireID(t, login, printed)
	require.Equal(t, first, made(), "the changes after a second run")
}

func TestThreeCommandsAtOnceMakeTheTablesOnce(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	type result struct {
		printed string
		err     error
	}
	results := make(chan result, 3)
	for range cap(results) {
		go func() {
			printed, err := migrate(t, databaseURL)
			results <- result{printed, err}
		}()
	}
	login := open(t, databaseURL)
	for range cap(results) {
		ended := testwait.Receive(t, "a command to end", results)
		require.NoError(t, ended.err)
		requireID(t, login, ended.printed)
	}
}

//nolint:paralleltest // it captures the process's default logger (logtest.SetDefault)
func TestTheCommandOnALaterDatabase(t *testing.T) {
	for name, row := range map[string]struct {
		missing int
		ends    func(t *testing.T, login *logindb.Database, printed, warned string, err error)
	}{
		"every change of this release is made": {0, func(t *testing.T, login *logindb.Database, printed, warned string, err error) {
			t.Helper()
			require.NoError(t, err)
			requireID(t, login, printed)
			require.Contains(t, warned, "9999")
		}},
		"one change of this release is missing": {1, func(t *testing.T, _ *logindb.Database, printed, _ string, err error) {
			t.Helper()
			require.ErrorContains(t, err, "9999")
			require.Empty(t, printed)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
			databaseURL := storetest.DatabaseURL(t)
			login := open(t, databaseURL)
			made := logindb.Migrations()
			names, err := fs.Glob(made.Files, "migrations/*.up.sql")
			require.NoError(t, err)
			files := fstest.MapFS{}
			for _, name := range names[:len(names)-row.missing] {
				text, err := fs.ReadFile(made.Files, name)
				require.NoError(t, err)
				files[name] = &fstest.MapFile{Data: text}
			}
			made.Files = files
			require.NoError(t, (&store.Store{Pool: login.Pool}).MigrateSet(t.Context(), made))
			_, err = login.Pool.Exec(t.Context(), `insert into nats_login_schema_migrations (version, name, checksum) values (9999, '9999_a_later_release.up.sql', repeat('ab', 32))`)
			require.NoError(t, err)
			before, err := login.CheckVersions(t.Context())
			require.NoError(t, err)
			require.Len(t, before.Pending, row.missing, "the changes that this release still has to make")

			printed, err := migrate(t, databaseURL)
			row.ends(t, login, printed, logs.Lines("level=WARN"), err)
			after, err := login.CheckVersions(t.Context())
			require.NoError(t, err)
			require.Equal(t, before, after, "what the database records after the command")
		})
	}
}
