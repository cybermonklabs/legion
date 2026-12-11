package embedharness

//ci:reads packages/envoy/internal/dispatch/api/testdata/main_meaning_statements/kinds-00-meaningEvery.sql meaningOnlyStatement reads it (mainMeaningStatements, ../api/testdata/main_meaning_statements): main's meaning statement over every project, whose meaning arms the meaning-only rendering keeps byte for byte and whose kinds the harness's meaning list ranks (meaningListKinds)
//ci:reads packages/envoy/internal/dispatch/api/testdata/main_meaning_statements/kinds-00-meaningScoped.sql meaningOnlyStatement reads it, as it reads the statement over every project: main's meaning statement narrowed to one project, for a query the set narrows to one, which must hold the same kinds of meaning arm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// This file is what the harness reads of the database it measures, a copy of the corpus: the
// meaning list of a vector set through search's own arms, the sample, each sample item's text at
// each text version, and whether a keyword-only answer was broadened. The statements are here, in
// a test file, because a run of the harness is a run of this package's tests and nothing else
// imports them.

// harnessRig is the database a run measures and the document service whose block-index tick
// windows the sample's owners (windowPassages).
type harnessRig struct {
	database  *store.Store
	documents *docs.Service
}

// openCopy opens the copy at databaseURL as a test of the head opens one (api's
// TestSearchLatencyOnCorpus): migrated by the head's own migrations, which a copy the head's
// build has served already holds, with a document service whose links are read by the origins
// of serverURL, the served build's own address.
func openCopy(t *testing.T, databaseURL, serverURL string) harnessRig {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the copy: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the copy: %v", err)
	}
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Origins: text.NewOrigins(serverURL), Settle: time.Hour})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	return harnessRig{database: database, documents: documents}
}

// mainMeaningStatements is where the goldens of main's meaning statements are
// (api's TestMainMeaningStatementsGolden), from this package's directory.
const mainMeaningStatements = "../api/testdata/main_meaning_statements"

// meaningOnlyTail ends a meaning-only statement whose meaning arms answer kinds: after the arms,
// each kind's rows numbered as the statement's own `ranked` numbers a list's rows (the nearest
// first, then the newest, then by id), cut at the depth bound at $7 as its `legs` cuts each list,
// and answered across kinds with no keyword row and no fusion. Each row carries its owner as a
// saved run names one (the issue, or the project of a document under no issue) and the first
// block its nearest window covers. harness_unread names the parameters of main's statement that
// only the keyword arms and the page read, so that every parameter keeps its type.
func meaningOnlyTail(kinds []string) string {
	arms := make([]string, len(kinds))
	for index, kind := range kinds {
		arms[index] = "select * from meaning_" + kind
	}
	return `harness_unread as (select $2::text, $3::integer, $5::text, $6::integer, $8::integer),
harness_ranked as (
  select arms.kind, arms.id, arms.r, arms.updated_at,
         case when arms.issue_key is not null then arms.issue_key
              when arms.kind = 'document' then arms.owner_project end as owner,
         arms.covers[1] as block_id,
         row_number() over (partition by arms.kind order by arms.r desc, arms.updated_at desc, arms.id) as pos
    from (` + strings.Join(arms, "\n          union all ") + `) arms
)
select kind, id, r::float8, updated_at, coalesce(owner, ''), coalesce(block_id, '')
  from harness_ranked
 where pos <= $7
 order by r desc, updated_at desc, id`
}

// meaningArm opens a meaning arm of main's meaning statement: the CTE named meaning_ and the kind
// of the rows it answers, as meaning_issue answers the issues. The CTEs an arm reads its
// candidates through are named past the kind, after another underscore (meaning_issue_walk,
// meaning_ask_candidates), which no kind's name holds, so none of them is an arm.
var meaningArm = regexp.MustCompile(`(?m)^meaning_([a-z]+) as \($`)

