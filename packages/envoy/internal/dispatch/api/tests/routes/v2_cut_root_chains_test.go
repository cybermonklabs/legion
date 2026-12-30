//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const cutChainPageSize = 7

var rrcPages atomic.Int64

var (
	rrcDB       *store.Store
	rrcExplains atomic.Int64
)

// rrcExplain replays one sampled page's statements in a transaction that it
// rolls back: settings as sent, every other statement under explain analyze.
func rrcExplain(t *testing.T, target string, handled time.Duration, sent []apitest.SpeedStatement, names map[string]string) {
	t.Helper()
	if rrcDB == nil || rrcExplains.Add(1)%9 != 1 {
		return
	}
	ctx := t.Context()
	tx, err := rrcDB.Pool.Begin(ctx)
	if err != nil {
		t.Logf("RRC explain begin: %v", err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t.Logf("RRC page %s handled in %s; %d statements", target, handled.Round(time.Millisecond), len(sent))
	for i, statement := range sent {
		if apitest.TransactionEdge.MatchString(statement.Sql) {
			continue
		}
		if apitest.SettingSelect.MatchString(statement.Sql) {
			if _, err := tx.Exec(ctx, statement.Sql, statement.Arguments...); err != nil {
				t.Logf("RRC   %d setting failed: %v", i, err)
				return
			}
			continue
		}
		query := apitest.CursorQuery(statement.Sql)
		var plan []byte
		began := time.Now()
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+query, statement.Arguments...).Scan(&plan); err != nil {
			t.Logf("RRC   %d explain of %q failed: %v", i, names[statement.Sql], err)
			return
		}
		var plans []struct {
			Planning  float64 `json:"Planning Time"`
			Execution float64 `json:"Execution Time"`
		}
		_ = json.Unmarshal(plan, &plans)
		if len(plans) == 1 {
			t.Logf("RRC   %d text %q (%d bytes) planning %.1f ms execution %.1f ms; call %s",
				i, names[statement.Sql], len(query), plans[0].Planning, plans[0].Execution, time.Since(began).Round(time.Millisecond))
		}
	}
}

type cutChainReader struct {
	name, login, class string
	sees               func(apitest.StoredIssueMeta) bool
}

type cutChainAnswer struct {
	priority, source, advances, originates string
}

const (
	cutChainOwnPriority          = "a priority of its own"
	cutChainNoPriority           = "no priority at all"
	cutChainSeenSourcePriority   = "a priority from an issue above in a project the reader may read"
	cutChainHiddenSourcePriority = "a priority from an issue above in a project the reader may not read"
)

var cutChainConditions = []string{cutChainOwnPriority, cutChainNoPriority, cutChainSeenSourcePriority, cutChainHiddenSourcePriority}

func cutChainCondition(stored cutChainAnswer, from string) string {
	switch {
	case stored.source == "" && stored.priority != "none":
		return cutChainOwnPriority
	case stored.source == "":
		return cutChainNoPriority
	case from != "":
		return cutChainSeenSourcePriority
	}
	return cutChainHiddenSourcePriority
}

// Each reader's priority= answers, on GET /api/v2/issues and on GET /api/v2/projects/SEEN/issues,
// are what its whole parent chain resolves, the priority of the nearest issue with one in any
// project (oracleReadablePriority), and its advances= answers what its cut chain resolves
// (oracleReadableAdvances): its view of a parent chain ends at the first issue it may not read, so
// an advances entry carried from at or above that issue reads as none, while what an issue it may
// read below that one states stays. The readers are one of each class the stored texts tell apart
// (cutChainWholeReader and the two below it), and each tree of cutChains is a shape a descent from
// a cut root must get right. Before it reads, the test holds the stored rows of priority_members
// and issue_resolved to what the whole chain resolves, so the triggers wrote them as production's
// writes do, and holds each tree to changing what some restricted reader reads against those rows,
// so no tree stops deciding anything.
//
// Each read, each level, none, the four levels, every level with none, advances= of each priority
// and of none, and own=true beside each priority, pages through its whole answer: with pinned=true
// over issues every reader pinned, when the server sends the walking texts, and without it, when
// it sends the stored texts, each priority= read once on each side
// of the stored rows (prioritySideDrops); each page is held to the texts of its phase and side.
// For each restricted reader the fixture holds issues it may read in each condition its stored
// row of issue_resolved and the project of that row's source can put it in (cutChainConditions),
// and the stored texts answer each such issue on the read of its stored level and on
// priority=none as its stored row does. A text that ends a restricted reader's priority at the
// first issue it may not read answers SEEN-2 to priority=none for the reader of SEEN and SIDE,
// where it resolves SEEN-1's level.
func TestEachReaderResolvesPriorityAndAdvancesByItsCutChain(t *testing.T) {
	t.Parallel()
	clk := rrcStart(t)
	defer clk.mark("end")
	ctx := t.Context()
	database := storetest.Open(t)
	rrcDB = database
	clk.mark("storetest.Open")
	apitest.WriteCutChains(t, database)
	clk.mark("WriteCutChains")

	var everyProjectButHide []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by key) from projects where key <> 'HIDE'`).Scan(&everyProjectButHide); err != nil {
		t.Fatalf("read every project but HIDE: %v", err)
	}
	readers := []cutChainReader{
		{"the reader who sees every project", apitest.CutChainWholeReader, core.V2ReaderSeesEveryProjectForTest, func(apitest.StoredIssueMeta) bool { return true }},
		{"the reader of SEEN and SIDE", apitest.CutChainSeenReader, core.V2ReaderCutsForTest, func(m apitest.StoredIssueMeta) bool { return m.Project == "SEEN" || m.Project == "SIDE" }},
		{"the reader of every project but HIDE", apitest.CutChainHiddenReader, core.V2ReaderCutsForTest, func(m apitest.StoredIssueMeta) bool { return m.Project != "HIDE" }},
	}
	restrictedSees := map[string][]string{apitest.CutChainSeenReader: {"SEEN", "SIDE"}, apitest.CutChainHiddenReader: everyProjectButHide}
	for _, reader := range readers {
		viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: reader.login, Credential: core.PersonCredentialForTest, Proven: true})
		if err != nil {
			t.Fatalf("resolve %s: %v", reader.login, err)
		}
		var holds bool
		if err := database.Pool.QueryRow(ctx, `select `+strings.ReplaceAll(reader.class, "$19", "$1"), access.VisibilityArgument(viewer)).Scan(&holds); err != nil || !holds {
			t.Fatalf("%s, who sees %v, reads as the class the test reads it by: %t (%v), want true", reader.name, viewer.Sees, holds, err)
		}
		if want, restricted := restrictedSees[reader.login]; restricted && !slices.Equal(slices.Sorted(slices.Values(viewer.Sees)), want) {
			t.Fatalf("%s sees %v, want %v", reader.name, viewer.Sees, want)
		}
	}

	issues := apitest.LoadStoredIssues(t, database)
	stated := apitest.LoadIssueAdvances(t, database)
	stored := loadCutChainStored(t, database)
	everything := func(apitest.StoredIssueMeta) bool { return true }
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		if want := cutChainOracle(issues, stated, key, everything); stored[key] != want {
			t.Errorf("the stored rows of %s answer %+v, the whole chain %+v", key, stored[key], want)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	for _, chain := range apitest.CutChains {
		decides := false
		for _, reader := range readers[1:] {
			for _, issue := range chain.Issues {
				if reader.sees(issues[issue.Key]) && cutChainOracle(issues, stated, issue.Key, reader.sees) != stored[issue.Key] {
					decides = true
				}
			}
		}
		if !decides {
			t.Errorf("each restricted reader reads every issue of %q as the stored rows answer it, so the tree decides nothing", chain.Name)
		}
	}
	sourceBy := func(reader cutChainReader, key string) string {
		_, from := apitest.OracleReadablePriority(issues, key, reader.sees)
		return core.DerefForTest(from)
	}
	for _, reader := range readers[1:] {
		held := map[string]int{}
		for key, m := range issues {
			if reader.sees(m) {
				held[cutChainCondition(stored[key], sourceBy(reader, key))]++
			}
		}
		for _, condition := range cutChainConditions {
			if held[condition] == 0 {
				t.Errorf("%s may read no issue whose stored row holds %s, so no read tests the stored texts' answer to it", reader.name, condition)
			}
		}
	}

	reads := []apitest.CutChainRead{}
	for level := range int16(4) {
		reads = append(reads, apitest.CutChainRead{Query: "priority=" + strconv.Itoa(int(level)), Levels: []int16{level}})
	}
	reads = append(reads,
		apitest.CutChainRead{Query: "priority=none", None: true},
		apitest.CutChainRead{Query: "priority=0&priority=1&priority=2&priority=3", Levels: []int16{0, 1, 2, 3}},
		apitest.CutChainRead{Query: "priority=0&priority=1&priority=2&priority=3&priority=none", Levels: []int16{0, 1, 2, 3}, None: true},
		apitest.CutChainRead{Query: "advances=none", Advances: "none"},
	)
	for _, id := range []string{apitest.CutChainA, apitest.CutChainB} {
		reads = append(reads,
			apitest.CutChainRead{Query: "advances=" + id, Advances: id},
			apitest.CutChainRead{Query: "advances=" + id + "&own=true", Advances: id, Own: true},
		)
	}
	routes := []struct {
		path string
		keep func(apitest.StoredIssueMeta) bool
	}{
		{"/api/v2/issues", func(apitest.StoredIssueMeta) bool { return true }},
		{"/api/v2/projects/SEEN/issues", func(m apitest.StoredIssueMeta) bool { return m.Project == "SEEN" }},
	}
	names := testserver.V2TextNames()
	logins := make([]string, len(readers))
	for index, reader := range readers {
		logins[index] = reader.login
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned)
		select reader.login, i.key, true from issues i cross join unnest($1::text[]) as reader(login)`, logins); err != nil {
		t.Fatalf("pin every issue for each reader: %v", err)
	}
	clk.mark("readers, oracle checks, pins")
	for _, phase := range []struct {
		name, query string
		stored      bool
	}{{"pinned, by the walking texts", "&pinned=true", false}, {"by the stored texts", "", true}} {
		t.Run(phase.name, func(t *testing.T) {
			phaseClock := rrcStart(t)
			pages := rrcPages.Load()
			defer func() { phaseClock.mark("phase end, pages " + strconv.FormatInt(rrcPages.Load()-pages, 10)) }()
			if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
				profile, err := os.Create(filepath.Join(dir, "rrc-eachreader-"+strconv.FormatBool(phase.stored)+".pprof"))
				if err == nil && pprof.StartCPUProfile(profile) == nil {
					defer func() { pprof.StopCPUProfile(); _ = profile.Close() }()
				}
			}
			trace := &testserver.SpeedTrace{}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: trace, Identity: apitest.HeaderIdentity(database)})
			phaseClock.mark("server")
			answered := map[string][]string{}
			for _, reader := range readers {
				for _, route := range routes {
					for _, read := range reads {
						target := route.path + "?" + read.Query + phase.query
						want := []string{}
						for _, key := range slices.Sorted(maps.Keys(issues)) {
							if m := issues[key]; reader.sees(m) && route.keep(m) && read.Keeps(issues, stated, key, reader.sees) {
								want = append(want, key)
							}
						}
						if len(want) == 0 {
							t.Fatalf("%s as %s answers no issue by the oracle, so it proves nothing", target, reader.name)
						}
						sides := []core.PrioritySideForTest{core.PrioritySideOfStatisticsForTest}
						if phase.stored && read.Advances == "" {
							sides = []core.PrioritySideForTest{core.PrioritySideKeepForTest, core.PrioritySideDropForTest}
						}
						for _, side := range sides {
							(*api.ServerPrioritySideForTest(served)) = side
							got := readCutChainKeys(t, handler, trace, names, reader.login, target, phase.stored, side == core.PrioritySideDropForTest)
							answered[reader.login+" "+target] = got
							if !slices.Equal(got, want) {
								t.Errorf("%s as %s on side %d answered %d issues, want %d: missing %v, extra %v", target, reader.name, side, len(got), len(want),
									cutChainLess(want, got), cutChainLess(got, want))
							}
						}
						(*api.ServerPrioritySideForTest(served)) = core.PrioritySideOfStatisticsForTest
					}
				}
			}
			if !phase.stored {
				return
			}
			for _, reader := range readers[1:] {
				for _, key := range slices.Sorted(maps.Keys(issues)) {
					if !reader.sees(issues[key]) {
						continue
					}
					condition := cutChainCondition(stored[key], sourceBy(reader, key))
					asked := []string{"none"}
					if stored[key].priority != "none" {
						asked = append(asked, stored[key].priority)
					}
					for _, level := range asked {
						target := "/api/v2/issues?priority=" + level
						if got, want := slices.Contains(answered[reader.login+" "+target], key), stored[key].priority == level; got != want {
							t.Errorf("%s as %s answered %s, whose stored row holds %s (%s from %q), %t, want %t",
								target, reader.name, key, condition, stored[key].priority, stored[key].source, got, want)
						}
					}
				}
			}
		})
	}
}

