//go:build testhooks

package roundtrips_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	roundTripEquivalentRewordings  = 6
	roundTripEquivalentAnswers     = 9
	roundTripEquivalentAnswerTexts = 4
)

var roundTripStoredRevisions = []struct{ name, statement string }{
	{"ask_blocks", `
		select block_id, position, type, text_sha256, excerpt, made_by, made_at is null as unmade, removed_at is null as live, changed_revision
		from ask_blocks where ask_id = $1::uuid order by length(block_id), block_id`},
	{"ask_block_texts", `
		select block_id, revision, text, text is null as removed
		from ask_block_texts where ask_id = $1::uuid order by revision, length(block_id), block_id`},
	{"ask_block_state", `
		select revision, next_block, body_sha256, owed_at is null as settled, windows_owed_at is null as windowed
		from ask_block_state where ask_id = $1::uuid`},
	{"rewordings", `
		select payload->>'question' as question, payload->'previous'->>'question' as previous
		from events where type = 'ask.edited' and payload->>'id' = $1 order by id`},
	{"answers", `
		select payload->'answer'->>'text' as text, payload->'answer'->'selected' as selected, payload->'previous_answer'->>'text' as previous
		from events where type = 'ask.answered' and payload->>'id' = $1 order by id`},
	{"question revisions", `
		with a as (select issue_key from asks where id = $1::uuid)
		select (select coalesce(sum(weight), 0) from question_owner_revisions r, a where r.issue_key = a.issue_key) as owner,
		       (select coalesce(sum(weight), 0) from question_document_revisions d join artifacts f on f.id = d.artifact_id, a
		        where f.issue_key = a.issue_key) as documents`},
}

//nolint:paralleltest // it makes the corpus template the round-trip tests clone, so it runs before them and not beside other tests.
func TestTheBulkCopiesOfTheRoundTripCorpusReadAsTheHandlersItems(t *testing.T) {
	database, corpus := openRoundTripCorpus(t, 1000)
	if len(corpus.samples) == 0 {
		t.Fatal("the round-trip corpus of 1,000 items samples no bulk copy")
	}
	names, descriptions := testserver.RoundTripStatementNames(t, asof.Cut{})
	rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
	testRoundTripCopiesReadAsHandlerItems(t, rig, names, descriptions, corpus.samples, func(t *testing.T, _ string, body []byte) string {
		return roundTripShape(t, body)
	})
}

func TestTheBulkCopiesOfTheRoundTripCorpusHoldTheRowsOfTheHandlersItems(t *testing.T) {
	t.Parallel()
	database, corpus := openRoundTripCorpus(t, 1000)
	if len(corpus.samples) == 0 {
		t.Fatal("the round-trip corpus of 1,000 items samples no bulk copy")
	}
	requireRoundTripCopiesHoldHandlerRows(t, database, corpus.samples)
}

type roundTripSampleKind int

const (
	roundTripItem roundTripSampleKind = iota
	roundTripRewording
	roundTripAnswer
)

type roundTripSample struct {
	label         string
	kind          roundTripSampleKind
	handler, bulk string
	reads         []string
}

var (
	roundTripAskReads     = []string{"/api/v1/asks/%s", "/api/v2/asks/%s?include=thread"}
	roundTripCommentReads = []string{"/api/v1/comments/%s", "/api/v2/comments/%s?include=blocks"}
)

