package embedharness

//ci:reads packages/envoy/internal/dispatch/api/testdata/main_meaning_statements/kinds-00-meaningEvery.sql meaningOnlyStatement reads it (mainMeaningStatements, ../api/testdata/main_meaning_statements): main's meaning statement over every project, whose meaning arms the meaning-only rendering keeps byte for byte and whose kinds the harness's meaning list ranks (meaningListKinds)
//ci:reads packages/envoy/internal/dispatch/api/testdata/main_meaning_statements/kinds-00-meaningScoped.sql meaningOnlyStatement reads it, as it reads the statement over every project: main's meaning statement narrowed to one project, for a query the set narrows to one, which must hold the same kinds of meaning arm

import (
	"cmp"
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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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
// meaning list of a vector set through search's own arms, the keyword lists and the conditions of
// a query through search's own bm25 read, the windows of the documents and comments of a query's
// body list, the time search orders each item by, the sample, and each sample item's text at each
// text version. The statements are here, in a test file, because a run of the harness is a run of
// this package's tests and nothing else imports them.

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
// every CTE before keyword_top, the bm25 read's answer that opens its keyword half (api's
// searchBM25Top), byte for byte, and the kind of each meaning arm among them, in the statement's
// order. Which arms main's statement holds is main's to decide: its statement of the present
// leaves out the arm of each kind whose windows have no vector index of their own (api's
// searchMeaningUnindexedKinds), and the golden is captured again when that changes. A golden that
// opens its keyword half other than once, holds no meaning arm, or holds an arm of no kind the
// harness knows (Kinds) fails the test with what moved.
func mainMeaningArms(t testing.TB, form string) (arms string, kinds []string) {
	t.Helper()
	golden, err := os.ReadFile(filepath.Join(mainMeaningStatements, form))
	if err != nil {
		t.Fatalf("read main's meaning statement: %v", err)
	}
	const keywordHalf = "\nkeyword_top as (\n"
	statement := string(golden)
	if strings.Count(statement, keywordHalf) != 1 {
		t.Fatalf("main's meaning statement %s opens its keyword half %d times, want once: its shape moved, and the meaning-only rendering with it", form, strings.Count(statement, keywordHalf))
	}
	arms = statement[:strings.Index(statement, keywordHalf)+1]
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

// copyRunViewer is what the caller of a copy run's searches may see. The copy Job's runner asks
// every search with the deployment's shared agent token (scripts/search-measure/copy_run_job.py,
// score_set.py's --bearer-file), which Dispatch reads as an actor of a credential that holds no
// scope and proves no author (api's optionalActor): its acting credential is the zero actor, and
// what it may see is access.Resolve of that actor. Every read of the harness that feeds a list
// fused with that caller's keyword-only answers runs as it.
func copyRunViewer(ctx context.Context, database *store.Store) (model.Viewer, error) {
	viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Credential: &model.Credential{}})
	if err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what the shared agent token may see: %w", err)
	}
	return viewer, nil
}

// meaningOnlyRows is the meaning list of one query over the set statement was rendered for
// (meaningOnlyStatement): each kind's rows at or above floor, to the depth search reads a list to,
// nearest first across kinds. vector is the query's vector by the set's own embedder, identity
// that embedder's identity as the set's rows hold it, project the project the query is narrowed
// to, which a scoped statement reads, and viewer what the reader may see.
//
// It binds what a search of the query binds (api's searchMeaningQueryArguments) but for the text:
// the arms read no word of it, so the query's text is not sent. The acting credential is no
// proved author's, the copy run's caller's (copyRunViewer), and the viewer every arm holds its
// rows' projects to (api's searchReadable, access.VisibilityArgument) is viewer: the caller's,
// for a list fused with that caller's keyword-only answers, or the server's own
// (model.ServerViewer), which reads every project, for the list the sample control compares the
// sample with. A run of the harness reads a copy of the corpus, never a caller's request.
func meaningOnlyRows(ctx context.Context, database *store.Store, statement string, vector []float32, floor float64, identity, project string, viewer model.Viewer) ([]Row, error) {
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
		[]string{}, "", "", (*time.Time)(nil), refs.VisibilityArg(model.Actor{}),
		access.VisibilityArgument(viewer))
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

