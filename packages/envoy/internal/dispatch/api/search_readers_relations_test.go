package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// keywordReaderForm is one statement form of a present keyword reader: the reader, the form, and
// the statement's text exactly as the package builds it for the code that runs it.
type keywordReaderForm struct {
	reader, form, sql string
}

// keywordReaderForms is the inventory of every statement form of every present keyword reader,
// each read from what the package builds and runs, never copied: present search's statements for
// each kind set and each project scope (searchKinds.statements, whose every text field is read, so
// a form added there joins the inventory), whose meaning statements hold the meaning document arm;
// the related-item check's keyword and meaning statements in both their shapes and its
// cross-project statement; the related terms' picker and probe; the term weights the near-copy
// gate and the related-item check read; broadening's choice of words for one project and for
// several; and the near-copy gate's two statements, each holding the gate's live read.
func keywordReaderForms() []keywordReaderForm {
	var forms []keywordReaderForm
	for kinds := searchKinds(0); kinds <= searchNoKind; kinds++ {
		set := reflect.ValueOf(kinds.statements()).Elem()
		for at := range set.NumField() {
			if set.Field(at).Kind() != reflect.String {
				continue
			}
			forms = append(forms, keywordReaderForm{
				reader: "present search",
				form:   set.Type().Field(at).Name + " over " + searchKindSetName(kinds),
				sql:    set.Field(at).String(),
			})
		}
	}
	for _, check := range []struct {
		form      string
		statement relatedStatement
	}{
		{"relatedKeywordStatement", relatedKeywordStatement},
		{"relatedMeaningStatement", relatedMeaningStatement},
		{"relatedMeaningScopedStatement", relatedMeaningScopedStatement},
		{"relatedMeaningJoinedStatement", relatedMeaningJoinedStatement},
	} {
		forms = append(forms,
			keywordReaderForm{"the related-item check", check.form + ", plain", check.statement.plain},
			keywordReaderForm{"the related-item check", check.form + ", excluding", check.statement.excluding})
	}
	return append(forms,
		keywordReaderForm{"the related-item check", "relatedOtherProjectsSQL", relatedOtherProjectsSQL},
		keywordReaderForm{"the related terms", "relatedTermsSQL", relatedTermsSQL},
		keywordReaderForm{"the related terms", "relatedProbeSQL", relatedProbeSQL},
		keywordReaderForm{"the term weights of the near-copy gate and the related-item check", "store.TextTermStatsQuery", store.TextTermStatsQuery},
		keywordReaderForm{"broadening", "searchRarestWordsIn, one project", searchRarestWordsSQL},
		keywordReaderForm{"broadening", "searchRarestWordsIn, several projects", searchRarestWordsSeveralSQL},
		keywordReaderForm{"the near-copy gate", "duplicateScoreQuery, with the gate's live read", duplicateScoreQuery},
		keywordReaderForm{"the near-copy gate", "duplicateEqualLexemesQuery, with the gate's live read", duplicateEqualLexemesQuery},
	)
}

// searchKindSetName names a kind set by the kinds it ranks.
func searchKindSetName(kinds searchKinds) string {
	switch ranked := kinds.ranked(); {
	case kinds == 0:
		return "every kind"
	case len(ranked) == 0:
		return "no kind"
	default:
		return strings.Join(ranked, "+")
	}
}

// triggerKeptColumns and triggerKeptRelations are the structures the keyword triggers keep for
// the release before (D2), which no present keyword reader reads: each per-table `search` column
// and issues.title_lexemes, and document_search, the queue the term triggers fill and the release
// before's term statistics. The near-copy gate's live read reads an issue's own title and its
// spec's markdown, which are none of them.
var (
	triggerKeptColumns = map[string][]string{
		"issues":            {"search", "title_lexemes"},
		"comments":          {"search"},
		"asks":              {"search"},
		"messages":          {"search"},
		"artifact_versions": {"search"},
	}
	triggerKeptRelations = []string{"document_search", "search_term_queue", "search_term_stats", "search_term_totals"}
)

