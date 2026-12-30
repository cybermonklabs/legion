//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateTextReadCosts = flag.Bool("update-text-read-costs", false,
	"write "+scopedReadCostsGolden+", the statements and round trips each text read sends: only for a change that "+
		"intends to move a count, whose pull request gives the reason; every other change must match it")

const scopedReadCostsGolden = "../../testdata/text-read-costs.json"

type scopedReadCount struct {
	Statements int `json:"statements"`
	RoundTrips int `json:"round_trips"`
}

var scopedReadCostsGoldenMu sync.Mutex

// TestScopedReadInventoryAndCostBudgetMatchParts checks without a database that each read of the
// text-read inventory names a mounted GET route, that each display tree in the committed OpenAPI GET
// answers of the inventory's routes maps to an inventory case, holder or exclusion, that the
// route-group parts partition scopedReadInventory() + scopedCostOnlyReads() exhaustively and
// disjointly, that, unless -update-text-read-costs is set, scopedReadCostsGolden holds the exact
// variant key set of their union, that each part of each route group selects reads, and that
// scopedCostPartTests lists a function under the name scopedCostPartTestName gives each part, and
// no function of another name. Of the listed functions it checks only the names, not the bodies: a
// listed function that does not call runScopedReadCostsPart does not by itself make it fail, so it
// does not show that any part's reads are measured.
func TestScopedReadInventoryAndCostBudgetMatchParts(t *testing.T) {
	t.Parallel()
	inventory := scopedReadInventory()
	requireScopedReadCoverage(t, inventory)
	t.Run("each display tree of a read's answer schema has a case, a holder or a reason", func(t *testing.T) {
		requireScopedTreeCoverage(t, inventory)
	})

	knownGroups := map[scopedReadGroup]bool{}
	for _, group := range scopedReadGroups {
		if knownGroups[group] {
			t.Errorf("route group %q is listed twice in scopedReadGroups", group)
		}
		knownGroups[group] = true
	}

	docGroups := map[scopedReadGroup]int{}
	for index, part := range scopedDocumentInventoryParts {
		if len(part) == 0 {
			t.Errorf("scopedDocumentInventoryParts[%d] is empty", index)
		}
		for _, group := range part {
			if !knownGroups[group] {
				t.Errorf("scopedDocumentInventoryParts[%d] names unknown route group %q", index, group)
			}
			docGroups[group]++
		}
	}
	for _, group := range scopedReadGroups {
		if docGroups[group] != 1 {
			t.Errorf("route group %q appears %d times across scopedDocumentInventoryParts, want 1", group, docGroups[group])
		}
	}

	allReads := slices.Concat(inventory, scopedCostOnlyReads())
	seen := map[string]scopedReadGroup{}
	counts := map[scopedReadGroup]int{}
	parts := map[scopedReadGroup]map[int]int{}
	expectedVariants := make(map[string]bool, 2*len(allReads))
	for _, read := range allReads {
		group, ok := scopedReadGroupOf(read)
		if !ok {
			t.Errorf("read %s belongs to no route group (scopedReadGroupOf)", read.Name())
			continue
		}
		if !knownGroups[group] {
			t.Errorf("read %s mapped to unknown route group %q", read.Name(), group)
			continue
		}
		if prev, dup := seen[read.Name()]; dup {
			t.Errorf("read %s is listed twice (groups %q and %q)", read.Name(), prev, group)
		}
		seen[read.Name()] = group
		counts[group]++
		if parts[group] == nil {
			parts[group] = map[int]int{}
		}
		parts[group][scopedCostPartOf(read)]++
		for _, trees := range []bool{false, true} {
			expectedVariants[scopedReadVariant(read, trees)] = true
		}
	}
	for _, group := range scopedReadGroups {
		if counts[group] == 0 {
			t.Errorf("route group %q selects no reads", group)
		}
	}

	tests := map[string]bool{}
	for _, test := range scopedCostPartTests {
		name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
		tests[name[strings.LastIndex(name, ".")+1:]] = true
	}
	wanted := map[string]bool{}
	for _, group := range scopedReadGroups {
		for part := 1; part <= scopedCostPartsPerGroup; part++ {
			name, ok := scopedCostPartTestName(group, part)
			if !ok {
				t.Errorf("route group %q has no name in scopedReadGroupTestNames", group)
				break
			}
			wanted[name] = true
			if !tests[name] {
				t.Errorf("part %d of route group %q has no test function named %s in scopedCostPartTests",
					part, group, name)
			}
			if counts[group] != 0 && parts[group][part] == 0 {
				t.Errorf("part %d of route group %q selects no reads", part, group)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(tests)) {
		if !wanted[name] {
			t.Errorf("scopedCostPartTests holds %s, which matches no expected part test name", name)
		}
	}

	if !*updateTextReadCosts {
		golden := readScopedReadCostsGolden(t)
		for _, name := range slices.Sorted(maps.Keys(expectedVariants)) {
			if _, ok := golden[name]; !ok {
				t.Errorf("%s has no budget in %s", name, scopedReadCostsGolden)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(golden)) {
			if !expectedVariants[name] {
				t.Errorf("the budget holds %s, which is no read of the inventory", name)
			}
		}
	}
}

// TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart1, together with the other
// parts of the four route groups, checks that each read of the inventory (text_read_inventory_test.go)
// and of scopedCostOnlyReads, with and without `Dispatch-Trees: 1`, sends the statements and the
// wire round trips the budget holds, exactly: on a cold physical connection, on the same
// connection warm, from the answer the server keeps where it keeps one, and as the 304 of a
// validator where it gives one. The handlers are the server's own, on a real Postgres store whose
// every connection records what it sends and what the server answers (storetest.SentStore), the
// counted reader signed in with a session cookie whose lookup is on the same store, as a page's is.
//
// Every pass starts with no write of the servers on the database running, reads the counters, runs
// the read, waits until the work the read started has ended, and reads them again; the counted
// pools refuse to share the interval with any statement of another caller (scopedCostGuard).
// Connection startup is outside it: the cold pass dials its connection before the read, and an
// exchange of the startup kind is no round trip of the read's. The counted server's document
// service runs no compaction queue (testServerOptions' noCompactionQueue), whose check of a
// document would come minutes after the load that noted it, on the counted store's compaction
// pool, in whichever pass runs then. It is marked as running a search items worker
// (searchItemsWorkerRuns), as every server that people reach is, so no search takes the worker's
// queue inside its request; the queue is empty before the first count. The seed's server is
// another server on the same database, whose rooms are closed before the first count.
//
// Each route group's reads are dealt to scopedCostPartsPerGroup parts by FNV-1a of the read's name
// (scopedCostPartOf), so a read keeps its part while others come and go, and each part is a test of
// its own, named for its group and part, on a database of its own with its own seed and counted
// server. One test of a whole group took 25.1 to 39.6 s on a hosted runner (seven of eight times at
// 35.4 s or more), and with 3 parts a group the slowest part still took 31 to 33 s there; a part pays
// the setup again (the clone and seedScopedReads, 7.1 to 11.4 s there) and stays far inside the 60 s
// case cap. The part tests are declared one after another, and api_test's shards deal top-level
// tests by their place in the binary's list, so each part runs on a shard of its own.
// TestScopedReadInventoryAndCostBudgetMatchParts requires scopedCostPartTests to list, for each
// part of each group, a function of the name scopedCostPartTestName gives it.
//
// The budget (scopedReadCostsGolden) holds the count of each read, and each part compares its own
// entries with it exactly: a change that intends to move a count writes it again with
// -update-text-read-costs and gives the reason in its pull request, and every other change must
// match it.
func TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart1(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart2(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart3(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart4(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart1(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart2(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart3(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart4(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart1(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart2(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart3(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart4(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart1(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart2(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart3(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart4(t *testing.T) {
	t.Parallel()
	runScopedReadCostsPart(t)
}

// scopedCostPartTests holds every part test, for TestScopedReadInventoryAndCostBudgetMatchParts to
// read their names from.
var scopedCostPartTests = []func(*testing.T){
	TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart1,
	TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart2,
	TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart3,
	TestEachTextReadKeepsItsStatementsAndRoundTripsInboxAndPersonalPart4,
	TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart1,
	TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart2,
	TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart3,
	TestEachTextReadKeepsItsStatementsAndRoundTripsSearchAndReferencesPart4,
	TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart1,
	TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart2,
	TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart3,
	TestEachTextReadKeepsItsStatementsAndRoundTripsAsksAndMessagesPart4,
	TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart1,
	TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart2,
	TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart3,
	TestEachTextReadKeepsItsStatementsAndRoundTripsCommentsAndEventsPart4,
}

// scopedCostPartsPerGroup is the count of parts each route group's reads are dealt to.
const scopedCostPartsPerGroup = 4

// scopedReadGroupTestNames names each route group in the names of its part tests.
var scopedReadGroupTestNames = map[scopedReadGroup]string{
	scopedReadGroupInboxAndPersonal:  "InboxAndPersonal",
	scopedReadGroupSearchAndRefs:     "SearchAndReferences",
	scopedReadGroupAsksAndMessages:   "AsksAndMessages",
	scopedReadGroupCommentsAndEvents: "CommentsAndEvents",
}

// scopedCostPartTestName is the name of the test of part of group, and whether group has a name
// for its tests at all.
func scopedCostPartTestName(group scopedReadGroup, part int) (string, bool) {
	name, ok := scopedReadGroupTestNames[group]
	return "TestEachTextReadKeepsItsStatementsAndRoundTrips" + name + "Part" + strconv.Itoa(part), ok
}

// scopedCostPartOf is the part of read within its route group, from 1 to scopedCostPartsPerGroup.
func scopedCostPartOf(read scopedRead) int {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(read.Name()))
	return int(hash.Sum32()%scopedCostPartsPerGroup) + 1
}

// runScopedReadCostsPart measures the reads of the group and part the test's own name names.
func runScopedReadCostsPart(t *testing.T) {
	var group scopedReadGroup
	part := 0
	for _, candidate := range scopedReadGroups {
		for index := 1; index <= scopedCostPartsPerGroup; index++ {
			if name, ok := scopedCostPartTestName(candidate, index); ok && name == t.Name() {
				group, part = candidate, index
			}
		}
	}
	if part == 0 {
		t.Fatalf("%s names no part of a route group: a part test is named by scopedCostPartTestName", t.Name())
	}
	allReads := slices.Concat(scopedReadInventory(), scopedCostOnlyReads())
	reads := slices.DeleteFunc(scopedReadsInGroups(t, allReads, group), func(read scopedRead) bool {
		return scopedCostPartOf(read) != part
	})
	if len(reads) == 0 {
		t.Fatalf("part %d of route group %q selects no reads", part, group)
	}
	database := storetest.Open(t)
	seedHandler, _, seedDeps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	f := seedScopedReads(t, seedHandler, database)
	documents, ok := seedDeps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the seed's server runs document service %T, which cannot close its rooms", seedDeps.Docs)
	}
	if err := documents.Quiesce(context.Background()); err != nil {
		t.Fatalf("close the seed's document rooms: %v", err)
	}
	apitest.DrainSearchItems(t, context.Background(), database)
	rig := newScopedCostRig(t, database)
	costs := map[string]map[string]scopedReadCount{}
	var report strings.Builder
	report.WriteString("| read | pass | statements | round trips |\n| --- | --- | ---: | ---: |\n")
	for _, read := range reads {
		for _, trees := range []bool{false, true} {
			name := scopedReadVariant(read, trees)
			t.Run(name, func(t *testing.T) {
				counts := rig.measureRead(t, f, read, trees)
				costs[name] = counts
				for _, pass := range scopedCostPasses {
					if count, ok := counts[pass]; ok {
						fmt.Fprintf(&report, "| %s | %s | %d | %d |\n", name, pass, count.Statements, count.RoundTrips)
					}
				}
			})
		}
	}
	t.Logf("statements and round trips of %s text reads, part %d:\n%s", group, part, report.String())
	compareScopedReadCosts(t, allReads, reads, costs, rig)
}

func TestOrdinaryReferencesReadCostsTheSameWithANamedSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedHandler, _, seedDeps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, seedHandler, "TEST", "Ordinary References", "A spec.")
	message := apitest.CreateIssueMessage(t, seedHandler, issue.Key, map[string]any{"body": "The issue update."}, "alice")
	apitest.SeedExec(t, database, "record the token owner's session",
		`insert into session_owners (session_id, login) values ('s-reader', 'alice')`)
	caller := apitest.BearerCaller("a personal token", testserver.PersonalTokenOwnedBy(t, database, "alice"), "")
	if err := seedDeps.Docs.(*docs.Service).Quiesce(t.Context()); err != nil {
		t.Fatalf("close the seed's document rooms: %v", err)
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	rig := newScopedCostRig(t, database)
	ref := "dispatch://" + issue.Key + "/message/" + message.ID
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/references?to=" + url.QueryEscape(ref)
		for _, trees := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/trees=%t", version, trees), func(t *testing.T) {
				serve := func(target string) *httptest.ResponseRecorder {
					request := caller.Request(target).WithContext(context.WithValue(t.Context(), apitest.ScopedCostRequest{}, true))
					if trees {
						request.Header.Set(core.DisplayTreesHeaderForTest, "1")
					}
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					return apitest.WantStatus(t, "read "+target, response, http.StatusOK)
				}
				withSession := path + "&session=s-reader"
				serve(path)
				serve(withSession)
				without, baseline, _ := rig.measureResponse(t, "without session", func() *httptest.ResponseRecorder { return serve(path) })
				with, named, _ := rig.measureResponse(t, "with session", func() *httptest.ResponseRecorder { return serve(withSession) })
				if node := apitest.DecodeBody[core.GraphReferencesRead](t, without).Node; node.ID != message.ID {
					t.Fatalf("the ordinary read returned node %q, want %s", node.ID, message.ID)
				}
				if without.Body.String() != with.Body.String() {
					t.Errorf("naming the session changed the response body: without %s with %s", without.Body, with.Body)
				}
				if baseline.Statements == 0 || baseline.RoundTrips == 0 || named.Statements == 0 || named.RoundTrips == 0 {
					t.Fatalf("UNKNOWN: the recorder saw no statements or no database calls in a measured read: without %+v with %+v", baseline, named)
				}
				if baseline != named {
					t.Errorf("warmed References costs with session = %+v, without session = %+v, want equal statement and round-trip counts", named, baseline)
				}
			})
		}
	}
}

func scopedCostOnlyReads() []scopedRead {
	reads := make([]scopedRead, len(testserver.ReferenceTargetsRoutes))
	for index, route := range testserver.ReferenceTargetsRoutes {
		reads[index] = scopedRead{
			route: route.Path, etag: true,
			target: func(f *scopedReadFixture) string {
				return route.Target(f.ref("cS"), f.ref("cD3"), f.ref("aD2"), f.ref("mS"), f.ref("cP"))
			},
		}
	}
	return reads
}

var scopedCostPasses = []string{"cold", "warm", "kept", "not modified"}

type scopedCostRig struct {
	handler   http.Handler
	database  *store.Store
	served    *api.ServerForTest
	pool      *store.Pool
	sent      *storetest.SentStatements
	guard     *apitest.ScopedCostGuard
	cookie    *http.Cookie
	exchanges map[string]map[string][2]int
}

func newScopedCostRig(t *testing.T, database *store.Store) *scopedCostRig {
	t.Helper()
	sent := new(storetest.SentStatements)
	guard := new(apitest.ScopedCostGuard)
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		tracers := []pgx.QueryTracer{guard}
		if config.ConnConfig.Tracer != nil {
			tracers = []pgx.QueryTracer{config.ConnConfig.Tracer, guard}
		}
		config.ConnConfig.Tracer = multitracer.New(tracers...)
	})
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:             recorded,
		Identity:          identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(recorded.Pool)},
		Settle:            time.Hour,
		DocsTestOptions:   apitest.DocsTestOptions{NoCompactionQueue: true},
		SearchTestOptions: apitest.SearchTestOptions{SearchItemsWorkerRuns: true},
	})
	testwait.Receive(t, "the counted server's boot mark", api.ServerBootMarkForTest(served))
	generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(context.Background(), "alice")
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse alice's session cookie: %v", err)
	}
	return &scopedCostRig{
		handler: handler, database: database, served: served, pool: recorded.Pool, sent: sent, guard: guard, cookie: cookie,
		exchanges: map[string]map[string][2]int{},
	}
}

func (r *scopedCostRig) measureRead(t *testing.T, f *scopedReadFixture, read scopedRead, trees bool) map[string]scopedReadCount {
	t.Helper()
	target := read.target(f)
	counts := map[string]scopedReadCount{}
	exchanges := map[string][2]int{}
	r.exchanges[scopedReadVariant(read, trees)] = exchanges
	r.Serve(t, target, trees, "", read.wantStatus(), "the warming")
	r.coldConnections(t)
	(*api.ServerListAnswersForTest(r.served)), (*api.ServerCommentListsForTest(r.served)) = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest), api.NewCommentListCacheForTest(api.CommentListCacheBytesForTest)
	_, counts["cold"], exchanges["cold"] = r.measure(t, target, trees, "", read.wantStatus(), "cold")
	(*api.ServerListAnswersForTest(r.served)), (*api.ServerCommentListsForTest(r.served)) = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest), api.NewCommentListCacheForTest(api.CommentListCacheBytesForTest)
	warm, warmCount, warmExchanges := r.measure(t, target, trees, "", read.wantStatus(), "warm")
	counts["warm"], exchanges["warm"] = warmCount, warmExchanges
	if read.kept && !read.asOf {
		before := core.ListAnswerCacheAnsweredForTest((*api.ServerListAnswersForTest(r.served)))
		_, counts["kept"], exchanges["kept"] = r.measure(t, target, trees, "", read.wantStatus(), "kept")
		if after := core.ListAnswerCacheAnsweredForTest((*api.ServerListAnswersForTest(r.served))); after != before+1 {
			t.Errorf("the kept pass was answered %d times from the kept answers, want once", after-before)
		}
	}
	if read.conditional() {
		etag := warm.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("the warm answer of %s carries no ETag", target)
		}
		_, counts["not modified"], exchanges["not modified"] = r.measure(t, target, trees, etag, http.StatusNotModified, "not modified")
	}
	return counts
}

func (r *scopedCostRig) measure(t *testing.T, target string, trees bool, etag string, status int, pass string) (*httptest.ResponseRecorder, scopedReadCount, [2]int) {
	t.Helper()
	return r.measureResponse(t, pass, func() *httptest.ResponseRecorder {
		return r.Serve(t, target, trees, etag, status, pass)
	})
}

func (r *scopedCostRig) measureResponse(t *testing.T, pass string, serve func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, scopedReadCount, [2]int) {
	t.Helper()
	testserver.AwaitQuietDatabase(t, r.database, false)
	statements, trips := r.sent.StatementCount(), r.sent.RoundTripCount()
	r.guard.Begin()
	response := serve()
	testserver.AwaitQuietDatabase(t, r.database, false)
	if foreign := r.guard.End(); len(foreign) != 0 {
		t.Errorf("%s: a caller other than the read sent statements on the counted pools while it was counted: %v", pass, foreign)
	}
	if blind := r.sent.Blind(); len(blind) != 0 {
		t.Fatalf("%s: the recorder could not read the wire: %v", pass, blind)
	}
	count := scopedReadCount{}
	for _, statement := range r.sent.StatementsSince(statements) {
		if !apitest.ScopedReadConnectionSetup(statement) {
			count.Statements++
		}
	}
	exchanges := r.sent.RoundTripsSince(trips)
	for _, trip := range exchanges {
		if trip.Kind != storetest.RoundTripStartup &&
			!(trip.Kind == storetest.RoundTripSimple && len(trip.Statements) == 1 && apitest.ScopedReadConnectionSetup(trip.Statements[0])) {
			count.RoundTrips++
		}
	}
	return response, count, [2]int{trips, trips + len(exchanges)}
}

func (r *scopedCostRig) logExchanges(t *testing.T, name, pass string, exchanges []storetest.RoundTrip) {
	t.Helper()
	span := r.exchanges[name][pass]
	for index, trip := range exchanges[span[0]:span[1]] {
		t.Logf("%s %s exchange %d: kind=%s connection=%d application=%q prepared=%q closes=%d refused=%+v",
			name, pass, index+1, trip.Kind, trip.Connection, trip.ApplicationName, trip.Prepared, trip.Closes, trip.Refused)
		for _, statement := range trip.Statements {
			t.Logf("%s %s exchange %d statement: sql=%q failed=%t code=%q connection_first=%t",
				name, pass, index+1, statement.SQL, statement.Failed, statement.Code, statement.ConnectionFirst)
		}
	}
}

func (r *scopedCostRig) Serve(t *testing.T, target string, trees bool, etag string, status int, pass string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(t.Context(), apitest.ScopedCostRequest{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.AddCookie(r.cookie)
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s read of %s: status=%d body=%s, want %d", pass, target, response.Code, response.Body.String(), status)
	}
	return response
}

func (r *scopedCostRig) coldConnections(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	testserver.AwaitQuietDatabase(t, r.database, false)
	closeIdle := func(pool *store.Pool) {
		for _, conn := range pool.AcquireAllIdle(ctx) {
			_ = conn.Conn().Close(ctx)
			conn.Release()
		}
	}
	closeIdle(r.pool)
	for _, open := range []func() (*pgxpool.Pool, error){r.pool.Rooms, r.pool.RoomAppends, r.pool.Compaction, r.pool.Horizon} {
		separate, err := open()
		if err != nil {
			t.Fatalf("open a separate pool of the counted store: %v", err)
		}
		separate.Reset()
	}
	for _, open := range []func() (*store.Pool, error){r.pool.TextTrees, r.pool.Outbox} {
		separate, err := open()
		if err != nil {
			t.Fatalf("open a separate pool of the counted store: %v", err)
		}
		closeIdle(separate)
	}
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("dial the counted connection: %v", err)
	}
	conn.Release()
}

func readScopedReadCostsGolden(t *testing.T) map[string]map[string]scopedReadCount {
	t.Helper()
	data, err := os.ReadFile(scopedReadCostsGolden)
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no budget at %s: it holds the count of each read; write it with -update-text-read-costs and commit "+
			"what it writes, giving the reason in the pull request", scopedReadCostsGolden)
	}
	if err != nil {
		t.Fatalf("read %s: %v", scopedReadCostsGolden, err)
	}
	var golden map[string]map[string]scopedReadCount
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatalf("decode %s: %v", scopedReadCostsGolden, err)
	}
	return golden
}

