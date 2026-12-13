package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// readsRareFloor is the fewest items the rare word of a reads measurement is in: a word of one or
// two items measures arms that rank almost nothing.
const readsRareFloor = 10

// readsSubjects are what TestSearchReadsNoMoreBuffersThanMain searches by on the database it
// measures: the project holding the most issues; one of its issues with a vector in each set read,
// whose vectors are the query vectors (an issue's own vector scores above any floor against
// itself, so every meaning arm ranks rows); and the project's words at three frequencies.
type readsSubjects struct {
	project, issue           string
	mainVector, mainModel    string
	headVector, headIdentity string
	common, medium, rare     string
	sentence                 []string
}

// readsHeadSet is the set this head's search reads on the database measured, as a server whose
// setup names that set reads it: the set of the new store the newest move went to, while its
// catalog row is not dropped (vectorsets.MovedSet), else the embeddings store's; and the state
// the measurement is in, for its log.
func readsHeadSet(t *testing.T, database *store.Store) (vectorsets.Set, string) {
	t.Helper()
	ctx := context.Background()
	set, moved, err := vectorsets.MovedSet(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if moved {
		return set, fmt.Sprintf("after the move to %s", set)
	}
	// The counts are of a column, not of the whole row: a whole-row datum detoasts every vector
	// and every text snapshot it meets, for a log line. set_id is not null, so a row counts once
	// and a set with no row of its own counts none.
	var sets, rows, embedded int64
	if err := database.Pool.QueryRow(ctx, `
		select count(distinct s.id), count(r.set_id), count(r.set_id) filter (where r.embedding is not null)
		from embedding_sets s left join embedding_set_rows r on r.set_id = s.id
		where s.store = 'embedding_set_rows' and s.dropped_at is null`).Scan(&sets, &rows, &embedded); err != nil {
		t.Fatalf("read the live sets of the new store: %v", err)
	}
	if sets == 0 {
		return searchEmbeddingsStore, "with no next set"
	}
	return searchEmbeddingsStore, fmt.Sprintf("with %d live sets of the new store beside the current one, %d of their %d rows embedded", sets, embedded, rows)
}

// readReadsSubjects reads the subjects of the database measured. head is the set this head's
// search reads (readsHeadSet): where it is a set of the new store, the issue is one with a vector
// in both stores, each side's query vector its own set's.
func readReadsSubjects(t *testing.T, database *store.Store, head vectorsets.Set) readsSubjects {
	t.Helper()
	ctx := context.Background()
	var subjects readsSubjects
	if err := database.Pool.QueryRow(ctx, `
		select i.project_key from issues i group by i.project_key order by count(*) desc, i.project_key limit 1`).Scan(&subjects.project); err != nil {
		t.Fatalf("read the project holding the most issues: %v", err)
	}
	both, headVector := "", "e.embedding::text"
	if head.Store == vectorsets.SetRowsStore {
		both = ` join embedding_set_rows r on r.set_id = ` + strconv.FormatInt(head.ID, 10) + ` and r.kind = 'issue' and r.id = e.id and r.embedding is not null`
		headVector = "r.embedding::text"
	}
	err := database.Pool.QueryRow(ctx, `
		select e.id, e.embedding::text, e.model, `+headVector+`
		from embeddings e join issues i on i.key = e.id`+both+`
		where e.kind = 'issue' and i.project_key = $1 and e.embedding is not null and e.model is not null
		order by e.id limit 1`, subjects.project).Scan(&subjects.issue, &subjects.mainVector, &subjects.mainModel, &subjects.headVector)
	if err != nil {
		t.Fatalf("read an issue of %s with a vector in each set read: %v", subjects.project, err)
	}
	subjects.headIdentity = subjects.mainModel
	if head.Store == vectorsets.SetRowsStore {
		subjects.headIdentity = head.Identity
	}
	// Only a word that search's parser reads as that one word, unnegated: websearch_to_tsquery
	// reads a lexeme such as "-99" (a signed integer the seed's text holds) as `!'99'`, which
	// matches almost every item, and as the rare word it read more than the common word.
	rows, err := database.Pool.Query(ctx, `
		select s.lexeme, s.ndoc from search_term_stats s
		where s.project_key = $1 and s.ndoc >= $2
		  and websearch_to_tsquery('english', s.lexeme)::text = '''' || s.lexeme || ''''
		order by s.ndoc desc, s.lexeme`, subjects.project, readsRareFloor)
	if err != nil {
		t.Fatalf("read %s's words: %v", subjects.project, err)
	}
	type word struct {
		Lexeme string
		Ndoc   int64
	}
	words, err := pgx.CollectRows(rows, pgx.RowToStructByPos[word])
	if err != nil {
		t.Fatalf("read %s's words: %v", subjects.project, err)
	}
	if len(words) < 30 {
		t.Fatalf("%s holds %d words in at least %d of its items, and a 30-word sentence needs 30: its term statistics are not built", subjects.project, len(words), readsRareFloor)
	}
	// The commonest word, the rarest still in readsRareFloor items, and the word whose count is
	// nearest the geometric middle of theirs: the three classes at any scale of the corpus.
	subjects.common, subjects.rare = words[0].Lexeme, words[len(words)-1].Lexeme
	middle := float64(words[0].Ndoc) * float64(words[len(words)-1].Ndoc)
	medium := slices.MinFunc(words, func(a, b word) int {
		distance := func(w word) float64 {
			square := float64(w.Ndoc) * float64(w.Ndoc)
			return max(square, middle) / min(square, middle)
		}
		switch da, db := distance(a), distance(b); {
		case da < db:
			return -1
		case da > db:
			return 1
		}
		return strings.Compare(a.Lexeme, b.Lexeme)
	})
	subjects.medium = medium.Lexeme
	// Thirty words at evenly spaced places of the project's frequency order, common and rare
	// together, as a sentence of a person's mixes them.
	for index := range 30 {
		subjects.sentence = append(subjects.sentence, words[index*(len(words)-1)/29].Lexeme)
	}
	return subjects
}

// readsPlan runs statement with arguments under EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) on conn,
// in a transaction it rolls back that sets what beginMeaningScan sets (searchMeaningScan) and jit
// off, as production runs, and answers the plan's nodes, the top node first, whose shared hit and
// read blocks are the whole statement's reads. It runs the statement twice and answers the second
// run, so that a page's first touch since the database was written (its hint bits, its
// visibility) is counted against neither side of a pair. conn is the one connection every reading
// of a run shares, as benchtime's pairs share theirs: what a backend reads of the catalog the
// first time it runs a statement's functions is counted in that statement's buffers, so two
// backends would give one text two counts. The statement is described and run for its values,
// never as a cached generic plan.
func readsPlan(t *testing.T, conn *pgxpool.Conn, name, statement string, arguments []any) []explaintest.Node {
	t.Helper()
	ctx := context.Background()
	var raw []byte
	for range 2 {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", name, err)
		}
		for _, setting := range append([]string{`set local jit = off`}, searchMeaningScan...) {
			if _, err := tx.Exec(ctx, setting); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("%s: %s: %v", name, setting, err)
			}
		}
		err = tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement,
			append([]any{pgx.QueryExecModeDescribeExec}, arguments...)...).Scan(&raw)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("%s: explain: %v", name, err)
		}
	}
	return explaintest.Nodes(t, explaintest.OnePlan(t, raw))
}

