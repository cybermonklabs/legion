package refs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	closureMeasureDatabaseURLEnv = "DISPATCH_CLOSURE_MEASURE_DATABASE_URL"
	closureMeasureKeysEnv        = "DISPATCH_CLOSURE_MEASURE_KEYS"
	closureMeasureReadersEnv     = "DISPATCH_CLOSURE_MEASURE_READERS"
	closureMeasureOutEnv         = "DISPATCH_CLOSURE_MEASURE_OUT"
	closureMeasureTimeoutEnv     = "DISPATCH_CLOSURE_MEASURE_TIMEOUT"
	closureMeasureAnalyzeEnv     = "DISPATCH_CLOSURE_MEASURE_ANALYZE"
	closureMeasureCompareEnv     = "DISPATCH_CLOSURE_MEASURE_COMPARE"
	closureMeasureTextsEnv       = "DISPATCH_CLOSURE_MEASURE_TEXTS"
)

const (
	closureGenericPlan = "generic"
	closureCustomPlan  = "custom"
)

const closurePrepared = "closure_measure"

type closureMeasureReader struct {
	name, spec string
	who        model.Actor
	resolve    bool
}

func parseClosureMeasureReaders(spec string) ([]closureMeasureReader, error) {
	var readers []closureMeasureReader
	tokens := 0
	list := func(field string) []string {
		if field == "" {
			return nil
		}
		return strings.Split(field, ",")
	}
	for item := range strings.SplitSeq(spec, ";") {
		item = strings.TrimSpace(item)
		switch {
		case item == "server":
			readers = append(readers, closureMeasureReader{name: "server", spec: item, who: model.ServerReader})
		case item == "shared-token":
			readers = append(readers, closureMeasureReader{name: "shared-token", spec: item, who: model.Actor{Credential: &model.Credential{}}, resolve: true})
		case strings.HasPrefix(item, "token:"):
			fields := strings.Split(strings.TrimPrefix(item, "token:"), ":")
			if len(fields) != 3 || fields[0] == "" {
				return nil, fmt.Errorf("reader %q: want token:<person>:<project,...>:<scope,...>, each list possibly empty", item)
			}
			person := fields[0]
			tokens++
			readers = append(readers, closureMeasureReader{
				name: "token" + strconv.Itoa(tokens), spec: item, resolve: true,
				who: model.Actor{Kind: "session", Owner: &person, Credential: &model.Credential{Projects: list(fields[1]), Scopes: list(fields[2])}},
			})
		default:
			return nil, fmt.Errorf("reader %q: want server, shared-token or token:<person>:<project,...>:<scope,...>", item)
		}
	}
	return readers, nil
}

func (r closureMeasureReader) resolved(ctx context.Context, q store.Queryer) (model.Actor, error) {
	if !r.resolve {
		return r.who, nil
	}
	viewer, err := access.Resolve(ctx, q, r.who)
	if err != nil {
		return model.Actor{}, fmt.Errorf("resolve what reader %s (%s) sees: %w", r.name, r.spec, err)
	}
	who := r.who
	who.Viewer = &viewer
	return who, nil
}

func openClosureMeasureConn(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	config, err := store.PoolConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the measured database's URL: %v", err)
	}
	config.MaxConns = 1
	config.ConnConfig.RuntimeParams["jit"] = "off"
	config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the measured database: %v", err)
	}
	testcleanup.Add(t, opened.Close)
	pooled, err := opened.Acquire(t.Context())
	if err != nil {
		t.Fatalf("connect to the measured database: %v", err)
	}
	testcleanup.Add(t, pooled.Release)
	conn := pooled.Conn()
	var readOnly string
	if err := conn.QueryRow(t.Context(), `show default_transaction_read_only`).Scan(&readOnly); err != nil || readOnly != "on" {
		t.Fatalf("the measurement connection reads default_transaction_read_only %q (%v), want on", readOnly, err)
	}
	return conn
}

type closureMeasureRun struct {
	keys             []string
	readers          []closureMeasureReader
	out              string
	timeout          time.Duration
	analyze, compare bool
	readings         []closureMeasureReading
}

type closureMeasureReading struct {
	Key         string   `json:"key"`
	Reader      string   `json:"reader"`
	Statement   string   `json:"statement"`
	Variant     string   `json:"variant"`
	StatementID string   `json:"statement_id"`
	Kind        string   `json:"kind"`
	PlanMode    string   `json:"plan_mode,omitempty"`
	Analyzed    bool     `json:"analyzed,omitempty"`
	Planning    *float64 `json:"planning_ms,omitempty"`
	Execution   *float64 `json:"execution_ms,omitempty"`
	Hit         int64    `json:"shared_hit,omitempty"`
	Read        int64    `json:"shared_read,omitempty"`
	OldOnly     *int     `json:"old_only,omitempty"`
	NewOnly     *int     `json:"new_only,omitempty"`
	File        string   `json:"file,omitempty"`
}

