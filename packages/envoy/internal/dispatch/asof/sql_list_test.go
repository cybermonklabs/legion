package asof

import (
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// A shadow reads its event types through sqlList, and a connection can read the shadow's text with
// standard_conforming_strings off. Then a backslash is an escape in a plain '…' literal, so a list of
// quote-doubled literals would hold another value than the one written, or end a literal early.
var listedValues = []string{
	"plain",
	"it's",
	`back\slash`,
	`\`,
	`a backslash before a quote: \'`,
	// Read with escapes, this ends the literal early, and the rest of the value runs as SQL.
	`\' || set_config($$asof.injected$$, $$ran$$, false) --`,
}

// The values a list of plain quote-doubled literals would hold in place of listedValues where a
// backslash is an escape, so the list must hold none of them.
var unlistedValues = []string{"backslash", "'", "a backslash before a quote: '"}

func TestAListHoldsEachValueAsWrittenWhateverTheConnectionQuotes(t *testing.T) {
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL must be set to read a list on a Postgres server")
	}
	statement := "select v from unnest($1::text[]) v where v in " + sqlList(listedValues)
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			ctx := t.Context()
			config, err := pgx.ParseConfig(testdb.WithConnectDeadline(t, server))
			if err != nil {
				// pgx's error can quote the URL's password, so none of it is printed.
				t.Fatal("the test database URL does not parse")
			}
			config.RuntimeParams["standard_conforming_strings"] = setting
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatalf("connect with standard_conforming_strings %s: %v", setting, err)
			}
			t.Cleanup(func() { _ = conn.Close(ctx) })
			if got := conn.PgConn().ParameterStatus("standard_conforming_strings"); got != setting {
				t.Fatalf("the connection reads standard_conforming_strings %q, want %q", got, setting)
			}
			rows, err := conn.Query(ctx, statement, slices.Concat(listedValues, unlistedValues))
			if err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			held, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			want := slices.Sorted(slices.Values(listedValues))
			slices.Sort(held)
			if !slices.Equal(held, want) {
				t.Errorf("%s holds %q of the values %q, want %q", statement, held, slices.Concat(listedValues, unlistedValues), want)
			}
			var ran string
			if err := conn.QueryRow(ctx, `select coalesce(current_setting('asof.injected', true), '')`).Scan(&ran); err != nil {
				t.Fatalf("read asof.injected: %v", err)
			}
			if ran != "" {
				t.Fatalf("%s ran SQL from inside a value: asof.injected is %q", statement, ran)
			}
		})
	}
}