// planColumnReference is an alias-qualified column as EXPLAIN (VERBOSE) writes one into an
// expression, which names every column by the unique alias of the relation it is read from.
var planColumnReference = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)\b`)

// planReader reads which relations a statement scans and which of their columns its plan reads,
// from EXPLAIN (GENERIC_PLAN, VERBOSE, FORMAT JSON) on one connection of a migrated database.
type planReader struct {
	conn    *pgx.Conn
	columns map[string][]string
}

// reads answers each relation statement's generic plan scans, with the columns any of the plan's
// expressions reads of it: an output, a filter, an index or join condition, a sort or group key.
// A scan that hands up every column of its relation (a physical target list) reads none of them
// by that list; a column it hands up that something uses appears again where it is used.
func (r *planReader) reads(t *testing.T, statement string) map[string][]string {
	t.Helper()
	ctx := context.Background()
	results, err := r.conn.PgConn().Exec(ctx, "explain (generic_plan, verbose, format json) "+statement).ReadAll()
	if err == nil && (len(results) != 1 || len(results[0].Rows) != 1) {
		err = fmt.Errorf("the explain answered %d results", len(results))
	}
	if err != nil {
		t.Fatalf("explain the statement: %v\n%s", err, statement)
	}
	var plans []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(results[0].Rows[0][0], &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	var scans []map[string]any
	var nodes []map[string]any
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		nodes = append(nodes, node)
		if _, scan := node["Relation Name"].(string); scan {
			scans = append(scans, node)
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any))
		}
	}
	walk(plans[0].Plan)

	relationOf := map[string]string{}
	read := map[string]map[string]bool{}
	for _, scan := range scans {
		relation := scan["Relation Name"].(string)
		alias, _ := scan["Alias"].(string)
		relationOf[cmp.Or(alias, relation)] = relation
		if read[relation] == nil {
			read[relation] = map[string]bool{}
		}
	}
	for _, node := range nodes {
		physical := r.handsUpEveryColumn(t, node)
		for key, value := range node {
			if key == "Plans" || (physical && key == "Output") {
				continue
			}
			for _, text := range planTexts(value) {
				for _, reference := range planColumnReference.FindAllStringSubmatch(text, -1) {
					if relation, held := relationOf[reference[1]]; held {
						read[relation][reference[2]] = true
					}
				}
			}
		}
	}
	answer := make(map[string][]string, len(read))
	for relation, columns := range read {
		answer[relation] = slices.Sorted(maps.Keys(columns))
	}
	return answer
}

// handsUpEveryColumn reports whether node is a scan whose output is every column of its relation
// by name alone: a physical target list, which the planner chooses for speed and which says
// nothing of what the statement reads.
func (r *planReader) handsUpEveryColumn(t *testing.T, node map[string]any) bool {
	t.Helper()
	relation, scan := node["Relation Name"].(string)
	if !scan {
		return false
	}
	alias, _ := node["Alias"].(string)
	output := map[string]bool{}
	for _, entry := range planTexts(node["Output"]) {
		column, bare := strings.CutPrefix(entry, cmp.Or(alias, relation)+".")
		if !bare || strings.ContainsAny(column, " ()") {
			return false
		}
		output[column] = true
	}
	columns, known := r.columns[relation]
	if !known {
		rows, err := r.conn.Query(context.Background(), `
			select attname from pg_attribute
			 where attrelid = to_regclass('public.' || quote_ident($1)) and attnum > 0 and not attisdropped`, relation)
		if err != nil {
			t.Fatalf("read the columns of %s: %v", relation, err)
		}
		columns, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the columns of %s: %v", relation, err)
		}
		r.columns[relation] = columns
	}
	for _, column := range columns {
		if !output[column] {
			return false
		}
	}
	return len(columns) > 0
}

// planTexts is every string a plan node's value holds: the value itself, or each string of a list.
func planTexts(value any) []string {
	switch held := value.(type) {
	case string:
		return []string{held}
	case []any:
		var texts []string
		for _, item := range held {
			texts = append(texts, planTexts(item)...)
		}
		return texts
	}
	return nil
}

// triggerKeptReads is every read of reads that touches a structure the keyword triggers keep.
func triggerKeptReads(reads map[string][]string) []string {
	var kept []string
	for relation, columns := range reads {
		if slices.Contains(triggerKeptRelations, relation) {
			kept = append(kept, relation)
			continue
		}
		for _, column := range columns {
			if slices.Contains(triggerKeptColumns[relation], column) {
				kept = append(kept, relation+"."+column)
			}
		}
	}
	slices.Sort(kept)
	return kept
}

// describeReads writes reads as one line: each relation with the columns read of it.
func describeReads(reads map[string][]string) string {
	parts := make([]string, 0, len(reads))
	for _, relation := range slices.Sorted(maps.Keys(reads)) {
		parts = append(parts, relation+"("+strings.Join(reads[relation], ", ")+")")
	}
	return strings.Join(parts, " ")
}

// TestEveryKeywordReaderReadsOnlyTheIndex is the readers' part of check cb-keyword-upkeep: each
// statement form of each present keyword reader (keywordReaderForms) is explained on a migrated
// database as Postgres plans it for any parameters (GENERIC_PLAN), the test logs the relations
// and columns its plan reads, and a form that reads a structure the keyword triggers keep for the
// release before (triggerKeptColumns, triggerKeptRelations) fails, naming what it reads there.
// Each form is a subtest of its own, so a failure names its reader and its form.
func TestEveryKeywordReaderReadsOnlyTheIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the connection the plans are read on: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	reader := &planReader{conn: conn, columns: map[string][]string{}}
	for _, form := range keywordReaderForms() {
		t.Run(form.reader+", "+form.form, func(t *testing.T) {
			reads := reader.reads(t, form.sql)
			t.Logf("%s, %s reads %s", form.reader, form.form, describeReads(reads))
			if kept := triggerKeptReads(reads); len(kept) > 0 {
				t.Errorf("%s, %s reads %s, which the keyword triggers keep for the release before", form.reader, form.form,
					strings.Join(kept, ", "))
			}
		})
	}
}

// The texts of keywordReadersWorld, each a word the others do not hold.
const (
	readersProject      = "RDR"
	readersOtherProject = "RDB"
	readersGateProject  = "RDG"
	readersShortProject = "RDE"
	readersWord         = "quokka"
	readersTitle        = "Quokka ledger reconciliation drifts"
	readersSpec         = "The quokka ledger drifts whenever the weekly reconciliation skips a crate."
	readersDocument     = "# Quokka notes\n\nThe quokka ledger notes for the quarter.\n"
	readersComment      = "The quokka ledger is late again."
	readersMeaningTitle = "Marsupial grazing timetable"
	readersMeaningSpec  = "Grazing rota for the marsupials."
	readersQuestion     = "Which quokka ledger do we reconcile first?"
	readersShortTitle   = "Numbat tally"
	readersGateTitle    = "Astrolabe calibration drifts after a reseat"
	readersLiveTitle    = "Orchard pickers cannot log a crate"
)

// keywordReadersWorld is the corpus every reader of the inventory answers an item of: in one
// project an issue and its spec, a project document and a comment holding readersWord, and an
// issue its question can find by meaning alone; in a second project a document holding the word
// and an answered question the cross-project statement offers; a near copy's original in a third,
// which the worker has taken, and one created after the worker's last batch, which the gate reads
// live; and a short title in a fourth, which the gate judges by its equal lexemes.
type keywordReadersWorld struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	embedder *crossProjectEmbedder
	// The items: the keyword issue, the issue only meaning finds, the project document, the other
	// project's answered question, the gate's taken and live originals and its short title.
	issue, meaning, document, offered string
	gate, live, short                 string
}

func newKeywordReadersWorld(t *testing.T) keywordReadersWorld {
	t.Helper()
	embedder := newCrossProjectEmbedder()
	embedder.vectors[readersQuestion] = queryVector()
	embedder.vectors[issueEmbeddingText(readersMeaningTitle, readersMeaningSpec)] = angledVector(0.85, 4)
	handler, database, deps := newTestServer(t, testServerOptions{
		embedder: embedder, clock: clocktest.Held(), settle: pastTheRun,
		duplicateBound: nearCopyVerdictBound(t), relatedBound: meaningVerdictBound(t),
	})
	world := keywordReadersWorld{handler: handler, database: database, deps: deps, embedder: embedder}
	for _, project := range []string{readersProject, readersOtherProject, readersGateProject, readersShortProject} {
		createSuggestionProject(t, handler, project)
	}
	world.issue = createSearchIssue(t, handler, readersProject, readersTitle, readersSpec)
	world.meaning = createSearchIssue(t, handler, readersProject, readersMeaningTitle, readersMeaningSpec)
	world.document = createProjectDocument(t, handler, readersProject, "quokka-notes.md", readersDocument).ID
	searchComment(t, handler, world.issue, "alice", readersComment)
	createProjectDocument(t, handler, readersOtherProject, "quokka-log.md", "# Quokka log\n\nQuokka sightings on the ridge.\n")
	owner := createSearchIssue(t, handler, readersOtherProject, "Ledger runbook", "What to do when a ledger drifts.")
	world.offered = seedAnsweredQuestion(t, handler, database, embedder, owner,
		"Which ledger store do we empty first?", "Empty the page store first; the index store costs more to rebuild.", 0.9, 6)
	world.gate = createSearchIssue(t, handler, readersGateProject, readersGateTitle, duplicateSpecAstrolabe)
	world.short = createSearchIssue(t, handler, readersShortProject, readersShortTitle, "")
	processAllPending(t, database, embedder)
	indexRelatedItems(t, database)
	world.live = createSearchIssue(t, handler, readersGateProject, readersLiveTitle, duplicateSpecHarvest)
	return world
}

// blankTriggerKeptStructures empties every structure the keyword triggers keep, with the
// triggers of each table off while it does, so none writes them again or queues the change for
// the search table: each per-table `search` column and issues.title_lexemes are set empty, and
// document_search, search_term_queue and the release before's term statistics lose every row.
func (w keywordReadersWorld) blankTriggerKeptStructures(t *testing.T) {
	t.Helper()
	tables := []string{"issues", "comments", "asks", "messages", "artifact_versions", "document_search"}
	statements := make([]string, 0, 2*len(tables)+10)
	for _, table := range tables {
		statements = append(statements, "alter table "+table+" disable trigger user")
	}
	statements = append(statements,
		`update issues set search = ''::tsvector, title_lexemes = '{}'`,
		`update comments set search = ''::tsvector`,
		`update asks set search = ''::tsvector`,
		`update messages set search = ''::tsvector`,
		`update artifact_versions set search = ''::tsvector`,
		`delete from document_search`,
		`delete from search_term_queue`,
		`delete from search_term_stats`,
		`delete from search_term_totals`)
	for _, table := range tables {
		statements = append(statements, "alter table "+table+" enable trigger user")
	}
	tx, err := w.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the blanking: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range statements {
		if _, err := tx.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the blanking: %v", err)
	}
}

// searchHits runs one of present search's statements over arguments and answers each hit as
// kind:id.
func (w keywordReadersWorld) searchHits(t *testing.T, statement string, arguments []any) []string {
	t.Helper()
	tx, err := w.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the search: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	rows, err := tx.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the search: %v", err)
	}
	response, err := scanSearchRows(rows, readersWord, searchMaxLimit, 0, false)
	rows.Close()
	if err != nil {
		t.Fatalf("scan the search's rows: %v", err)
	}
	hits := make([]string, len(response.Results))
	for index, result := range response.Results {
		hits[index] = result.Kind + ":" + result.ID
	}
	return hits
}

// strings answers the first column of every row statement answers over arguments.
func (w keywordReadersWorld) strings(t *testing.T, statement string, arguments ...any) []string {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the statement: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		values, err := row.Values()
		if err != nil {
			return "", err
		}
		return fmt.Sprint(values[0]), nil
	})
	if err != nil {
		t.Fatalf("read the statement's rows: %v", err)
	}
	return read
}

// termDF is the df a term statement (relatedTermsSQL's columns) answers for lexeme, -1 for none.
func (w keywordReadersWorld) termDF(t *testing.T, statement, lexeme string, arguments ...any) int {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the term statement: %v", err)
	}
	defer rows.Close()
	df := -1
	for rows.Next() {
		var held, quoted, surface string
		var tf int
		var count, items *int
		if err := rows.Scan(&held, &tf, &quoted, &count, &surface, &items); err != nil {
			t.Fatalf("scan the term statement: %v", err)
		}
		if held == lexeme && count != nil {
			df = *count
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the term statement: %v", err)
	}
	return df
}

// requireNearCopyOf holds a create of title and spec in project to the gate's refusal naming key.
func (w keywordReadersWorld) requireNearCopyOf(t *testing.T, project, title, spec, key string) {
	t.Helper()
	body := map[string]any{"project": project, "title": title}
	if spec != "" {
		body["spec"] = spec
	}
	refusal := requireDuplicateRefusal(t, createIssueRequest(t, w.handler, body))
	if len(refusal.Candidates) == 0 || refusal.Candidates[0].Key != key {
		t.Errorf("the gate refused the copy naming %+v, want %s first", refusal.Candidates, key)
	}
}

// TestEveryKeywordReaderAnswersFromTheSearchTable holds each reader of the inventory
// (keywordReaderForms) to answering its item from the search table and its statistics alone:
// after every structure the keyword triggers keep is emptied (blankTriggerKeptStructures), each
// reader still answers the item its keywords, or its live read, find, one subtest per reader.
func TestEveryKeywordReaderAnswersFromTheSearchTable(t *testing.T) {
	t.Parallel()
	world := newKeywordReadersWorld(t)
	world.blankTriggerKeptStructures(t)
	nobody := refs.VisibilityArg(model.Actor{})
	subject := searchParameters{text: readersWord, project: readersProject, limit: searchMaxLimit, viewer: everyProject}

	t.Run("present search, keyword statement", func(t *testing.T) {
		hits := world.searchHits(t, searchKinds(0).statements().keyword, searchQueryArguments(subject))
		if !slices.Contains(hits, "issue:"+world.issue) {
			t.Errorf("the keyword statement answered %v, want issue %s, whose title holds %q", hits, world.issue, readersWord)
		}
	})
	t.Run("present search, meaning statement", func(t *testing.T) {
		hits := world.searchHits(t, searchKinds(0).statements().meaningScoped,
			searchMeaningQueryArguments(subject, queryVector(), world.embedder.Identity()))
		if !slices.Contains(hits, "document:"+world.document) {
			t.Errorf("the meaning statement answered %v, want document %s, which holds %q", hits, world.document, readersWord)
		}
	})
	t.Run("broadening, one project", func(t *testing.T) {
		if words := world.strings(t, searchRarestWordsSQL, []string{"xqzvbnmw", readersWord}, readersProject, 1, nobody, everyProjectArgument); !slices.Equal(words, []string{readersWord}) {
			t.Errorf("broadening chose %v, want %q, the one word an item holds", words, readersWord)
		}
	})
	t.Run("broadening, several projects", func(t *testing.T) {
		if words := world.strings(t, searchRarestWordsSeveralSQL, []string{"xqzvbnmw", readersWord},
			[]string{readersProject, readersOtherProject}, 1, nobody, everyProjectArgument); !slices.Equal(words, []string{readersWord}) {
			t.Errorf("broadening chose %v, want %q, the one word an item holds", words, readersWord)
		}
	})
	t.Run("the related terms, relatedTermsSQL", func(t *testing.T) {
		if df := world.termDF(t, relatedTermsSQL, readersWord, readersProject, readersWord, "", nil, readersWord, everyProjectArgument); df <= 0 {
			t.Errorf("the picker's statement answered df %d for %q, want the items that hold it", df, readersWord)
		}
	})
	t.Run("the related terms, relatedProbeSQL", func(t *testing.T) {
		if probed := world.strings(t, relatedProbeSQL, readersProject, []string{readersWord}, "", nil, everyProjectArgument); !slices.Equal(probed, []string{readersWord}) {
			t.Errorf("the probe answered %v, want %q", probed, readersWord)
		}
	})
	t.Run("the term weights, store.TextTermStatsQuery", func(t *testing.T) {
		if df := world.termDF(t, store.TextTermStatsQuery, readersWord, readersProject, readersWord, everyProjectArgument); df <= 0 {
			t.Errorf("the term weights answered df %d for %q, want the items that hold it", df, readersWord)
		}
	})
	t.Run("the related-item check, keyword statement", func(t *testing.T) {
		suggestions := awaitRelatedCheck(t, directServer(world.deps), relatedInput{
			project: readersProject, text: readersTitle, title: readersTitle, keywordsOnly: true, viewer: everyProject,
		})
		if !slices.Contains(relatedOwnerKeys(suggestions.Related), world.issue) {
			t.Errorf("the check by keywords offered %+v, want issue %s", suggestions.Related, world.issue)
		}
	})
	t.Run("the related-item check, meaning and cross-project statements", func(t *testing.T) {
		suggestions := awaitRelatedCheck(t, meaningVerdictServer(t, world.deps), relatedInput{
			project: readersProject, text: readersQuestion, title: readersQuestion, question: true, viewer: everyProject,
		})
		if suggestions.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(suggestions.Related), world.meaning) {
			t.Errorf("the question's check answered %+v, want it searched by meaning and keywords and offered issue %s, which only its meaning finds",
				suggestions, world.meaning)
		}
		if !slices.Contains(crossProjectItemIDs(suggestions.OtherProjects), world.offered) {
			t.Errorf("the question's check offered %+v of the other projects, want the answered question %s", suggestions.OtherProjects, world.offered)
		}
	})
	t.Run("the near-copy gate, duplicateScoreQuery over an issue the worker has taken", func(t *testing.T) {
		world.requireNearCopyOf(t, readersGateProject, readersGateTitle, duplicateSpecAstrolabe, world.gate)
	})
	t.Run("the near-copy gate, duplicateScoreQuery's live read of an issue the worker has not taken", func(t *testing.T) {
		world.requireNearCopyOf(t, readersGateProject, readersLiveTitle, duplicateSpecHarvest, world.live)
	})
	t.Run("the near-copy gate, duplicateEqualLexemesQuery over a short title", func(t *testing.T) {
		world.requireNearCopyOf(t, readersShortProject, readersShortTitle, "", world.short)
	})
}
