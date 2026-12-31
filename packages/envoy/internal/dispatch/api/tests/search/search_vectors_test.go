//go:build testhooks

package search_test

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func execOnSearchVectors(t *testing.T, database *store.Store, sql string, arguments ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, arguments...); err != nil {
		t.Fatalf("%.200s: %v", sql, err)
	}
}

func fillSearchVectors(t *testing.T, database *store.Store) {
	t.Helper()
	if err := search.FillSearchVectorsPassForTest(t.Context(), database.Pool, time.Hour, math.MaxInt64); err != nil {
		t.Fatalf("fill the search vectors: %v", err)
	}
	var ready bool
	if err := database.Pool.QueryRow(t.Context(), `select search_vectors_ready()`).Scan(&ready); err != nil || !ready {
		t.Fatalf("the search vectors are ready %t after their fill (%v)", ready, err)
	}
}

func requireVectorsRead(t *testing.T, database *store.Store, served *api.ServerForTest, searchID, outcome string, want map[string]string) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	records := testserver.SearchRecordsWhere(t, database, "id = $1::uuid", searchID)
	if len(records) != 1 {
		t.Fatalf("%d records of the search %s, want 1", len(records), searchID)
	}
	for _, step := range records[0].Steps {
		if step.Name == "statement" {
			if step.Outcome != outcome || !maps.Equal(step.Vectors, want) {
				t.Errorf("the search's record says that its statement ended %s and compared %v, want %s and %v", step.Outcome, step.Vectors, outcome, want)
			}
			return
		}
	}
	t.Errorf("the search's record holds no statement among %+v", records[0].Steps)
}

func scaledVector(vector []float32, by float32) []float32 {
	scaled := slices.Clone(vector)
	for at := range scaled {
		scaled[at] *= by
	}
	return scaled
}

