//go:build testhooks

package step3_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// step3LastNeeds is how much time has to be left for somebody else's file to start. It is stopped after as long.
const step3LastNeeds = 90 * time.Minute

// TestStep3Last runs the SQL file STEP3_LAST_SQL on the database STEP3_DSN, if enough time is left until STEP3_END. It starts after
// every result of TestStep3 has been copied away. Without a database it only shows what it lets out.
func TestStep3Last(t *testing.T) {
	if os.Getenv("STEP3_DSN") == "" {
		step3LastControl(t)
		return
	}
	sql, err := os.ReadFile(os.Getenv("STEP3_LAST_SQL"))
	if err != nil {
		t.Fatal("no file to run: STEP3_LAST_SQL names none that can be read")
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256(sql)); sum != os.Getenv("STEP3_LAST_SHA256") {
		t.Fatalf("not run: the file's SHA-256 is %s, and STEP3_LAST_SHA256 names another or none: a later version has to be read first", sum)
	}
	end, err := time.Parse(time.RFC3339, os.Getenv("STEP3_END"))
	if err != nil {
		t.Fatal("STEP3_END says no time at which the database has to be given back")
	}
	if left := time.Until(end); left < step3LastNeeds {
		t.Skipf("not run: %.0f minutes are left, and it needs %.0f", left.Minutes(), step3LastNeeds.Minutes())
	}
	config, err := pgx.ParseConfig(os.Getenv("STEP3_DSN"))
	if err != nil {
		t.Fatal(step3Told(err))
	}
	var super bool
	if conn, err := pgx.ConnectConfig(t.Context(), config); err != nil {
		t.Fatal(step3Told(err))
	} else if err := errors.Join(conn.QueryRow(t.Context(), `select rolsuper from pg_roles where rolname = current_user`).Scan(&super), conn.Close(t.Context())); err != nil || !super {
		t.Fatalf("not run: this login is a superuser: %t; only one can keep the file's statements out of the server's log", super)
	}
	started := time.Now()
	through := step3Last(t, config, string(sql), step3LastNeeds, func(line string) { t.Log("LAST," + line) })
	t.Logf("every statement ran: %t; %.0f s", through, time.Since(started).Seconds())
	if !through {
		t.Error("the file stopped before its end; what it said until then stands above")
	}
}

// step3Last runs the statements one after the other on one connection and stops at the first that fails. It says numbers, times and
// yes or no as they are. Of a text it says only what stands in the file itself as a quoted text, and of an error only the code: both
// could hold words that somebody searched for.
func step3Last(t *testing.T, config *pgx.ConnConfig, file string, limit time.Duration, say func(string)) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		say("no connection: " + step3Told(err))
		return false
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	open := []uint32{pgtype.BoolOID, pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.Float4OID, pgtype.Float8OID, pgtype.NumericOID, pgtype.IntervalOID, pgtype.TimestamptzOID, pgtype.DateOID,
		pgtype.BoolArrayOID, pgtype.Int2ArrayOID, pgtype.Int4ArrayOID, pgtype.Int8ArrayOID, pgtype.Float4ArrayOID, pgtype.Float8ArrayOID, pgtype.NumericArrayOID}
	statements := step3Statements(file)
	for at, statement := range statements {
		started, results := time.Now(), conn.PgConn().Exec(ctx, statement)
		for results.NextResult() {
			reader := results.ResultReader()
			for reader.NextRow() {
				line := []string{}
				for i, field := range reader.FieldDescriptions() {
					value := string(reader.Values()[i])
					switch {
					case reader.Values()[i] == nil:
						value = "null"
					case slices.Contains(open, field.DataTypeOID), strings.Contains(file, "'"+value+"'"):
					default:
						value = "[a text that the file doesn't hold]"
					}
					name := field.Name
					if !strings.Contains(file, name) && name != "?column?" {
						name = "[a name that the file doesn't hold]"
					}
					line = append(line, name+"="+value)
				}
				say(strings.Join(line, " | "))
			}
			_, _ = reader.Close()
		}
		if err := results.Close(); err != nil {
			say(fmt.Sprintf("statement %d of %d stopped after %.0f s: %s", at+1, len(statements), time.Since(started).Seconds(), cmp.Or(ctxTold(ctx), step3Told(err))))
			return false
		}
		if took := time.Since(started); took > 10*time.Second {
			say(fmt.Sprintf("statement %d of %d: %.0f s", at+1, len(statements), took.Seconds()))
		}
	}
	return true
}

