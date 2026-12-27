package api

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects of the filtered fixture: FFAR, most of whose passing rows lie past the rows a first
// graph search reaches; FNEAR, whose passing rows are the nearest of each of its slices; and FHIDE,
// private to alice, whose rows lie nearest of all and which the fixture's reader may not read.
const (
	filteredFar    = "FFAR"
	filteredNear   = "FNEAR"
	filteredHidden = "FHIDE"
)

// filteredQuery is no word of any fixture row, so a search of it answers the meaning list alone.
// Every passing row is bob's, on its project's issue in status backlog, and written after
// filteredSince; every failing row is alice's, on its project's issue in triage, and written at
// filteredOld, so each filter of filteredFilters passes the same rows.
const (
	filteredQuery  = "zephyrquill"
	filteredAuthor = "bob"
	filteredStatus = "backlog"
)

var (
	filteredOld   = time.Date(2000, 6, 1, 0, 0, 0, 0, time.UTC)
	filteredSince = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	filteredUntil = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// filteredDepth is each kind's L and one-project depth in the fixture's searches, and so a walk's
// hnsw.ef_search; filteredMergeDepth is each kind's D, past every row a search of FFAR and FNEAR
// hands up, so its merge keeps them all.
const (
	filteredDepth      = 4
	filteredMergeDepth = 40
)

// The distances of the fixture's rows from the query's bits. FFAR and FNEAR each hold a row at
// every distance from 1 to filteredNearRows, more rows than a graph's neighbor list of 32 holds,
// and FFAR's far passing rows start at filteredFarFrom, so a first graph search from the query
// visits rows near it and none of the far ones (checkFilteredFirstSearch). FFAR's deleted passing
// rows lie further still, from filteredGoneFrom.
const (
	filteredNearRows = 48
	filteredFarFrom  = 200
	filteredGoneFrom = 300
)

// filteredDeleted is how many deleted passing rows of each kind FFAR holds: soft-deleted comments,
// and documents with an artifact_deletions mark, each of which keeps its search_items row.
// filteredAmpleRows is an R no pass of the fixture reaches.
const (
	filteredDeleted   = 24
	filteredAmpleRows = 1 << 20
)

// filteredReader reads FFAR and FNEAR, and not FHIDE.
var filteredReader = model.Viewer{Person: filteredAuthor, Open: true, AnyPrivate: true, Sees: []string{filteredFar, filteredNear}}

// filteredKinds are the two kinds whose slices take the count pass, by their search kind's name,
// which is their graph kind's key too.
var filteredKinds = []string{"document", "comment"}

// filteredRole is how a seeded row stands to the filters: passing, failing, or hidden (alice's, on
// FHIDE's backlog issue, written after filteredSince).
type filteredRole int

const (
	filteredPassing filteredRole = iota
	filteredFailing
	filteredHiddenRole
)

// filteredSeed is one row the fixture writes of each kind: its project, its bits' Hamming distance
// from the query's, its full vector's similarity to the query in thousandths, its role, and whether
// it is deleted.
type filteredSeed struct {
	project    string
	hamming    int
	similarity int
	role       filteredRole
	deleted    bool
}

// filteredSeeds is the fixture's rows of each kind, nearest first within each project, so each
// graph's build inserts its far rows after its near ones. FFAR passes h02, h07 and h08, which a
// first graph search reaches, h07 and h08 past the depth nearest rows, and the far h200 to h203:
// a code read at the fixture's depth keeps h200 alone of those, and h203, the most similar, would
// rank first in a read that kept more. FNEAR passes its three nearest rows. Every other near row
// fails. FHIDE's rows are the nearest and most similar of all.
func filteredSeeds() []filteredSeed {
	nearPassing := map[string]map[int]int{
		filteredFar:  {2: 800, 7: 860, 8: 840},
		filteredNear: {1: 830, 2: 810, 3: 850},
	}
	var seeds []filteredSeed
	for _, project := range []string{filteredFar, filteredNear} {
		for hamming := 1; hamming <= filteredNearRows; hamming++ {
			if similarity, passes := nearPassing[project][hamming]; passes {
				seeds = append(seeds, filteredSeed{project, hamming, similarity, filteredPassing, false})
				continue
			}
			seeds = append(seeds, filteredSeed{project, hamming, 600, filteredFailing, false})
		}
	}
	for at, similarity := range []int{820, 780, 760, 900} {
		seeds = append(seeds, filteredSeed{filteredFar, filteredFarFrom + at, similarity, filteredPassing, false})
	}
	for hamming, similarity := range []int{950, 940, 930} {
		seeds = append(seeds, filteredSeed{filteredHidden, hamming + 1, similarity, filteredHiddenRole, false})
	}
	for at := range filteredDeleted {
		seeds = append(seeds, filteredSeed{filteredFar, filteredGoneFrom + at, 970, filteredPassing, true})
	}
	return seeds
}

// filteredMarker is the token in a fixture row's text that names its vector (filteredVector).
func filteredMarker(hamming, similarity int) string {
	return fmt.Sprintf("qvx%02ds%03d", hamming, similarity)
}

var filteredMarkerPattern = regexp.MustCompile(`qvx(\d+)s(\d+)`)

// filteredMarkerOf is the distance and similarity text's marker names, and false where it holds none.
func filteredMarkerOf(text string) (int, float64, bool) {
	match := filteredMarkerPattern.FindStringSubmatch(text)
	if match == nil {
		return 0, 0, false
	}
	hamming, _ := strconv.Atoi(match[1])
	similarity, _ := strconv.Atoi(match[2])
	return hamming, float64(similarity) / 1000, true
}

// filteredDocumentName and filteredDocumentText are a fixture document's name and markdown: one
// paragraph, so the document has one window.
func filteredDocumentName(project string, hamming, similarity int) string {
	return "fdoc-" + strings.ToLower(project) + "-" + filteredMarker(hamming, similarity) + ".md"
}

func filteredDocumentText(hamming, similarity int) string {
	return "Filtered note " + filteredMarker(hamming, similarity) + ".\n"
}

func filteredCommentText(hamming, similarity int) string {
	return "Filtered remark " + filteredMarker(hamming, similarity) + "."
}

// filteredBit is the value of each coded place of a fixture vector past its first: above zero, so
// the place is a one in the bits, and small enough that the vector stays a unit one at every
// distance the fixture writes.
const filteredBit = 0.01

// filteredVector is the vector whose bits differ from the query's (queryVector's are its first
// place alone) in hamming places and whose full vector's cosine similarity to the query is
// similarity. The coded places of two vectors nest, so their bits differ by the difference of
// their distances and each slice's rows lie on one line of its graph. The last place, past the
// bits, makes the vector a unit one.
func filteredVector(hamming int, similarity float64) []float32 {
	vector := make([]float32, embed.Dimension)
	vector[0] = float32(similarity)
	for at := 2; at < 2+hamming; at++ {
		vector[at] = filteredBit
	}
	vector[embed.Dimension-1] = float32(math.Sqrt(1 - similarity*similarity - float64(hamming)*filteredBit*filteredBit))
	return vector
}

// filteredEmbedder embeds every query as queryVector and every text that holds a marker by
// filteredVector; any other text, such as an issue's, by defaultVector. It holds no state.
type filteredEmbedder struct{}

func (filteredEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		hamming, similarity, marked := filteredMarkerOf(text)
		switch {
		case inputType == embed.InputQuery:
			out[index] = queryVector()
		case marked:
			out[index] = filteredVector(hamming, similarity)
		default:
			out[index] = defaultVector()
		}
	}
	return out, nil
}

