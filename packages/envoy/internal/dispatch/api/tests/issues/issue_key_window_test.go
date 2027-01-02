//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type windowState struct {
	tables   map[string]string
	proofs   map[apitest.DpopProof]bool
	owners   map[string]bool
	sessions map[string]string
}

func readWindowState(t *testing.T, database *store.Store) windowState {
	t.Helper()
	return windowState{tables: apitest.DatabaseFingerprint(t, database), proofs: apitest.DpopProofRows(t, database), owners: apitest.SessionOwnerRows(t, database),
		sessions: apitest.AgentSessionRows(t, database)}
}

type keyWindow struct {
	database *store.Store
	servers  []*api.ServerForTest
	hold     *lockstep.Hold
	key      keyNaming
	writes   []string
	before   windowState
	named    []string
}

func (w *keyWindow) Since(state windowState) *keyWindow {
	return &keyWindow{database: w.database, servers: w.servers, hold: w.hold, key: w.key, before: state}
}

func (w *keyWindow) drain(t *testing.T) string {
	t.Helper()
	idle := make(chan struct{})
	go func() {
		for _, served := range w.servers {
			api.ServerDetachedForTest(served).Wait()
		}
		close(idle)
	}()
	queued := testwait.Until(t, "the detached work of the servers that answered to end, or a backend to queue behind "+w.hold.Name+" (the backends queued)", func() (int, bool) {
		select {
		case <-idle:
			return 0, true
		default:
		}
		waiting, err := storetest.LockWaiters(context.Background(), w.hold.Tx)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	if queued > 0 {
		return fmt.Sprintf("its work queued behind %s: %d backends wait for it", w.hold.Name, queued)
	}
	for _, served := range w.servers {
		testserver.AwaitBackgroundWrites(t, served)
	}
	testserver.AwaitRelayAndOutboxIdle(t, w.database)
	return ""
}

func partitionsOf(t *testing.T, database *store.Store, tables []string) []string {
	t.Helper()
	if len(tables) == 0 {
		return nil
	}
	rows, err := database.Pool.Query(context.Background(), `
		select part.relname from pg_inherits i
		join pg_class part on part.oid = i.inhrelid
		join pg_class parent on parent.oid = i.inhparent
		join pg_namespace n on n.oid = parent.relnamespace
		where n.nspname = 'public' and parent.relname = any($1)`, tables)
	if err != nil {
		t.Fatalf("read the partitions of %v: %v", tables, err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the partitions of %v: %v", tables, err)
	}
	return parts
}

// keptRecord names the record in which a write keeps by design the key that it was sent: the run
// whose context.issue POST /api/v2/going-runs records, or the test report in which POST
// /api/v2/projects/{key}/test-reports stores a declared check of the key as sent and refuses it.
type keptRecord struct {
	run    string
	report int64
}

func (w *keyWindow) Problems(t *testing.T, sending *http.Request, writer, tie string, kept keptRecord) ([]string, windowState) {
	t.Helper()
	if queued := w.drain(t); queued != "" {
		return []string{queued}, windowState{}
	}
	after := readWindowState(t, w.database)
	judgedBefore, judgedAfter := maps.Clone(w.before.tables), maps.Clone(after.tables)
	for _, table := range append(slices.Clone(w.writes), partitionsOf(t, w.database, w.writes)...) {
		delete(judgedBefore, table)
		delete(judgedAfter, table)
	}
	apitest.AllowTheUseOf(writer, judgedBefore, judgedAfter, w.before.sessions, after.sessions)
	var proof apitest.DpopProof
	carried := false
	if sending != nil {
		proof, carried = apitest.DpopProofOf(t, sending)
	}
	problems := apitest.RefusedWriteProblems(judgedBefore, judgedAfter, w.before.proofs, after.proofs, w.before.owners, after.owners, proof, carried, tie)
	named := w.key.Values(t, w.database, w.writes)
	var excused []string
	if kept.run != "" {
		value, problem := w.keptContext(t, kept.run)
		if problem != "" {
			problems = append(problems, problem)
		}
		if value != "" {
			excused = append(excused, value)
		}
	}
	if kept.report != 0 {
		values, problem := w.keptReport(t, kept.report)
		if problem != "" {
			problems = append(problems, problem)
		}
		excused = append(excused, values...)
	}
	for _, value := range excused {
		if index := slices.Index(named, value); index >= 0 {
			named = slices.Delete(named, index, index+1)
		}
	}
	held := map[string]int{}
	for _, value := range w.named {
		held[value]++
	}
	var left []string
	for _, value := range named {
		if held[value] > 0 {
			held[value]--
			continue
		}
		left = append(left, value)
	}
	if len(left) > 0 {
		problems = append(problems, "left in the tables it writes "+strings.Join(left, "; "))
	}
	if len(problems) > 0 {
		var changed []string
		for _, table := range slices.Sorted(maps.Keys(after.tables)) {
			if w.before.tables[table] != after.tables[table] {
				changed = append(changed, table)
			}
		}
		problems = append(problems, fmt.Sprintf("the values naming %s in the tables it changed: %s", w.key.key,
			strings.Join(w.key.Values(t, w.database, changed), "; ")))
	}
	return problems, after
}

func (w *keyWindow) keptContext(t *testing.T, run string) (string, string) {
	t.Helper()
	var runContext map[string]any
	if err := w.database.Pool.QueryRow(context.Background(), `select context from going_runs where id::text = $1`, run).Scan(&runContext); err != nil {
		return "", fmt.Sprintf("read the context of its run %q: %v", run, err)
	}
	if issue, _ := runContext["issue"].(string); issue != w.key.key {
		return "", fmt.Sprintf("kept %q as the context.issue of its run %q, want %s", issue, run, w.key.key)
	}
	rest := maps.Clone(runContext)
	delete(rest, "issue")
	if text, readable := readableText(rest); readable && w.key.in(text) {
		return "", ""
	}
	text, _ := readableText(runContext)
	return namedValue("going_runs", "context", text), ""
}

// keptReport answers the payload and the receipt of test report id where they name the key only
// as the issue of a declared check, which the payload holds as the report sent it and the receipt
// lists as refused. It answers a problem when the receipt refuses no check of the key.
func (w *keyWindow) keptReport(t *testing.T, report int64) ([]string, string) {
	t.Helper()
	var payload, receipt map[string]any
	if err := w.database.Pool.QueryRow(context.Background(), `select payload, receipt from test_reports where id = $1`, report).Scan(&payload, &receipt); err != nil {
		return nil, fmt.Sprintf("read its test report %d: %v", report, err)
	}
	payloadText, _ := readableText(payload)
	receiptText, _ := readableText(receipt)
	refused := false
	refusals, _ := receipt["refused"].([]any)
	for _, item := range refusals {
		if refusal, _ := item.(map[string]any); refusal["issue"] == w.key.key {
			refused = true
			delete(refusal, "issue")
		}
	}
	if !refused {
		return nil, fmt.Sprintf("kept its test report %d with no refusal of a check of %s: its receipt is %s", report, w.key.key, receiptText)
	}
	inventory, _ := payload["inventory"].(map[string]any)
	declarations, _ := inventory["declarations"].([]any)
	for _, item := range declarations {
		declaration, _ := item.(map[string]any)
		checks, _ := declaration["checks"].([]any)
		for _, entry := range checks {
			if check, _ := entry.(map[string]any); check["issue"] == w.key.key {
				delete(check, "issue")
			}
		}
	}
	var kept []string
	for _, column := range []struct {
		name, text string
		rest       map[string]any
	}{{"payload", payloadText, payload}, {"receipt", receiptText, receipt}} {
		if rest, readable := readableText(column.rest); readable && !w.key.in(rest) {
			kept = append(kept, namedValue("test_reports", column.name, column.text))
		}
	}
	return kept, ""
}

func namedValue(table, column, text string) string {
	return table + "." + column + " = " + text
}

type keyNaming struct {
	key     string
	pattern *regexp.Regexp
}

func (n keyNaming) in(text string) bool { return n.pattern.MatchString(strings.ToLower(text)) }

func (n keyNaming) Values(t *testing.T, database *store.Store, tables []string) []string {
	t.Helper()
	var named []string
	for _, table := range tables {
		rows, err := database.Pool.Query(context.Background(), "select * from "+pgx.Identifier{"public", table}.Sanitize())
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		columns := rows.FieldDescriptions()
		for rows.Next() {
			row, err := rows.Values()
			if err != nil {
				t.Fatalf("read a row of %s: %v", table, err)
			}
			for index, value := range row {
				if text, readable := readableText(value); readable && n.in(text) {
					named = append(named, namedValue(table, columns[index].Name, text))
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
	}
	slices.Sort(named)
	return named
}

func readableText(value any) (string, bool) {
	switch value := value.(type) {
	case nil:
		return "", false
	case string:
		return value, true
	case []byte:
		return string(value), utf8.Valid(value)
	case map[string]any, []any:
		encoded, err := json.Marshal(value)
		return string(encoded), err == nil
	}
	return fmt.Sprint(value), true
}
