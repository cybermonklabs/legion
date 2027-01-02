//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type keyedState struct {
	rows     map[string][]string
	tables   map[string]string
	proofs   map[apitest.DpopProof]bool
	owners   map[string]bool
	sessions map[string]string
	counts   map[string]int
	broker   map[string]apitest.TourBrokerEffect
	reads    *keyedReads
	fresh    []string
}

var keyedFreshPattern = regexp.MustCompile(`\b[0-9a-f]{8}\b`)

func (call keyedCall) fresh(t *testing.T) []string {
	t.Helper()
	sent := call.request(t)
	named := sent.URL.Path
	if sent.Body != nil {
		body, err := io.ReadAll(sent.Body)
		if err != nil {
			t.Fatalf("read what the request names: %v", err)
		}
		named += " " + string(body)
	}
	var fresh []string
	for _, word := range keyedFreshPattern.FindAllString(apitest.KeywordUUID.ReplaceAllString(named, ""), -1) {
		if !slices.Contains(fresh, word) {
			fresh = append(fresh, word)
		}
	}
	return fresh
}

func (call keyedCall) stateBefore(t *testing.T) keyedState {
	t.Helper()
	if call.tour.Secrets != nil {
		call.tour.Secrets.UseState()
	}
	fresh := call.fresh(t)
	if _, err := call.tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
		t.Fatalf("stamp the personal tokens' last use: %v", err)
	}
	state := call.State(t)
	state.fresh = fresh
	return state
}

func (call keyedCall) State(t *testing.T) keyedState {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, call.tour.Served)
	database := call.tour.Database
	testserver.AwaitRelayAndOutboxIdle(t, database)
	testserver.AwaitSettledDocuments(t, database)
	testserver.AwaitRelayAndOutboxIdle(t, database)
	storetest.MakeVersionWords(t, database)
	apitest.DrainSearchItems(t, t.Context(), database)
	counts := map[string]int{}
	var broker map[string]apitest.TourBrokerEffect
	if call.tour.Secrets != nil {
		counts[brokerChanges] = call.tour.Secrets.Writes()
		broker = call.tour.Secrets.Changed()
	}
	if call.tour.Github != nil {
		counts["changes asked of GitHub"] = call.tour.Github.Writes()
	}
	call.reads.refresh(t)
	return keyedState{
		rows: maps.Clone(call.reads.rows), tables: maps.Clone(call.reads.digests), proofs: apitest.DpopProofRows(t, database),
		owners: apitest.SessionOwnerRows(t, database), sessions: apitest.AgentSessionRows(t, database), counts: counts,
		broker: broker, reads: call.reads,
	}
}

func (call keyedCall) refusedProblems(t *testing.T, sent *http.Request, before, after keyedState, may ...string) []string {
	t.Helper()
	proof, carried := apitest.DpopProofOf(t, sent)
	may = append(may, "request_keys")
	judged := func(state keyedState) map[string]string {
		tables := maps.Clone(state.tables)
		maps.DeleteFunc(tables, func(table, _ string) bool { return slices.Contains(may, table) })
		return tables
	}
	tablesBefore, tablesAfter := judged(before), judged(after)
	apitest.AllowTheUseOf(call.writer, tablesBefore, tablesAfter, before.sessions, after.sessions)
	problems := apitest.RefusedWriteProblems(tablesBefore, tablesAfter, before.proofs, after.proofs, before.owners, after.owners, proof, carried, call.tie)
	for _, what := range slices.Sorted(maps.Keys(after.counts)) {
		if made := after.counts[what] - before.counts[what]; made != 0 {
			problems = append(problems, fmt.Sprintf("made %d %s", made, what))
		}
	}
	return problems
}

type keyedRewriteLog struct {
	route, method, actor, project string
}

func keyedPathID(target string) string {
	parts := strings.Split(strings.Trim(target, "/"), "/")
	if len(parts) > 3 {
		return parts[3]
	}
	return ""
}