func (filteredEmbedder) Identity() string     { return embed.BedrockModel }
func (filteredEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

// filteredServerOptions is a server of the filtered fixture: walkTwinServerOptions, every slice of
// more than one copy a dependent one, with filteredEmbedder.
func filteredServerOptions(t testing.TB, database *store.Store) testServerOptions {
	t.Helper()
	options := walkTwinServerOptions(t, database, nil)
	options.embedder = filteredEmbedder{}
	return options
}

// filteredBaseFilled is the template every filtered fixture clones: filteredSeeds' rows of each
// kind, each comment and document with one window, every window embedded, search_items drained,
// and every project's partition with its graphs built and recorded warm.
func filteredBaseFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, filteredBaseUsers)
	return storetest.Filled{
		Key: "filtered document and comment slices: far and near passing rows, failing rows, deleted passing rows and a hidden project",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := filteredServerOptions(t, database)
			options.searchItemsWorkerRuns = false
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer stop()
			if err := writeFilteredBase(t, handler, database, deps, served); err != nil {
				return err
			}
			t.Logf("wrote the filtered template in %v", time.Since(started).Round(time.Millisecond))
			return nil
		},
	}
}

func writeFilteredBase(t testing.TB, handler http.Handler, database *store.Store, deps Deps, served *server) error {
	t.Helper()
	ctx := context.Background()
	type thread struct{ triage, backlog string }
	threads := map[string]thread{}
	for _, project := range []string{filteredFar, filteredNear, filteredHidden} {
		triage := createInteractionIssue(t, handler, project, "Filtered triage thread of "+project, "").Key
		backlog := createSearchIssue(t, handler, project, "Filtered backlog thread of "+project, "")
		setIssueStatus(t, handler, backlog, filteredStatus)
		threads[project] = thread{triage: triage, backlog: backlog}
	}
	makeProjectPrivate(t, database, deps, filteredHidden)
	seedMember(t, database, deps, filteredAuthor, "full", "")
	var failingComments, failingDocuments, deletedComments, deletedDocuments, live []string
	distances := map[string]int{}
	for _, seed := range filteredSeeds() {
		issue, login := threads[seed.project].backlog, filteredAuthor
		switch seed.role {
		case filteredFailing:
			issue, login = threads[seed.project].triage, "alice"
		case filteredHiddenRole:
			login = "alice"
		}
		comment := searchComment(t, handler, issue, login, filteredCommentText(seed.hamming, seed.similarity))
		document := filteredUpload(t, handler, issue, login, filteredDocumentName(seed.project, seed.hamming, seed.similarity),
			filteredDocumentText(seed.hamming, seed.similarity))
		switch {
		case seed.deleted:
			deletedComments, deletedDocuments = append(deletedComments, comment), append(deletedDocuments, document)
		case seed.role == filteredFailing:
			failingComments, failingDocuments = append(failingComments, comment), append(failingDocuments, document)
		}
		if !seed.deleted {
			live = append(live, comment, document)
			distances[comment], distances[document] = seed.hamming, seed.hamming
		}
	}
	awaitBackgroundWrites(t, served)
	windowOwedOwners(t, deps)
	processAllPending(t, database, filteredEmbedder{})
	for _, comment := range deletedComments {
		asOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, filteredAuthor)
	}
	for _, document := range deletedDocuments {
		markDeleted(t, database, document, 1)
	}
	// edited_at in the set list queues each comment for the search_items worker, which then reads
	// its written time again; a document_search update queues its document.
	seedExec(t, database, "the failing comments written long ago",
		`update comments set created_at = $2, edited_at = null where id = any($1::uuid[])`, failingComments, filteredOld)
	seedExec(t, database, "the failing documents written long ago",
		`update document_search set created_at = $2 where artifact_id = any($1::uuid[])`, failingDocuments, filteredOld)
	awaitBackgroundWrites(t, served)
	windowOwedOwners(t, deps)
	processAllPending(t, database, filteredEmbedder{})
	drainSearchItems(t, ctx, database)
	recordEmbeddingProjectKeyFill(t, database, true)
	buildWalkTwinGraphs(t, database, filteredFar, filteredNear, filteredHidden)
	if err := checkFilteredFirstSearch(ctx, database, distances, []string{filteredFar, filteredNear}, []int{filteredDepth, filteredDepth + 1}); err != nil {
		return err
	}
	markMeaningVectorGraphsResident(t, database)
	seeded := slices.Concat(live, deletedComments, deletedDocuments)
	return checkFilteredBase(ctx, database, live, seeded)
}

