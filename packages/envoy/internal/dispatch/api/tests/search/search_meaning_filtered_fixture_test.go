//go:build testhooks

package search_test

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
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	filteredFar    = "FFAR"
	filteredNear   = "FNEAR"
	filteredHidden = "FHIDE"
)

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

const (
	filteredDepth      = 4
	filteredMergeDepth = 40
)

const (
	filteredNearRows = 48
	filteredFarFrom  = 200
	filteredGoneFrom = 300
)

const (
	filteredDeleted   = 24
	filteredAmpleRows = 1 << 20
)

var filteredReader = model.Viewer{Person: filteredAuthor, Open: true, AnyPrivate: true, Sees: []string{filteredFar, filteredNear}}

var filteredKinds = []string{"document", "comment"}

type filteredRole int

const (
	filteredPassing filteredRole = iota
	filteredFailing
	filteredHiddenRole
)

type filteredSeed struct {
	project    string
	hamming    int
	similarity int
	role       filteredRole
	deleted    bool
}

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

func filteredMarker(hamming, similarity int) string {
	return fmt.Sprintf("qvx%02ds%03d", hamming, similarity)
}

var filteredMarkerPattern = regexp.MustCompile(`qvx(\d+)s(\d+)`)

func filteredMarkerOf(text string) (int, float64, bool) {
	match := filteredMarkerPattern.FindStringSubmatch(text)
	if match == nil {
		return 0, 0, false
	}
	hamming, _ := strconv.Atoi(match[1])
	similarity, _ := strconv.Atoi(match[2])
	return hamming, float64(similarity) / 1000, true
}

func filteredDocumentName(project string, hamming, similarity int) string {
	return "fdoc-" + strings.ToLower(project) + "-" + filteredMarker(hamming, similarity) + ".md"
}

func filteredDocumentText(hamming, similarity int) string {
	return "Filtered note " + filteredMarker(hamming, similarity) + ".\n"
}

func filteredCommentText(hamming, similarity int) string {
	return "Filtered remark " + filteredMarker(hamming, similarity) + "."
}

const filteredBit = 0.01

func filteredVector(hamming int, similarity float64) []float32 {
	vector := make([]float32, embed.Dimension)
	vector[0] = float32(similarity)
	for at := 2; at < 2+hamming; at++ {
		vector[at] = filteredBit
	}
	vector[embed.Dimension-1] = float32(math.Sqrt(1 - similarity*similarity - float64(hamming)*filteredBit*filteredBit))
	return vector
}

type filteredEmbedder struct{}

func (filteredEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		hamming, similarity, marked := filteredMarkerOf(text)
		switch {
		case inputType == embed.InputQuery:
			out[index] = apitest.QueryVector()
		case marked:
			out[index] = filteredVector(hamming, similarity)
		default:
			out[index] = apitest.DefaultVector()
		}
	}
	return out, nil
}

func (filteredEmbedder) Identity() string     { return embed.BedrockModel }
func (filteredEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func filteredServerOptions(t testing.TB, database *store.Store) testserver.TestServerOptions {
	t.Helper()
	options := walkTwinServerOptions(t, database, nil)
	options.Embedder = filteredEmbedder{}
	return options
}

var phaseMu sync.Mutex
var phaseSum = map[string]time.Duration{}
var phaseCount = map[string]int{}

func phase(name string) func() {
	started := time.Now()
	return func() {
		phaseMu.Lock()
		defer phaseMu.Unlock()
		phaseSum[name] += time.Since(started)
		phaseCount[name]++
	}
}

func phaseReport(at string) {
	phaseMu.Lock()
	defer phaseMu.Unlock()
	names := make([]string, 0, len(phaseSum))
	for name := range phaseSum {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Printf("PHASE %s | %-34s n=%4d sum=%8.3fs\n", at, name, phaseCount[name], phaseSum[name].Seconds())
	}
}

func filteredBaseFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, filteredBaseUsers)
	return storetest.Filled{
		Key: "filtered document and comment slices: far and near passing rows, failing rows, deleted passing rows and a hidden project",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := filteredServerOptions(t, database)
			options.SearchItemsWorkerRuns = false
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
			defer stop()
			if err := writeFilteredBase(t, handler, database, deps, served); err != nil {
				return err
			}
			t.Logf("wrote the filtered template in %v", time.Since(started).Round(time.Millisecond))
			fmt.Printf("PHASE fill | whole %8.3fs\n", time.Since(started).Seconds())
			phaseReport("fill")
			return nil
		},
	}
}