// ownWindowBlockKinds is the kinds of block a document's or a comment's window covers, as the
// registry's predicate reads a covered block's node (refs.VisibleEnd).
var ownWindowBlockKinds = refs.KindsOf(refs.BlockNodeKind, refs.ItemComment.BlockKind())

// ownWindowsOf is what the head's own-window legs read of the documents and comments among items,
// in the vector set set, for the query whose vector by set's embedder is vector (api's
// searchOwnWindowLeg): how many windows of each the reader may see, which its kind's budget
// counts, and the nearest of those to the query that set's embedder embedded, at its cosine
// similarity, with the first block it covers. The reader may see a window when the acting
// credential may see every block it covers, by the registry's own predicate over the block's
// node; the credential is no proved author's, as meaningOnlyRows binds it. Over the embeddings
// store's set the count reads the windows of every model and the nearest those of identity, the
// set's embedder's, as main's legs do; over a set of the new store both read the set's own rows.
// Fuse walks the budgets and applies the floor.
func ownWindowsOf(ctx context.Context, database *store.Store, set vectorsets.Set, identity string, vector []float32, items []Item) (OwnWindows, error) {
	own := OwnWindows{Nearest: map[Item]Row{}, Windows: map[Item]int{}}
	blockKinds := map[string]string{KindDocument: refs.BlockNodeKind, KindComment: refs.ItemComment.BlockKind()}
	var kinds, ids, windowKinds, ownerKeys, blocks []string
	for _, item := range items {
		blockKind, windowed := blockKinds[item.Kind]
		if !windowed {
			continue
		}
		windowKind, ownerKey, _ := windowOwner(item)
		kinds, ids, blocks = append(kinds, item.Kind), append(ids, item.ID), append(blocks, blockKind)
		windowKinds, ownerKeys = append(windowKinds, windowKind), append(ownerKeys, ownerKey)
	}
	if len(ids) == 0 {
		return own, nil
	}
	table, counted, match := "embeddings", "", "e.model = $7"
	if set.Store == vectorsets.SetRowsStore {
		id := strconv.FormatInt(set.ID, 10)
		table, counted = "embedding_set_rows", " and c.set_id = "+id
		match = "e.set_id = " + id + " and e.embedded_hash is not null and $7::text = " + store.QuoteLiteral(set.Identity)
	}
	seen := func(alias string) string {
		return `not exists (select from unnest(` + alias + `.covers) covered (block_id)
				where (` + refs.VisibleEnd(ownWindowBlockKinds, "o.block_kind", "b.block_owner || '#' || covered.block_id", true, "$8") + `) is not true)`
	}
	found, err := database.Pool.Query(ctx, `
		select o.kind, o.id, n.windows, w.r, coalesce(w.covers[1], '')
		from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[]) as o (kind, id, window_kind, owner_key, block_kind)
		cross join lateral (
			select case when o.kind = 'document' then (select a.ref_key from artifacts a where a.id = o.id::uuid) else o.owner_key end as block_owner
		) b
		cross join lateral (
			select count(*) as windows from `+table+` c
			where c.kind = o.window_kind and split_part(c.id, '#', 1) = o.owner_key`+counted+`
			  and `+seen("c")+`
		) n
		left join lateral (
			select e.covers, 1 - (`+vectorsets.OrderExpression(set, "e.embedding", "$1::vector")+`) as r
			from `+table+` e
			where e.kind = o.window_kind and split_part(e.id, '#', 1) = o.owner_key and `+match+`
			  and `+seen("e")+`
			order by r desc nulls last, e.id
			limit 1
		) w on true`,
		embed.Literal(vector), kinds, ids, windowKinds, ownerKeys, blocks, identity, refs.VisibilityArg(model.Actor{}))
	if err != nil {
		return OwnWindows{}, fmt.Errorf("read the windows of the body list's documents and comments: %w", err)
	}
	var kind, id, block string
	var windows int
	var similarity *float64
	if _, err := pgx.ForEachRow(found, []any{&kind, &id, &windows, &similarity, &block}, func() error {
		item := Item{Kind: kind, ID: id}
		own.Windows[item] = windows
		if similarity != nil {
			own.Nearest[item] = Row{Item: item, Similarity: *similarity, BlockID: block}
		}
		return nil
	}); err != nil {
		return OwnWindows{}, fmt.Errorf("read the windows of the body list's documents and comments: %w", err)
	}
	return own, nil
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

// corpusItems is every item of the corpus that stands, as SQL: every issue and ask, every document
// and comment not deleted, and every message on an issue and not deleted, each with its kind, its
// id as a search answer gives it, and the project search's arms narrow it to, as itemFacts reads it.
// The random sample is drawn from it (randomItems) and the nearest items are read from it
// (nearestItems), so both parts of the sample are of one corpus.
const corpusItems = `
	select 'issue' as kind, i.key as id, i.project_key as project from issues i
	union all
	select 'document', a.id::text, a.project_key from artifacts a where a.kind = 'doc'
	  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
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

// rowQuerier is what the harness reads rows through: a database's pool, or a transaction of it.
type rowQuerier interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
}

// itemFacts is what a meaning list and a search page say of each of items that the copy still
// holds, by the item. facts holds the project it belongs to, as search's arms narrow a row to a
// project (an issue's own, a document's, and a comment's, an ask's or a message's issue's, or its
// project document's), and its owner as a saved run names it (the issue, or the project of a
// document under no issue). times holds the time the head's arms order it by (api's
// searchBM25Legs and its meaning arms): an issue's updated_at; for a document, a comment, an ask
// or a message on an issue, its issue's; and otherwise a document's written_at in search_items, as
// the bm25 read answers it, and a comment's or an ask's created_at. The page orders hits of one
// score by that time and the meaning list rows of one similarity, the newest first; a saved run
// holds no time, so the harness reads it here (Fuse). A message on no issue is left out, as
// search's message arm lists none, and so is an item the copy no longer holds or a deleted document.
// One statement reads every kind, through querier.
func itemFacts(ctx context.Context, querier rowQuerier, items []Item) (facts map[Item]RankedItem, times map[Item]time.Time, err error) {
	ids := map[string][]string{}
	for _, item := range items {
		ids[item.Kind] = append(ids[item.Kind], item.ID)
	}
	found, err := querier.Query(ctx, `
		select '`+KindIssue+`', i.key, i.project_key, i.key, i.updated_at
		from issues i where i.key = any($1::text[])
		union all
		select '`+KindDocument+`', a.id::text, a.project_key, coalesce(a.issue_key, a.project_key), coalesce(i.updated_at, s.written_at)
		from artifacts a
		left join issues i on i.key = a.issue_key
		left join search_items s on s.kind = 'document' and s.id = a.id::text
		where a.id = any($2::uuid[]) and a.kind = 'doc'
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		union all
		select '`+KindComment+`', c.id::text, coalesce(i.project_key, d.project_key, ''), coalesce(c.issue_key, ''), coalesce(i.updated_at, c.created_at)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts d on d.id = c.artifact_id
		where c.id = any($3::uuid[])
		union all
		select '`+KindAsk+`', k.id::text, coalesce(i.project_key, d.project_key, ''), coalesce(k.issue_key, ''), coalesce(i.updated_at, k.created_at)
		from asks k
		left join issues i on i.key = k.issue_key
		left join artifacts d on d.id = coalesce(k.artifact_id, k.block_artifact_id)
		where k.id = any($4::uuid[])
		union all
		select '`+KindMessage+`', m.id::text, i.project_key, m.issue_key, i.updated_at
		from messages m join issues i on i.key = m.issue_key
		where m.id = any($5::uuid[])`,
		ids[KindIssue], ids[KindDocument], ids[KindComment], ids[KindAsk], ids[KindMessage])
	if err != nil {
		return nil, nil, fmt.Errorf("read the items' projects, owners and times: %w", err)
	}
	facts, times = make(map[Item]RankedItem, len(items)), make(map[Item]time.Time, len(items))
	var kind, id, project, owner string
	var at *time.Time
	if _, err := pgx.ForEachRow(found, []any{&kind, &id, &project, &owner, &at}, func() error {
		item := Item{Kind: kind, ID: id}
		facts[item] = RankedItem{Item: item, Project: project, Owner: owner}
		if at != nil {
			times[item] = *at
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the items' projects, owners and times: %w", err)
	}
	return facts, times, nil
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

// keywordRead is what the reads of one query cost the harness (keywordAnswerOf): their wall time,
// and the statements sent through their transaction.
type keywordRead struct {
	took       time.Duration
	statements int
}

// harnessReadBound bounds each read of one query the harness runs on the copy after the head's
// bm25 read: the times and owners of the query's candidates (keywordAnswerOf), and each test of
// the query's conditions on the meaning rows of a list (testConditions). Neither runs within the
// bound a search has, which the bm25 read spends. Each reads a few thousand rows at most, by their
// keys, which took milliseconds in TestHarnessFusionIsTheHeadsFusion's world, so 30 seconds is far
// above what either takes, and a read that stalls ends the run in that time, naming its query.
const harnessReadBound = 30 * time.Second

// keywordAnswerOf is the keyword-only answer line holds for query, read as the caller whose answer
// it is, who sees what viewer names (copyRunViewer), with what the head's bm25 read of the query
// says beside it (KeywordAnswer): the read's body list, the time the head's arms order each hit
// and each candidate by and each one's owner (itemFacts), each candidate's own keyword score, and
// the query's conditions, which testConditions tests on the meaning rows of each list fused with
// the answer. It answers what those reads cost too.
//
// The own scores are the places of the head's keyword lists of the query on database, read once
// for the query by the head's own bm25 read (api.ReadBM25), as the caller, and placed as the head
// places them (keywordScores). The read is the one statement the head's search runs for its
// keyword candidates, so its lists are the ones the answer was fused from wherever database is
// the one the answer was read on. A hit the database holds no time for, or whose score the read's
// places do not give (exactly for a hit of any kind but an issue, and as an upper bound for an
// issue, which the head may lift above its documents), is of another database's answer or another
// caller's, and is refused, before any list is ranked. A query answered with no hit is read as
// well, since its conditions hold its meaning rows all the same.
//
// The read runs under the head's plan settings (api.SearchBM25ReadPlanSettings), made in its
// transaction before it as a search of the present makes them in its opening settings: only that
// plan, the ordered scan of the bm25 index, gives the scores the head's read places by. The times
// and owners are read in one statement in the bm25 read's transaction after it, so they are of the
// snapshot the read is. The read leaves the rest of the transaction what the search's bound left;
// the statement runs under harnessReadBound in its place.
func keywordAnswerOf(ctx context.Context, database *store.Store, viewer model.Viewer, query Query, line RunLine) (KeywordAnswer, keywordRead, error) {
	if line.Standing() == nil {
		return KeywordAnswer{}, keywordRead{}, nil
	}
	named := map[Item]bool{}
	for _, hit := range line.Results {
		if hit.Score != nil && *hit.Score >= OwnKeyLead {
			named[hit.Item()] = true
		}
	}
	began := time.Now()
	begun, err := database.Pool.Begin(ctx)
	if err != nil {
		return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: begin the bm25 read: %w", query.ID, err)
	}
	defer func() { _ = begun.Rollback(context.WithoutCancel(ctx)) }()
	tx := &countingTx{Tx: begun}
	if _, err := tx.Exec(ctx, api.SearchBM25ReadPlanSettings); err != nil {
		return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: the bm25 read's plan settings: %w", query.ID, err)
	}
	read, err := api.ReadBM25(ctx, tx, api.SearchParameters{Text: query.Text, Project: query.Project, Viewer: viewer}, api.SearchStatementBound)
	if err != nil {
		return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: the bm25 read: %w", query.ID, err)
	}
	answer := KeywordAnswer{Hits: line.Results, Owners: map[Item]string{}, Own: map[Item]float64{}, Conditions: read.Conditions}
	candidates := items(line.Results)
	for index, list := range read.Lists {
		item := Item{Kind: read.Kinds[index], ID: read.IDs[index]}
		candidates = append(candidates, item)
		if list == api.SearchListKeyword {
			answer.Body = append(answer.Body, item)
		}
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(harnessReadBound)); err != nil {
		return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: bound the read of the candidates: %w", query.ID, err)
	}
	facts, times, err := itemFacts(ctx, tx, candidates)
	if err != nil {
		return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: %w", query.ID, err)
	}
	answer.UpdatedAt = times
	for item, fact := range facts {
		answer.Owners[item] = fact.Owner
	}
	for _, hit := range line.Results {
		if _, held := answer.UpdatedAt[hit.Item()]; !held {
			return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: the copy holds no %s %s, a hit of the keyword-only answer: the answers are of another copy", query.ID, hit.Kind, hit.ID)
		}
	}
	scores := keywordScores(read, named, answer.UpdatedAt)
	for _, hit := range line.Results {
		item := hit.Item()
		if named[item] {
			continue
		}
		answered := 0.0
		if hit.Score != nil {
			answered = *hit.Score
		}
		score, placed := scores[item]
		if !placed || score > answered+fusionTie || (item.Kind != KindIssue && score < answered-fusionTie) {
			return KeywordAnswer{}, keywordRead{}, fmt.Errorf("query %s: the keyword lists read here score the %s %s %v, and the keyword-only answer scores it %v: the answer is of another database or another caller",
				query.ID, item.Kind, item.ID, score, answered)
		}
	}
	for item, score := range scores {
		if !named[item] {
			answer.Own[item] = score
		}
	}
	return answer, keywordRead{took: time.Since(began), statements: tx.statements}, nil
}

// testConditions tests the conditions of answer's query (KeywordAnswer.Conditions) on the item of
// each of rows they were not yet tested on, by the rule of searchBM25MeaningPage's ranked: a
// meaning row takes a place only where the conditions are empty, or search_items holds its kind
// and id with `search @@ conditions::tsquery`. rows are the meaning rows a fusion can place
// (meaningPlaces), as the head tests its own meaning candidates alone. It notes each item tested
// in answer.Unmet, true where the conditions leave its row out, and answers how many items it
// tested. Each is tested by one read of search_items by its kind and id, all in one statement,
// under harnessReadBound. A query that writes no operator has no conditions, and nothing is read
// for it.
func testConditions(ctx context.Context, database *store.Store, answer *KeywordAnswer, rows []Row) (int, error) {
	if answer.Conditions == "" {
		return 0, nil
	}
	var kinds, ids []string
	for _, row := range rows {
		if _, tested := answer.Unmet[row.Item]; !tested {
			kinds, ids = append(kinds, row.Kind), append(ids, row.ID)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	bounded, cancel := context.WithTimeout(ctx, harnessReadBound)
	defer cancel()
	found, err := database.Pool.Query(bounded, `
		select o.kind, o.id,
		       not exists (select from search_items s where s.kind = o.kind and s.id = o.id and s.search @@ $3::tsquery)
		from unnest($1::text[], $2::text[]) as o (kind, id)`,
		kinds, ids, answer.Conditions)
	if err != nil {
		return 0, fmt.Errorf("test the meaning rows against the query's conditions: %w", err)
	}
	if answer.Unmet == nil {
		answer.Unmet = map[Item]bool{}
	}
	var item Item
	var unmet bool
	if _, err := pgx.ForEachRow(found, []any{&item.Kind, &item.ID, &unmet}, func() error {
		answer.Unmet[item] = unmet
		return nil
	}); err != nil {
		return 0, fmt.Errorf("test the meaning rows against the query's conditions: %w", err)
	}
	return len(ids), nil
}

// keywordScores is each candidate's keyword score as the head's keyword statement of the present
// gives it from read, the bm25 read's lists. Each list's candidates are in the read's order, r the
// negated place (api's searchBM25Top). An issue of named, an issue the query names by key, leaves
// every list and stands in the body list at its place there, or above every other candidate where
// the body list does not hold it (searchBM25Legs, r 0). Each kind's first KindDepth candidates of
// each list stay, the named issues first, then by r, the newest and id (searchBM25QueryBody's
// ranked and legs). A hit's place in a list is then its place among the list's distinct hits by r,
// the newest, kind and id, and it scores 1/(FusionK + place) for each list that holds it
// (searchBM25FusedSQL). times is the time each hit's arm orders it by, which orders only the
// named issues among themselves, every other r being a place of its own.
func keywordScores(read api.SearchBM25Read, named map[Item]bool, times map[Item]time.Time) map[Item]float64 {
	type leg struct {
		Item
		list string
		own  bool
		r    float64
	}
	legs := make([]leg, 0, len(read.Lists)+len(named))
	places, body := map[string]int{}, map[Item]float64{}
	for index, list := range read.Lists {
		item := Item{Kind: read.Kinds[index], ID: read.IDs[index]}
		places[list]++
		r := -float64(places[list])
		if named[item] {
			if list == api.SearchListKeyword {
				body[item] = r
			}
			continue
		}
		legs = append(legs, leg{Item: item, list: list, r: r})
	}
	for item := range named {
		legs = append(legs, leg{Item: item, list: api.SearchListKeyword, own: true, r: body[item]})
	}
	newest := func(a, b leg) int { return times[b.Item].Compare(times[a.Item]) }
	slices.SortFunc(legs, func(a, b leg) int {
		if a.own != b.own {
			if a.own {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.list, b.list), cmp.Compare(a.Kind, b.Kind), cmp.Compare(b.r, a.r), newest(a, b), cmp.Compare(a.ID, b.ID))
	})
	kept := map[[2]string]int{}
	legs = slices.DeleteFunc(legs, func(l leg) bool {
		kept[[2]string{l.list, l.Kind}]++
		return kept[[2]string{l.list, l.Kind}] > KindDepth
	})
	slices.SortFunc(legs, func(a, b leg) int {
		return cmp.Or(cmp.Compare(a.list, b.list), cmp.Compare(b.r, a.r), newest(a, b), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	scores, place := map[Item]float64{}, map[string]int{}
	for _, l := range legs {
		place[l.list]++
		scores[l.Item] += 1 / float64(FusionK+place[l.list])
	}
	return scores
}

// countingTx is a transaction that counts the statements sent through it: what the harness
// reports of its bm25 read.
type countingTx struct {
	pgx.Tx
	statements int
}

func (tx *countingTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	tx.statements++
	return tx.Tx.Exec(ctx, sql, arguments...)
}

func (tx *countingTx) Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	tx.statements++
	return tx.Tx.Query(ctx, sql, arguments...)
}

func (tx *countingTx) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	tx.statements++
	return tx.Tx.QueryRow(ctx, sql, arguments...)
}