// filteredUpload uploads markdown as login's document name on issue, and answers its id.
func filteredUpload(t testing.TB, handler http.Handler, issue, login, name, markdown string) string {
	t.Helper()
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": name}, name,
		"text/markdown", []byte(markdown), login)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s as %s: status=%d body=%s", name, login, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact.ID
}

// filteredPartition is project's partition of meaning_vectors.
func filteredPartition(project string) string {
	return "meaning_vectors_p_" + strings.ToLower(project)
}

// filteredReach is the distance up to which a first graph search from the query must visit every
// row of FFAR's and FNEAR's slices: FFAR's furthest near passing row's.
const filteredReach = 8

// checkFilteredFirstSearch rebuilds each graph of projects' document and comment slices until a
// first graph search from the query, at each of depths, visits every row up to filteredReach and
// no row from filteredFarFrom on, distances naming each row's distance by its owner, and answers
// why where ten builds never do: a build or an insert draws each row's level at random, and a
// first search that starts among the far rows visits them.
func checkFilteredFirstSearch(ctx context.Context, database *store.Store, distances map[string]int, projects []string, depths []int) error {
	reaches := func(project, kind string) (string, error) {
		for _, depth := range depths {
			visited, err := filteredFirstSearch(ctx, database, project, kind, depth)
			if err != nil {
				return "", fmt.Errorf("read the first search of %s's %s graph: %w", project, kind, err)
			}
			near, far := 0, 0
			seen := make([]int, len(visited))
			for index, owner := range visited {
				seen[index] = distances[owner]
				switch hamming := distances[owner]; {
				case hamming >= filteredFarFrom:
					far++
				case hamming >= 1 && hamming <= filteredReach:
					near++
				}
			}
			if near != filteredReach || far != 0 {
				return fmt.Sprintf("at depth %d visits %d of its %d nearest rows and %d far rows, the rows at distances %v",
					depth, near, filteredReach, far, seen), nil
			}
		}
		return "", nil
	}
	for _, project := range projects {
		for _, kind := range filteredKinds {
			for builds := 1; ; builds++ {
				short, err := reaches(project, kind)
				if err != nil {
					return err
				}
				if short == "" {
					break
				}
				if builds == 10 {
					return fmt.Errorf("%s's %s graph, built %d times, has a first search that %s", project, kind, builds, short)
				}
				if _, err := database.Pool.Exec(ctx, "reindex index public."+store.MeaningGraphName(filteredPartition(project), kind)); err != nil {
					return fmt.Errorf("rebuild %s's %s graph: %w", project, kind, err)
				}
			}
		}
	}
	return nil
}