// mainMeaningArms is the meaning half of main's meaning statement form, read from its golden:
// every CTE before its keyword arms, byte for byte, and the kind of each meaning arm among them,
// in the statement's order. Which arms main's statement holds is main's to decide: its statement
// of the present leaves out the arm of each kind whose windows have no vector index of their own
// (api's searchMeaningUnindexedKinds), and the golden is captured again when that changes. A
// golden that opens its kinds other than once, holds no meaning arm, or holds an arm of no kind
// the harness knows (Kinds) fails the test with what moved.
func mainMeaningArms(t testing.TB, form string) (arms string, kinds []string) {
	t.Helper()
	golden, err := os.ReadFile(filepath.Join(mainMeaningStatements, form))
	if err != nil {
		t.Fatalf("read main's meaning statement: %v", err)
	}
	const keywordArms = "\nkinds as (select * from ("
	statement := string(golden)
	if strings.Count(statement, keywordArms) != 1 {
		t.Fatalf("main's meaning statement %s opens its kinds %d times, want once: its shape moved, and the meaning-only rendering with it", form, strings.Count(statement, keywordArms))
	}
	arms = statement[:strings.Index(statement, keywordArms)+1]
	for _, arm := range meaningArm.FindAllStringSubmatch(arms, -1) {
		if !slices.Contains(Kinds[:], arm[1]) {
			t.Fatalf("main's meaning statement %s holds the CTE meaning_%s, whose name is that of no kind's arm (Kinds %v): its shape moved, and the meaning-only rendering with it", form, arm[1], Kinds)
		}
		kinds = append(kinds, arm[1])
	}
	if len(kinds) == 0 {
		t.Fatalf("main's meaning statement %s holds no CTE meaning_<kind> before its kinds: its meaning arms moved, and the meaning-only rendering with them", form)
	}
	return arms, kinds
}

// meaningForms is the two goldens of main's meaning statement the harness reads, by whether the
// query is narrowed to a project: the statement over every project and the one narrowed to the
// project bound at $2.
var meaningForms = map[bool]string{false: "kinds-00-meaningEvery.sql", true: "kinds-00-meaningScoped.sql"}

// meaningListKinds is the kinds the head's meaning list of the present ranks, which the harness's
// list ranks too: the kinds whose meaning arm main's meaning statement holds (mainMeaningArms),
// in Kinds' order. Both forms of the statement must hold the same kinds, since the harness ranks
// a query narrowed to a project by the same kinds as one over every project.
func meaningListKinds(t testing.TB) []string {
	t.Helper()
	_, every := mainMeaningArms(t, meaningForms[false])
	_, scoped := mainMeaningArms(t, meaningForms[true])
	if !slices.Equal(every, scoped) {
		t.Fatalf("main's meaning statement %s holds the arms of %v and %s those of %v: a query narrowed to a project is ranked by other kinds, which the harness's meaning list does not model", meaningForms[false], every, meaningForms[true], scoped)
	}
	return slices.DeleteFunc(slices.Clone(Kinds[:]), func(kind string) bool { return !slices.Contains(every, kind) })
}

// meaningOnlyStatement is a meaning-only rendering of search's meaning arms over set: the meaning
// arms of main's meaning statement, taken from its golden byte for byte (mainMeaningArms), the
// one over every project or the one narrowed to the project bound at $2 (scoped), and then
// meaningOnlyTail of those arms' kinds in place of the keyword arms, the fusion and the page.
//
// For the embeddings store's set the arms are main's own. For a set of the new store they are
// main's with the three changes the head renders such a set by (api's meaningSetFrom,
// meaningSetMatch and meaningSetDistance), wherever main's arms name what each replaces: the
// set's rows, of embedding_set_rows under its id, at every read of the vectors; the bound identity
// compared with the set's in place of a model column; and the distance by the expression the set's
// index holds (vectorsets.OrderExpression), wherever an arm computes or orders by it. How many of
// each there are is main's shape, not this rendering's: the issue, ask and message arms read their
// candidates through a short walk of the kind's index and again through an exact sort that runs
// only where that walk came up short (api's searchMeaningCandidates), the issue arm both with no
// filter and under the filters (api's searchMeaningIssueArm), and an arm names the distance more
// often than it reads the rows. So every occurrence of each is replaced, and none is counted. api
// exports no statement, so the head's own text for such a set is not this package's to read;
// TestHarnessFusionIsTheHeadsFusion holds this rendering to it, since a list of this statement
// fused with the head's keyword-only answers must be the head's own full search of that set.
func meaningOnlyStatement(t testing.TB, set vectorsets.Set, scoped bool) string {
	t.Helper()
	form := meaningForms[scoped]
	arms, kinds := mainMeaningArms(t, form)
	if set.Store == vectorsets.SetRowsStore {
		for _, change := range [][2]string{
			{"from embeddings e", "from embedding_set_rows e"},
			{"e.model = $11", "e.set_id = " + strconv.FormatInt(set.ID, 10) + " and e.embedded_hash is not null and $11::text = " + store.QuoteLiteral(set.Identity)},
			{"e.embedding <=> $9::vector", vectorsets.OrderExpression(set, "e.embedding", "$9::vector")},
		} {
			if !strings.Contains(arms, change[0]) {
				t.Fatalf("main's meaning statement %s holds no %q: its shape moved, and the rendering of a set of the new store with it", form, change[0])
			}
			arms = strings.ReplaceAll(arms, change[0], change[1])
		}
	}
	return arms + meaningOnlyTail(kinds)
}