// readsShared is the shared buffers of node and of every node under it, hit and read together.
func readsShared(node explaintest.Node) float64 {
	return node.SharedHitBlocks + node.SharedReadBlocks
}

// The names readsByScan gives what is not one scan of one table: readsOfTheSet, every scan of the
// vector set a statement reads, its table and its indexes together, since main's statement and
// this head's read two tables under indexes of other names, which no line could set side by
// side; and readsOutsideScans, what a statement read in no scan of a table or an index, a value
// stored out of line that a join or a sort above the scans read among it, and what its functions
// read.
const (
	readsOfTheSet     = "the vector set's table and indexes"
	readsOutsideScans = "outside any scan"
)

// readsDifferencesNamed is how many differences readsDifferences names, the largest ones.
const readsDifferencesNamed = 8

// readsTheSet reports whether node scans a vector set's rows: the table of either store, or an
// index of it.
func readsTheSet(node explaintest.Node) bool {
	for _, table := range []string{vectorsets.EmbeddingsStore.String(), vectorsets.SetRowsStore.String()} {
		if node.Relation == table || (node.Relation == "" && strings.HasPrefix(node.Index, table+"_")) {
			return true
		}
	}
	return false
}

// readsByScan is the shared buffers each scan of a plan read itself, by the scan's name
// (explaintest.Node.String: its type, its table and its index; readsOfTheSet for a scan of the
// vector set): the scan's buffers less those of the nodes directly under it, its bitmap and its
// subplans, so the pages of its table or its index and the values stored out of line that its
// own filter and output read. The rest of the statement's reads are under readsOutsideScans.
func readsByScan(nodes []explaintest.Node) map[string]float64 {
	children := explaintest.Children(nodes)
	reads := map[string]float64{}
	scanned := 0.0
	for at, node := range nodes {
		if node.Relation == "" && node.Index == "" {
			continue
		}
		own := readsShared(node)
		for _, child := range children[at] {
			own -= readsShared(nodes[child])
		}
		name := node.String()
		if readsTheSet(node) {
			name = readsOfTheSet
		}
		reads[name] += own
		scanned += own
	}
	reads[readsOutsideScans] = readsShared(nodes[0]) - scanned
	return reads
}