// distances is each live row's distance by its owner's id, as checkFilteredFirstSearch reads it.
func (w *filteredWorld) distances() map[string]int {
	distances := make(map[string]int, len(w.rows))
	for _, row := range w.rows {
		distances[row.id] = row.hamming
	}
	return distances
}

// filteredFirstSearch is every row of project's slice of kind that a walk's first graph search
// from the query visits at depth: with no filter and hnsw.max_scan_tuples 1, the scan hands up the
// rows its first search kept and then each it visited and passed over.
func filteredFirstSearch(ctx context.Context, database *store.Store, project, kind string, depth int) ([]string, error) {
	graph, _ := store.MeaningGraphKindOf(kind)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{
		"set local hnsw.ef_search = " + strconv.Itoa(depth), "set local hnsw.iterative_scan = relaxed_order",
		"set local hnsw.max_scan_tuples = 1", "set local enable_seqscan = off", "set local enable_sort = off",
	} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `select owner_id from public.`+filteredPartition(project)+`
		where kind = $1 order by `+graph.Column+` <~> $2::bit(1024) limit 1000`, graph.VectorKind, "1"+strings.Repeat("0", 1023))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// checkFilteredBase answers why the template is not the fixture its tests count on, or nil: each
// live seeded row has exactly one window with a code, no other owner has a document or comment
// window with one, every seeded row deleted or not has its search_items row, and each row's written
// time there is its live one.
func checkFilteredBase(ctx context.Context, database *store.Store, live, seeded []string) error {
	rows, err := database.Pool.Query(ctx, `select v.owner_id, count(*)::int from meaning_vectors v
		where v.kind in ('document_block', 'comment_block') and coalesce(v.document_bits, v.comment_bits) is not null
		group by v.owner_id`)
	if err != nil {
		return fmt.Errorf("read the fixture's coded windows: %w", err)
	}
	windows := map[string]int{}
	var owner string
	var count int
	for rows.Next() {
		if err := rows.Scan(&owner, &count); err != nil {
			rows.Close()
			return err
		}
		windows[owner] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range live {
		if windows[id] != 1 {
			return fmt.Errorf("the fixture's row %s has %d coded windows, want 1", id, windows[id])
		}
	}
	for id, count := range windows {
		if !slices.Contains(seeded, id) {
			return fmt.Errorf("the fixture holds %d coded windows of %s, a row it did not seed", count, id)
		}
	}
	var held, stale int
	if err := database.Pool.QueryRow(ctx, `select count(*)::int,
		       count(*) filter (where s.written_at is distinct from coalesce(c.edited_at, c.created_at, d.created_at))::int
		  from search_items s
		  left join comments c on s.kind = 'comment' and c.id::text = s.id
		  left join document_search d on s.kind = 'document' and d.artifact_id::text = s.id
		 where s.id = any($1)`, seeded).Scan(&held, &stale); err != nil {
		return fmt.Errorf("read the fixture's search_items rows: %w", err)
	}
	if held != len(seeded) || stale != 0 {
		return fmt.Errorf("search_items holds %d of the fixture's %d rows, %d with a written time other than the row's", held, len(seeded), stale)
	}
	return nil
}

// filteredRow is one live row of the fixture as a search reads it: its owner's id, project and
// kind, a document's name, the marker its text holds, its bits' distance and full vector's
// similarity, and what each filter reads of it: its author, its issue's status and its written
// time.
type filteredRow struct {
	id, project, kind, name, marker string
	hamming                         int
	similarity                      float64
	author, status                  string
	written                         time.Time
}

func (row filteredRow) label() string {
	return fmt.Sprintf("%s %s h%02d", row.project, row.kind, row.hamming)
}

// filteredFilter is one filter of a filtered search: what it sets, and which rows it passes.
type filteredFilter struct {
	name   string
	set    func(*searchParameters)
	passes func(filteredRow) bool
}

// filteredFilters are the searches' filters: status, author and written time, the last also as a
// date window, whose end is part of the written-time filter.
var filteredFilters = []filteredFilter{
	{
		name:   "status",
		set:    func(p *searchParameters) { p.status = filteredStatus },
		passes: func(row filteredRow) bool { return row.status == filteredStatus },
	},
	{
		name:   "author",
		set:    func(p *searchParameters) { p.author = filteredAuthor },
		passes: func(row filteredRow) bool { return row.author == filteredAuthor },
	},
	{
		name: "updated_since",
		set: func(p *searchParameters) {
			since := filteredSince
			p.since = &since
		},
		passes: func(row filteredRow) bool { return !row.written.Before(filteredSince) },
	},
	{
		name: "a date window",
		set: func(p *searchParameters) {
			since, until := filteredSince, filteredUntil
			p.since, p.until = &since, &until
		},
		passes: func(row filteredRow) bool {
			return !row.written.Before(filteredSince) && row.written.Before(filteredUntil)
		},
	},
}

// filteredWrittenFilters are filteredFilters' written-time forms.
var filteredWrittenFilters = filteredFilters[2:]

// filteredUnfiltered is a search with no filter, whose slices take no count pass and no place.
var filteredUnfiltered = filteredFilter{
	name:   "no filter",
	set:    func(*searchParameters) {},
	passes: func(filteredRow) bool { return true },
}

// filteredWorld is a clone of the filtered template with one server over it: every slice of more
// than one copy a dependent one, each kind's depth (L and one-project depth) world.depth and its D
// filteredMergeDepth, the search's bound and each kind's allowance the test binary's time left, R
// and T as each search sets them, its filtered work's events recorded, and a fake clock that only
// a test moves.
type filteredWorld struct {
	database *store.Store
	handler  http.Handler
	deps     Deps
	served   *server
	registry *metrics.Registry
	clock    *clocktest.Fake
	rows     []filteredRow

	mu       sync.Mutex
	depth    int
	exact    int64
	passRows int64
	events   []meaningFilteredEvent
	searches int
}

func newFilteredWorld(t *testing.T) *filteredWorld {
	t.Helper()
	database := storetest.OpenFilled(t, filteredBaseFilled(t))
	// The residency record is in unlogged tables, which a clone starts empty.
	markMeaningVectorGraphsResident(t, database)
	w := &filteredWorld{database: database, registry: metrics.New(), clock: clocktest.New(time.Now()), depth: filteredDepth}
	options := filteredServerOptions(t, database)
	options.metrics, options.clock = w.registry, w.clock
	w.handler, _, w.deps, w.served = newRegisteredTestServer(t, options)
	bound := sharedWaitBound(t)
	w.served.searchBound = bound
	w.served.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		w.mu.Lock()
		defer w.mu.Unlock()
		kind.L, kind.OneProjectDepth, kind.D = w.depth, w.depth, filteredMergeDepth
		return kind
	}
	w.served.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
		w.mu.Lock()
		defer w.mu.Unlock()
		budget.allowance, budget.passRows, budget.exactWindows = bound, w.passRows, w.exact
		return budget
	}
	w.served.meaningFilteredSeen = func(event meaningFilteredEvent) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.events = append(w.events, event)
	}
	w.readRows(t)
	return w
}