// meaningOnlyStatements is set's meaning-only rendering in both its forms, by whether the query
// is narrowed to a project (meaningOnlyStatement): a loop over queries renders them once here
// and reads each query's, rather than reading the golden and rebuilding the statement for every
// query.
func meaningOnlyStatements(t testing.TB, set vectorsets.Set) map[bool]string {
	t.Helper()
	return map[bool]string{false: meaningOnlyStatement(t, set, false), true: meaningOnlyStatement(t, set, true)}
}

// meaningScan is the two settings of the index walk a meaning statement of search runs under
// (api's searchMeaningScan), which decide the rows an arm's index hands it: a meaning-only list
// read under other settings is another list.
const meaningScan = `set local hnsw.ef_search = 400; set local hnsw.iterative_scan = relaxed_order`

// meaningOnlyRows is the meaning list of one query over the set statement was rendered for
// (meaningOnlyStatement): each kind's rows at or above floor, to the depth search reads a list to,
// nearest first across kinds. vector is the query's vector by the set's own embedder, identity
// that embedder's identity as the set's rows hold it, and project the project the query is
// narrowed to, which a scoped statement reads.
//
// It binds what a search of the query binds (api's searchMeaningQueryArguments) but for the text:
// the arms read no word of it, so the query's text is not sent. The acting credential is no
// proved author's, as the copy run's runner is none on the shared bearer, and the viewer every
// arm holds its rows' projects to (api's searchReadable, access.VisibilityArgument) is the
// server's own (model.ServerViewer), which reads every project: the keyword answer this list is
// fused with reads the corpus through each item's search column with no access test
// (keywordAnswerOf), so a meaning list of fewer projects would rank against another corpus. A run
// of the harness reads a copy of the corpus, never a caller's request.
func meaningOnlyRows(ctx context.Context, database *store.Store, statement string, vector []float32, floor float64, identity, project string) ([]Row, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, meaningScan); err != nil {
		return nil, fmt.Errorf("set the meaning scan: %w", err)
	}
	found, err := tx.Query(ctx, statement,
		"", project, 0, "", "", 0, KindDepth, FusionK, embed.Literal(vector), floor, identity,
		"", "", []string{}, "", "", (*time.Time)(nil), refs.VisibilityArg(model.Actor{}),
		access.VisibilityArgument(*model.ServerViewer))
	if err != nil {
		return nil, fmt.Errorf("read the meaning list: %w", err)
	}
	rows, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (Row, error) {
		var read Row
		err := row.Scan(&read.Kind, &read.ID, &read.Similarity, &read.UpdatedAt, &read.Owner, &read.BlockID)
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the meaning list: %w", err)
	}
	return rows, nil
}

