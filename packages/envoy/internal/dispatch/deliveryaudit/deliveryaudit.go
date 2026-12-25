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

//go:embed comments.sql
var CommentsSQL string

//go:embed trace.sql
var TraceSQL string

const applicationName = "envoy-dispatch delivery-audit"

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

type statement struct {
	sql    string
	values [][]byte
}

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

var psqlVariable = regexp.MustCompile(`:'([A-Za-z_][A-Za-z0-9_]*)'`)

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
