//go:build testhooks && projection_native_parser && linux && !android && cgo

package issues_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	native "github.com/pganalyze/pg_query_go/v6/parser"
	wasmquery "github.com/wasilibs/go-pgquery"
	wasm "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
)

var projectionParser = eventidtest.Parser{
	ParseSQL:     readNativeProjectionSQL(native.ParseToJSON),
	ParsePLpgSQL: readNativeProjectionSQL(native.ParsePlPgSqlToJSON),
	Scan: func(sql string) (*pgquery.ScanResult, error) {
		encoded, err := native.ScanToProtobuf(sql)
		if err != nil {
			return nil, projectionParserError(err)
		}
		result := &pgquery.ScanResult{}
		return result, proto.Unmarshal(encoded, result)
	},
}

const projectionTraceBackend = "wasm"

var tracedProjectionParser = traceProjectionParser(eventidtest.Parser{
	ParseSQL: wasm.ParseToJSON,
	ParsePLpgSQL: wasm.ParsePlPgSqlToJSON,
	Scan: wasmquery.Scan,
})

func walkProjectionSQL(sql string, visitor eventidtest.Visitor) error {
	return tracedProjectionParser.Walk(sql, visitor)
}

func readNativeProjectionSQL(parse func(string) (string, error)) func(string) (string, error) {
	return func(sql string) (string, error) {
		tree, err := parse(sql)
		return tree, projectionParserError(err)
	}
}

func projectionParserError(err error) error {
	if parseErr, ok := err.(*native.Error); ok {
		return (*wasm.Error)(parseErr)
	}
	return err
}

var projectionParserTrace = struct {
	sync.Mutex
	rows map[string]int
	phase string
}{rows: make(map[string]int)}

func setProjectionTracePhase(phase string) {
	projectionParserTrace.Lock()
	projectionParserTrace.phase = phase
	projectionParserTrace.Unlock()
}

func recordProjectionObservation(kind, input, output string, err error) {
	diagnostic := ""
	if err != nil {
		diagnostic = fmt.Sprintf("%T %q", err, err.Error())
		if pgErr, ok := err.(*wasm.Error); ok {
			diagnostic += fmt.Sprintf(" at %d", pgErr.Cursorpos)
		}
	}
	row := fmt.Sprintf("%s\t%x\t%x\t%s", kind, sha256.Sum256([]byte(input)), sha256.Sum256([]byte(output)), diagnostic)
	projectionParserTrace.Lock()
	projectionParserTrace.rows[projectionParserTrace.phase+"/"+row]++
	projectionParserTrace.Unlock()
}

func traceProjectionParser(parser eventidtest.Parser) eventidtest.Parser {
	traceSQL := func(kind string, parse func(string) (string, error)) func(string) (string, error) {
		return func(sql string) (string, error) {
			tree, err := parse(sql)
			recordProjectionObservation(kind, sql, tree, err)
			return tree, err
		}
	}
	return eventidtest.Parser{
		ParseSQL: traceSQL("parse_sql", parser.ParseSQL),
		ParsePLpgSQL: traceSQL("parse_plpgsql", parser.ParsePLpgSQL),
		Scan: func(sql string) (*pgquery.ScanResult, error) {
			result, err := parser.Scan(sql)
			var encoded []byte
			if err == nil {
				var encodeErr error
				encoded, encodeErr = (proto.MarshalOptions{Deterministic: true}).Marshal(result)
				if encodeErr != nil {
					panic(encodeErr)
				}
			}
			recordProjectionObservation("scan", sql, string(encoded), err)
			return result, err
		},
	}
}

func writeProjectionParserTrace(t *testing.T) {
	t.Helper()
	projectionParserTrace.Lock()
	defer projectionParserTrace.Unlock()
	var lines []string
	calls := map[string]int{}
	for row, count := range projectionParserTrace.rows {
		_, observation, _ := strings.Cut(row, "/")
		kind, _, _ := strings.Cut(observation, "\t")
		calls[kind] += count
		lines = append(lines, fmt.Sprintf("%s\t%d\n", row, count))
	}
	for _, kind := range []string{"parse_sql", "parse_plpgsql", "scan", "report", "migration", "routine", "trigger"} {
		if calls[kind] == 0 {
			t.Errorf("projection parser trace recorded no %s calls", kind)
		}
	}
	out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if out == "" {
		t.Fatal("projection parser trace requires TEST_UNDECLARED_OUTPUTS_DIR")
	}
	slices.Sort(lines)
	if err := os.WriteFile(filepath.Join(out, "projection-parser-trace.tsv"), []byte(strings.Join(lines, "")), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("projection parser trace %s: %d rows, %v", projectionTraceBackend, len(lines), calls)
}