// copyCurrentSet is the vector set search reads on a copy, whose vectors are production's, and
// false on a database that holds no such vectors. It is the copy command's own rule
// (packages/envoy/scripts/corpus-copy-current-set.sql): the set of the new store that the newest
// move of search went to, while its catalog row is live, and otherwise the embeddings store's
// set, whose vectors are of the identity embedder_active names; a copy run writes its build's
// identity on whichever it is. The set answered carries that identity, the embeddings store's
// too, which is what a meaning statement of it binds.
func copyCurrentSet(ctx context.Context, database *store.Store) (vectorsets.Set, bool, error) {
	moved := vectorsets.Set{Store: vectorsets.SetRowsStore}
	var version int
	switch err := database.Pool.QueryRow(ctx, `
		select s.id, s.identity, s.text_version, s.dimension
		from embedding_set_moves m join embedding_sets s on s.id = m.to_set_id
		where s.dropped_at is null and s.store = 'embedding_set_rows'
		order by m.moved_at desc, m.to_set_id desc
		limit 1`).Scan(&moved.ID, &moved.Identity, &version, &moved.Dimension); {
	case err == nil:
		if moved.TextVersion, err = itemblocks.TextVersionOf(version); err != nil {
			return vectorsets.Set{}, false, fmt.Errorf("read the vector set search moved to: %w", err)
		}
		return moved, true, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return vectorsets.Set{}, false, fmt.Errorf("read the vector set search moved to: %w", err)
	}
	var identity string
	switch err := database.Pool.QueryRow(ctx, `select identity from embedder_active`).Scan(&identity); {
	case errors.Is(err, pgx.ErrNoRows):
		return vectorsets.Set{}, false, nil
	case err != nil:
		return vectorsets.Set{}, false, fmt.Errorf("read the active embedder identity: %w", err)
	}
	return vectorsets.Set{Store: vectorsets.EmbeddingsStore, Identity: identity, TextVersion: itemblocks.TextOne, Dimension: embed.DefaultDimension}, true, nil
}

// corpusItems is every item of the corpus that stands, as SQL: every issue, document and ask, every
// comment not deleted, and every message on an issue and not deleted, each with its kind, its id
// as a search answer gives it, and the project search's arms narrow it to, as itemFacts reads it.
// The random sample is drawn from it (randomItems) and the nearest items are read from it
// (nearestItems), so both parts of the sample are of one corpus.
const corpusItems = `
	select 'issue' as kind, i.key as id, i.project_key as project from issues i
	union all
	select 'document', a.id::text, a.project_key from artifacts a where a.kind = 'doc'
	union all
	select 'comment', c.id::text, coalesce(i.project_key, d.project_key, '')
	from comments c
	left join issues i on i.key = c.issue_key
	left join artifacts d on d.id = c.artifact_id
	where c.deleted_at is null
	union all
	select 'ask', k.id::text, coalesce(i.project_key, d.project_key, '')
	from asks k
	left join issues i on i.key = k.issue_key
	left join artifacts d on d.id = coalesce(k.artifact_id, k.block_artifact_id)
	union all
	select 'message', m.id::text, i.project_key
	from messages m join issues i on i.key = m.issue_key
	where m.deleted_at is null`

// setRowItemKind and setRowItemID are the item a row e of a vector set is of, as SQL: its kind,
// and its id, which is the row's own for an issue and, for every other kind, the owner key its
// windows are written under (windowOwner) up to the '#' before the first block a window covers,
// past the prefix the owner key gives the kind. A row of no kind of item has no kind.
var setRowItemKind, setRowItemID = func() (kind, id string) {
	kinds, starts := make([]string, len(Kinds)), make([]string, len(Kinds))
	for index, itemKind := range Kinds {
		rowKind, prefix, windowed := windowOwner(Item{Kind: itemKind})
		if !windowed {
			rowKind = itemKind
		}
		kinds[index] = "when " + store.QuoteLiteral(rowKind) + " then " + store.QuoteLiteral(itemKind)
		starts[index] = "when " + store.QuoteLiteral(rowKind) + " then " + strconv.Itoa(len(prefix)+1)
	}
	return "case e.kind " + strings.Join(kinds, " ") + " end",
		"substr(split_part(e.id, '#', 1), case e.kind " + strings.Join(starts, " ") + " end)"
}()

