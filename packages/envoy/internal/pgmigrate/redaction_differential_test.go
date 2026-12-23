package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

const marker = "zqz"
const markerReplacement = ")))"

// alphabet builds every quote, prefix, escape and refusal scan.l reads apart, among them a {param}
// whose number no int32 holds and a quarter of NAMEDATALEN bytes of {op_chars}, four of which
// {operator} refuses.
var alphabet = []string{
	"'", "''", `\`, `\'`, `"`, "--", "/*", "*/", "\n", " ", "$t$", "$", "1", ",",
	"B'", "X'", "N'", "E'", "U&'", "a", ".", "..", "e", "_", "\r", `\xff`,
	`\ud83d`, `\udc00`, `\udc00'`, `\u0000`, "0x", "0o", "0b", "$9999999999", strings.Repeat("@", 16),
}

func FuzzRedactedQuery(f *testing.F) {
	f.Add("select ", "")
	for _, before := range alphabet {
		f.Add(before, "")
		f.Add("", before)
		for _, after := range alphabet {
			f.Add(before, after)
		}
	}
	for _, row := range redactionServerCases {
		before, after, _ := strings.Cut(row.sql, marker)
		f.Add(before, after)
	}
	f.Fuzz(func(t *testing.T, before, after string) {
		text := before + marker + after
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) ||
			strings.Index(text, marker) != len(before) || strings.LastIndex(text, marker) != len(before) {
			return
		}
		on, off := readingOf(text, true), readingOf(text, false)
		redacted := redactedQuery(text)
		printed := strings.Contains(redacted, marker)
		if readingHides(on, len(before)) || readingHides(off, len(before)) {
			if printed {
				t.Fatalf("redactedQuery(%q) = %q: printed a marker inside a literal, comment, or refused tail", text, redacted)
			}
		} else if on.failure < 0 && off.failure < 0 && sameOpaqueSpans(on.tokens, off.tokens) && !printed {
			t.Fatalf("redactedQuery(%q) = %q: lost a marker both settings read as shape", text, redacted)
		}
	})
}

func readingHides(r reading, at int) bool {
	end := at + len(marker)
	if r.failure >= 0 && r.failure < end {
		return true
	}
	for _, tok := range r.tokens {
		if tok.kind.opaque() && tok.start < end && at < tok.end {
			return true
		}
	}
	return false
}

func sameOpaqueSpans(a, b []sqlToken) bool {
	for {
		for len(a) > 0 && !a[0].kind.opaque() {
			a = a[1:]
		}
		for len(b) > 0 && !b[0].kind.opaque() {
			b = b[1:]
		}
		if len(a) == 0 || len(b) == 0 {
			return len(a) == len(b)
		}
		if a[0] != b[0] {
			return false
		}
		a, b = a[1:], b[1:]
	}
}

var redactionServerCases = []struct {
	name, sql string
	refusal   string
	located   bool
}{
	{name: "literal content", sql: "select '" + marker + "'"},
	{name: "unquoted alias", sql: "select 1 as " + marker},
	{name: "quoted alias", sql: `select 1 as "` + marker + `"`},
	{name: "comment content", sql: "select 1 /* " + marker + " */"},
	{"unterminated comment", "select /* " + marker, "unterminated /* comment", true},
	{"unterminated bit string", "select B'" + marker, "unterminated bit string literal", true},
	{"unterminated hexadecimal string", "select X'" + marker, "unterminated hexadecimal string literal", true},
	{"unterminated string", "select '" + marker, "unterminated quoted string", true},
	{"unterminated dollar quote", "select $t$" + marker, "unterminated dollar-quoted string", true},
	{"unterminated identifier", `select "` + marker, "unterminated quoted identifier", true},
	{"empty identifier", `select "",` + marker, "zero-length delimited identifier", true},
	{"Unicode string setting", "select U&'" + marker + "'", "unsafe use of string constant with Unicode escapes", false},
	{"numeric junk", "select 1" + marker, "trailing junk after numeric literal", true},
	{"parameter junk", "select $1" + marker, "trailing junk after parameter", true},
	{"bad hexadecimal integer", "select 0x," + marker, "invalid hexadecimal integer", true},
	{"bad octal integer", "select 0o," + marker, "invalid octal integer", true},
	{"bad binary integer", "select 0b," + marker, "invalid binary integer", true},
	{"oversized operator", "select " + strings.Repeat("@", 64) + " " + marker, "operator too long", true},
	{"oversized parameter", "select $9999999999," + marker, "parameter number too large", true},
	{"invalid encoding in a literal", `select e'\xff',` + marker, "invalid byte sequence for encoding", false},
	{"invalid surrogate before the marker", "select E'\\ud83d\r\\udc00'" + marker, "invalid Unicode surrogate pair", true},
	{"invalid escape value", `select E'\U00110000',` + marker, "invalid Unicode escape value", true},
	{"invalid Unicode escape", `select E'\u12',` + marker, "invalid Unicode escape", false},
}