func keyedRewriteLogOf(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, id, actor string) *keyedRewriteLog {
	t.Helper()
	logged := strings.Replace(route.Pattern, "/api/v1/", "/api/v2/", 1)
	if !slices.Contains([]string{"POST /api/v2/asks/{id}/rewrites", "POST /api/v2/asks/{id}/instructed-rewrites", "PUT /api/v2/asks/{id}/rewrite"}, route.Method+" "+logged) {
		return nil
	}
	var project string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(i.project_key, a.project_key) from asks q
		left join issues i on i.key = q.issue_key left join artifacts a on a.id = q.artifact_id
		where q.id = $1::uuid`, id).Scan(&project); err != nil {
		t.Fatalf("read the rewrite request log's project: %v", err)
	}
	return &keyedRewriteLog{route: logged, method: route.Method, actor: actor, project: project}
}

func (log *keyedRewriteLog) permits(row string) bool {
	if log == nil {
		return false
	}
	var event struct {
		Route, Method, Outcome, Reader, Project string
		ActorKind                               string  `json:"actor_kind"`
		ActorID                                 string  `json:"actor_id"`
		ActSession                              *string `json:"act_session"`
		TokenID                                 *string `json:"token_id"`
		WriteID                                 *string `json:"write_id"`
		Detail                                  *string
		Rules, Fields                           []string
	}
	return json.Unmarshal([]byte(row), &event) == nil &&
		event.Route == log.route && event.Method == log.method &&
		event.Outcome == store.WritingCheckRewriteRequested && event.ActorKind == "user" &&
		event.ActorID == log.actor && event.Reader == log.actor && event.Project == log.project &&
		event.ActSession == nil && event.TokenID == nil && event.WriteID == nil && event.Detail == nil &&
		len(event.Rules) == 0 && len(event.Fields) == 0
}

func (call keyedCall) withoutRewriteLog(t *testing.T, before, after keyedState) keyedState {
	t.Helper()
	if call.log == nil {
		return after
	}
	removed, added := keyedRowDifference(before.rows["writing_check_events"], after.rows["writing_check_events"])
	if len(removed) != 0 || len(added) != 1 || !call.log.permits(added[0]) {
		t.Errorf("rewrite request log removed %v and added %v, want exactly its expected request record", removed, added)
		return after
	}
	after.rows = maps.Clone(after.rows)
	after.tables = maps.Clone(after.tables)
	after.rows["writing_check_events"] = before.rows["writing_check_events"]
	after.tables["writing_check_events"] = before.tables["writing_check_events"]
	return after
}

type keyedField struct{ path, value string }

type keyedRow []keyedField

type keyedRowChange struct{ removed, added []keyedRow }

func (rows keyedRowChange) compared(table string, varying map[string]bool) string {
	text := func(side string, changed []keyedRow) string {
		texts := make([]string, len(changed))
		for at, row := range changed {
			var fields []string
			for _, field := range row {
				if !varying[table+" "+side+" "+field.path] {
					fields = append(fields, field.path+"="+field.value)
				}
			}
			texts[at] = "{" + strings.Join(fields, " ") + "}"
		}
		slices.Sort(texts)
		return side + " [" + strings.Join(texts, " ") + "]"
	}
	return text("removed", rows.removed) + " " + text("added", rows.added)
}

func (rows keyedRowChange) Values(table string) map[string][]string {
	values := map[string][]string{}
	collect := func(side string, changed []keyedRow) {
		for _, row := range changed {
			for _, field := range row {
				member := table + " " + side + " " + field.path
				values[member] = append(values[member], field.value)
			}
		}
	}
	collect("removed", rows.removed)
	collect("added", rows.added)
	for _, held := range values {
		slices.Sort(held)
	}
	return values
}

type keyedChange struct {
	tables  map[string]keyedRowChange
	counts  map[string]int
	broker  map[string]string
	varying map[string]bool
}

func (change keyedChange) Empty() bool { return len(change.tables) == 0 && len(change.counts) == 0 }

func (change keyedChange) variesFrom(twin keyedChange) map[string]bool {
	varying := map[string]bool{}
	for table := range merged(change.tables, twin.tables) {
		own, others := change.tables[table].Values(table), twin.tables[table].Values(table)
		for member := range merged(own, others) {
			if !slices.Equal(own[member], others[member]) {
				varying[member] = true
			}
		}
	}
	return varying
}

func (before keyedState) change(t *testing.T, after keyedState) keyedChange {
	t.Helper()
	change := keyedChange{tables: map[string]keyedRowChange{}, counts: map[string]int{}, broker: map[string]string{}}
	events := slices.Concat(before.rows["events"], after.rows["events"])
	names := keyedNames{
		before: before, after: after, objects: map[string]string{}, places: map[keyedColumn]map[string]string{},
		asks: sync.OnceValue(func() keyedAskOrder { return keyedAskOrderOf(t, events) }),
		times: sync.OnceValue(func() map[string]int {
			return keyedVersionTimes(t, slices.Concat(before.rows["artifact_versions"], after.rows["artifact_versions"]), events)
		}),
	}
	for table, rows := range after.rows {
		if besideKeyedWrites[table] != "" || before.tables[table] == after.tables[table] {
			continue
		}
		if removed, added := keyedRowDifference(before.rows[table], rows); len(removed)+len(added) > 0 {
			change.tables[table] = keyedRowChange{removed: names.Rows(t, table, removed), added: names.Rows(t, table, added)}
		}
	}
	for what, count := range after.counts {
		if count != before.counts[what] {
			change.counts[what] = count - before.counts[what]
		}
	}
	for record, effect := range after.broker {
		if old, now := fmt.Sprintf("%+v", before.broker[record]), fmt.Sprintf("%+v", effect); old != now {
			change.broker[apitest.KeywordUUID.ReplaceAllString(record, "<uuid>")] = now
		}
	}
	return change
}

type keyedColumn struct{ table, name string }

var keyedMeasured = []keyedColumn{
	{"related_checks", "keyword_ms"},
	{"related_checks", "meaning_ms"},
	{"related_checks", "total_ms"},
	{"near_copy_checks", "read_ms"},
	{"ask_rewrites", "queued_ms"},
	{"ask_rewrites", "elapsed_ms"},
	{"definitions", "queued_ms"},
	{"definitions", "elapsed_ms"},
	{"going_runs", "queued_ms"},
	{"search_records", "us"},
	{"search_records", "total_us"},
	{"search_records", "embed_us"},
}

var keyedEventReferences = []string{"event_id", "event_ids", "_event", "source_seq", "event_id_before_creation"}

var keyedCoverageInputs = []string{"created_at", "embedding_id", "embedding_xmin", "version_id", "version_xmin", "content_hash", "title"}

var keyedUnnaming = []keyedColumn{
	{"doc_updates", "update"},
	{"artifact_versions", "doc_update_row"},
	{"search_coverage_issues", "inputs.created_at"},
	{"search_coverage_issues", "inputs.embedding_xmin"},
	{"search_coverage_issues", "inputs.version_xmin"},
	{"search_coverage_issues", "inputs.content_hash"},
	{"document_blocks", "text_sha256"},
	{"embeddings", "content_hash"},
	{"agent_tokens", "prefix"},
	{"agent_tokens", "token_hash"},
	{"workflow_run_report_acceptances", "request_digest"},
	{"workflow_run_report_acceptances", "original_reply"},
}

func keyedColumns(t *testing.T, database *store.Store) (map[keyedColumn]keyedColumn, map[keyedColumn]bool) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with serial as (
			select c.oid, c.relname::text as relname, a.attname::text as attname, a.attnum
			from pg_class c
			join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
			  and (a.attidentity <> '' or pg_get_expr(d.adbin, d.adrelid) like 'nextval(%')
		)
		select relname, attname, relname, attname, false from serial
		union all
		select c.relname::text, a.attname::text, serial.relname, serial.attname, false
		from serial
		join pg_constraint k on k.contype = 'f' and k.confrelid = serial.oid and k.confkey = array[serial.attnum]
		join pg_class c on c.oid = k.conrelid
		join pg_attribute a on a.attrelid = k.conrelid and a.attnum = k.conkey[1]
		union all
		select c.relname::text, a.attname::text, ''::text, ''::text, true
		from pg_class c
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		  and a.atttypid = 'xid8'::regtype`)
	if err != nil {
		t.Fatalf("read sequence and transaction columns: %v", err)
	}
	defer rows.Close()
	readSeq := keyedColumn{"ci_check_map_heads", "read_seq"}
	serials := map[keyedColumn]keyedColumn{
		readSeq:                         readSeq,
		{"workflow_step_order", "edge"}: {"workflow_tuples", "seq"},
		{"event_delivery_state", "id"}:  {"events", "id"},
	}
	xids := map[keyedColumn]bool{}
	for rows.Next() {
		var held, of keyedColumn
		var transaction bool
		if err := rows.Scan(&held.table, &held.name, &of.table, &of.name, &transaction); err != nil {
			t.Fatalf("read a sequence or transaction column: %v", err)
		}
		if transaction {
			xids[held] = true
		} else if _, own := serials[held]; !own || held == of {
			serials[held] = of
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read sequence and transaction columns: %v", err)
	}
	return serials, xids
}