func ctxTold(ctx context.Context) string {
	if ctx.Err() != nil {
		return "its time was up"
	}
	return ""
}

// step3Statements cuts a file at the semicolons outside of quotes, dollar quotes and comments.
func step3Statements(file string) (statements []string) {
	from, full := 0, false
	skip := func(at int, end string) int {
		if i := strings.Index(file[at:], end); i >= 0 {
			return at + i + len(end)
		}
		return len(file)
	}
	for at := 0; at < len(file); {
		rest := file[at:]
		switch {
		case strings.HasPrefix(rest, "--"):
			at = skip(at, "\n")
			continue
		case strings.HasPrefix(rest, "/*"):
			depth := 1
			for at += 2; at < len(file) && depth > 0; {
				switch {
				case strings.HasPrefix(file[at:], "/*"):
					depth, at = depth+1, at+2
				case strings.HasPrefix(file[at:], "*/"):
					depth, at = depth-1, at+2
				default:
					at++
				}
			}
			continue
		case rest[0] == '\'' || rest[0] == '"':
			escapes := rest[0] == '\'' && at > 0 && (file[at-1] == 'E' || file[at-1] == 'e') && (at == 1 || !step3InName(file[at-2]))
			quote := rest[0]
			for at++; at < len(file) && file[at] != quote; at++ {
				if escapes && file[at] == '\\' {
					at++
				}
			}
			full, at = true, at+1
			continue
		case rest[0] == '$' && (at == 0 || !step3InName(file[at-1])):
			if end := strings.IndexByte(rest[1:], '$'); end >= 0 && !strings.ContainsFunc(rest[1:end+1], func(r rune) bool { return r > 127 || !step3InName(byte(r)) }) && (end == 0 || rest[1] < '0' || rest[1] > '9') {
				full, at = true, skip(at+end+2, rest[:end+2])
				continue
			}
		case rest[0] == ';':
			if full {
				statements = append(statements, file[from:at])
			}
			from, full = at+1, false
		case rest[0] > ' ':
			full = true
		}
		at++
	}
	if full {
		statements = append(statements, file[from:])
	}
	return statements
}

func step3InName(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func step3LastControl(t *testing.T) {
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.DiscardHandler)})
	const file = `-- a comment with ; and ' in it
create schema extra; create table extra.one as select 'a;b'::text as label, 7 as n; /* ; /* ' */ ; */
do $body$ begin perform ';'; end $body$;
insert into extra.one select string_agg(chr(96 + i), '' order by i), 12345 from generate_series(3, 7) i;
select 'got ; through' as told, E'it\'s;' as quoted, label, n, n > 7 as more, array[n, 1] as both, null::text as nothing, 42::text as digits from extra.one order by n;
select label::int from extra.one where n = 12345;
select 'never reached' as told`
	const hidden = "[a text that the file doesn't hold]"
	want := []string{
		"told=got ; through | quoted=" + hidden + " | label=a;b | n=7 | more=f | both={7,1} | nothing=null | digits=" + hidden,
		"told=got ; through | quoted=" + hidden + " | label=" + hidden + " | n=12345 | more=t | both={12345,1} | nothing=null | digits=" + hidden,
		"statement 6 of 7 stopped after 0 s: PostgreSQL's code 22P02 from pg_strtoint32_safe",
	}
	got := []string{}
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	if step3Last(t, config, file, time.Minute, func(line string) { got = append(got, line) }) {
		t.Error("the file went through, though its statement before the last must fail")
	}
	if len(step3Statements(file)) != 7 {
		t.Errorf("%d statements, want 7: %q", len(step3Statements(file)), step3Statements(file))
	}
	if !slices.Equal(got, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	slowest := []string{}
	if step3Last(t, config, `select pg_sleep(60)`, 2*time.Second, func(line string) { slowest = append(slowest, line) }) || len(slowest) != 1 || !strings.Contains(slowest[0], "its time was up") {
		t.Errorf("a statement past the limit said %q", slowest)
	}
	t.Logf("control 10: a word from a row, a number kept as text, and the value in an error stay inside; a file past its limit is stopped")
}