func closureMeasureRunFromEnv(t *testing.T) *closureMeasureRun {
	t.Helper()
	required := func(name string) string {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			t.Fatalf("%s is unset; the measurement needs it", name)
		}
		return value
	}
	run := &closureMeasureRun{out: required(closureMeasureOutEnv)}
	for key := range strings.SplitSeq(required(closureMeasureKeysEnv), ",") {
		if key = strings.TrimSpace(key); key != "" {
			run.keys = append(run.keys, key)
		}
	}
	if len(run.keys) == 0 {
		t.Fatalf("%s names no key", closureMeasureKeysEnv)
	}
	readers, err := parseClosureMeasureReaders(required(closureMeasureReadersEnv))
	if err != nil {
		t.Fatalf("%s: %v", closureMeasureReadersEnv, err)
	}
	run.readers = readers
	timeout, err := time.ParseDuration(required(closureMeasureTimeoutEnv))
	if err != nil || timeout <= 2*time.Second {
		t.Fatalf("%s = %q: want a Go duration above the read's 2s budget (%v)", closureMeasureTimeoutEnv, os.Getenv(closureMeasureTimeoutEnv), err)
	}
	run.timeout = timeout
	run.analyze = os.Getenv(closureMeasureAnalyzeEnv) == "1"
	run.compare = os.Getenv(closureMeasureCompareEnv) == "1"
	if info, err := os.Stat(run.out); err != nil || !info.IsDir() {
		t.Fatalf("%s = %q names no directory: %v", closureMeasureOutEnv, run.out, err)
	}
	return run
}

// TestClosureMeasureLinkStatements writes, for each key and reader the environment names, the link
// statements refs.Closure sends with their bound arguments, a psql script of each, today's and each
// variant's plans under the generic and the custom plan, and with DISPATCH_CLOSURE_MEASURE_COMPARE=1
// each variant's rows that today's do not answer, and the reverse. It reads only, on one
// connection that opens read-only, under refs.Closure's settings and the raised statement timeout
// DISPATCH_CLOSURE_MEASURE_TIMEOUT names; it runs EXPLAIN ANALYZE only under
// DISPATCH_CLOSURE_MEASURE_ANALYZE=1.
func TestClosureMeasureLinkStatements(t *testing.T) {
	databaseURL := os.Getenv(closureMeasureDatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(closureMeasureDatabaseURLEnv + " is unset: the link statements are measured only on a database named for it, never in CI")
	}
	run := closureMeasureRunFromEnv(t)
	conn := openClosureMeasureConn(t, databaseURL)
	if err := schemanodes.InstallFromStore(t.Context(), conn); err != nil {
		t.Fatalf("load the measured database's block schema: %v", err)
	}
	run.measure(t, conn)
}

// TestClosureMeasureWritesTheStatementTexts writes today's link statements and each variant's, as
// refs.Closure sends them, to the directory DISPATCH_CLOSURE_MEASURE_TEXTS names, one file per
// variant and statement. It reads no database.
func TestClosureMeasureWritesTheStatementTexts(t *testing.T) {
	directory := os.Getenv(closureMeasureTextsEnv)
	if directory == "" {
		t.Skip(closureMeasureTextsEnv + " is unset: the statement texts are written only into a directory named for them")
	}
	variants, err := ClosureLinkVariants()
	if err != nil {
		t.Fatal(err)
	}
	for _, variant := range variants {
		for _, statement := range closureStatementNames {
			writeClosureMeasureFile(t, filepath.Join(directory, closureMeasureFileName(variant.Name, statement)+".sql"), ClosureTag+variant.Text(statement))
		}
	}
}

var closureMeasureUnsafe = regexp.MustCompile(`[^A-Za-z0-9._+-]`)

func closureMeasureFileName(parts ...string) string {
	return closureMeasureUnsafe.ReplaceAllString(strings.Join(parts, "."), "_")
}

func writeClosureMeasureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func (run *closureMeasureRun) measure(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	variants, err := ClosureLinkVariants()
	if err != nil {
		t.Fatal(err)
	}
	type readerRecord struct {
		Name         string   `json:"name"`
		Spec         string   `json:"spec"`
		SeesEveryRow bool     `json:"sees_every_row"`
		Sees         []string `json:"sees"`
		Restricted   bool     `json:"restricted"`
		AnyPrivate   bool     `json:"any_private"`
		Lists        []string `json:"lists"`
	}
	var readers []readerRecord
	resolved := make([]model.Actor, len(run.readers))
	for index, reader := range run.readers {
		who, err := reader.resolved(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		resolved[index] = who
		viewer := *who.Viewer
		readers = append(readers, readerRecord{Name: reader.name, Spec: reader.spec, SeesEveryRow: access.SeesEveryRow(viewer),
			Sees: viewer.Sees, Restricted: viewer.Restricted, AnyPrivate: viewer.AnyPrivate, Lists: viewer.Lists})
	}
	run.writeJSON(t, "readers.json", readers)
	for _, key := range run.keys {
		for index, reader := range run.readers {
			statements, err := ClosureLinkStatements(key, resolved[index])
			if err != nil {
				t.Fatalf("the link statements of %s for %s: %v", key, reader.name, err)
			}
			arguments := map[string][]ClosureBoundArgument{}
			for _, statement := range statements {
				arguments[statement.Name] = run.statement(t, conn, key, reader.name, statement, variants)
			}
			run.writeJSON(t, closureMeasureFileName(key, reader.name, "args")+".json", arguments)
		}
	}
	var lines strings.Builder
	encoder := json.NewEncoder(&lines)
	for _, reading := range run.readings {
		if err := encoder.Encode(reading); err != nil {
			t.Fatalf("encode a reading: %v", err)
		}
	}
	writeClosureMeasureFile(t, filepath.Join(run.out, "closure-measure.jsonl"), lines.String())
	writeClosureMeasureFile(t, filepath.Join(run.out, "closure-measure.md"), run.table())
	t.Log("\n" + run.table())
}

func (run *closureMeasureRun) statement(t *testing.T, conn *pgx.Conn, key, reader string, statement ClosureLinkStatement, variants []ClosureLinkVariant) []ClosureBoundArgument {
	t.Helper()
	ctx := t.Context()
	today := variants[0].Text(statement.Name)
	var todayBound []ClosureBoundArgument
	for _, variant := range variants {
		text := variant.Text(statement.Name)
		if variant.Name != ClosureToday && text == today {
			continue
		}
		base := closureMeasureFileName(key, reader, statement.Name, variant.Name)
		sql := ClosureTag + text
		digest := sha256.Sum256([]byte(sql))
		statementID := fmt.Sprintf("%x", digest[:6])
		bound, err := ClosureBoundArguments(ctx, conn, sql, statement.Args)
		if err != nil {
			t.Fatalf("%s: the bound arguments: %v", base, err)
		}
		if variant.Name == ClosureToday {
			todayBound = bound
		}
		writeClosureMeasureFile(t, filepath.Join(run.out, base+".sql"), sql)
		writeClosureMeasureFile(t, filepath.Join(run.out, base+".psql"), run.script(key, reader, statement.Name, variant.Name, sql, bound))
		for _, mode := range []string{closureGenericPlan, closureCustomPlan} {
			raw, err := run.explain(ctx, conn, sql, bound, mode)
			if err != nil {
				t.Fatalf("%s: explain under the %s plan: %v", base, mode, err)
			}
			file := base + "." + mode + ".plan.json"
			writeClosureMeasureFile(t, filepath.Join(run.out, file), string(raw))
			reading, err := closurePlanReading(raw)
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			reading.Key, reading.Reader, reading.Statement, reading.Variant = key, reader, statement.Name, variant.Name
			reading.StatementID, reading.Kind, reading.PlanMode, reading.Analyzed, reading.File = statementID, "plan", mode, run.analyze, file
			run.readings = append(run.readings, reading)
		}
		if !run.compare || variant.Name == ClosureToday {
			continue
		}
		difference, err := run.difference(ctx, conn, today, text, statement.Args)
		if err != nil {
			t.Fatalf("%s: compare with today's rows: %v", base, err)
		}
		file := base + ".difference.txt"
		writeClosureMeasureFile(t, filepath.Join(run.out, file), fmt.Sprintf("old only %d\nnew only %d\n%s\n",
			difference.OldOnly, difference.NewOnly, strings.Join(difference.Rows, "\n")))
		run.readings = append(run.readings, closureMeasureReading{Key: key, Reader: reader, Statement: statement.Name, Variant: variant.Name,
			StatementID: statementID, Kind: "difference", OldOnly: &difference.OldOnly, NewOnly: &difference.NewOnly, File: file})
		if difference.OldOnly+difference.NewOnly > 0 {
			t.Errorf("%s answers %d rows today's does not and leaves out %d of today's:\n%s",
				base, difference.NewOnly, difference.OldOnly, strings.Join(difference.Rows, "\n"))
		}
	}
	return todayBound
}

func (run *closureMeasureRun) setUp(ctx context.Context, tx pgx.Tx, mode string) error {
	if _, err := tx.Exec(ctx, ClosureMeasureSettings); err != nil {
		return fmt.Errorf("refs.Closure's settings: %w", err)
	}
	if _, err := tx.Exec(ctx, ClosureTag+"select set_config('statement_timeout', $1, true)", strconv.FormatInt(run.timeout.Milliseconds(), 10)+"ms"); err != nil {
		return fmt.Errorf("the raised statement timeout: %w", err)
	}
	if mode == closureCustomPlan {
		if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_custom_plan"); err != nil {
			return fmt.Errorf("the custom plan: %w", err)
		}
	}
	return nil
}