func TestTheMaintenancePassFillsTheSearchVectorsInSteps(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	copies := func() (count int, ready bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from search_vectors), search_vectors_ready()`).Scan(&count, &ready); err != nil {
			t.Fatal(err)
		}
		return count, ready
	}
	execOnSearchVectors(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select 'issue', 'STEP-' || n, 'text', 'hash', 'hash', 'model', array_fill(0.1::real, array[1536])::vector, now() from generate_series(1000, 1449) n`)
	if _, err := store.StartSearchVectorsFill(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	execOnSearchVectors(t, database, `update search_vectors_fill set kind = 'issue'`)
	for _, want := range []int{200, 400, 450} {
		if err := search.FillSearchVectorsPassForTest(ctx, database.Pool, time.Hour, 1); err != nil {
			t.Fatal(err)
		}
		if count, ready := copies(); count != want || ready {
			t.Fatalf("after a pass that may write one batch the copy holds %d texts and is ready %t, want %d of the 450 and not ready", count, ready, want)
		}
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	if count, ready := copies(); count != 450 || !ready {
		t.Fatalf("after a maintenance pass the copy holds %d texts and is ready %t, want 450 and ready", count, ready)
	}
	execOnSearchVectors(t, database, `alter table embeddings disable trigger search_vectors_delete`)
	execOnSearchVectors(t, database, `delete from embeddings where id = 'STEP-1000'`)
	if _, ready := copies(); ready {
		t.Error("the copy is ready with a trigger switched off")
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	if count, ready := copies(); count != 449 || !ready {
		t.Errorf("after the maintenance pass that follows a delete past the triggers the copy holds %d texts and is ready %t, want 449 and ready", count, ready)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheMaintenancePassSaysOnceThatTheSearchVectorsAreNotReadyAndOnceThatTheyAre(t *testing.T) {
	database := storetest.Open(t)
	execOnSearchVectors(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select 'issue', 'SAYS-' || n, 'text', 'hash', 'hash', 'model', array_fill(0.1::real, array[1536])::vector, now() from generate_series(1000, 1449) n`)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	requireSaid := func(t *testing.T, want ...string) {
		t.Helper()
		const passes = 9
		for range passes {
			if err := search.FillSearchVectorsPassForTest(t.Context(), database.Pool, time.Hour, 1); err != nil {
				t.Fatal(err)
			}
		}
		var said []string
		for _, record := range records.Records() {
			if strings.Contains(record.Message, "the rounded copy of the search vectors") {
				line := record.Level.String() + " ready"
				if strings.Contains(record.Message, "not ready") {
					line = record.Level.String() + " not ready"
				}
				said = append(said, line)
			}
		}
		if !slices.Equal(said, want) {
			t.Errorf("%d passes say %q, want %q", passes, said, want)
		}
	}
	requireSaid(t, "INFO not ready", "INFO ready")
	requireSaid(t, "INFO not ready", "INFO ready")
	execOnSearchVectors(t, database, `alter table embeddings disable trigger search_vectors_delete`)
	requireSaid(t, "INFO not ready", "INFO ready", "WARN not ready", "INFO ready")
	execOnSearchVectors(t, database, `update search_vectors_fill set ready = false, triggers = null, paused = true`)
	requireSaid(t, "INFO not ready", "INFO ready", "WARN not ready", "INFO ready")
}

func TestASearchAtACutReadsTheSearchVectorsWhereTheyTellTheOrder(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "SVREQ", "Tide tables", "The harbour keeps a tide table.")
	const texts = 3
	messages := make([]string, texts)
	for at := range messages {
		messages[at] = w.Message(t, fmt.Sprintf("The ferry leaves pier %d at noon.", at))
	}
	w.Settle(t)
	vectorOf := func(at int) []float32 { return apitest.AngledVector(0.9-0.1*float64(at), 2) }
	embedAs := func(at int, vector []float32) {
		t.Helper()
		changed, err := w.database.Pool.Exec(t.Context(), `update embeddings set embedding = $2::vector where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`, messages[at], embed.Literal(vector))
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("gave %d texts of message %d another vector (%v), want 1", changed.RowsAffected(), at, err)
		}
	}
	for at, message := range messages {
		w.embedPost(t, "message", message, vectorOf(at))
	}
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	fillSearchVectors(t, w.database)
	var answer searchAnswer
	found := func(t *testing.T) (positions []int) {
		t.Helper()
		answer = w.searchAt(t, url.Values{"q": {searchAtCutQuery}, "kind": {"message"}}, cut)
		if answer.Degraded != "" {
			t.Fatalf("the search answers degraded %q, want a search by meaning", answer.Degraded)
		}
		for _, result := range answer.Results {
			positions = append(positions, slices.Index(messages, result.ID))
		}
		return positions
	}
	readsTheCopy := func(t *testing.T) bool {
		t.Helper()
		execOnSearchVectors(t, w.database, `update search_vectors set covers = null, model = 'hidden' where kind = 'message_block'`)
		defer execOnSearchVectors(t, w.database, `update search_vectors v set model = e.model, covers = e.covers from embeddings e where e.kind = v.kind and e.id = v.id`)
		return len(found(t)) == 0
	}
	for _, row := range []struct {
		name   string
		vector []float32
		query  []float32
		want   []int
		read   string
	}{
		{"vectors of length 1", vectorOf(0), apitest.QueryVector(), []int{0, 1, 2}, core.SearchVectorsCopy},
		{"a vector of another length within the margin's range", scaledVector(vectorOf(0), 50), apitest.QueryVector(), []int{0, 1, 2}, core.SearchVectorsCopy},
		{"a vector too long for the margin", scaledVector(vectorOf(0), 5_000), apitest.QueryVector(), []int{0, 1, 2}, core.SearchVectorsTextUnrounds},
		{"a vector too short for the margin", scaledVector(vectorOf(0), 1e-5), apitest.QueryVector(), []int{0, 1, 2}, core.SearchVectorsTextUnrounds},
		{"a vector of length 0", make([]float32, embed.Dimension), apitest.QueryVector(), []int{1, 2}, core.SearchVectorsCopy},
		{"a query too long for the margin", vectorOf(0), scaledVector(apitest.QueryVector(), 5_000), []int{0, 1, 2}, core.SearchVectorsQueryUnrounds},
	} {
		t.Run(row.name, func(t *testing.T) {
			embedAs(0, row.vector)
			w.embedder.Vectors[searchAtCutQuery] = row.query
			if got := found(t); !slices.Equal(got, row.want) {
				t.Errorf("the search answers the messages %v, want %v", got, row.want)
			}
			requireVectorsRead(t, w.database, w.served, answer.SearchID, core.SearchOutcomeOK, map[string]string{"message": row.read})
			if got, want := readsTheCopy(t), row.read == core.SearchVectorsCopy; got != want {
				t.Errorf("the search reads the copy: %t, want %t", got, want)
			}
			execOnSearchVectors(t, w.database, `update search_vectors_fill set ready = false`)
			defer execOnSearchVectors(t, w.database, `update search_vectors_fill set ready = true`)
			if got := found(t); !slices.Equal(got, row.want) {
				t.Errorf("the search answers the messages %v while the copy is not ready, want %v", got, row.want)
			}
			requireVectorsRead(t, w.database, w.served, answer.SearchID, core.SearchOutcomeOK, map[string]string{"message": core.SearchVectorsCopyNotReady})
		})
	}
}

const copiedSearchDepth = 20

type copiedSearch struct {
	database  *store.Store
	sql       string
	arguments []any
}

func searchOverCopies(t *testing.T, cosine func(at int) float64, filters url.Values) copiedSearch {
	t.Helper()
	const near = 400
	random := rand.New(rand.NewPCG(7377, 1))
	unit := func(along []float32, cosine float64) []float32 {
		values, product, length := make([]float64, len(along)), 0.0, 0.0
		for at := range values {
			values[at] = random.NormFloat64()
			product += values[at] * float64(along[at])
		}
		for at := range values {
			values[at] -= product * float64(along[at])
			length += values[at] * values[at]
		}
		turned := make([]float32, len(along))
		for at := range turned {
			turned[at] = float32(cosine*float64(along[at]) + math.Sqrt(1-cosine*cosine)/math.Sqrt(length)*values[at])
		}
		return turned
	}
	counts := cutReadsCounts
	counts.documentWindows, counts.commentWindows, counts.messageWindows, counts.askWindows = 1_400, 1_500, 950, 600
	query := unit(apitest.QueryVector(), 0.1)
	built := newCutReadsCorpus(t, counts, cutReadsCorpusOptions{})
	vectors := make([]string, near)
	for at := range vectors {
		vectors[at] = embed.Literal(unit(query, cosine(at)))
	}
	execOnSearchVectors(t, built.database, `update embeddings e set embedding = moved.embedding::vector
		from (select id, row_number() over (order by md5(id)) as place from embeddings where kind = 'issue' and project_key = $2) chosen
		join unnest($1::text[]) with ordinality moved(embedding, place) using (place)
		where e.kind = 'issue' and e.id = chosen.id`, vectors, built.project)
	fillSearchVectors(t, built.database)

	statements := &apitest.StatementCounter{}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: built.database, Tracer: statements,
		Embedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: query}}})
	asked := url.Values{"q": {searchAtCutQuery}, "kind": {"issue"}, "limit": {"50"}}
	maps.Copy(asked, filters)
	sent := searchStatementSent(t, statements, handler, testserver.WithAsOf(t, "/api/v1/search/results?"+asked.Encode(), built.cut), built.cut.String(),
		"statements of the page", func(sql string) bool { return strings.Contains(sql, "search_vectors_nearest_first") },
		func(answer displaymodel.SearchResponse) string {
			if answer.Degraded != "" || len(answer.Results) != 50 {
				return fmt.Sprintf("answered %d results, degraded %q, want 50", len(answer.Results), answer.Degraded)
			}
			return ""
		})
	arguments := slices.Clone(sent.Args)
	if arguments[6] != contracts.SearchKindDepth {
		t.Fatalf("the statement's seventh argument is %v, want the depth %d", arguments[6], contracts.SearchKindDepth)
	}
	arguments[6] = copiedSearchDepth
	return copiedSearch{database: built.database, sql: sent.SQL, arguments: arguments}
}

func (s copiedSearch) replaced(t *testing.T, sql, from, to string, times int) string {
	t.Helper()
	if count := strings.Count(sql, from); count != times {
		t.Fatalf("the statement holds %q %d times, want %d", from, count, times)
	}
	return strings.ReplaceAll(sql, from, to)
}

func (s copiedSearch) answers(t *testing.T, sql string) []string {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), "select to_jsonb(answer)::text from ("+sql+") answer", s.arguments...)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func (s copiedSearch) holdsTheExactAnswer(t *testing.T, sql, control, fault string) {
	t.Helper()
	copied, broken := s.answers(t, sql), s.answers(t, control)
	execOnSearchVectors(t, s.database, `update search_vectors_fill set ready = false`)
	exact := s.answers(t, sql)
	if len(exact) == 0 || !slices.Equal(copied, exact) {
		t.Errorf("the search by the copies answers %d rows that are not the %d of the exact comparison", len(copied), len(exact))
	}
	if slices.Equal(broken, exact) {
		t.Errorf("the control, %s, answers as the exact comparison does", fault)
	}
}

func TestTextsNearerToEachOtherThanTheirCopiesTellAreInTheExactOrder(t *testing.T) {
	t.Parallel()
	const group = 40
	search := searchOverCopies(t, func(at int) float64 { return 0.95 - 0.004*float64(at/group) - 2e-7*float64(at%group) }, nil)
	search.holdsTheExactAnswer(t, search.sql, search.replaced(t, search.sql, "n.distance + 0.00252", "n.distance", 1), "whose band is empty")
}

func TestMoreTextsWithinTheMarginThanTheSearchReadsAreComparedExactly(t *testing.T) {
	t.Parallel()
	search := searchOverCopies(t, func(at int) float64 { return 0.95 - 2e-8*float64(at) }, nil)
	search.holdsTheExactAnswer(t, search.sql, search.replaced(t, search.sql, "(select max(n.distance) from near n) > (select most from edge)", "true", 1),
		"which takes a list that ends inside the margin for whole")
}

func TestASearchWhoseFirstTextsDoNotSufficeReadsOn(t *testing.T) {
	t.Parallel()
	search := searchOverCopies(t, func(at int) float64 { return 0.95 - 0.001*float64(at) }, url.Values{"status": {"triage"}})
	first := search.sql
	for _, place := range []string{"$9::vector, %d)", "(select count(*) from first) = %d then", "offset %d)"} {
		first = search.replaced(t, first, fmt.Sprintf(place, 9*contracts.SearchKindDepth), fmt.Sprintf(place, copiedSearchDepth), 1)
	}
	search.holdsTheExactAnswer(t, first, search.replaced(t, first, "when (select count(*) from first) = 20 then 'issue' end", "when false then 'issue' end", 1),
		"which reads the first texts alone")
}