const (
	roundTripRewordingRows = `
		with e as (select payload->>'id' as ask, payload->>'question' as wording from events where id = $1::bigint and type = 'ask.edited')
		select 'events naming the wording', count(*) from events x, e
		  where x.type = 'ask.edited' and (x.payload->>'question' = e.wording or x.payload->'previous'->>'question' = e.wording)
		union all select 'ask_block_texts', count(*) from ask_block_texts x, e where x.ask_id::text = e.ask and x.text = e.wording
		union all select 'text_trees', count(*) from text_trees x, e where x.sum = sha256(convert_to(e.wording, 'UTF8'))`
	roundTripAnswerRows = `
		with e as (select id, payload->>'id' as ask, payload->'answer'->>'text' as text from events where id = $1::bigint and type = 'ask.answered'),
		     b as (select x.ask_id, x.block_id from ask_blocks x, e where x.ask_id::text = e.ask and x.type = 'answer' and x.text_sha256 = $2)
		select 'events', count(*) from e
		union all select 'graph_tuples', count(*) from graph_tuples x, e where x.source_event = e.id
		union all select 'ask_blocks', count(*) from b
		union all select 'ask_block_texts', count(*) from ask_block_texts x join b using (ask_id, block_id)
		union all select 'backlink_pending', count(*) from backlink_pending x join b on x.kind = 'ask_block_row' and x.key = b.ask_id::text || '/' || b.block_id
		union all select 'text_trees', count(*) from text_trees x, e where x.sum = sha256(convert_to(e.text, 'UTF8'))`
	roundTripItemTrees = `
		select count(*) from text_trees where sum in (
		  select sha256(convert_to(body, 'UTF8')) from comments where id::text = $1
		  union select sha256(convert_to(question, 'UTF8')) from asks where id::text = $1)`
)

func roundTripRowsNaming(t *testing.T, database *store.Store, ids []string) map[string]map[string]int {
	t.Helper()
	ctx := t.Context()
	tables, err := database.Pool.Query(ctx, `
		select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'r' and c.relname not like 'text\_trees%' order by 1`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = `select '` + name + `', id, count(*) from (select t::text as row from ` + pgx.Identifier{name}.Sanitize() +
			` t) r join unnest($1::text[]) id on strpos(r.row, id) > 0 group by id`
	}
	rows, err := database.Pool.Query(ctx, strings.Join(parts, " union all "), ids)
	if err != nil {
		t.Fatalf("count the rows that name each sampled item: %v", err)
	}
	held := map[string]map[string]int{}
	for rows.Next() {
		var table, id string
		var count int
		if err := rows.Scan(&table, &id, &count); err != nil {
			t.Fatal(err)
		}
		if held[id] == nil {
			held[id] = map[string]int{}
		}
		held[id][table] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the rows that name each sampled item: %v", err)
	}
	return held
}

func requireRoundTripCopiesHoldHandlerRows(t *testing.T, database *store.Store, samples []roundTripSample) {
	t.Helper()
	var ids []string
	for _, sample := range samples {
		if sample.kind == roundTripItem {
			ids = append(ids, sample.handler, sample.bulk)
		}
	}
	held := roundTripRowsNaming(t, database, ids)
	count := func(statement string, args ...any) map[string]int {
		rows, err := database.Pool.Query(t.Context(), statement, args...)
		if err != nil {
			t.Fatalf("count the rows of %v: %v", args, err)
		}
		read := map[string]int{}
		for rows.Next() {
			var table string
			var count int
			if err := rows.Scan(&table, &count); err != nil {
				t.Fatal(err)
			}
			read[table] = count
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("count the rows of %v: %v", args, err)
		}
		return read
	}
	for _, sample := range samples {
		var got [2]map[string]int
		for i, id := range []string{sample.handler, sample.bulk} {
			switch sample.kind {
			case roundTripRewording:
				got[i] = count(roundTripRewordingRows, id)
			case roundTripAnswer:
				got[i] = count(roundTripAnswerRows, id, roundTripAnsweredPart(t, database, id).Hash)
			default:
				got[i] = map[string]int{"text_trees": count(`select 'text_trees', (`+roundTripItemTrees+`)`, id)["text_trees"]}
				for table, rows := range held[id] {
					got[i][table] = rows
				}
			}
		}
		if fmt.Sprint(got[0]) != fmt.Sprint(got[1]) {
			t.Errorf("the bulk %s %s holds rows %v, the handler's %s holds %v", sample.label, sample.bulk, got[1], sample.handler, got[0])
			continue
		}
		t.Logf("the handler's %s and the bulk copy hold the same rows: %v", sample.label, got[0])
	}
}