func (run *closureMeasureRun) explain(ctx context.Context, conn *pgx.Conn, sql string, bound []ClosureBoundArgument, mode string) ([]byte, error) {
	if _, err := conn.Prepare(ctx, closurePrepared, sql); err != nil {
		return nil, fmt.Errorf("prepare the statement: %w", err)
	}
	defer func() { _ = conn.Deallocate(context.WithoutCancel(ctx), closurePrepared) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := run.setUp(ctx, tx, mode); err != nil {
		return nil, err
	}
	options := "settings, format json"
	if run.analyze {
		options = "analyze, buffers, settings, format json"
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain ("+options+") execute "+closurePrepared+closureLiterals(bound)).Scan(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (run *closureMeasureRun) difference(ctx context.Context, conn *pgx.Conn, old, changed string, args []any) (ClosureDifference, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return ClosureDifference{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := run.setUp(ctx, tx, closureGenericPlan); err != nil {
		return ClosureDifference{}, err
	}
	return ClosureLinkDifference(ctx, tx, old, changed, args)
}

func closureLiterals(bound []ClosureBoundArgument) string {
	literals := make([]string, len(bound))
	for index, argument := range bound {
		literals[index] = argument.Literal
	}
	return "(" + strings.Join(literals, ", ") + ")"
}

func (run *closureMeasureRun) script(key, reader, statement, variant, sql string, bound []ClosureBoundArgument) string {
	types := make([]string, len(bound))
	for index, argument := range bound {
		types[index] = argument.Type
	}
	return fmt.Sprintf(`-- %s, reader %s, the %s statement, %s
\set ON_ERROR_STOP on
begin transaction read only;
%s;
select set_config('statement_timeout', '%dms', true);
prepare %s (%s) as %s;
explain (analyze, buffers, settings) execute %s%s;
rollback;
deallocate %s;
`, key, reader, statement, variant, ClosureMeasureSettings, run.timeout.Milliseconds(),
		closurePrepared, strings.Join(types, ", "), sql, closurePrepared, closureLiterals(bound), closurePrepared)
}

func closurePlanReading(raw []byte) (closureMeasureReading, error) {
	type buffers struct {
		Hit  int64 `json:"Shared Hit Blocks"`
		Read int64 `json:"Shared Read Blocks"`
	}
	var explained []struct {
		Plan          buffers  `json:"Plan"`
		Planning      buffers  `json:"Planning"`
		PlanningTime  *float64 `json:"Planning Time"`
		ExecutionTime *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &explained); err != nil {
		return closureMeasureReading{}, fmt.Errorf("decode the plan: %w", err)
	}
	if len(explained) != 1 {
		return closureMeasureReading{}, errors.New("the explain answered other than one plan")
	}
	plan := explained[0]
	return closureMeasureReading{Planning: plan.PlanningTime, Execution: plan.ExecutionTime,
		Hit: plan.Plan.Hit + plan.Planning.Hit, Read: plan.Plan.Read + plan.Planning.Read}, nil
}

func (run *closureMeasureRun) writeJSON(t *testing.T, name string, value any) {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	writeClosureMeasureFile(t, filepath.Join(run.out, name), string(encoded)+"\n")
}

func (run *closureMeasureRun) table() string {
	milliseconds := func(value *float64) string {
		if value == nil {
			return ""
		}
		return strconv.FormatFloat(*value, 'f', 3, 64)
	}
	count := func(value *int) string {
		if value == nil {
			return ""
		}
		return strconv.Itoa(*value)
	}
	var table strings.Builder
	fmt.Fprintf(&table, "Statement timeout %v; EXPLAIN ANALYZE %t; compared %t.\n\n", run.timeout, run.analyze, run.compare)
	table.WriteString("| Key | Reader | Statement | Variant | SQL ID | Kind | Plan | Planning ms | Execution ms | Shared hit | Shared read | Old only | New only | File |\n")
	table.WriteString("| --- | --- | --- | --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for _, r := range run.readings {
		fmt.Fprintf(&table, "| %s | %s | %s | %s | `%s` | %s | %s | %s | %s | %d | %d | %s | %s | `%s` |\n",
			r.Key, r.Reader, r.Statement, r.Variant, r.StatementID, r.Kind, r.PlanMode, milliseconds(r.Planning), milliseconds(r.Execution),
			r.Hit, r.Read, count(r.OldOnly), count(r.NewOnly), r.File)
	}
	return table.String()
}