// A stored read of priority= tests each issue against the smaller side of issue_resolved's rows,
// as the planner's statistics of the table give it (prioritySideDrops). On cutChains with WIDE's
// padding at level 2 and issue_resolved analyzed, the four levels keep most rows and read
// priority_drop, none and level 0 keep few and read priority_keys, and every level with none reads
// priority_drop by the request alone. Each read's side is held to the side the counts of the
// table's rows decide, and the test stops where a read keeps between four and six tenths of them,
// a share too near half for its side to matter.
func TestAStoredPriorityReadTestsTheSmallerSideOfTheStoredRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	apitest.WriteCutChains(t, database)
	apitest.SeedExec(t, database, "WIDE's padding at level 2", `update issues set priority = 2 where project_key = 'WIDE' and number > 4`)
	apitest.SeedExec(t, database, "the planner's statistics of issue_resolved", `analyze issue_resolved`)

	reads := []apitest.CutChainRead{
		{Query: "priority=0&priority=1&priority=2&priority=3", Levels: []int16{0, 1, 2, 3}},
		{Query: "priority=none", None: true},
		{Query: "priority=0", Levels: []int16{0}},
		{Query: "priority=0&priority=1&priority=2&priority=3&priority=none", Levels: []int16{0, 1, 2, 3}, None: true},
	}
	decided := map[bool]bool{}
	wants := make([]bool, len(reads))
	for index, read := range reads {
		var kept, rows int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where priority = any($1) or ($2 and priority is null)), count(*) from issue_resolved`,
			read.Levels, read.None).Scan(&kept, &rows); err != nil {
			t.Fatalf("count the rows %s keeps: %v", read.Query, err)
		}
		share := float64(kept) / float64(rows)
		if read.None && len(read.Levels) == core.PriorityLevelsForTest {
			wants[index] = true
			continue
		}
		if share > 0.4 && share < 0.6 {
			t.Fatalf("%s keeps %d of %d rows, too near half for its side to be decided", read.Query, kept, rows)
		}
		wants[index] = share > 0.5
		decided[wants[index]] = true
	}
	if !decided[true] || !decided[false] {
		t.Fatalf("the statistics decide the sides %v alone, so a server that reads one side always passes", decided)
	}
	trace := &testserver.SpeedTrace{}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: trace, Identity: apitest.HeaderIdentity(database)})
	names := testserver.V2TextNames()
	for index, read := range reads {
		readCutChainKeys(t, handler, trace, names, apitest.CutChainWholeReader, "/api/v2/issues?"+read.Query, true, wants[index])
	}
}

func loadCutChainStored(t *testing.T, database *store.Store) map[string]cutChainAnswer {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select r.issue_key, r.priority, coalesce(r.priority_source, ''),
		       coalesce(array_agg(m.priority_id order by m.priority_id collate "C") filter (where m.priority_id is not null), '{}'),
		       coalesce(array_agg(m.priority_id order by m.priority_id collate "C") filter (where m.own and not m.inherited), '{}')
		from issue_resolved r
		left join priority_members m on m.issue_key = r.issue_key
		group by r.issue_key, r.priority, r.priority_source`)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	defer rows.Close()
	answers := map[string]cutChainAnswer{}
	for rows.Next() {
		var key, source string
		var priority *int16
		var advances, originates []string
		if err := rows.Scan(&key, &priority, &source, &advances, &originates); err != nil {
			t.Fatalf("scan a stored row: %v", err)
		}
		answers[key] = cutChainAnswer{
			priority: apitest.CutChainLevel(priority), source: source,
			advances: strings.Join(advances, ","), originates: strings.Join(originates, ","),
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the stored rows: %v", err)
	}
	return answers
}