func roundTripAnsweredPart(t *testing.T, database *store.Store, eventID string) itemblocks.Block {
	t.Helper()
	var answer model.AskAnswer
	if err := database.Pool.QueryRow(t.Context(), `select payload->'answer' from events where id = $1::bigint`, eventID).Scan(&answer); err != nil {
		t.Fatalf("read the answer of event %s: %v", eventID, err)
	}
	return roundTripAnswerPart(answer)
}

func TestTheBulkRewordingsAndAnswersOfAnAskAreWhatItsHandlersWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour, SearchTestOptions: apitest.SearchTestOptions{SearchItemsWorkerRuns: true}})
	(*api.ServerSuggestionTimeoutForTest(served)) = apitest.SpentRelatedAllowance
	prefix := uuid.NewString()
	body := func(kind string, index int) string {
		return fmt.Sprintf("%s %s %04d", prefix, kind, index)
	}
	wording := func(i int) string { return body("wording", i) }
	answer := func(i int) string { return body("answer", i%roundTripEquivalentAnswerTexts) }
	projects := []string{"RHAND", "RBULK"}
	var asks []string
	for _, project := range projects {
		issue := apitest.CreateInteractionIssue(t, handler, project, "One long ask thread", "Scale fixture.").Key
		asks = append(asks, apitest.CreatePartAsk(t, handler, issue, body("question", 0), map[string]string{"label": "Yes"}).ID)
	}
	handled, bulk := asks[0], asks[1]
	for i := range roundTripEquivalentRewordings {
		rewordRoundTripAsk(t, handler, handled, wording(i))
	}
	answerRoundTripAsk(t, handler, handled, 0, roundTripEquivalentAnswers, answer)
	for i := range roundTripHandlerItems {
		rewordRoundTripAsk(t, handler, bulk, wording(i))
	}
	copyRoundTripRewordings(t, database, bulk, roundTripHandlerItems, roundTripEquivalentRewordings, wording)
	answerRoundTripAsk(t, handler, bulk, 0, roundTripHandlerItems, answer)
	copyRoundTripAnswers(t, database, bulk, roundTripHandlerItems, roundTripEquivalentAnswers, answer)
	testserver.AwaitBackgroundWrites(t, served)

	names, descriptions := testserver.RoundTripStatementNames(t, asof.Cut{})
	rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
	testRoundTripCopiesReadAsHandlerItems(t, rig, names, descriptions,
		[]roundTripSample{{label: "ask", handler: handled, bulk: bulk, reads: roundTripAskReads}},
		func(t *testing.T, id string, body []byte) string {
			return normalizedRoundTripAnswer(t, body, projects[slices.Index(asks, id)])
		})

	for _, stored := range roundTripStoredRevisions {
		var got [2][]string
		for i, id := range asks {
			got[i] = roundTripStoredRows(t, database, stored.statement, id)
		}
		if !slices.Equal(got[0], got[1]) {
			t.Errorf("the bulk ask holds %s\n%s\nthe handler's holds\n%s", stored.name, strings.Join(got[1], "\n"), strings.Join(got[0], "\n"))
			continue
		}
		t.Logf("the handler's ask and the bulk ask hold the same %d rows of %s", len(got[0]), stored.name)
	}
	held := roundTripRowsNaming(t, database, asks)
	if fmt.Sprint(held[handled]) != fmt.Sprint(held[bulk]) {
		t.Errorf("rows naming the bulk ask: %v, rows naming the handler's: %v", held[bulk], held[handled])
	} else {
		t.Logf("the same rows name the handler's ask and the bulk ask: %v", held[handled])
	}
}

func roundTripStoredRows(t *testing.T, database *store.Store, statement, askID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), statement, askID)
	if err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	shown := make([]string, len(read))
	for i, row := range read {
		shown[i] = fmt.Sprint(row)
	}
	return shown
}

var roundTripUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func normalizedRoundTripAnswer(t *testing.T, body []byte, project string) string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	ids := map[string]string{}
	var normalize func(key string, value any) any
	normalize = func(key string, value any) any {
		switch value := value.(type) {
		case map[string]any:
			for _, member := range slices.Sorted(maps.Keys(value)) {
				value[member] = normalize(member, value[member])
			}
			return value
		case []any:
			for i, item := range value {
				value[i] = normalize(key, item)
			}
			return value
		case string:
			if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
				return "<time>"
			}
			value = roundTripUUID.ReplaceAllStringFunc(value, func(id string) string {
				if ids[id] == "" {
					ids[id] = fmt.Sprintf("<id %d>", len(ids)+1)
				}
				return ids[id]
			})
			return strings.ReplaceAll(value, project, "<project>")
		case json.Number:
			if strings.HasSuffix(key, "event_id") {
				return "<event>"
			}
		}
		return value
	}
	var encoded strings.Builder
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(normalize("", value)); err != nil {
		t.Fatal(err)
	}
	return encoded.String()
}

func testRoundTripCopiesReadAsHandlerItems(t *testing.T, rig testserver.ReadWireRig, names map[string]string, descriptions map[string]bool, samples []roundTripSample,
	answerOf func(t *testing.T, id string, body []byte) string) {
	t.Helper()
	for _, sample := range samples {
		for _, form := range sample.reads {
			t.Run(sample.label+" "+strings.ReplaceAll(form, "%s", "{id}"), func(t *testing.T) {
				var reads [2]readMeasurement
				var answers [2]string
				for i, id := range []string{sample.handler, sample.bulk} {
					var response *httptest.ResponseRecorder
					var sent apitest.SentRead
					for range 2 {
						response, sent = rig.Request(t, fmt.Sprintf(form, id), false)
					}
					if response.Code != http.StatusOK {
						t.Fatalf("read %s: %d %s", fmt.Sprintf(form, id), response.Code, response.Body.String())
					}
					reads[i] = measureRead(t, names, descriptions, sent)
					answers[i] = answerOf(t, id, response.Body.Bytes())
				}
				if !slices.EqualFunc(reads[0].stages, reads[1].stages, func(a, b apitest.ReadStage) bool { return slices.Equal(a, b) }) || reads[0].statements != reads[1].statements {
					t.Errorf("the bulk %s read sent %v (%d statements), the handler's sent %v (%d statements)",
						sample.label, reads[1].stages, reads[1].statements, reads[0].stages, reads[0].statements)
				}
				if answers[0] != answers[1] {
					t.Errorf("the bulk %s read answered\n%s\nthe handler's answered\n%s", sample.label, answers[1], answers[0])
				}
				t.Logf("the handler's %s and the bulk copy each read in %d exchanges of %d statements: %v",
					sample.label, len(reads[0].stages), reads[0].statements, reads[0].stages)
			})
		}
	}
}

func roundTripShape(t *testing.T, body []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var shape func(value any) any
	shape = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			shaped := make(map[string]any, len(value))
			for key, item := range value {
				shaped[key] = shape(item)
			}
			return shaped
		case []any:
			shaped := make([]any, len(value))
			for i, item := range value {
				shaped[i] = shape(item)
			}
			return shaped
		case nil:
			return "null"
		default:
			return fmt.Sprintf("%T", value)
		}
	}
	encoded, err := json.Marshal(shape(value))
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func roundTripEventOf(t *testing.T, database *store.Store, kind, askID string, index int) string {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `
		select id from events where type = $1 and payload->>'id' = $2 order by id offset $3 limit 1`, kind, askID, index).Scan(&id); err != nil {
		t.Fatalf("read %s event %d of ask %s: %v", kind, index, askID, err)
	}
	return fmt.Sprint(id)
}
