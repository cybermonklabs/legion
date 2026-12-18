// Package deliveryaudit holds the read-only SQL that audits whether a person's Dispatch comments
// reached the agent sessions they were owed to (sjawhar/legion#2366), and the runner that
// `envoy-dispatch delivery-audit` runs it with (Run): comments.sql lists every person's comment of
// a window with each session or role it was owed or addressed to, and trace.sql shows everything
// recorded about one comment's delivery. An operator runs them with that subcommand or with psql
// (README.md), and both write the same CSV: the runner binds each psql variable as a parameter and
// writes each result in the bytes psql --csv writes. The package's test runs the runner over
// records the real API handlers and outbox wrote.
package deliveryaudit

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgtrace"
	"github.com/sjawhar/envoy/pgdsn"
)

// CommentsSQL is comments.sql: one select over the psql variables from and to.
//
//go:embed comments.sql
var CommentsSQL string

// TraceSQL is trace.sql: five selects over the psql variable comment.
//
//go:embed trace.sql
var TraceSQL string

// applicationName is how the runner's connection appears in pg_stat_activity, so an operator
// reading the activity of the database sees which pass holds it.
const applicationName = "envoy-dispatch delivery-audit"

// Run runs script on the database databaseURL names and writes each of its statements' results to
// out, one after the other, as psql --csv writes them (writeRecord): the result's header line, then
// its rows. variables are the psql variables script reads (:'name'), each bound as a parameter
// whose value is the text psql would quote into the statement (bind); a variable script reads that
// variables lacks, or one script never reads, is refused before the database is opened.
//
// It holds one connection of its own (store.Connect) and migrates nothing, and it runs every
// statement in one read-only transaction, so a statement that writes is refused (SQLSTATE 25006)
// and the error Run returns unwraps to that *pgconn.PgError. A failure to reach the database is
// named with no password (pgdsn.ConnectError). The results of the statements before one that
// failed stay written, as psql's do.
func Run(ctx context.Context, databaseURL, script string, variables map[string]string, out io.Writer) error {
	statements, err := prepare(script, variables)
	if err != nil {
		return err
	}
	if err := pgdsn.Refusal(store.DSNSetting, databaseURL); err != nil {
		return err
	}
	conn, err := store.Connect(ctx, databaseURL, applicationName)
	if err != nil {
		return pgdsn.ConnectError(store.DSNSetting, databaseURL, err)
	}
	defer conn.Close(ctx)
	return runOn(ctx, conn, statements, out)
}

// RunOn is Run on conn, a connection the caller opened and closes, in a read-only transaction
// of its own on it: each statement goes through conn's tracer (pgtrace.Untraced), as a statement
// pgx sends itself does, so a connection of a pool that times its statements times these too.
func RunOn(ctx context.Context, conn *pgx.Conn, script string, variables map[string]string, out io.Writer) error {
	statements, err := prepare(script, variables)
	if err != nil {
		return err
	}
	return runOn(ctx, conn, statements, out)
}

func runOn(ctx context.Context, conn *pgx.Conn, statements []statement, out io.Writer) error {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("open the read-only transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	for index, statement := range statements {
		if err := runStatement(ctx, conn, statement, out); err != nil {
			return fmt.Errorf("statement %d of %d: %w", index+1, len(statements), err)
		}
	}
	return nil
}

// statement is one statement of a script with its psql variables bound: its SQL, and the value of
// each of its parameters as text, $1's first.
type statement struct {
	sql    string
	values [][]byte
}

// prepare splits script into its statements (splitStatements) and binds each one's psql variables
// to variables (bind). A variable no statement reads is an error.
func prepare(script string, variables map[string]string) ([]statement, error) {
	read := map[string]bool{}
	var statements []statement
	for _, text := range splitStatements(script) {
		sql, names, err := bind(text, variables)
		if err != nil {
			return nil, err
		}
		values := make([][]byte, len(names))
		for index, name := range names {
			read[name] = true
			values[index] = []byte(variables[name])
		}
		statements = append(statements, statement{sql: sql, values: values})
	}
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		if !read[name] {
			return nil, fmt.Errorf("the script never reads psql variable %q", name)
		}
	}
	return statements, nil
}