func TestRedactionAgainstServerOutcomes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	conns := [2]*pgconn.PgConn{
		redactionServerConn(t, ctx, url, "on"),
		redactionServerConn(t, ctx, url, "off"),
	}
	for _, row := range redactionServerCases {
		t.Run(row.name, func(t *testing.T) {
			at := strings.Index(row.sql, marker)
			redacted := redactedQuery(row.sql)
			printed := strings.Contains(redacted, marker)
			shape := true
			for i, conn := range conns {
				on := i == 0
				ours := readingOf(row.sql, on)
				first := askRedactionServer(t, ctx, conn, row.sql)
				wantRefusal := row.refusal != "" && !(row.name == "Unicode string setting" && on)
				if wantRefusal != first.failed || wantRefusal && !strings.HasPrefix(first.message, row.refusal) {
					t.Fatalf("server with standard_conforming_strings=%t: %q returned %+v; want refusal %q (required: %t)", on, row.sql, first, row.refusal, wantRefusal)
				}
				if wantRefusal && row.located && !strings.HasPrefix(first.message, row.refusal+" at or near ") && first.message != row.refusal+" at end of input" {
					t.Fatalf("server refusal is not from the lexer: %q", first.message)
				}
				if (ours.failure >= 0) != first.failed {
					t.Errorf("with standard_conforming_strings=%t, local lexer refusal at %d disagrees with server: %+v", on, ours.failure, first)
				}
				if first.failed && (first.position <= 0 || int(first.position)-1 < at+len(marker)) {
					if printed {
						t.Errorf("%q printed a marker in the refused part of %q", redacted, row.sql)
					}
					shape = false
					continue
				}
				changed := askRedactionServer(t, ctx, conn, strings.Replace(row.sql, marker, markerReplacement, 1))
				first.message = strings.ReplaceAll(first.message, marker, "@")
				changed.message = strings.ReplaceAll(changed.message, markerReplacement, "@")
				if first == changed {
					if printed {
						t.Errorf("%q printed a marker in %q that did not change the server's outcome", redacted, row.sql)
					}
					shape = false
				}
			}
			if shape && !printed {
				t.Errorf("%q lost a marker in %q that changes the outcome under both settings", redacted, row.sql)
			}
		})
	}
}

func redactionServerConn(t *testing.T, ctx context.Context, url, setting string) *pgconn.PgConn {
	t.Helper()
	config, err := pgconn.ParseConfig(url)
	if err != nil {
		t.Fatal("parse the URL of the test database")
	}
	config.RuntimeParams["options"] = "-c standard_conforming_strings=" + setting
	conn, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if got := conn.ParameterStatus("standard_conforming_strings"); got != setting {
		t.Fatalf("standard_conforming_strings = %q, want %q", got, setting)
	}
	return conn
}

type redactionAnswer struct {
	failed   bool
	sqlstate string
	position int32
	message  string
	columns  string
}

func askRedactionServer(t *testing.T, ctx context.Context, conn *pgconn.PgConn, sql string) redactionAnswer {
	t.Helper()
	results, err := conn.Exec(ctx, sql).ReadAll()
	if err != nil {
		var failure *pgconn.PgError
		if !errors.As(err, &failure) {
			t.Fatalf("read the server response for %q: %v", sql, err)
		}
		return redactionAnswer{failed: true, sqlstate: failure.Code, position: failure.Position, message: failure.Message}
	}
	if len(results) != 1 {
		t.Fatalf("server returned %d results for %q, want one", len(results), sql)
	}
	var columns strings.Builder
	for _, field := range results[0].FieldDescriptions {
		fmt.Fprintf(&columns, "%s:%d,", field.Name, field.DataTypeOID)
	}
	return redactionAnswer{columns: columns.String()}
}
