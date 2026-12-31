//go:build testhooks && projection_native_parser && linux && !android && cgo && !pgquery_cgo && !tinygo

package issues_test

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	native "github.com/pganalyze/pg_query_go/v6/parser"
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

const projectionTraceBackend = "native"

func projectionWalkFor(root string, compareOffsets bool) projectionWalk {
	parser := traceProjectionParser(projectionParser, root, compareOffsets)
	return parser.Walk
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
	rows     map[string]int
	wasmRows map[string]int
	sources  map[string]string
	pairs    map[string]*projectionSQLPairSummary
	phase    string
}{
	rows:     make(map[string]int),
	wasmRows: make(map[string]int),
	sources:  make(map[string]string),
	pairs:    make(map[string]*projectionSQLPairSummary),
}

func setProjectionTracePhase(phase string) {
	projectionParserTrace.Lock()
	projectionParserTrace.phase = phase
	projectionParserTrace.Unlock()
}

func projectionErrorDiagnostic(err error) string {
	diagnostic := ""
	if err != nil {
		diagnostic = fmt.Sprintf("%T %q", err, err.Error())
		if pgErr, ok := err.(*wasm.Error); ok {
			diagnostic += fmt.Sprintf(" at %d", pgErr.Cursorpos)
		}
	}
	return diagnostic
}

func projectionObservationRow(kind, input, output string, err error) string {
	return fmt.Sprintf("%s\t%x\t%x\t%s", kind, sha256.Sum256([]byte(input)), sha256.Sum256([]byte(output)), projectionErrorDiagnostic(err))
}

func recordProjectionObservation(kind, input, output string, err error) {
	row := projectionObservationRow(kind, input, output, err)
	projectionParserTrace.Lock()
	projectionParserTrace.rows[projectionParserTrace.phase+"/"+row]++
	projectionParserTrace.Unlock()
}