func writeFilteredBase(t testing.TB, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) error {
	t.Helper()
	ctx := context.Background()
	type thread struct{ triage, backlog string }
	threads := map[string]thread{}
	for _, project := range []string{filteredFar, filteredNear, filteredHidden} {
		triage := apitest.CreateInteractionIssue(t, handler, project, "Filtered triage thread of "+project, "").Key
		backlog := apitest.CreateSearchIssue(t, handler, project, "Filtered backlog thread of "+project, "")
		apitest.SetIssueStatus(t, handler, backlog, filteredStatus)
		threads[project] = thread{triage: triage, backlog: backlog}
	}
	testserver.SeedMember(t, database, deps, filteredAuthor, "full", "")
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
		end := phase("fill 1 comment writes")
		comment := apitest.SearchComment(t, handler, issue, login, filteredCommentText(seed.hamming, seed.similarity))
		end()
		end = phase("fill 1 document writes")
		document := filteredUpload(t, handler, issue, login, filteredDocumentName(seed.project, seed.hamming, seed.similarity),
			filteredDocumentText(seed.hamming, seed.similarity))
		end()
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
	end := phase("fill 2 background+window")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	end()
	end = phase("fill 3 embed")
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	end()
	end = phase("fill 4 deletes")
	for _, comment := range deletedComments {
		apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, filteredAuthor)
	}
	for _, document := range deletedDocuments {
		apitest.MarkDeleted(t, database, document, 1)
	}
	end()
	end = phase("fill 5 redate+background")
	facts.ExecItems(t, database.Pool,
		`update comments set created_at = $2, edited_at = null where id = any($1::uuid[])`, failingComments, filteredOld)
	apitest.SeedExec(t, database, "the failing documents written long ago",
		`update document_search set created_at = $2 where artifact_id = any($1::uuid[])`, failingDocuments, filteredOld)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	end()
	end = phase("fill 6 embed again")
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	end()
	end = phase("fill 7 drain items")
	apitest.DrainSearchItems(t, ctx, database)
	end()
	end = phase("fill 8 graphs")
	buildWalkTwinGraphs(t, database, filteredFar, filteredNear, filteredHidden)
	end()
	end = phase("fill 9 private+checks")
	defer func() { end() }()
	testserver.MakeProjectPrivate(t, database, deps, filteredHidden)
	if err := checkFilteredFirstSearch(ctx, database, distances, []string{filteredFar, filteredNear}, []int{filteredDepth, filteredDepth + 1}); err != nil {
		return err
	}
	markMeaningVectorGraphsResident(t, database)
	seeded := slices.Concat(live, deletedComments, deletedDocuments)
	return checkFilteredBase(ctx, database, live, seeded)
}

func filteredUpload(t testing.TB, handler http.Handler, issue, login, name, markdown string) string {
	t.Helper()
	response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": name}, name,
		"text/markdown", []byte(markdown), login)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s as %s: status=%d body=%s", name, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact.ID
}

func filteredPartition(project string) string {
	return "meaning_vectors_p_" + strings.ToLower(project)
}

const filteredReach = 8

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

func (w *filteredWorld) distances() map[string]int {
	distances := make(map[string]int, len(w.rows))
	for _, row := range w.rows {
		distances[row.id] = row.hamming
	}
	return distances
}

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

type filteredFilter struct {
	name   string
	set    func(*searchkit.SearchParameters)
	passes func(filteredRow) bool
}

var filteredFilters = []filteredFilter{
	{
		name:   "status",
		set:    func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersStatusForTest(p)) = filteredStatus },
		passes: func(row filteredRow) bool { return row.status == filteredStatus },
	},
	{
		name:   "author",
		set:    func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersAuthorForTest(p)) = filteredAuthor },
		passes: func(row filteredRow) bool { return row.author == filteredAuthor },
	},
	{
		name: "updated_since",
		set: func(p *searchkit.SearchParameters) {
			since := filteredSince
			(*searchkit.SearchParametersSinceForTest(p)) = &since
		},
		passes: func(row filteredRow) bool { return !row.written.Before(filteredSince) },
	},
	{
		name: "a date window",
		set: func(p *searchkit.SearchParameters) {
			since, until := filteredSince, filteredUntil
			(*searchkit.SearchParametersSinceForTest(p)), (*searchkit.SearchParametersUntilForTest(p)) = &since, &until
		},
		passes: func(row filteredRow) bool {
			return !row.written.Before(filteredSince) && row.written.Before(filteredUntil)
		},
	},
}

var filteredWrittenFilters = filteredFilters[2:]

var filteredUnfiltered = filteredFilter{
	name:   "no filter",
	set:    func(*searchkit.SearchParameters) {},
	passes: func(filteredRow) bool { return true },
}

type filteredWorld struct {
	database *store.Store
	handler  http.Handler
	deps     core.Deps
	served   *api.ServerForTest
	registry *metrics.Registry
	clock    *clocktest.Fake
	rows     []filteredRow

	mu       sync.Mutex
	depth    int
	exact    int64
	passRows int64
	events   []core.MeaningFilteredEvent
	searches int
}