func compareScopedReadCosts(t *testing.T, allReads, partReads []scopedRead, costs map[string]map[string]scopedReadCount, rig *scopedCostRig) {
	t.Helper()
	partVariants := make(map[string]bool, 2*len(partReads))
	for _, read := range partReads {
		for _, trees := range []bool{false, true} {
			partVariants[scopedReadVariant(read, trees)] = true
		}
	}
	if *updateTextReadCosts {
		if t.Failed() {
			t.Fatalf("not writing %s: a read of this run failed", scopedReadCostsGolden)
		}
		var unmeasured []string
		for _, name := range slices.Sorted(maps.Keys(partVariants)) {
			_, cold := costs[name]["cold"]
			_, warm := costs[name]["warm"]
			if !cold || !warm {
				unmeasured = append(unmeasured, name)
			}
		}
		if len(unmeasured) != 0 {
			t.Fatalf("not writing %s: this run measured no cold and warm pass of %d reads of this part, the budget must hold "+
				"every read (run the whole part, with no -run narrowing it): %s", scopedReadCostsGolden, len(unmeasured),
				strings.Join(unmeasured, "; "))
		}
		allVariants := make(map[string]bool, 2*len(allReads))
		for _, read := range allReads {
			for _, trees := range []bool{false, true} {
				allVariants[scopedReadVariant(read, trees)] = true
			}
		}
		scopedReadCostsGoldenMu.Lock()
		defer scopedReadCostsGoldenMu.Unlock()
		merged := map[string]map[string]scopedReadCount{}
		data, err := os.ReadFile(scopedReadCostsGolden)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read %s: %v", scopedReadCostsGolden, err)
		}
		if err == nil {
			if err := json.Unmarshal(data, &merged); err != nil {
				t.Fatalf("decode %s: %v", scopedReadCostsGolden, err)
			}
			if merged == nil {
				merged = map[string]map[string]scopedReadCount{}
			}
		}
		for name := range merged {
			if !allVariants[name] {
				delete(merged, name)
			}
		}
		for name := range partVariants {
			merged[name] = costs[name]
		}
		encoded, err := json.MarshalIndent(merged, "", "  ")
		if err != nil {
			t.Fatalf("encode the budget: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(scopedReadCostsGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(scopedReadCostsGolden, append(encoded, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", scopedReadCostsGolden, err)
		}
		t.Logf("wrote %s", scopedReadCostsGolden)
		return
	}
	golden := readScopedReadCostsGolden(t)
	var exchanges []storetest.RoundTrip
	exchangesRead := false
	for _, name := range slices.Sorted(maps.Keys(costs)) {
		budget, ok := golden[name]
		if !ok {
			t.Errorf("%s has no budget", name)
			continue
		}
		for _, pass := range slices.Sorted(maps.Keys(costs[name])) {
			count := costs[name][pass]
			want, ok := budget[pass]
			switch {
			case !ok:
				t.Errorf("%s %s: %d statements and %d round trips, and the budget holds no such pass", name, pass, count.Statements, count.RoundTrips)
			case count != want:
				if !exchangesRead {
					exchanges = rig.sent.RoundTrips()
					exchangesRead = true
				}
				rig.logExchanges(t, name, pass, exchanges)
				t.Errorf("%s %s: %d statements and %d round trips, the budget holds %d and %d: a change that intends to "+
					"move a count writes %s again with -update-text-read-costs and gives the reason in its pull request, "+
					"and every other change must match it", name, pass,
					count.Statements, count.RoundTrips, want.Statements, want.RoundTrips, scopedReadCostsGolden)
			}
		}
		for pass := range budget {
			if _, ok := costs[name][pass]; !ok {
				t.Errorf("%s: the budget holds a %s pass, which this run did not measure", name, pass)
			}
		}
	}
}