func traceProjectionParser(parser eventidtest.Parser, root string, compareOffsets bool) eventidtest.Parser {
	traceSQL := func(kind string, parse func(string) (string, error)) func(string) (string, error) {
		return func(sql string) (string, error) {
			tree, err := parse(sql)
			recordProjectionObservation(kind, sql, tree, err)
			return tree, err
		}
	}
	return eventidtest.Parser{
		ParseSQL: func(sql string) (string, error) {
			tree, err := parser.ParseSQL(sql)
			recordProjectionObservation("parse_sql", sql, tree, err)
			wasmTree, wasmErr := wasm.ParseToJSON(sql)
			recordProjectionSQLPair(root, sql, tree, err, wasmTree, wasmErr, compareOffsets)
			return tree, err
		},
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
		phaseKind, _, _ := strings.Cut(row, "\t")
		calls[phaseKind] += count
		lines = append(lines, fmt.Sprintf("%s\t%d\n", row, count))
	}
	for kind, want := range map[string]int{
		"migrations/parse_sql": 29806, "migrations/parse_plpgsql": 1146, "migrations/scan": 4937,
		"migrations/report": 454, "migrations/migration": 1484, "migrations/dynamic": 3,
		"migrations/unresolved": 2, "migrations/write": 15,
		"routines/parse_sql": 19434, "routines/parse_plpgsql": 472, "routines/scan": 3064,
		"routines/report": 559, "routines/routine": 807, "routines/trigger": 723, "routines/write": 4,
	} {
		if calls[kind] != want {
			t.Errorf("projection parser trace %s count=%d want=%d", kind, calls[kind], want)
		}
	}
	reportProjectionSQLPairs(t, calls)
	out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if out == "" {
		t.Fatal("projection parser trace requires TEST_UNDECLARED_OUTPUTS_DIR")
	}
	slices.Sort(lines)
	if err := os.WriteFile(filepath.Join(out, "projection-parser-trace.tsv"), []byte(strings.Join(lines, "")), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("projection parser trace %s: %d rows, %v", projectionTraceBackend, len(lines), calls)
	var wasmLines []string
	for row, count := range projectionParserTrace.wasmRows {
		wasmLines = append(wasmLines, fmt.Sprintf("%s\t%d\n", row, count))
	}
	slices.Sort(wasmLines)
	if err := os.WriteFile(filepath.Join(out, "projection-parser-wasm-sql.tsv"), []byte(strings.Join(wasmLines, "")), 0600); err != nil {
		t.Fatal(err)
	}
}

const projectionSQLControlReplacement = `"relname":"block_refs"`

func checkProjectionSQLComparison(t *testing.T) {
	t.Helper()
	const sql = "DELETE FROM public.comments"
	nativeTree, nativeErr := projectionParser.ParseSQL(sql)
	wasmTree, wasmErr := wasm.ParseToJSON(sql)
	if nativeErr != nil || wasmErr != nil {
		t.Fatalf("projection SQL AST control could not parse %q: native=%v wasm=%v", sql, nativeErr, wasmErr)
	}
	const original = `"relname":"comments"`
	if strings.Count(wasmTree, original) != 1 {
		t.Fatalf("projection SQL AST control did not find exactly one relation name in %q", sql)
	}
	wasmTree = strings.Replace(wasmTree, original, projectionSQLControlReplacement, 1)
	versions, diff := compareProjectionJSON(nativeTree, wasmTree, make(map[string]projectionJSONOffset))
	if diff != "" {
		t.Fatalf("projection SQL AST control for %q: %s", sql, diff)
	}
	t.Logf("projection SQL AST control for %q matched with $.version native=%s wasm=%s", sql, versions.native, versions.wasm)

	const left = `{"version":170007,"stmts":[{"integer":9007199254740992,"dup":1,"dup":2},null]}`
	const reordered = `{"stmts":[{"dup":1,"dup":2,"integer":9007199254740992},null],"version":170008}`
	versions, diff = compareProjectionJSON(left, reordered, nil)
	if versions != (projectionJSONVersions{native: "170007", wasm: "170008"}) || diff != "" {
		t.Fatalf("projection SQL JSON control object order or version: versions=%+v diff=%q", versions, diff)
	}
	for _, control := range []struct{ right, path string }{
		{strings.Replace(left, "9007199254740992", "9007199254740993", 1), `$["stmts"][0]["integer"]`},
		{strings.Replace(left, `"dup":1,`, "", 1), `$["stmts"][0]["dup"]`},
		{strings.Replace(left, `},null]`, `}]`, 1), `$["stmts"][1]`},
		{strings.Replace(left, `[{`, `[null,{`, 1), `$["stmts"][0]`},
		{strings.Replace(left, `"integer":9007199254740992,`, "", 1), `$["stmts"][0]["integer"]`},
		{strings.Replace(left, `"integer":`, `"version":170008,"integer":`, 1), `$["stmts"][0]["version"]`},
	} {
		if _, diff := compareProjectionJSON(left, control.right, nil); !strings.HasPrefix(diff, control.path+":") {
			t.Fatalf("projection SQL JSON control wanted first difference at %s, got %q", control.path, diff)
		}
	}

	const withOffset = `{"version":170007,"stmts":[{"stmt":{"DefElem":{"arg_location":41,"location":3}}}]}`
	const withoutOffset = `{"version":170007,"stmts":[{"stmt":{"DefElem":{"location":3}}}]}`
	const offsetPath = `$["stmts"][0]["stmt"]["DefElem"]["arg_location"]`
	offsets := make(map[string]projectionJSONOffset)
	if _, diff := compareProjectionJSON(withOffset, withoutOffset, offsets); diff != "" ||
		offsets["DefElem.arg_location"] != (projectionJSONOffset{count: 1, path: offsetPath, value: 41}) {
		t.Fatalf("projection SQL JSON control wanted one recorded native-only source offset: offsets=%v diff=%q", offsets, diff)
	}
	for _, control := range []struct {
		native, wasm string
		offsets      map[string]projectionJSONOffset
	}{
		{withOffset, withoutOffset, nil},
		{withoutOffset, withOffset, offsets},
		{withOffset, strings.Replace(withOffset, "41", "42", 1), offsets},
	} {
		if _, diff := compareProjectionJSON(control.native, control.wasm, control.offsets); !strings.HasPrefix(diff, offsetPath+":") {
			t.Fatalf("projection SQL JSON control wanted offset mismatch at %s, got %q", offsetPath, diff)
		}
	}
}

type projectionJSONVersions struct {
	native, wasm json.Number
}

type projectionJSONObject map[string][]any

func compareProjectionJSON(nativeTree, wasmTree string, offsets map[string]projectionJSONOffset) (projectionJSONVersions, string) {
	native, nativeVersion, err := decodeProjectionJSONObject(nativeTree)
	if err != nil {
		return projectionJSONVersions{}, fmt.Sprintf("native JSON is invalid: %s", projectionTextExcerpt(err.Error()))
	}
	versions := projectionJSONVersions{native: nativeVersion}
	if nativeTree == wasmTree {
		versions.wasm = nativeVersion
		return versions, ""
	}
	wasm, wasmVersion, err := decodeProjectionJSONObject(wasmTree)
	if err != nil {
		return versions, fmt.Sprintf("WASM JSON is invalid: %s", projectionTextExcerpt(err.Error()))
	}
	versions.wasm = wasmVersion
	delete(native, "version")
	delete(wasm, "version")
	return versions, firstProjectionJSONDifference("$", "", native, wasm, offsets)
}

func decodeProjectionJSONObject(tree string) (projectionJSONObject, json.Number, error) {
	decoder := jsontext.NewDecoder(strings.NewReader(tree), jsontext.AllowDuplicateNames(true))
	value, err := decodeProjectionJSONValue(decoder)
	if err != nil {
		return nil, "", err
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return nil, "", fmt.Errorf("unexpected content after the JSON value: %v", err)
	}
	object, ok := value.(projectionJSONObject)
	if !ok {
		return nil, "", fmt.Errorf("parser result is not a JSON object")
	}
	versions := object["version"]
	if len(versions) != 1 {
		return nil, "", fmt.Errorf("$.version has %d values, want exactly one", len(versions))
	}
	version, ok := versions[0].(json.Number)
	if !ok {
		return nil, "", fmt.Errorf("$.version is %T, want a JSON number", versions[0])
	}
	return object, version, nil
}

func decodeProjectionJSONValue(decoder *jsontext.Decoder) (any, error) {
	token, err := decoder.ReadToken()
	if err != nil {
		return nil, err
	}
	switch token.Kind() {
	case '{':
		fields := make(projectionJSONObject)
		for decoder.PeekKind() != '}' {
			key, err := decoder.ReadToken()
			if err != nil {
				return nil, err
			}
			name := key.String()
			child, err := decodeProjectionJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			fields[name] = append(fields[name], child)
		}
		_, err := decoder.ReadToken()
		return fields, err
	case '[':
		var items []any
		for decoder.PeekKind() != ']' {
			child, err := decodeProjectionJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			items = append(items, child)
		}
		_, err := decoder.ReadToken()
		return items, err
	case '0':
		return json.Number(token.String()), nil
	case '"':
		return token.String(), nil
	case 't', 'f':
		return token.Bool(), nil
	case 'n':
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected JSON token %q", token.Kind())
	}
}

func firstProjectionJSONDifference(path, node string, native, wasm any, offsets map[string]projectionJSONOffset) string {
	if reflect.TypeOf(native) != reflect.TypeOf(wasm) {
		return fmt.Sprintf("%s: native=%s wasm=%s", path, projectionJSONValue(native), projectionJSONValue(wasm))
	}
	switch native := native.(type) {
	case projectionJSONObject:
		wasm := wasm.(projectionJSONObject)
		keys := slices.AppendSeq(slices.Collect(maps.Keys(native)), maps.Keys(wasm))
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			at := fmt.Sprintf("%s[%q]", path, key)
			n, w := native[key], wasm[key]
			if len(n) == 0 {
				return fmt.Sprintf("%s: native=<missing> wasm=%s", at, projectionJSONValue(w[0]))
			}
			if len(w) == 0 {
				if offsets != nil && len(n) == 1 && strings.HasPrefix(path, `$["stmts"][`) {
					if offset, ok := projectionSourceOffset(node, key, n[0]); ok {
						kind := node + "." + key
						entry := offsets[kind]
						entry.count++
						if entry.path == "" {
							entry.path, entry.value = at, offset
						}
						offsets[kind] = entry
						continue
					}
				}
				return fmt.Sprintf("%s: native=%s wasm=<missing>", at, projectionJSONValue(n[0]))
			}
			if len(n) != len(w) {
				return fmt.Sprintf("%s: native has %d occurrences, wasm has %d", at, len(n), len(w))
			}
			for i := range n {
				field := at
				if len(n) > 1 {
					field = fmt.Sprintf("%s#%d", at, i)
				}
				if diff := firstProjectionJSONDifference(field, key, n[i], w[i], offsets); diff != "" {
					return diff
				}
			}
		}
	case []any:
		wasm := wasm.([]any)
		for i := range min(len(native), len(wasm)) {
			at := fmt.Sprintf("%s[%d]", path, i)
			if diff := firstProjectionJSONDifference(at, "", native[i], wasm[i], offsets); diff != "" {
				return diff
			}
		}
		if len(native) != len(wasm) {
			return fmt.Sprintf("%s[%d]: native array length=%d wasm array length=%d", path, min(len(native), len(wasm)), len(native), len(wasm))
		}
	case string:
		wasm := wasm.(string)
		if native != wasm {
			i := 0
			for i < min(len(native), len(wasm)) && native[i] == wasm[i] {
				i++
			}
			return fmt.Sprintf("%s: strings differ at byte %d, native suffix=%s wasm suffix=%s", path, i,
				projectionTextExcerpt(native[i:]), projectionTextExcerpt(wasm[i:]))
		}
	default:
		if native != wasm {
			return fmt.Sprintf("%s: native=%s wasm=%s", path, projectionJSONValue(native), projectionJSONValue(wasm))
		}
	}
	return ""
}

