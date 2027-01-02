package explaintest

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// explainExecuted writes each argument of the statement it explains as a literal in the text of
// EXECUTE, and a connection can read that text with standard_conforming_strings off. Then a
// backslash is an escape in a plain '…' literal, so doubling the quotes of a value does not keep a
// backslash before a quote from ending the literal early.
var quotedValues = []string{
	"plain",
	"it's",
	`back\slash`,
	`\`,
	`a backslash before a quote: \'`,
	// Read with escapes, this ends the literal early, sets explaintest.injected on the session and
	// comments out the closing quote.
	`\' || set_config($$explaintest.injected$$, $$ran$$, false) --`,
}

func TestAQuotedArgumentReadsAsWrittenWhateverTheConnectionQuotes(t *testing.T) {
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL must be set to read a literal on a Postgres server")
	}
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
			for _, value := range quotedValues {
				statement := "select " + quoteLiteral(value)
				var got string
				if err := conn.QueryRow(ctx, statement).Scan(&got); err != nil || got != value {
					t.Errorf("%s read %q, %v; want %q", statement, got, err, value)
				}
				var ran string
				if err := conn.QueryRow(ctx, `select coalesce(current_setting('explaintest.injected', true), '')`).Scan(&ran); err != nil {
					t.Fatalf("read explaintest.injected: %v", err)
				}
				if ran != "" {
					t.Fatalf("%s ran SQL from inside the value: explaintest.injected is %q", statement, ran)
				}
			}
		})
	}
}