// nearestItems is each of queries' count nearest items of the corpus (corpusItems) by set's own
// vectors, nearest first, of every kind: one row an item, at the cosine similarity of its row
// nearest the query, a query narrowed to a project taking only that project's items. The queries'
// vectors are by set's embedder, and set names that embedder's identity, as copyCurrentSet's set
// does for the embeddings store's too. It also answers how many of the set's rows it read.
//
// It reads every row of the set once, however many queries there are, as one stream it ranks
// row by row (Ranking.Add), so it holds one vector at a time beside each query's kept rows and
// never the set's vectors. Search's own statements would scan the set once for each query, since
// documents and comments have no vector index of their own, and would rank no document or comment
// at all while main's meaning statement holds no arm for them. The list is exact: a Ranking keeps
// each kind's rankingDepth nearest items, and the count nearest across kinds are among them while
// count is at most rankingDepth, which it refuses past.
func nearestItems(ctx context.Context, database *store.Store, set vectorsets.Set, queries []RankedQuery, count int) (nearest [][]Item, read int, err error) {
	if count > rankingDepth {
		return nil, 0, fmt.Errorf("the %d nearest items of a query: a ranking keeps each kind's %d nearest, so it ranks no more than %d exactly", count, rankingDepth, rankingDepth)
	}
	if set.Identity == "" {
		return nil, 0, fmt.Errorf("%s names no identity, by which its rows are read (copyCurrentSet names embedder_active's)", set)
	}
	ranking, err := NewRanking(queries)
	if err != nil {
		return nil, 0, err
	}
	table, match, at := "embeddings", "e.model = $1", any(set.Identity)
	if set.Store == vectorsets.SetRowsStore {
		table, match, at = "embedding_set_rows", "e.set_id = $1 and e.embedded_hash is not null", any(set.ID)
	}
	found, err := database.Pool.Query(ctx, `
		select c.kind, c.id, c.project, e.embedding::real[]
		from `+table+` e
		join (`+corpusItems+`) c on c.kind = `+setRowItemKind+` and c.id = `+setRowItemID+`
		where e.embedding is not null and `+match, at)
	if err != nil {
		return nil, 0, fmt.Errorf("read the vectors of %s: %w", set, err)
	}
	var item RankedItem
	vectors, blocks := make([][]float32, 1), []string{""}
	if _, err := pgx.ForEachRow(found, []any{&item.Kind, &item.ID, &item.Project, &vectors[0]}, func() error {
		read++
		return ranking.Add(item, vectors, blocks)
	}); err != nil {
		return nil, read, fmt.Errorf("read the vectors of %s: %w", set, err)
	}
	nearest = make([][]Item, len(queries))
	for index := range queries {
		rows := ranking.Rows(index)
		for _, row := range rows[:min(len(rows), count)] {
			nearest[index] = append(nearest[index], row.Item)
		}
	}
	return nearest, read, nil
}

// randomItems is a random sample of at most size items of the corpus (corpusItems): those whose
// md5 of the seed, the kind and the id sort first. The same seed on the same copy gives the same
// sample, and each item is as likely as any other, whatever its kind and however many windows it
// is embedded in. It reads the items themselves and no vector set, so the sample is the same
// whichever set search reads.
func randomItems(ctx context.Context, database *store.Store, seed string, size int) ([]Item, error) {
	found, err := database.Pool.Query(ctx, `
		select kind, id from (`+corpusItems+`) items
		order by md5($1 || ':' || kind || ':' || id), kind, id
		limit $2`, seed, size)
	if err != nil {
		return nil, fmt.Errorf("draw the random sample: %w", err)
	}
	items, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (Item, error) {
		var item Item
		err := row.Scan(&item.Kind, &item.ID)
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("draw the random sample: %w", err)
	}
	return items, nil
}