func newFilteredWorld(t *testing.T) *filteredWorld {
	t.Helper()
	defer phase("row 1 new world")()
	database := storetest.OpenFilled(t, filteredBaseFilled(t))
	markMeaningVectorGraphsResident(t, database)
	w := &filteredWorld{database: database, registry: metrics.New(), clock: clocktest.New(time.Now()), depth: filteredDepth}
	options := filteredServerOptions(t, database)
	options.Metrics, options.Clock = w.registry, w.clock
	w.handler, _, w.deps, w.served = testserver.NewRegisteredTestServer(t, options)
	const bound = apitest.PastTheRun
	(*api.ServerSearchBoundForTest(w.served)) = bound
	w.served.Hooks.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		w.mu.Lock()
		defer w.mu.Unlock()
		kind.L, kind.OneProjectDepth, kind.D = w.depth, w.depth, filteredMergeDepth
		return kind
	}
	w.served.Hooks.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudget) core.MeaningFilteredBudget {
		w.mu.Lock()
		defer w.mu.Unlock()
		(*core.MeaningFilteredBudgetAllowanceForTest(&budget)), (*core.MeaningFilteredBudgetPassRowsForTest(&budget)), (*core.MeaningFilteredBudgetExactWindowsForTest(&budget)) = bound, w.passRows, w.exact
		return budget
	}
	w.served.Hooks.MeaningFilteredSeen = func(event core.MeaningFilteredEvent) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.events = append(w.events, event)
	}
	w.readRows(t)
	return w
}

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