type projectionJSONOffset struct {
	count int
	path  string
	value int64
}

func projectionSourceOffset(node, field string, value any) (int64, bool) {
	switch node + "." + field {
	case "DefElem.arg_location", "NotifyStmt.payload_location",
		"CreateSubscriptionStmt.conninfo_location", "AlterSubscriptionStmt.conninfo_location":
	default:
		return 0, false
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	offset, err := strconv.ParseInt(string(number), 10, 32)
	return offset, err == nil && offset >= -1
}

func projectionJSONValue(value any) string {
	switch value := value.(type) {
	case projectionJSONObject:
		return fmt.Sprintf("object with %d distinct keys", len(value))
	case []any:
		return fmt.Sprintf("array of length %d", len(value))
	case string:
		return projectionTextExcerpt(value)
	case nil:
		return "null"
	default:
		return fmt.Sprint(value)
	}
}

func projectionTextExcerpt(text string) string {
	const limit = 160
	if len(text) <= limit {
		return fmt.Sprintf("%q", text)
	}
	return fmt.Sprintf("%q (%d bytes, sha256=%x)", text[:limit], len(text), sha256.Sum256([]byte(text)))
}

type projectionSQLPairSummary struct {
	pairs       int
	errors      int
	byteDiffs   int
	unexpected  int
	first       string
	versions    map[projectionJSONVersions]int
	offsets     map[string]int
	firstOffset map[string]string
}

func recordProjectionSource(sql, source string) {
	projectionParserTrace.Lock()
	defer projectionParserTrace.Unlock()
	if existing := projectionParserTrace.sources[sql]; existing == "" || source < existing {
		projectionParserTrace.sources[sql] = source
	}
}

func recordProjectionSQLPair(root, sql, nativeTree string, nativeErr error, wasmTree string, wasmErr error, compareOffsets bool) {
	var offsets map[string]projectionJSONOffset
	var versions projectionJSONVersions
	var diff string
	if nativeErr == nil && wasmErr == nil {
		if compareOffsets && nativeTree != wasmTree {
			offsets = make(map[string]projectionJSONOffset)
		}
		versions, diff = compareProjectionJSON(nativeTree, wasmTree, offsets)
	} else if nativeDiagnostic, wasmDiagnostic := projectionErrorDiagnostic(nativeErr), projectionErrorDiagnostic(wasmErr); nativeDiagnostic != wasmDiagnostic || nativeTree != wasmTree {
		diff = fmt.Sprintf("parser result or error differs: native error=%s wasm error=%s native output SHA-256=%x wasm output SHA-256=%x",
			projectionTextExcerpt(nativeDiagnostic), projectionTextExcerpt(wasmDiagnostic), sha256.Sum256([]byte(nativeTree)), sha256.Sum256([]byte(wasmTree)))
	}

	wasmRow := projectionObservationRow("parse_sql", sql, wasmTree, wasmErr)
	projectionParserTrace.Lock()
	defer projectionParserTrace.Unlock()
	phase := projectionParserTrace.phase
	projectionParserTrace.wasmRows[phase+"/"+wasmRow]++
	pair := projectionParserTrace.pairs[phase]
	if pair == nil {
		pair = &projectionSQLPairSummary{
			versions:    make(map[projectionJSONVersions]int),
			offsets:     make(map[string]int),
			firstOffset: make(map[string]string),
		}
		projectionParserTrace.pairs[phase] = pair
	}
	pair.pairs++
	if nativeErr != nil && wasmErr != nil {
		pair.errors++
	} else {
		pair.versions[versions]++
	}
	if nativeTree != wasmTree {
		pair.byteDiffs++
	}
	if diff != "" || len(offsets) != 0 {
		location := fmt.Sprintf("source=%q root SHA-256=%x SQL SHA-256=%x", projectionParserTrace.sources[root], sha256.Sum256([]byte(root)), sha256.Sum256([]byte(sql)))
		if diff != "" {
			pair.unexpected++
			first := fmt.Sprintf("%s SQL=%s: %s", location, projectionTextExcerpt(sql), diff)
			if pair.first == "" || first < pair.first {
				pair.first = first
			}
		}
		for kind, offset := range offsets {
			pair.offsets[kind] += offset.count
			first := fmt.Sprintf("%s %s: native=%d wasm=<missing>", location, offset.path, offset.value)
			if pair.firstOffset[kind] == "" || first < pair.firstOffset[kind] {
				pair.firstOffset[kind] = first
			}
		}
	}
}

func reportProjectionSQLPairs(t *testing.T, phaseCalls map[string]int) {
	t.Helper()
	for _, phase := range []string{"migrations", "routines"} {
		pair := projectionParserTrace.pairs[phase]
		if pair == nil || pair.pairs != phaseCalls[phase+"/parse_sql"] || pair.pairs == pair.errors {
			t.Errorf("projection SQL comparison incomplete for %s: paired=%+v native SQL calls=%d", phase, pair, phaseCalls[phase+"/parse_sql"])
			continue
		}
		t.Logf("projection SQL comparison %s: pairs=%d parser_errors=%d raw_byte_differences=%d unexpected=%d", phase, pair.pairs, pair.errors, pair.byteDiffs, pair.unexpected)
		var versions []string
		for pair, count := range pair.versions {
			versions = append(versions, fmt.Sprintf("native=%s wasm=%s count=%d", pair.native, pair.wasm, count))
		}
		slices.Sort(versions)
		t.Logf("projection SQL comparison %s $.version: %s", phase, strings.Join(versions, "; "))
		for _, kind := range slices.Sorted(maps.Keys(pair.offsets)) {
			t.Logf("projection SQL comparison %s native-only %s count=%d first %s", phase, kind, pair.offsets[kind], pair.firstOffset[kind])
		}
		if pair.unexpected != 0 {
			t.Errorf("projection SQL comparison %s first unexpected difference: %s", phase, pair.first)
		}
	}
}