// itemFacts is what a meaning list says of each of items that the copy still holds, by the item:
// the project it belongs to, as search's arms narrow a row to a project (an issue's own, a
// document's, and a comment's, an ask's or a message's issue's, or its project document's), and
// its owner as a saved run names it (the issue, or the project of a document under no issue).
// A message on no issue is left out, as search's message arm lists none, and so is an item the
// copy no longer holds.
func itemFacts(ctx context.Context, database *store.Store, items []Item) (map[Item]RankedItem, error) {
	ids := map[string][]string{}
	for _, item := range items {
		ids[item.Kind] = append(ids[item.Kind], item.ID)
	}
	statements := map[string]string{
		KindIssue: `select i.key, i.project_key, i.key from issues i where i.key = any($1::text[])`,
		KindDocument: `
			select a.id::text, a.project_key, coalesce(a.issue_key, a.project_key)
			from artifacts a where a.id = any($1::uuid[]) and a.kind = 'doc'`,
		KindComment: `
			select c.id::text, coalesce(i.project_key, d.project_key, ''), coalesce(c.issue_key, '')
			from comments c
			left join issues i on i.key = c.issue_key
			left join artifacts d on d.id = c.artifact_id
			where c.id = any($1::uuid[])`,
		KindAsk: `
			select k.id::text, coalesce(i.project_key, d.project_key, ''), coalesce(k.issue_key, '')
			from asks k
			left join issues i on i.key = k.issue_key
			left join artifacts d on d.id = coalesce(k.artifact_id, k.block_artifact_id)
			where k.id = any($1::uuid[])`,
		KindMessage: `
			select m.id::text, i.project_key, m.issue_key
			from messages m join issues i on i.key = m.issue_key
			where m.id = any($1::uuid[])`,
	}
	facts := make(map[Item]RankedItem, len(items))
	for _, kind := range Kinds {
		if len(ids[kind]) == 0 {
			continue
		}
		found, err := database.Pool.Query(ctx, statements[kind], ids[kind])
		if err != nil {
			return nil, fmt.Errorf("read the sample's %ss: %w", kind, err)
		}
		var id, project, owner string
		if _, err := pgx.ForEachRow(found, []any{&id, &project, &owner}, func() error {
			item := Item{Kind: kind, ID: id}
			facts[item] = RankedItem{Item: item, Project: project, Owner: owner}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the sample's %ss: %w", kind, err)
		}
	}
	return facts, nil
}

// issuePassages is the text each of the issues keys is embedded as, by its key, read through the
// head's own functions: at text version 1 (specRunes 0) main's issue_embedding_text of the title
// and the spec, and at text version 2 embedding_issue_text_at of the key, the title and the first
// specRunes runes of the spec, the one source of that text, which the version-2 text of a set is
// at the length the migration names. An issue whose text holds nothing to embed has no passage.
func issuePassages(ctx context.Context, database *store.Store, keys []string, specRunes int) (map[string][]Passage, error) {
	statement := `select i.key, issue_embedding_text(i.title, issue_embedding_spec(i.key)) from issues i where i.key = any($1::text[])`
	args := []any{keys}
	if specRunes > 0 {
		statement = `select i.key, embedding_issue_text_at(i.key, i.title, issue_embedding_spec(i.key), $2::integer) from issues i where i.key = any($1::text[])`
		args = append(args, specRunes)
	}
	found, err := database.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the issues' texts: %w", err)
	}
	passages := make(map[string][]Passage, len(keys))
	var key, issueText string
	if _, err := pgx.ForEachRow(found, []any{&key, &issueText}, func() error {
		if strings.TrimSpace(issueText) != "" {
			passages[key] = []Passage{{Text: issueText}}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the issues' texts: %w", err)
	}
	return passages, nil
}

// harnessSetIdentity is the identity of the two vector sets the harness registers to have the
// head's window writer write the sample's windows at each text version (windowPassages). No
// embedder has it, so no queue embeds a row of them.
const harnessSetIdentity = "embed-harness:texts"

// The pace of windowPassages: how many owners one statement marks, how often the harness names its
// sets again, well inside the ten minutes after which a set no process names is dropped
// (vectorsets' namedGrace), and how many ticks in a row may leave every mark where it was before
// the owners still marked are taken as owners the window arm cannot window.
const (
	markPage         = 1000
	nameSetsEvery    = 2 * time.Minute
	idleWindowTicks  = 30
	windowTickReport = 50
)

// windowOwner is the window kind and the owner key the windows of item are written under
// (refs.DocumentWindowKind, refs.ItemKind), and false for an issue, which has no window.
func windowOwner(item Item) (kind, ownerKey string, windowed bool) {
	switch item.Kind {
	case KindDocument:
		return refs.DocumentWindowKind, item.ID, true
	case KindComment:
		return refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(item.ID), true
	case KindAsk:
		return refs.ItemAsk.WindowKind(), refs.ItemAsk.WindowOwnerKey(item.ID), true
	case KindMessage:
		return refs.ItemMessage.WindowKind(), refs.ItemMessage.WindowOwnerKey(item.ID), true
	}
	return "", "", false
}

// windowTexts is the passages of each windowed item of a sample at one text version, by the item.
type windowTexts map[Item][]Passage

// windowPassages reads the windows of each of items, the sample's documents, comments, asks and
// messages, at text version 1 and at text version 2, as the head's own window writer writes them,
// and answers how many of the items it wrote no window for.
//
// The head exports no read of an owner's windows at a text version: its writers decide them
// (refs.WriteItemWindows and docs' window arm, which reads a document as the server serves it),
// and a write goes to each set that is owed the owner's windows, at that set's text version. So
// the harness registers two sets of the new store under an identity of its own, one at each text
// version; marks the sample's owners owed their windows in both; runs the block-index tick, whose
// window arm takes each marked owner, until no mark of the two sets is left; reads each window's
// text and the first block it covers from the sets' rows; and records the sets dropped, which the
// served build's coverage loop then empties (vectorsets.Drop). No embedder has the sets'
// identity, so no vector is ever written to them, and the embeddings store's rows are untouched:
// an owner marked for a set of the new store alone is written to that set alone.
//
// While it runs it names its sets again every nameSetsEvery, since a served build drops a set no
// process names; it records every owner marked at once (marked_at), so no build's boot marks the
// rest of the corpus for them. An owner whose mark outlasts idleWindowTicks ticks that moved no
// mark is one the arm cannot window: its state row is gone, or its document cannot be read. Such
// an item has no passage and is in no list, and the run says how many there were.
func windowPassages(t testing.TB, ctx context.Context, rig harnessRig, items []Item) (one, two windowTexts, unwindowed int) {
	t.Helper()
	setup := vectorsets.Setup{
		Current: &vectorsets.Key{Identity: harnessSetIdentity, TextVersion: itemblocks.TextTwo, Dimension: embed.DefaultDimension},
		Next:    &vectorsets.Key{Identity: harnessSetIdentity, TextVersion: itemblocks.TextOne, Dimension: embed.DefaultDimension},
	}
	nameSets := func() *vectorsets.State {
		sets, err := vectorsets.Register(ctx, rig.database, setup)
		if err != nil {
			t.Fatalf("register the harness's vector sets: %v", err)
		}
		return sets.State()
	}
	state := nameSets()
	named := time.Now()
	textOne, textTwo := state.Next.ID, state.Current.ID
	ids := []int64{textOne, textTwo}
	slices.Sort(ids)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("record the harness's vector sets marked", `update embedding_sets set marked_at = coalesce(marked_at, now()) where id = any($1::integer[])`, ids)
	defer func() {
		// A context that ended must not leave the sets live: the drop is the one thing that
		// takes their rows away.
		if _, err := rig.database.Pool.Exec(context.WithoutCancel(ctx),
			`update embedding_sets set dropped_at = now() where id = any($1::integer[]) and dropped_at is null`, ids); err != nil {
			t.Errorf("record the harness's vector sets dropped: %v", err)
		}
	}()

	owners := map[string][]string{}
	itemOf := map[[2]string]Item{}
	for _, item := range items {
		if kind, key, windowed := windowOwner(item); windowed {
			owners[kind] = append(owners[kind], key)
			itemOf[[2]string{kind, key}] = item
		}
	}
	// The marks, in the order every statement takes marks in: the set, the kind, the owner key.
	// A mark already there takes a new generation, so a window write that read the old one
	// leaves this one for the next write.
	for _, kind := range slices.Sorted(maps.Keys(owners)) {
		keys := owners[kind]
		slices.Sort(keys)
		for start := 0; start < len(keys); start += markPage {
			exec("mark the sample's owners owed their windows", `
				insert into embedding_windows_owed (set_id, kind, owner_key)
				select s.id, $2, o.owner_key
				from unnest($1::integer[]) as s (id)
				cross join (select distinct u.owner_key from unnest($3::text[]) as u (owner_key)) o
				order by s.id, o.owner_key
				on conflict (set_id, kind, owner_key) do update set generation = default`,
				ids, kind, keys[start:min(start+markPage, len(keys))])
		}
	}
	marks := func() int {
		t.Helper()
		var left int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from embedding_windows_owed where set_id = any($1::integer[])`, ids).Scan(&left); err != nil {
			t.Fatalf("count the marks of the harness's vector sets: %v", err)
		}
		return left
	}
	var cursors docs.BlockIndexCursors
	left := marks()
	for ticks, idle := 0, 0; left > 0 && idle < idleWindowTicks; ticks++ {
		tick, err := rig.documents.ReconcileBlockIndex(ctx, cursors, nil)
		if err != nil {
			t.Fatalf("a tick of the block-index reconciliation: %v", err)
		}
		cursors = tick.Cursor
		now := marks()
		if now < left {
			idle = 0
		} else {
			idle++
		}
		left = now
		if time.Since(named) > nameSetsEvery {
			nameSets()
			named = time.Now()
		}
		if (ticks+1)%windowTickReport == 0 {
			t.Logf("windowing the sample: %d ticks, %d marks left", ticks+1, left)
		}
	}

	one, two = windowTexts{}, windowTexts{}
	found, err := rig.database.Pool.Query(ctx, `
		select r.set_id, r.kind, split_part(r.id, '#', 1), r.text_snapshot, coalesce(r.covers[1], '')
		from embedding_set_rows r
		where r.set_id = any($1::integer[]) and r.kind <> 'issue'
		order by r.set_id, r.kind, r.id`, ids)
	if err != nil {
		t.Fatalf("read the sample's windows: %v", err)
	}
	var set int64
	var kind, ownerKey, windowText, block string
	if _, err := pgx.ForEachRow(found, []any{&set, &kind, &ownerKey, &windowText, &block}, func() error {
		item, sampled := itemOf[[2]string{kind, ownerKey}]
		if !sampled || strings.TrimSpace(windowText) == "" {
			return nil
		}
		texts := one
		if set == textTwo {
			texts = two
		}
		texts[item] = append(texts[item], Passage{Text: windowText, BlockID: block})
		return nil
	}); err != nil {
		t.Fatalf("read the sample's windows: %v", err)
	}
	for _, item := range itemOf {
		if len(one[item]) == 0 && len(two[item]) == 0 {
			unwindowed++
		}
	}
	return one, two, unwindowed
}

// keywordAnswerOf is the keyword-only answer line holds for query, with whether it was broadened.
//
// A saved run does not record that, and the fusion needs it (Fuse). It is read from the answer
// itself: a broadened answer is the fallback of a query whose words as typed matched no row at
// all, so no hit of it matches the query as typed, where every hit of an answer that was not
// broadened does, but for an issue the query names by its key, which needs no word to match and
// whose score carries the own-key lead. So the answer was broadened when it holds no such issue
// and its first hit's search vector does not match websearch_to_tsquery of the query, the reading
// search gives the words as typed (api's searchQOpener). The search vector is the column each
// keyword arm matches: issues.search, document_search.search, comments.search, asks.search and
// messages.search.
func keywordAnswerOf(ctx context.Context, database *store.Store, query Query, line RunLine) (KeywordAnswer, error) {
	answer := KeywordAnswer{}
	if line.Standing() == nil || len(line.Results) == 0 {
		return answer, nil
	}
	answer.Hits = line.Results
	for _, hit := range answer.Hits {
		if hit.Score != nil && *hit.Score >= OwnKeyLead {
			return answer, nil
		}
	}
	first := answer.Hits[0]
	statement, known := map[string]string{
		KindIssue:    `select i.search @@ websearch_to_tsquery('english', $2) from issues i where i.key = $1`,
		KindDocument: `select bool_or(v.search @@ websearch_to_tsquery('english', $2)) from document_search v where v.artifact_id = $1::uuid`,
		KindComment:  `select c.search @@ websearch_to_tsquery('english', $2) from comments c where c.id = $1::uuid`,
		KindAsk:      `select k.search @@ websearch_to_tsquery('english', $2) from asks k where k.id = $1::uuid`,
		KindMessage:  `select m.search @@ websearch_to_tsquery('english', $2) from messages m where m.id = $1::uuid`,
	}[first.Kind]
	if !known {
		return KeywordAnswer{}, fmt.Errorf("query %s: the keyword-only answer's first hit is of the kind %q", query.ID, first.Kind)
	}
	var matches *bool
	switch err := database.Pool.QueryRow(ctx, statement, first.ID, query.Text).Scan(&matches); {
	case errors.Is(err, pgx.ErrNoRows) || (err == nil && matches == nil):
		return KeywordAnswer{}, fmt.Errorf("query %s: the copy holds no %s %s, the keyword-only answer's first hit: the answers are of another copy", query.ID, first.Kind, first.ID)
	case err != nil:
		return KeywordAnswer{}, fmt.Errorf("query %s: read whether its keyword-only answer was broadened: %w", query.ID, err)
	}
	answer.Broadened = !*matches
	return answer, nil
}