func (w *filteredWorld) issue(t *testing.T, project, status string) string {
	t.Helper()
	var key string
	if err := w.database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1 and status = $2 and title like 'Filtered %'`,
		project, status).Scan(&key); err != nil {
		t.Fatalf("find %s's %s issue: %v", project, status, err)
	}
	return key
}

func (w *filteredWorld) settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.served)
	testserver.WindowOwedOwners(t, w.deps)
	apitest.ProcessAllPending(t, w.database, filteredEmbedder{})
}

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

func (w *filteredWorld) passing(kind, project string, filter filteredFilter) []filteredRow {
	return slices.DeleteFunc(w.slice(kind, project), func(row filteredRow) bool { return !filter.passes(row) })
}

func (w *filteredWorld) count(kind, project string, filter filteredFilter) int64 {
	return int64(len(w.passing(kind, project, filter)))
}

func (w *filteredWorld) code(kind, project string, filter filteredFilter) []filteredRow {
	rows := w.passing(kind, project, filter)
	return rows[:min(len(rows), w.depth)]
}

func (w *filteredWorld) walk(kind, project string, filter filteredFilter) []filteredRow {
	reached := slices.DeleteFunc(w.passing(kind, project, filter), func(row filteredRow) bool { return row.hamming >= filteredFarFrom })
	return reached[:min(len(reached), w.depth)]
}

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

func (w *filteredWorld) exactCodeAnswer(kind, project string, filter filteredFilter) []string {
	var handed [][]filteredRow
	for _, read := range filteredProjects(project) {
		handed = append(handed, w.code(kind, read, filter))
	}
	return w.answer(project, handed...)
}

func (w *filteredWorld) walkAnswer(kind, project string, filter filteredFilter) []string {
	var handed [][]filteredRow
	for _, read := range filteredProjects(project) {
		handed = append(handed, w.walk(kind, read, filter))
	}
	return w.answer(project, handed...)
}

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

type filteredSearchOf struct {
	kind    string
	filter  filteredFilter
	project string
	exact   int64
	rows    int64
	reader  *model.Viewer
	stored  bool
}

type filteredRan struct {
	answer displaymodel.SearchResponse
	err    error
}

type filteredResult struct {
	filteredRan
	what   string
	named  []string
	record search.SearchRecordReadForTest
	stored testserver.StoredSearchRecord
	before map[string]int64
	passes []core.MeaningFilteredEvent
}

type filteredRunning struct {
	what       string
	parameters searchkit.SearchParameters
	before     map[string]int64
	answered   chan filteredRan
	stored     bool
}

func (w *filteredWorld) search(t *testing.T, of filteredSearchOf) filteredResult {
	t.Helper()
	return w.searchHeld(t, of, nil)
}

func (w *filteredWorld) searchHeld(t *testing.T, of filteredSearchOf, hold func(answered <-chan filteredRan) (drive, finish func())) filteredResult {
	t.Helper()
	defer phase("search whole")()
	running := w.prepare(t, of)
	var drive, finish func()
	if hold != nil {
		drive, finish = hold(running.answered)
	}
	w.launch(t.Context(), running)
	if drive != nil {
		drive()
	}
	endAnswer := phase("search a answer")
	ran := testwait.Receive(t, "the filtered search's answer", running.answered)
	endAnswer()
	defer phase("search b record")()
	if finish != nil {
		finish()
	}
	return w.result(t, running, ran)
}

func (w *filteredWorld) prepare(t *testing.T, of filteredSearchOf) *filteredRunning {
	t.Helper()
	w.mu.Lock()
	w.searches++
	w.exact, w.passRows, w.events = of.exact, cmp.Or(of.rows, filteredAmpleRows), nil
	searches := w.searches
	w.mu.Unlock()
	kinds, known := search.ParseSearchKindsForTest(strings.Split(of.kind, "+"))
	if !known {
		t.Fatalf("no search kind %q", of.kind)
	}
	reader := filteredReader
	if of.reader != nil {
		reader = *of.reader
	}
	parameters := searchkit.SearchParameters{Text: fmt.Sprintf("%s fqrun%d", filteredQuery, searches), Project: of.project, Kinds: kinds,
		Limit: search.SearchMaxLimitForTest, Viewer: reader, Who: model.Actor{Kind: "user", ID: filteredAuthor}, Clock: w.clock}
	of.filter.set(&parameters)
	return &filteredRunning{
		what:       fmt.Sprintf("a %s search of %s with %s, T %d and R %d", of.kind, filteredScope(of.project), of.filter.name, of.exact, cmp.Or(of.rows, filteredAmpleRows)),
		parameters: parameters, before: searchDegradedCounts(t, w.registry), answered: make(chan filteredRan, 1), stored: of.stored,
	}
}

func (w *filteredWorld) launch(ctx context.Context, running *filteredRunning) {
	ctx = core.WithHeldViewer(ctx, (*searchkit.SearchParametersViewerForTest(&running.parameters)))
	go func() {
		answer, err := api.ServerRunSearchForTest(w.served, ctx, directSearchOrigin(), running.parameters)
		running.answered <- filteredRan{answer, err}
	}()
}

func (w *filteredWorld) result(t *testing.T, running *filteredRunning, ran filteredRan) filteredResult {
	t.Helper()
	got := filteredResult{filteredRan: ran, what: running.what, before: running.before}
	api.ServerDetachedForTest(w.served).Wait()
	w.mu.Lock()
	for _, event := range w.events {
		if core.MeaningFilteredEventPathForTest(&event) == searchkit.MeaningFilteredPassForTest && !core.MeaningFilteredEventStartedForTest(&event) {
			got.passes = append(got.passes, event)
		}
	}
	w.mu.Unlock()
	for _, result := range got.answer.Results {
		got.named = append(got.named, w.label(result))
	}
	if got.err == nil {
		got.stored = oneSearchRecord(t, w.database, "words = $1", (*searchkit.SearchParametersTextForTest(&running.parameters)))
		if !running.stored {
			got.record = searchRecordThroughAPI(t, w.handler, got.stored.ID)
		}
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
	if core.Deref(got.record.Degraded) != reason || core.Deref(got.record.DegradedCause) != cause || got.record.Status != core.SearchOutcomeOK {
		t.Errorf("%s's record holds degraded %q, cause %q and status %q, want %q, %q and ok", got.what,
			core.Deref(got.record.Degraded), core.Deref(got.record.DegradedCause), got.record.Status, reason, cause)
	}
	requireSearchDegradedCountChange(t, w.registry, got.before, reason, cause, rise)
}

func requireFilteredPass(t *testing.T, got filteredResult, kind string, outcome core.MeaningFilteredOutcome) {
	t.Helper()
	var ended []core.MeaningFilteredOutcome
	for _, event := range got.passes {
		if core.MeaningFilteredEventGraphForTest(&event) == kind {
			ended = append(ended, core.MeaningFilteredEventOutcomeForTest(&event))
		}
	}
	var recorded []string
	for _, step := range got.record.Steps {
		if step.Name == searchkit.SearchStepFilteredPassForTest && step.Path == kind {
			recorded = append(recorded, step.Outcome)
		}
	}
	if !slices.Equal(ended, []core.MeaningFilteredOutcome{outcome}) || !slices.Equal(recorded, []string{outcome.String()}) {
		t.Errorf("%s's %s pass ended %v and its record holds the steps %v, want one end %s", got.what, kind, ended, recorded, outcome)
	}
}

func requireFilteredDifference(t *testing.T, a, b filteredResult) {
	t.Helper()
	if slices.Equal(a.named, b.named) && a.answer.Degraded == b.answer.Degraded {
		t.Errorf("%s and %s answered alike, %v marked %q, so neither proves its path", a.what, b.what, a.named, a.answer.Degraded)
	}
}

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
