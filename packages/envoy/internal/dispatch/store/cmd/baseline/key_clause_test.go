package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The cut writes keyClause's text into the baseline, and the checks run it on a scratch database:
// either can read it on a connection with standard_conforming_strings off. A text key holding a
// backslash before a quote must still name its own row, and nothing of the key may run as SQL.
func TestAKeyClauseNamesItsRowWhateverTheConnectionQuotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := testServer(t)
	database := testDatabase(t, server)
	keys := []string{
		`it's`,
		`back\slash`,
		`a backslash before a quote: \'`,
		// Read with escapes, this ends the literal early, sets baseline.injected on the session and
		// comments out the closing quote and the rest of the line.
		`\') or set_config($$baseline.injected$$, $$ran$$, false) = $$ran$$ --`,
	}
	setup, err := testdb.Connect(ctx, urlFlag, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = setup.Close(ctx) }()
	if _, err := setup.Exec(ctx, `create table keyed_t (name text primary key, n integer not null)`); err != nil {
		t.Fatal(err)
	}
	for i, k := range keys {
		if _, err := setup.Exec(ctx, `insert into keyed_t values ($1, $2)`, k, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := setup.Exec(ctx, `insert into keyed_t values ('other', -1)`); err != nil {
		t.Fatal(err)
	}
	table, err := describeTable(ctx, setup, "public", "keyed_t")
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			config, err := pgx.ParseConfig(database.URL())
			if err != nil {
				t.Fatal("the scratch database URL does not parse")
			}
			config.RuntimeParams["standard_conforming_strings"] = setting
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatalf("connect with standard_conforming_strings %s: %v", setting, err)
			}
			defer func() { _ = conn.Close(ctx) }()
			if got := conn.PgConn().ParameterStatus("standard_conforming_strings"); got != setting {
				t.Fatalf("the connection reads standard_conforming_strings %q, want %q", got, setting)
			}
			for i, k := range keys {
				where, err := table.keyClause([]key{keyOf(k)})
				if err != nil {
					t.Fatal(err)
				}
				statement := "select array_agg(n order by n) from keyed_t where " + where + "\n"
				var named []int32
				if err := conn.QueryRow(ctx, statement).Scan(&named); err != nil || len(named) != 1 || named[0] != int32(i) {
					t.Errorf("%s named the rows %v, %v; want only the row of %q", statement, named, err, k)
				}
				var injected string
				if err := conn.QueryRow(ctx, `select coalesce(current_setting('baseline.injected', true), '')`).Scan(&injected); err != nil {
					t.Fatal(err)
				}
				if injected != "" {
					t.Fatalf("%s ran SQL from inside a key: baseline.injected is %q", statement, injected)
				}
			}
		})
	}
}