// readRows reads the fixture's live rows as they stand now.
func (w *filteredWorld) readRows(t *testing.T) {
	t.Helper()
	rows, err := w.database.Pool.Query(t.Context(), `
		select c.id::text, i.project_key, 'comment', '', c.body, coalesce(c.author ->> 'id', ''), i.status,
		       coalesce(c.edited_at, c.created_at)
		  from comments c join issues i on i.key = c.issue_key
		 where c.deleted_at is null and c.body like '%qvx%'
		union all
		select a.id::text, a.project_key, 'document', a.name, a.name, coalesce(a.created_by ->> 'id', ''), i.status, ds.created_at
		  from artifacts a
		  join issues i on i.key = a.issue_key
		  join document_search ds on ds.artifact_id = a.id
		 where a.kind = 'doc' and a.name like 'fdoc-%'
		   and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)`)
	if err != nil {
		t.Fatalf("read the fixture's rows: %v", err)
	}
	defer rows.Close()
	w.rows = nil
	for rows.Next() {
		var row filteredRow
		var marked string
		if err := rows.Scan(&row.id, &row.project, &row.kind, &row.name, &marked, &row.author, &row.status, &row.written); err != nil {
			t.Fatalf("scan a fixture row: %v", err)
		}
		var ok bool
		if row.hamming, row.similarity, ok = filteredMarkerOf(marked); !ok {
			t.Fatalf("the fixture's %s %s holds no marker: %q", row.kind, row.id, marked)
		}
		row.marker = filteredMarkerPattern.FindString(marked)
		w.rows = append(w.rows, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the fixture's rows: %v", err)
	}
}

// row is the live row of kind in project at distance hamming.
func (w *filteredWorld) row(t *testing.T, kind, project string, hamming int) filteredRow {
	t.Helper()
	at := slices.IndexFunc(w.rows, func(row filteredRow) bool {
		return row.kind == kind && row.project == project && row.hamming == hamming
	})
	if at < 0 {
		t.Fatalf("the fixture holds no live %s of %s at distance %d", kind, project, hamming)
	}
	return w.rows[at]
}

// issue is project's issue in status.
func (w *filteredWorld) issue(t *testing.T, project, status string) string {
	t.Helper()
	var key string
	if err := w.database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1 and status = $2 and title like 'Filtered %'`,
		project, status).Scan(&key); err != nil {
		t.Fatalf("find %s's %s issue: %v", project, status, err)
	}
	return key
}

// settle brings the windows and their vectors up to date with every write so far, and leaves
// search_items as the worker last left it.
func (w *filteredWorld) settle(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, filteredEmbedder{})
}

// filteredProjects is the projects a search of project reads: project, or for every project ("")
// the two the reader reads.
func filteredProjects(project string) []string {
	if project == "" {
		return []string{filteredFar, filteredNear}
	}
	return []string{project}
}

func filteredScope(project string) string {
	if project == "" {
		return "every project"
	}
	return project
}

// slice is project's live rows of kind, nearest the query's bits first.
func (w *filteredWorld) slice(kind, project string) []filteredRow {
	var rows []filteredRow
	for _, row := range w.rows {
		if row.kind == kind && row.project == project {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b filteredRow) int { return cmp.Compare(a.hamming, b.hamming) })
	return rows
}

// passing is project's live rows of kind that filter passes, nearest first; each has one window,
// so their number is the slice's count.
func (w *filteredWorld) passing(kind, project string, filter filteredFilter) []filteredRow {
	return slices.DeleteFunc(w.slice(kind, project), func(row filteredRow) bool { return !filter.passes(row) })
}

func (w *filteredWorld) count(kind, project string, filter filteredFilter) int64 {
	return int64(len(w.passing(kind, project, filter)))
}

// code is what a code read of project's slice hands up: the depth of its passing rows nearest the
// query's bits.
func (w *filteredWorld) code(kind, project string, filter filteredFilter) []filteredRow {
	rows := w.passing(kind, project, filter)
	return rows[:min(len(rows), w.depth)]
}

// walk is what a walk of project's slice hands up at hnsw.max_scan_tuples 1: its first graph search
// visits the near rows and no far one (checkFilteredFirstSearch), and at that setting the scan hands
// up every row it visited, so the walk keeps the near rows filter passes, up to its depth.
func (w *filteredWorld) walk(kind, project string, filter filteredFilter) []filteredRow {
	reached := slices.DeleteFunc(w.passing(kind, project, filter), func(row filteredRow) bool { return row.hamming >= filteredFarFrom })
	return reached[:min(len(reached), w.depth)]
}

// answer is the meaning list a search of project answers from the rows its slices handed up: the
// merge keeps its depth of them nearest the query's bits, and the candidate statement ranks those
// by the full vector's similarity.
func (w *filteredWorld) answer(project string, handed ...[]filteredRow) []string {
	rows := slices.Concat(handed...)
	slices.SortFunc(rows, func(a, b filteredRow) int {
		return cmp.Or(cmp.Compare(a.hamming, b.hamming), cmp.Compare(a.project, b.project))
	})
	depth := filteredMergeDepth
	if project != "" {
		depth = w.depth
	}
	rows = rows[:min(len(rows), depth)]
	slices.SortFunc(rows, func(a, b filteredRow) int { return cmp.Compare(b.similarity, a.similarity) })
	labels := make([]string, len(rows))
	for index, row := range rows {
		labels[index] = row.label()
	}
	return labels
}

// exactCodeAnswer is the answer of a search of project whose every slice is read by its codes.
func (w *filteredWorld) exactCodeAnswer(kind, project string, filter filteredFilter) []string {
	var handed [][]filteredRow
	for _, read := range filteredProjects(project) {
		handed = append(handed, w.code(kind, read, filter))
	}
	return w.answer(project, handed...)
}

// walkAnswer is the answer of a search of project whose every slice is walked.
func (w *filteredWorld) walkAnswer(kind, project string, filter filteredFilter) []string {
	var handed [][]filteredRow
	for _, read := range filteredProjects(project) {
		handed = append(handed, w.walk(kind, read, filter))
	}
	return w.answer(project, handed...)
}

// countedAnswer is the answer of a search of project whose complete pass chose each slice's path by
// its count against exact: a code read at or below it, a walk above it.
func (w *filteredWorld) countedAnswer(kind, project string, filter filteredFilter, exact int64) []string {
	var handed [][]filteredRow
	for _, read := range filteredProjects(project) {
		if w.count(kind, read, filter) <= exact {
			handed = append(handed, w.code(kind, read, filter))
			continue
		}
		handed = append(handed, w.walk(kind, read, filter))
	}
	return w.answer(project, handed...)
}

// filteredSearchOf is one filtered search of a fixture: of kind, or of both kinds as
// "document+comment", with filter, of project ("" for every project the reader reads), with T
// exact and R rows (0 for filteredAmpleRows), as reader (nil for filteredReader).
type filteredSearchOf struct {
	kind    string
	filter  filteredFilter
	project string
	exact   int64
	rows    int64
	reader  *model.Viewer
}

type filteredRan struct {
	answer displaymodel.SearchResponse
	err    error
}

// filteredResult is a filtered search as its caller reads it: its answer or error, the answer's
// rows by fixture label, its record through /api/v2/search-records, the degraded counter before it,
// and its passes' end events.
type filteredResult struct {
	filteredRan
	what   string
	named  []string
	record searchRecordRead
	before map[string]int64
	passes []meaningFilteredEvent
}

// filteredRunning is a filtered search made ready (prepare) or started (launch): what it is, its
// parameters, the degraded counter as it was made, and the channel its answer arrives on.
type filteredRunning struct {
	what       string
	parameters searchParameters
	before     map[string]int64
	answered   chan filteredRan
}

// search runs of through runSearch.
func (w *filteredWorld) search(t *testing.T, of filteredSearchOf) filteredResult {
	t.Helper()
	return w.searchHeld(t, of, nil)
}

// searchHeld is search with hold, where not nil, made before the search starts and given the
// channel its answer arrives on: its drive runs while the search runs, and its finish once it has
// answered (holdDegradedGraphSwap).
func (w *filteredWorld) searchHeld(t *testing.T, of filteredSearchOf, hold func(answered <-chan filteredRan) (drive, finish func())) filteredResult {
	t.Helper()
	running := w.prepare(t, of)
	var drive, finish func()
	if hold != nil {
		drive, finish = hold(running.answered)
	}
	w.launch(t.Context(), running)
	if drive != nil {
		drive()
	}
	ran := testwait.Receive(t, "the filtered search's answer", running.answered)
	if finish != nil {
		finish()
	}
	return w.result(t, running, ran)
}

// prepare makes of ready to run, the world's T and R its own and the world's events its own from
// now: searches that run at once share them.
func (w *filteredWorld) prepare(t *testing.T, of filteredSearchOf) *filteredRunning {
	t.Helper()
	w.mu.Lock()
	w.searches++
	w.exact, w.passRows, w.events = of.exact, cmp.Or(of.rows, filteredAmpleRows), nil
	searches := w.searches
	w.mu.Unlock()
	kinds, known := parseSearchKinds(strings.Split(of.kind, "+"))
	if !known {
		t.Fatalf("no search kind %q", of.kind)
	}
	reader := filteredReader
	if of.reader != nil {
		reader = *of.reader
	}
	parameters := searchParameters{text: fmt.Sprintf("%s fqrun%d", filteredQuery, searches), project: of.project, kinds: kinds,
		limit: searchMaxLimit, viewer: reader, who: model.Actor{Kind: "user", ID: filteredAuthor}, clock: w.clock}
	of.filter.set(&parameters)
	return &filteredRunning{
		what:       fmt.Sprintf("a %s search of %s with %s, T %d and R %d", of.kind, filteredScope(of.project), of.filter.name, of.exact, cmp.Or(of.rows, filteredAmpleRows)),
		parameters: parameters, before: searchDegradedCounts(t, w.registry), answered: make(chan filteredRan, 1),
	}
}

// launch runs running's search through runSearch on ctx, on a goroutine of its own, as the
// search's reader.
func (w *filteredWorld) launch(ctx context.Context, running *filteredRunning) {
	ctx = withHeldViewer(ctx, running.parameters.viewer)
	go func() {
		answer, err := w.served.runSearch(ctx, directSearchOrigin(), running.parameters)
		running.answered <- filteredRan{answer, err}
	}()
}

// result reads running's search once ran, its answer, has arrived. It waits for the server's
// detached work, the records among it, so no search may be starting while it reads.
func (w *filteredWorld) result(t *testing.T, running *filteredRunning, ran filteredRan) filteredResult {
	t.Helper()
	got := filteredResult{filteredRan: ran, what: running.what, before: running.before}
	w.served.detached.Wait()
	w.mu.Lock()
	for _, event := range w.events {
		if event.path == meaningFilteredPass && !event.started {
			got.passes = append(got.passes, event)
		}
	}
	w.mu.Unlock()
	for _, result := range got.answer.Results {
		got.named = append(got.named, w.label(result))
	}
	if got.err == nil {
		stored := oneSearchRecord(t, w.database, "words = $1", running.parameters.text)
		got.record = searchRecordThroughAPI(t, w.handler, stored.ID)
	}
	return got
}

func (w *filteredWorld) label(result displaymodel.SearchResult) string {
	at := slices.IndexFunc(w.rows, func(row filteredRow) bool { return row.kind == result.Kind && row.id == result.ID })
	if at < 0 {
		return fmt.Sprintf("%s %s, no live fixture row", result.Kind, result.ID)
	}
	return w.rows[at].label()
}

// requireAnswer fails t unless got answered want, in order, marked meaning_partial with cause where
// cause is not "" and unmarked otherwise: in the answer's degraded field, in its record read through
// /api/v2/search-records, and in the degraded counter's change.
func (w *filteredWorld) requireAnswer(t *testing.T, got filteredResult, want []string, cause string) {
	t.Helper()
	if got.err != nil {
		t.Fatalf("%s failed: %v", got.what, got.err)
	}
	reason, rise := "", int64(0)
	if cause != "" {
		reason, rise = contracts.SearchDegradedMeaningPartial, 1
	}
	if !slices.Equal(got.named, want) {
		t.Errorf("%s answered\n  %v\nwant\n  %v", got.what, got.named, want)
	}
	if got.answer.Degraded != reason {
		t.Errorf("%s answered degraded %q, want %q", got.what, got.answer.Degraded, reason)
	}
	if deref(got.record.Degraded) != reason || deref(got.record.DegradedCause) != cause || got.record.Status != searchOutcomeOK {
		t.Errorf("%s's record holds degraded %q, cause %q and status %q, want %q, %q and ok", got.what,
			deref(got.record.Degraded), deref(got.record.DegradedCause), got.record.Status, reason, cause)
	}
	requireSearchDegradedCountChange(t, w.registry, got.before, reason, cause, rise)
}

// requireFilteredPass fails t unless got's pass of kind ended once with outcome, as its end event
// and its record's filtered_pass step name it.
func requireFilteredPass(t *testing.T, got filteredResult, kind string, outcome meaningFilteredOutcome) {
	t.Helper()
	var ended []meaningFilteredOutcome
	for _, event := range got.passes {
		if event.graph == kind {
			ended = append(ended, event.outcome)
		}
	}
	var recorded []string
	for _, step := range got.record.Steps {
		if step.Name == searchStepFilteredPass && step.Path == kind {
			recorded = append(recorded, step.Outcome)
		}
	}
	if !slices.Equal(ended, []meaningFilteredOutcome{outcome}) || !slices.Equal(recorded, []string{outcome.String()}) {
		t.Errorf("%s's %s pass ended %v and its record holds the steps %v, want one end %s", got.what, kind, ended, recorded, outcome)
	}
}

// requireFilteredDifference fails t where two searches of one slice answered alike: a path is
// proved only by a difference the test forced.
func requireFilteredDifference(t *testing.T, a, b filteredResult) {
	t.Helper()
	if slices.Equal(a.named, b.named) && a.answer.Degraded == b.answer.Degraded {
		t.Errorf("%s and %s answered alike, %v marked %q, so neither proves its path", a.what, b.what, a.named, a.answer.Degraded)
	}
}

// eachFiltered runs check as a subtest for each kind, each of filters and each of projects ("" for
// every project the reader reads), one after the other on one world.
func eachFiltered(t *testing.T, filters []filteredFilter, projects []string, check func(t *testing.T, kind string, filter filteredFilter, project string)) {
	t.Helper()
	for _, kind := range filteredKinds {
		for _, filter := range filters {
			for _, project := range projects {
				t.Run(fmt.Sprintf("%s, %s, %s", kind, filter.name, filteredScope(project)), func(t *testing.T) {
					check(t, kind, filter, project)
				})
			}
		}
	}
}

// awaitFilteredSleep waits until a backend of database's own database runs a barrier's pg_sleep.
func awaitFilteredSleep(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "a barrier's pg_sleep to run", func() (int, bool) {
		var sleeping int
		if err := database.Pool.QueryRow(t.Context(), `select count(*)::int from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and state = 'active' and query like 'select pg_sleep(%'`).Scan(&sleeping); err != nil {
			t.Fatalf("read the sleeping backends: %v", err)
		}
		return sleeping, sleeping > 0
	})
}