func cutChainOracle(issues map[string]apitest.StoredIssueMeta, stated map[string][]string, key string, sees func(apitest.StoredIssueMeta) bool) cutChainAnswer {
	priority, from := apitest.OracleReadablePriority(issues, key, sees)
	own, inherited := apitest.OracleReadableAdvances(issues, stated, key, sees)
	var originates []string
	for _, id := range slices.Sorted(maps.Keys(own)) {
		if !inherited[id] {
			originates = append(originates, id)
		}
	}
	maps.Copy(inherited, own)
	answer := cutChainAnswer{
		priority:   apitest.CutChainLevel(priority),
		advances:   strings.Join(slices.Sorted(maps.Keys(inherited)), ","),
		originates: strings.Join(originates, ","),
	}
	if from != nil {
		answer.source = *from
	}
	return answer
}

func cutChainLess(from, keys []string) []string {
	return slices.DeleteFunc(slices.Clone(from), func(key string) bool { return slices.Contains(keys, key) })
}

func readCutChainKeys(t *testing.T, handler http.Handler, trace *testserver.SpeedTrace, names map[string]string, login, target string, stored, drops bool) []string {
	t.Helper()
	send := func(target string) *httptest.ResponseRecorder {
		trace.Take()
		rrcPages.Add(1)
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
		response := httptest.NewRecorder()
		began := time.Now()
		pprof.Do(request.Context(), pprof.Labels("rrc", "eachreader"), func(ctx context.Context) {
			handler.ServeHTTP(response, request.WithContext(ctx))
		})
		handled := time.Since(began)
		sent, _ := trace.Take()
		rrcExplain(t, target, handled, sent, names)
		if response.Code != http.StatusOK {
			return response
		}
		summaries := core.V2IssueListTextKeyNameForTest((*core.NewV2IssueListTextKeyForTest(core.V2IssueListTextKeyFieldsForTest{Filters: core.V2IssueFilterSetForTest{Key: true}})))
		var texts []string
		for _, statement := range sent {
			if name, ok := names[statement.Sql]; ok && name != summaries {
				texts = append(texts, name)
			}
		}
		if len(texts) == 0 {
			t.Fatalf("GET %s as %s sent no /api/v2 listing text that chooses its issues among its %d statements", target, login, len(sent))
		}
		for _, name := range texts {
			if sentStored := strings.Contains(name, "_stored"); sentStored != stored {
				t.Errorf("GET %s as %s sent %s, a stored text %t, want %t", target, login, name, sentStored, stored)
			}
			if sentDrops := strings.Contains(name, "_drops"); sentDrops != drops {
				t.Errorf("GET %s as %s sent %s, a text of priority_drop %t, want %t", target, login, name, sentDrops, drops)
			}
		}
		return response
	}
	items, _ := apitest.FetchAllV2IssuePages(t, send, target, cutChainPageSize)
	keys := make([]string, len(items))
	for index, item := range items {
		keys[index] = item.Key
	}
	slices.Sort(keys)
	return keys
}
