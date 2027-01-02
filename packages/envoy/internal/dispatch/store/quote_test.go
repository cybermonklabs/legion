package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// A connection can read string literals with standard_conforming_strings off: a DSN option, a role
// or database default, or a server connection a pooler hands on with a session setting another
// client left. With it off, a backslash is an escape in a plain '…' literal, so doubling the quotes
// of a value does not keep a backslash before a quote from ending the literal early.
var quotedValues = []string{
	"plain",
	"it's",
	`back\slash`,
	`\`,
	`a backslash before a quote: \'`,
	// Read with escapes, this ends the literal early, sets dispatch.injected on the session and
	// comments out the closing quote.
	`\' || set_config($$dispatch.injected$$, $$ran$$, false) --`,
}

func TestAQuotedLiteralReadsAsWrittenWhateverTheConnectionQuotes(t *testing.T) {
	t.Parallel()
	admin := adminDatabaseURL(t)
	database := testdb.DatabaseOn(t, admin.String(), "", "dispatch_quote")
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			ctx := t.Context()
			config, err := pgx.ParseConfig(database)
			if err != nil {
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
			injected := func() string {
				var value string
				if err := conn.QueryRow(ctx, `select coalesce(current_setting('dispatch.injected', true), '')`).Scan(&value); err != nil {
					t.Fatalf("read dispatch.injected: %v", err)
				}
				return value
			}
			for _, value := range quotedValues {
				statement := "select " + QuoteLiteral(value)
				var got string
				if err := conn.QueryRow(ctx, statement).Scan(&got); err != nil || got != value {
					t.Errorf("%s read %q, %v; want %q", statement, got, err, value)
				}
				if ran := injected(); ran != "" {
					t.Fatalf("%s ran SQL from inside the value: dispatch.injected is %q", statement, ran)
				}
			}
			statement := "select array[" + QuoteLiterals(quotedValues) + "]::text[]"
			var got []string
			if err := conn.QueryRow(ctx, statement).Scan(&got); err != nil || !slices.Equal(got, quotedValues) {
				t.Errorf("%s read %q, %v; want %q", statement, got, err, quotedValues)
			}
			if ran := injected(); ran != "" {
				t.Fatalf("%s ran SQL from inside a value: dispatch.injected is %q", statement, ran)
			}
		})
	}
}
