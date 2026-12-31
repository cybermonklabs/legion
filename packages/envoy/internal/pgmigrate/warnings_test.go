package pgmigrate

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAMigrationsWarningIsLoggedUnderItsName(t *testing.T) {
	ctx := testwait.Context(t)
	config, err := pgx.ParseConfig(testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	config.OnNotice = LogWarning
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	raise := func(level, text string) string { return "do $$ begin raise " + level + " '" + text + "'; end $$;" }

	if _, err := conn.Exec(ctx, raise("warning", "before the migration")); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		return Exec(ctx, tx, Migration{Version: 1, Name: "0001_warns.up.sql",
			SQL: raise("notice", "nothing is wrong") + raise("warning", "two transactions are still open")}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, raise("warning", "after the migration")); err != nil {
		t.Fatal(err)
	}

	var logged []map[string]string
	for _, record := range records.Records() {
		line := map[string]string{"level": record.Level.String()}
		record.Attrs(func(attr slog.Attr) bool { line[attr.Key] = attr.Value.String(); return true })
		logged = append(logged, line)
	}
	if len(logged) != 1 || logged[0]["level"] != "WARN" || logged[0]["migration"] != "0001_warns.up.sql" ||
		logged[0]["warning"] != "two transactions are still open" {
		t.Errorf("logged %v, want one WARN that names 0001_warns.up.sql and its warning, and neither its notice nor a warning of another statement", logged)
	}
}