// psqlVariable matches psql's quoted interpolation of a variable, :'name'.
var psqlVariable = regexp.MustCompile(`:'([A-Za-z_][A-Za-z0-9_]*)'`)

// bind rewrites statement's psql variables (:'name') as positional parameters, the first variable
// it reads as $1 and so on, a variable read twice taking the one parameter, and returns the
// variables' names in their parameters' order. So the statement psql runs is the statement a
// driver runs: psql quotes the variable's text into the statement as a literal, and each script
// casts every variable where it reads it, so a parameter sent as text with no type of its own is
// read as that literal is. A variable statement reads that variables lacks is an error.
func bind(statement string, variables map[string]string) (string, []string, error) {
	var names, missing []string
	bound := psqlVariable.ReplaceAllStringFunc(statement, func(match string) string {
		name := match[len(":'") : len(match)-len("'")]
		if _, ok := variables[name]; !ok {
			if !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
			return match
		}
		index := slices.Index(names, name)
		if index < 0 {
			names = append(names, name)
			index = len(names) - 1
		}
		return "$" + strconv.Itoa(index+1)
	})
	if len(missing) > 0 {
		return "", nil, fmt.Errorf("the script reads psql variables %v that are not bound", missing)
	}
	return bound, names, nil
}

// splitStatements splits script into its statements: each ends with a semicolon that ends its
// line, which is how both scripts are written. A piece holding only comments and blank lines is
// dropped.
func splitStatements(script string) []string {
	var statements []string
	var current strings.Builder
	code := false
	for line := range strings.Lines(script) {
		current.WriteString(line)
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			code = true
		}
		if strings.HasSuffix(trimmed, ";") && !strings.HasPrefix(trimmed, "--") {
			if code {
				statements = append(statements, current.String())
			}
			current.Reset()
			code = false
		}
	}
	if code {
		statements = append(statements, current.String())
	}
	return statements
}

// runStatement runs one bound statement on conn, its parameters sent as text and every column of
// its result read in Postgres's text format, the form psql receives each value in, and writes the
// result to out once the statement succeeds: its column names, then each row. A statement that
// answers no rows, as a SET does, writes nothing, as psql -q prints nothing for it; one that fails
// after Postgres has sent its header or rows writes nothing either, as psql (with no FETCH_COUNT)
// does.
func runStatement(ctx context.Context, conn *pgx.Conn, s statement, out io.Writer) error {
	var scratch bytes.Buffer
	err := pgtrace.Untraced(ctx, conn, s.sql, func(ctx context.Context) error {
		result := conn.PgConn().ExecParams(ctx, s.sql, s.values, nil, nil, nil)
		if fields := result.FieldDescriptions(); len(fields) > 0 {
			header := make([][]byte, len(fields))
			for index, field := range fields {
				header[index] = []byte(field.Name)
			}
			writeRecord(&scratch, header)
		}
		for result.NextRow() {
			writeRecord(&scratch, result.Values())
		}
		_, err := result.Close()
		return err
	})
	if err != nil {
		return err
	}
	if scratch.Len() == 0 {
		return nil
	}
	if _, err := out.Write(scratch.Bytes()); err != nil {
		return fmt.Errorf("write the results: %w", err)
	}
	return nil
}

// writeRecord writes one line of CSV in the bytes psql --csv writes (csv_print_field in psql's
// print.c): the fields joined by commas, and a LF at the end. A field is quoted, each double quote
// in it doubled, when it holds a comma, a double quote, a CR or a LF, or is exactly \. (the line
// COPY reads as the end of its data); every other field is written bare, as the server's text form
// gives it, and a NULL and an empty text are both an empty field.
func writeRecord(out *bytes.Buffer, fields [][]byte) {
	for index, field := range fields {
		if index > 0 {
			_ = out.WriteByte(',')
		}
		if !bytes.ContainsAny(field, ",\"\r\n") && string(field) != `\.` {
			_, _ = out.Write(field)
			continue
		}
		_ = out.WriteByte('"')
		for {
			quote := bytes.IndexByte(field, '"')
			if quote < 0 {
				break
			}
			_, _ = out.Write(field[:quote+1])
			_ = out.WriteByte('"')
			field = field[quote+1:]
		}
		_, _ = out.Write(field)
		_ = out.WriteByte('"')
	}
	_ = out.WriteByte('\n')
}