// readsDifferences names the places this head's plan and main's read another number of shared
// buffers (readsByScan), the readsDifferencesNamed largest differences, the largest first, each
// with this head's count against main's, and how many smaller ones it leaves out: what a failed
// pair logs, so that its log says which scans the difference is in.
func readsDifferences(main, head []explaintest.Node) string {
	mainReads, headReads := readsByScan(main), readsByScan(head)
	more := map[string]float64{}
	for name, read := range headReads {
		more[name] += read
	}
	for name, read := range mainReads {
		more[name] -= read
	}
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(more)), func(name string) bool { return more[name] == 0 })
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(math.Abs(more[b]), math.Abs(more[a])) })
	parts := make([]string, 0, readsDifferencesNamed+1)
	for _, name := range names[:min(len(names), readsDifferencesNamed)] {
		parts = append(parts, fmt.Sprintf("%s %.0f against %.0f", name, headReads[name], mainReads[name]))
	}
	if left := len(names) - len(parts); left > 0 {
		parts = append(parts, fmt.Sprintf("and %d smaller differences", left))
	}
	return strings.Join(parts, "; ")
}

// TestSearchReadsNoMoreBuffersThanMain is the reads half of RC4 of dispatch://INFRA-5538 (the check
// cc-reads): main's meaning statements of search, the full-text goldens of set 00
// (testdata/main_meaning_statements, the statement over every project and the one narrowed to one
// project), beside this head's for the set it reads, for a common, a medium and a rare word, a
// five-word question that holds the common word, and a 30-word sentence, each under EXPLAIN
// (ANALYZE, BUFFERS) on the database DISPATCH_BENCH_DATABASE_URL names: the seed of
// cmd/dispatch-seed with no next set, with a next set half filled (--next-set-size and
// --next-set-filled 0.5), after the move (--next-set-moved), or a copy of production's corpus.
// main's statement reads the embeddings store's set by its own vectors; this head's reads the set
// a server reads, the set the newest move went to once there is one (readsHeadSet). It gives each
// statement's shared hit and read blocks, and fails where this head reads more of them than main,
// naming the scans whose reads differ (readsDifferences). Every reading is taken on one
// connection (readsPlan).
//
// Its negative control: on main's statements a common word reads more buffers than a rare word,
// else the read does not see what a word costs. It runs only with DISPATCH_BENCH_DATABASE_URL, so
// CI never runs it.
func TestSearchReadsNoMoreBuffersThanMain(t *testing.T) {
	// Not parallel: a measurement on a database of its own, whose readings share its buffers.
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name the seeded database or a copy of the corpus (cc-reads); CI leaves it unset")
	}
	database := benchtime.OpenStore(t, databaseURL)
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the connection every reading shares: %v", err)
	}
	defer conn.Release()
	head, state := readsHeadSet(t, database)
	subjects := readReadsSubjects(t, database, head)
	read := "the embeddings store's set, as main's statement"
	if head.Store == vectorsets.SetRowsStore {
		read = head.String()
	}
	t.Logf("the database %s; project %s, the query vectors %s's, main's of the embeddings store's set under %s and this head's of %s; words common %q, medium %q, rare %q",
		state, subjects.project, subjects.issue, subjects.mainModel, read, subjects.common, subjects.medium, subjects.rare)

	golden := func(name string) string {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(mainMeaningStatementsDir, name))
		if err != nil {
			t.Fatalf("read main's statement %s: %v", name, err)
		}
		return string(text)
	}
	statements := searchKinds(0).statementsOf(head, 0)
	forms := []struct {
		name, main, head, project string
	}{
		{"over every project", golden("kinds-00-meaningEvery.sql"), statements.meaningEvery, ""},
		{"narrowed to " + subjects.project, golden("kinds-00-meaningScoped.sql"), statements.meaningScoped, subjects.project},
	}
	queries := []struct{ name, text string }{
		{"a common word", subjects.common},
		{"a medium word", subjects.medium},
		{"a rare word", subjects.rare},
		{"a five-word question holding the common word", "where is the " + subjects.common + " kept"},
		{"a 30-word sentence", strings.Join(subjects.sentence, " ")},
	}
	ctx := context.Background()
	for _, form := range forms {
		var mainCommon, mainRare float64
		for _, query := range queries {
			parameters := SearchParameters{Text: query.text, Project: form.project, limit: searchDefaultLimit, Viewer: everyProjectViewer}
			base := searchQueryArguments(parameters)
			// Each statement of the present takes its keyword candidates from the bm25 read, whose
			// answer it binds after its own arguments; the read reads search_items and no vector
			// set, so both sides bind the one answer (bm25ReadAnswered, which writes nothing).
			read := bm25ReadAnswered(t, ctx, database, parameters, nil)
			withVector := func(vector, identity string) []any {
				return slices.Concat(base[:8], []any{vector, vectorsets.DefaultFloor, identity}, base[8:], read)
			}
			name := fmt.Sprintf("%s, %s", query.name, form.name)
			mainPlan := readsPlan(t, conn, "main's "+name, form.main, withVector(subjects.mainVector, subjects.mainModel))
			headPlan := readsPlan(t, conn, "this head's "+name, form.head, withVector(subjects.headVector, subjects.headIdentity))
			mainHit, mainRead := mainPlan[0].SharedHitBlocks, mainPlan[0].SharedReadBlocks
			headHit, headRead := headPlan[0].SharedHitBlocks, headPlan[0].SharedReadBlocks
			t.Logf("%s: main's statement shared hit %.0f, read %.0f (%.0f); this head's shared hit %.0f, read %.0f (%.0f)",
				name, mainHit, mainRead, mainHit+mainRead, headHit, headRead, headHit+headRead)
			if headHit+headRead > mainHit+mainRead {
				t.Errorf("%s: this head's statement reads %.0f shared buffers, main's %.0f; where they differ, this head's against main's: %s",
					name, headHit+headRead, mainHit+mainRead, readsDifferences(mainPlan, headPlan))
			}
			switch query.text {
			case subjects.common:
				mainCommon = mainHit + mainRead
			case subjects.rare:
				mainRare = mainHit + mainRead
			}
		}
		t.Logf("the negative control, %s: main's statement reads %.0f shared buffers for the common word and %.0f for the rare word", form.name, mainCommon, mainRare)
		if mainCommon <= mainRare {
			t.Errorf("the negative control, %s: main's statement reads %.0f shared buffers for the common word %q and %.0f for the rare word %q, want more for the common word",
				form.name, mainCommon, subjects.common, mainRare, subjects.rare)
		}
	}
}
