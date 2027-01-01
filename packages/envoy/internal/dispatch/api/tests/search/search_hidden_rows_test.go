//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenTwinQuery        = "aurora tidewater"
	hiddenRowsMeaningQuery = "nebulaprobe"
	hiddenRowsMarker       = "concealed"
	hiddenRowsRevised      = "revised"
	hiddenRowsRespelled    = "brackish"

	hiddenRowsReader           = "bob"
	hiddenRowsScopedReader     = "carol@example.com"
	hiddenRowsRestrictedReader = "rita@example.com"

	hiddenRowsHostTitle       = "Neutral thread"
	hiddenRowsIssueTitle      = "Aurora survey ledger"
	hiddenRowsCommentA        = "Aurora aurora aurora tidewater almanac."
	hiddenRowsCommentB        = "Tidewater tidewater tidewater aurora compass."
	hiddenRowsCommentC        = "Aurora note quadrant."
	hiddenRowsAsk             = "Is the aurora lantern lit?"
	hiddenRowsMessage         = "The tidewater gauge reads high."
	hiddenRowsDocumentName    = "Tidewater handbook"
	hiddenRowsDocumentContent = "# Tidewater handbook\n\nThe tidewater handbook, beacon edition.\n"
	hiddenRowsDeletedComment  = "Aurora tidewater withdrawn plover."
	hiddenRowsDeletedMessage  = "Tidewater aurora withdrawn heron."
	hiddenRowsSideTitle       = "Side notes"
	hiddenRowsSideAskA        = "Where is the aurora weir kept?"
	hiddenRowsSideAskB        = "When does the tidewater sluice open?"
	hiddenRowsRelayTitle      = "Relay host"
	hiddenRowsRelayComment    = "Aurora tidewater relay kittiwake."
	hiddenRowsRelayMessage    = "Tidewater aurora relay puffin."
	hiddenRowsPrivateTitle    = "Private host"

	hiddenRowsCheckTitle = "Aurora tidewater survey"
	hiddenRowsCheckText  = "Notes on the aurora over the tidewater for the survey."

	hiddenRowsLetInTitle   = "Kestrel winch cable frays at the drum"
	hiddenRowsLetInSpec    = "The kestrel winch's cable frays where it wraps the drum, so every haul past the third layer snags the fairlead. Rewind the cable under tension and replace the worn drum liner."
	hiddenRowsRefusedTitle = "Zephyr turbine bearing seizes after a cold start"
	hiddenRowsRefusedSpec  = "The zephyr turbine's main bearing seizes whenever the nacelle cools below freezing, so every restart after a cold night trips the vibration alarm. Preheat the bearing housing before the first spin of the rotor."
)

const (
	hiddenRowsWide   = "wide"
	hiddenRowsNarrow = "narrow"
	hiddenRowsAuthor = "author"
	hiddenRowsNoRead = ""
)

func hiddenRowsSince(route string) string {
	if strings.HasPrefix(route, "/api/v2/") {
		return "&from=2000-01-01T00:00:00Z"
	}
	return "&updated_since=2000-01-01T00:00:00Z"
}

var hiddenRowsVectors = []struct {
	marker string
	vector []float32
}{
	{hiddenRowsRevised, apitest.AngledVector(0.90, 18)},
	{hiddenRowsRespelled, apitest.AngledVector(0.88, 19)},
	{hiddenRowsMarker, apitest.AngledVector(0.95, 2)},
	{"ledger", apitest.AngledVector(0.80, 3)},
	{"almanac", apitest.AngledVector(0.78, 4)},
	{"compass", apitest.AngledVector(0.76, 5)},
	{"quadrant", apitest.AngledVector(0.74, 6)},
	{"lantern", apitest.AngledVector(0.72, 7)},
	{"gauge", apitest.AngledVector(0.70, 8)},
	{"beacon", apitest.AngledVector(0.68, 9)},
	{"plover", apitest.AngledVector(0.66, 10)},
	{"heron", apitest.AngledVector(0.64, 11)},
	{"osprey", apitest.AngledVector(0.62, 12)},
	{"egret", apitest.AngledVector(0.60, 13)},
	{"weir", apitest.AngledVector(0.58, 14)},
	{"sluice", apitest.AngledVector(0.56, 15)},
	{"kittiwake", apitest.AngledVector(0.54, 16)},
	{"puffin", apitest.AngledVector(0.52, 17)},
}

type hiddenRowsEmbedder struct{}

func (hiddenRowsEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = apitest.DefaultVector()
		if inputType == embed.InputQuery {
			out[index] = apitest.QueryVector()
			continue
		}
		lower := strings.ToLower(text)
		for _, marked := range hiddenRowsVectors {
			if strings.Contains(lower, marked.marker) {
				out[index] = marked.vector
				break
			}
		}
	}
	return out, nil
}

func (hiddenRowsEmbedder) Identity() string     { return embed.BedrockModel }
func (hiddenRowsEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func hiddenRowsServerOptions(t testing.TB, database *store.Store) testserver.TestServerOptions {
	t.Helper()
	return testserver.TestServerOptions{
		Store: database, Embedder: hiddenRowsEmbedder{}, SearchItemsWorkerRuns: true, Clock: clocktest.Held(),
		RelatedBound: apitest.MeaningVerdictBound(t), DuplicateBound: apitest.NearCopyVerdictBound(t),
	}
}

type hiddenRowsKeyedWrite struct {
	name, method, key string
	target            func(base hiddenRowsBase) string
	body              func(base hiddenRowsBase) any
	status            int
}

func hiddenRowsLikelyTitle() string { return "New " + apitest.DuplicateWords[0] }
func hiddenRowsLikelySpec() string  { return strings.Join(apitest.DuplicateWords, " ") + "." }

func hiddenRowsKeyedWrites() []hiddenRowsKeyedWrite {
	fixed := func(target string) func(hiddenRowsBase) string { return func(hiddenRowsBase) string { return target } }
	body := func(value any) func(hiddenRowsBase) any { return func(hiddenRowsBase) any { return value } }
	check := map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
	return []hiddenRowsKeyedWrite{
		{name: "a refused create's kept 409 POSSIBLE_DUPLICATE", method: http.MethodPost, key: "hidden-rows-refused",
			target: fixed("/api/v1/issues"), status: http.StatusConflict,
			body: body(map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec})},
		{name: "a forced create's kept title_matches", method: http.MethodPost, key: "hidden-rows-forced",
			target: fixed("/api/v1/issues"), status: http.StatusCreated,
			body: body(map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec, "force": true})},
		{name: "a create's kept likely_duplicate", method: http.MethodPost, key: "hidden-rows-likely",
			target: fixed("/api/v1/issues"), status: http.StatusCreated,
			body: body(map[string]any{"project": "LIKE", "title": hiddenRowsLikelyTitle(), "spec": hiddenRowsLikelySpec()})},
		{name: "POST /api/v1/projects/{key}/related", method: http.MethodPost, key: "hidden-rows-related-v1",
			target: fixed("/api/v1/projects/HOME/related"), status: http.StatusOK, body: body(check)},
		{name: "POST /api/v2/projects/{key}/related-searches", method: http.MethodPost, key: "hidden-rows-related-v2",
			target: fixed("/api/v2/projects/HOME/related-searches?include=other_projects"), status: http.StatusOK, body: body(check)},
		{name: "an ask create's kept advice", method: http.MethodPost, key: "hidden-rows-ask",
			target: func(base hiddenRowsBase) string { return "/api/v1/issues/" + base.host + "/asks" }, status: http.StatusCreated,
			body: body(map[string]any{"question": "Aurora tidewater question for the survey?"})},
		{name: "a document edit's kept decision-block checks", method: http.MethodPost, key: "hidden-rows-edit",
			target: func(base hiddenRowsBase) string { return "/api/v1/artifacts/" + base.document + "/edits" }, status: http.StatusOK,
			body: body(apitest.InsertAtEnd(":::ask{#survey}\nIs the aurora tidewater survey due?\n:::"))},
		{name: "an issue create's kept advice", method: http.MethodPost, key: "hidden-rows-create",
			target: fixed("/api/v1/issues"), status: http.StatusCreated,
			body: body(map[string]any{"project": "SIDE", "title": "Aurora tidewater side survey", "force": true})},
	}
}

func hiddenMeaningPhase(t *testing.T, phase string, started time.Time) time.Time {
	t.Helper()
	end := time.Now()
	t.Logf("HIDDEN MEANING template phase=%s start=%d end=%d", phase, started.UnixNano(), end.UnixNano())
	return end
}

func hiddenRowsBaseFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "the readable rows every hidden-rows fixture and its twin copy (writeHiddenRowsBase)",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := hiddenRowsServerOptions(t, database)
			options.SearchItemsWorkerRuns = false
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
			defer stop()
			hiddenMeaningPhase(t, "start-server", started)
			var httpWall time.Duration
			requests := 0
			traced := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				at := time.Now()
				handler.ServeHTTP(w, r)
				httpWall += time.Since(at)
				requests++
			})
			writeHiddenRowsBase(t, traced, database, deps, served)
			t.Logf("HIDDEN MEANING template HTTP requests=%d wall_ns=%d", requests, httpWall.Nanoseconds())
			return nil
		},
	}
}

func hiddenRowsVectorBaseFilled(t *testing.T) storetest.Filled {
	t.Helper()
	base := hiddenRowsBaseFilled(t)
	return storetest.Filled{
		Key:  "the hidden-rows base with its meaning vector fill done and graphs built",
		From: &base,
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			apitest.SeedExec(t, database, "the meaning vector fill done",
				`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
			started = hiddenMeaningPhase(t, "mark-vector-fill-done", started)
			graphs(t, database)
			hiddenMeaningPhase(t, "graph-build", started)
			return nil
		},
	}
}

func writeHiddenRowsBase(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) {
	t.Helper()
	started := time.Now()
	host := apitest.CreateInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	apitest.CreateSearchIssue(t, handler, "HOME", hiddenRowsIssueTitle, "")
	for _, body := range []string{hiddenRowsCommentA, hiddenRowsCommentB, hiddenRowsCommentC, hiddenRowsDeletedComment} {
		apitest.CreateThreadComment(t, handler, host, map[string]any{"body": body}, "alice")
	}
	ask := apitest.CreateSearchAsk(t, handler, host, hiddenRowsAsk, "Yes", "No")
	apitest.AnswerSearchAsk(t, handler, ask, map[string]any{"text": "Yes, the lantern is lit."})
	for _, body := range []string{hiddenRowsMessage, hiddenRowsDeletedMessage} {
		apitest.CreateIssueMessage(t, handler, host, map[string]any{"body": body}, "alice")
	}
	document := testserver.CreateProjectDocument(t, handler, "HOME", hiddenRowsDocumentName, hiddenRowsDocumentContent).ID
	apitest.CreateSearchIssue(t, handler, "HOME", hiddenRowsRefusedTitle, hiddenRowsRefusedSpec)

	side := apitest.CreateInteractionIssue(t, handler, "SIDE", hiddenRowsSideTitle, "").Key
	for question, answer := range map[string]string{hiddenRowsSideAskA: "In the north shed.", hiddenRowsSideAskB: "At dawn."} {
		id := apitest.CreateSearchAsk(t, handler, side, question, "North", "South")
		apitest.AnswerSearchAsk(t, handler, id, map[string]any{"text": answer})
	}
	relay := apitest.CreateInteractionIssue(t, handler, "REVK", hiddenRowsRelayTitle, "").Key
	apitest.CreateThreadComment(t, handler, relay, map[string]any{"body": hiddenRowsRelayComment}, "alice")
	apitest.CreateIssueMessage(t, handler, relay, map[string]any{"body": hiddenRowsRelayMessage}, "alice")
	apitest.CreateInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "")
	testserver.MakeProjectPrivate(t, database, deps, "PRIV")
	apitest.NewDuplicateVocabulary(t, handler, "LIKE", (graphkit.DuplicateNudgeScoreForTest+graphkit.DuplicateRefuseScoreForTest)/2)

	started = hiddenMeaningPhase(t, "base-writes", started)
	testserver.SeedMember(t, database, deps, hiddenRowsReader, "full", "")
	testserver.SeedMember(t, database, deps, hiddenRowsScopedReader, "full", "PRIV")
	testserver.SeedMember(t, database, deps, hiddenRowsRestrictedReader, "restricted", "HOME")
	testserver.SeedMember(t, database, deps, hiddenRowsRestrictedReader, "restricted", "SIDE")
	started = hiddenMeaningPhase(t, "seed-members", started)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	started = hiddenMeaningPhase(t, "initial-settle", started)
	apitest.ProcessAllPending(t, database, hiddenRowsEmbedder{})
	started = hiddenMeaningPhase(t, "initial-embedding", started)

	targets := hiddenRowsBase{host: host, document: document}
	for _, write := range hiddenRowsKeyedWrites() {
		response := apitest.KeyedRequest(t, handler, write.method, write.target(targets), write.body(targets), hiddenRowsReader, write.key)
		if response.Code != write.status {
			t.Fatalf("the base's %s: status=%d body=%s, want %d", write.name, response.Code, response.Body.String(), write.status)
		}
	}
	started = hiddenMeaningPhase(t, "keyed-writes", started)
	testserver.AwaitBackgroundWrites(t, served)
	apitest.SettleNow(t, deps.Docs.(*docs.Service), database, document)
	testserver.WindowOwedOwners(t, deps)
	started = hiddenMeaningPhase(t, "final-settle", started)
	apitest.ProcessAllPending(t, database, hiddenRowsEmbedder{})
	started = hiddenMeaningPhase(t, "final-embedding", started)
	apitest.DrainSearchItems(t, context.Background(), database)
	hiddenMeaningPhase(t, "search-items-drain", started)
}

type hiddenRowsBase struct {
	host, issue, nearCopy, forcedCopy                                   string
	commentA, commentB, commentC, ask, message, document                string
	deletedComment, deletedMessage                                      string
	sideHost, sideAskA, sideAskB, relayHost, relayComment, relayMessage string
	privateHost, likelyCandidate                                        string
}

func readHiddenRowsBase(t *testing.T, database *store.Store) hiddenRowsBase {
	t.Helper()
	one := func(what, query string, args ...any) string {
		t.Helper()
		var ids []string
		rows, err := database.Pool.Query(t.Context(), query, args...)
		if err == nil {
			ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil || len(ids) != 1 {
			t.Fatalf("find %s in the hidden-rows base: %v (found %v, want one)", what, err, ids)
		}
		return ids[0]
	}
	issue := func(title, author string) string {
		return one("the issue "+title, `select key from issues where title = $1 and created_by ->> 'id' = $2`, title, author)
	}
	comment := func(marker string) string {
		return one("the comment holding "+marker, `select id::text from comments where strpos(body, $1) > 0`, marker)
	}
	message := func(marker string) string {
		return one("the message holding "+marker, `select id::text from messages where strpos(body, $1) > 0`, marker)
	}
	ask := func(marker string) string {
		return one("the ask holding "+marker, `select id::text from asks where strpos(question, $1) > 0`, marker)
	}
	return hiddenRowsBase{
		host: issue(hiddenRowsHostTitle, "alice"), issue: issue(hiddenRowsIssueTitle, "alice"),
		nearCopy: issue(hiddenRowsRefusedTitle, "alice"),
		forcedCopy: one("the forced create's issue", `select key from issues where title = $1 and created_by ->> 'id' = $2`,
			hiddenRowsRefusedTitle, hiddenRowsReader),
		commentA: comment("almanac"), commentB: comment("compass"), commentC: comment("quadrant"),
		ask: ask("lantern"), message: message("gauge"),
		document:       one("the project document", `select id::text from artifacts where project_key = 'HOME' and issue_key is null and strpos(lower(name), 'handbook') > 0`),
		deletedComment: comment("plover"), deletedMessage: message("heron"),
		sideHost: issue(hiddenRowsSideTitle, "alice"), sideAskA: ask("weir"), sideAskB: ask("sluice"),
		relayHost: issue(hiddenRowsRelayTitle, "alice"), relayComment: comment("kittiwake"), relayMessage: message("puffin"),
		privateHost:     issue(hiddenRowsPrivateTitle, "alice"),
		likelyCandidate: one("LIKE's candidate", `select key from issues where project_key = 'LIKE' and title = $1`, "Candidate "+apitest.DuplicateWords[0]),
	}
}

type hiddenRowsAdded struct {
	issue, issueSpec, document, comment, ask, openAsk, message string
	tidewaterOnly                                              []string
}

type hiddenRowsMeaningMode int

const (
	hiddenRowsArmsOff hiddenRowsMeaningMode = iota
	hiddenRowsExactSlices
	hiddenRowsWholeGraphs
)

type hiddenTwinWorld struct {
	side     string
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	served   *api.ServerForTest
	base     hiddenRowsBase
	added    hiddenRowsAdded
	hidden   map[string]map[string]bool
	labels   map[string]string
	cut      asof.Cut
	meaning  hiddenRowsMeaningMode
	sql      *hiddenMeaningSQLProfile
	itemsMu  sync.Mutex
	walked   map[string]bool
	read     map[string]bool
	lists    core.SearchKeywordListsForTest
}

func newHiddenTwinWorld(t *testing.T, side string, meaning hiddenRowsMeaningMode, lists core.SearchKeywordListsForTest) *hiddenTwinWorld {
	t.Helper()
	filled := hiddenRowsBaseFilled(t)
	if meaning != hiddenRowsArmsOff {
		filled = hiddenRowsVectorBaseFilled(t)
	}
	started := time.Now()
	database := storetest.OpenFilled(t, filled)
	if t.Name() == hiddenMeaningTest {
		t.Logf("HIDDEN MEANING %s open-filled start=%d end=%d", side, started.UnixNano(), time.Now().UnixNano())
	}
	return newHiddenTwinWorldOn(t, side, meaning, database, lists)
}

func newHiddenTwinWorldOn(t *testing.T, side string, meaning hiddenRowsMeaningMode, database *store.Store, lists core.SearchKeywordListsForTest) *hiddenTwinWorld {
	t.Helper()
	var sql *hiddenMeaningSQLProfile
	if t.Name() == hiddenMeaningTest {
		sql = &hiddenMeaningSQLProfile{}
		database.Pool = storetest.Traced(t, database.Pool, hiddenMeaningSQLTracer{}, nil)
		t.Cleanup(func() { sql.report(t, side) })
	}
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	options := hiddenRowsServerOptions(t, database)
	options.SearchOneKeywordList, options.SearchOneListRestricted = lists == oneList, lists == oneList
	if meaning != hiddenRowsArmsOff {
		options.MeaningVectorArms = true
		options.ForceMeaningVectorWalk = meaning == hiddenRowsWholeGraphs
	}
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, options)
	w := &hiddenTwinWorld{
		side: side, handler: handler, database: database, deps: deps, served: served, base: readHiddenRowsBase(t, database),
		hidden: map[string]map[string]bool{hiddenRowsReader: {}, hiddenRowsScopedReader: {}, hiddenRowsRestrictedReader: {}},
		labels: map[string]string{}, meaning: meaning, sql: sql, lists: lists, walked: map[string]bool{}, read: map[string]bool{},
	}
	if meaning != hiddenRowsArmsOff {
		searchkit.NewMeaningVectorResidency().Prewarm(t.Context(), database, time.Minute)
		indexes, err := store.ReadMeaningVectorIndexes(t.Context(), database.Pool, nil)
		if err != nil || len(indexes) == 0 {
			t.Fatalf("%s: read the prewarmed graphs: %v (found %d)", side, err, len(indexes))
		}
		for _, index := range indexes {
			if !index.Resident {
				t.Fatalf("%s: the %s graph of %s is not resident after the prewarm", side, index.Kind, index.Project)
			}
		}
		served.BeforeMeaningItem = w.sawItem
	}
	b := w.base
	for item, label := range map[string]string{
		"issue " + b.host: "HOME's host issue", "issue " + b.issue: "readable issue I1",
		"issue " + b.nearCopy: "the readable near copy", "issue " + b.forcedCopy: "bob's forced near copy",
		"comment " + b.commentA: "readable comment A", "comment " + b.commentB: "readable comment b",
		"comment " + b.commentC: "readable comment C", "ask " + b.ask: "readable ask", "message " + b.message: "readable message",
		"document " + b.document: "readable document", "comment " + b.deletedComment: "the comment the delete step deletes",
		"message " + b.deletedMessage: "the message the delete step deletes",
		"issue " + b.sideHost:         "SIDE's host issue", "ask " + b.sideAskA: "SIDE's answered question A",
		"ask " + b.sideAskB: "SIDE's answered question B", "issue " + b.relayHost: "REVK's host issue",
		"comment " + b.relayComment: "REVK's comment", "message " + b.relayMessage: "REVK's message",
		"issue " + b.privateHost: "PRIV's host issue",
	} {
		w.labels[item] = label
	}
	w.hide(hiddenRowsReader, "hidden: PRIV's host issue", "issue "+b.privateHost)
	for _, item := range []string{"issue " + b.relayHost, "comment " + b.relayComment, "message " + b.relayMessage} {
		w.hidden[hiddenRowsRestrictedReader][item] = true
	}
	return w
}

func (w *hiddenTwinWorld) hide(reader, label string, items ...string) {
	for _, item := range items {
		w.hidden[reader][item] = true
		if reader == hiddenRowsReader {
			w.hidden[hiddenRowsRestrictedReader][item] = true
		}
		if _, named := w.labels[item]; !named || strings.HasPrefix(label, "hidden") {
			w.labels[item] = label
		}
	}
}

func (w *hiddenTwinWorld) hideFromBoth(label string, items ...string) {
	w.hide(hiddenRowsReader, label, items...)
	w.hide(hiddenRowsScopedReader, label, items...)
}

func (w *hiddenTwinWorld) label(item string) string {
	if label, named := w.labels[item]; named {
		return label + " (" + item + ")"
	}
	return item
}

func (w *hiddenTwinWorld) labelled(items []string) string {
	labels := make([]string, len(items))
	for index, item := range items {
		labels[index] = w.label(item)
	}
	return "[" + strings.Join(labels, ", ") + "]"
}

func (w *hiddenTwinWorld) settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.served)
	testserver.WindowOwedOwners(t, w.deps)
	apitest.ProcessAllPending(t, w.database, hiddenRowsEmbedder{})
}

func hiddenRowsMeaningBounds(t *testing.T, worlds ...*hiddenTwinWorld) {
	t.Helper()
	bound := apitest.SharedWaitBound(t)
	for _, w := range worlds {
		if w.meaning == hiddenRowsArmsOff {
			continue
		}
		(*api.ServerSearchBoundForTest(w.served)) = bound
		w.served.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
			(*core.MeaningFilteredBudgetAllowanceForTest(&budget)) = bound
			return budget
		}
	}
}

func (w *hiddenTwinWorld) sawItem(_ context.Context, item core.MeaningItemSeenForTest) []string {
	w.itemsMu.Lock()
	defer w.itemsMu.Unlock()
	if core.MeaningItemSeenKindForTest(&item) == searchkit.MeaningWalkItemForTest {
		w.walked[core.MeaningItemSeenGraphForTest(&item)] = true
	}
	for _, project := range core.MeaningItemSeenProjectsForTest(&item) {
		w.read[core.MeaningItemSeenGraphForTest(&item)+" of "+project] = true
	}
	return nil
}

func (w *hiddenTwinWorld) takeRead() map[string]bool {
	w.itemsMu.Lock()
	defer w.itemsMu.Unlock()
	read := w.read
	w.read = map[string]bool{}
	return read
}

func (w *hiddenTwinWorld) requireRead(t *testing.T, what string, want ...string) map[string]bool {
	t.Helper()
	if w.meaning == hiddenRowsArmsOff {
		return nil
	}
	read := w.takeRead()
	for _, slice := range want {
		if !read[slice] {
			t.Errorf("%s: %s read by the vector arms the slices %v, want %s among them", w.side, what, slices.Sorted(maps.Keys(read)), slice)
		}
	}
	return read
}

func (w *hiddenTwinWorld) requireWholeGraphsWalked(t *testing.T) {
	t.Helper()
	if w.meaning != hiddenRowsWholeGraphs {
		return
	}
	w.itemsMu.Lock()
	defer w.itemsMu.Unlock()
	for _, kind := range store.MeaningGraphKinds {
		if !w.walked[kind.Key] {
			t.Errorf("%s: no compared reader walked the %s graph", w.side, kind.Key)
		}
	}
}

func (w *hiddenTwinWorld) requireAddedVectors(t *testing.T, changed bool) {
	t.Helper()
	a := w.added
	markers := map[string]string{}
	if changed {
		for _, item := range []string{a.issue, a.document, a.comment, a.openAsk, a.message} {
			markers[item] = hiddenRowsRevised
		}
		for _, item := range a.tidewaterOnly {
			markers[item] = hiddenRowsRespelled
		}
	}
	windows := map[string]struct{ kind, owner string }{
		"issue": {"issue", ""}, "document": {"document_block", ""}, "comment": {"comment_block", "comment/"},
		"ask": {"ask_part", "ask/"}, "message": {"message_block", "message/"},
	}
	for _, item := range append([]string{a.issue, a.issueSpec, a.document, a.comment, a.ask, a.openAsk, a.message}, a.tidewaterOnly...) {
		kind, id, _ := strings.Cut(item, " ")
		window, marker := windows[kind], cmp.Or(markers[item], hiddenRowsMarker)
		var held, copied int
		var marked bool
		if err := w.database.Pool.QueryRow(t.Context(), `
			select count(*),
			       count(*) filter (where e.embedded_hash = e.content_hash and v.model = e.model and v.embedding = e.embedding::halfvec(1536)),
			       coalesce(bool_or(strpos(lower(e.text_snapshot), $3) > 0), false)
			  from embeddings e
			  left join meaning_vectors v on v.project_key = 'PRIV' and v.kind = e.kind and v.id = e.id
			 where e.kind = $1 and split_part(e.id, '#', 1) = $2 and e.text_snapshot ~ '[^[:space:]]'`,
			window.kind, window.owner+id, marker).Scan(&held, &copied, &marked); err != nil {
			t.Fatalf("%s: read the vectors of %s: %v", w.side, w.label(item), err)
		}
		if held == 0 || copied != held || !marked {
			t.Fatalf("%s: meaning_vectors holds the present vector of %d of the %d windows of %s, one of them holding %q: %t; want each window's, one holding it",
				w.side, copied, held, w.label(item), marker, marked)
		}
	}
}

func (w *hiddenTwinWorld) documents() *docs.Service { return w.deps.Docs.(*docs.Service) }

func (w *hiddenTwinWorld) write(t *testing.T, method, target string, body any, login string, status int) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.WantStatus(t, w.side+": "+method+" "+target+" as "+login, apitest.DispatchRequest(t, w.handler, method, target, body, login), status)
}

func (w *hiddenTwinWorld) createIssue(t *testing.T, project, title, spec string) model.Issue {
	t.Helper()
	return apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, "alice"))
}

func (w *hiddenTwinWorld) refKey(t *testing.T, artifactID string) string {
	t.Helper()
	var refKey string
	if err := w.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref_key of artifact %s: %v", artifactID, err)
	}
	return refKey
}

func (w *hiddenTwinWorld) meaningCopies(t *testing.T, kind, owner string) int {
	t.Helper()
	var copies int
	if err := w.database.Pool.QueryRow(t.Context(),
		`select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, kind, owner).Scan(&copies); err != nil {
		t.Fatalf("count the meaning_vectors rows of %s %s: %v", kind, owner, err)
	}
	return copies
}

func (w *hiddenTwinWorld) deletePosts(t *testing.T, comments, messages []string, copied bool) {
	t.Helper()
	posts := []struct {
		kind, window, route string
		ids                 []string
	}{
		{"comment", "comment_block", "/api/v1/comments/", comments},
		{"message", "message_block", "/api/v1/messages/", messages},
	}
	for _, post := range posts {
		for _, id := range post.ids {
			if copied && w.meaningCopies(t, post.window, id) == 0 {
				t.Errorf("%s: %s held no meaning_vectors copy before its delete, so the delete's check proves nothing", w.side, w.label(post.kind+" "+id))
			}
			w.write(t, http.MethodDelete, post.route+id, nil, "alice", http.StatusOK)
			if copies := w.meaningCopies(t, post.window, id); copies != 0 {
				t.Errorf("%s: %s left %d live meaning_vectors rows once its delete committed, want none in any partition", w.side, w.label(post.kind+" "+id), copies)
			}
		}
	}
}

func (w *hiddenTwinWorld) addRowsOfAnotherProject(t *testing.T) {
	t.Helper()
	issue := w.createIssue(t, "PRIV", "Concealed aurora tidewater private issue", "Concealed aurora tidewater private spec.")
	w.added.issue, w.added.issueSpec = "issue "+issue.Key, "document "+issue.PrimaryArtifactID
	w.added.document = "document " + testserver.CreateProjectDocument(t, w.handler, "PRIV", "Concealed tidewater manual",
		"# Concealed tidewater manual\n\nConcealed aurora tidewater manual.\n").ID
	host := w.base.privateHost
	w.added.comment = "comment " + apitest.CreateThreadComment(t, w.handler, host, map[string]any{"body": "Concealed aurora tidewater private comment."}, "alice").ID
	ask := apitest.CreateSearchAsk(t, w.handler, host, "Concealed aurora tidewater question?", "Yes", "No")
	apitest.AnswerSearchAsk(t, w.handler, ask, map[string]any{"text": "Concealed answer, kept in the vault."})
	w.added.ask = "ask " + ask
	w.added.openAsk = "ask " + apitest.CreateSearchAsk(t, w.handler, host, "Concealed aurora tidewater open question?", "Yes", "No")
	w.added.message = "message " + apitest.CreateIssueMessage(t, w.handler, host, map[string]any{"body": "Concealed tidewater aurora private message."}, "alice").ID
	for index := range 10 {
		w.added.tidewaterOnly = append(w.added.tidewaterOnly, "comment "+apitest.CreateThreadComment(t, w.handler, host,
			map[string]any{"body": fmt.Sprintf("Concealed tidewater estuary entry %d.", index+1)}, "alice").ID)
	}
	w.hide(hiddenRowsReader, "hidden: a row of PRIV", w.added.issue, w.added.issueSpec, w.added.document, w.added.comment,
		w.added.ask, w.added.openAsk, w.added.message)
	w.hide(hiddenRowsReader, "hidden: a comment of PRIV holding tidewater alone", w.added.tidewaterOnly...)
}

func (w *hiddenTwinWorld) changeRowsOfAnotherProject(t *testing.T) {
	t.Helper()
	id := func(item string) string { return strings.SplitN(item, " ", 2)[1] }
	w.write(t, http.MethodPatch, "/api/v1/issues/"+id(w.added.issue), map[string]any{"title": "Concealed aurora tidewater private issue revised"}, "alice", http.StatusOK)
	w.write(t, http.MethodPost, "/api/v1/artifacts/"+id(w.added.document)+"/edits", apitest.InsertAtEnd("Concealed tidewater tidewater revised paragraph."), "alice", http.StatusOK)
	apitest.SettleNow(t, w.documents(), w.database, id(w.added.document))
	w.write(t, http.MethodPatch, "/api/v1/comments/"+id(w.added.comment), map[string]any{"body": "Concealed tidewater tidewater aurora revised comment."}, "alice", http.StatusOK)
	w.write(t, http.MethodPatch, "/api/v1/asks/"+id(w.added.openAsk), map[string]any{"question": "Concealed aurora tidewater open question, revised?"}, "alice", http.StatusOK)
	w.write(t, http.MethodPatch, "/api/v1/messages/"+id(w.added.message), map[string]any{"body": "Concealed aurora tidewater revised message."}, "alice", http.StatusOK)
	for index, item := range w.added.tidewaterOnly {
		w.write(t, http.MethodPatch, "/api/v1/comments/"+id(item), map[string]any{"body": fmt.Sprintf("Concealed tidewater tidewater brackish entry %d.", index+1)}, "alice", http.StatusOK)
	}
}

type hiddenTwinAnswer struct {
	named []string
	body  string
	exact string
	set   []string
	pair  string
	path  string
}

type hiddenRowsRead struct {
	name, reader string
	route        string
	family       hiddenRowsReaderFamily
	read         func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer
	beforeSteps  func(t *testing.T, w *hiddenTwinWorld, answer hiddenTwinAnswer)
}

type hiddenRowsSearchShape int

const (
	hiddenRowsKeywords hiddenRowsSearchShape = iota
	hiddenRowsFused
	hiddenRowsMeaningList
)

type hiddenRowsReaderFamily int

const (
	hiddenRowsOtherReaders hiddenRowsReaderFamily = iota
	hiddenRowsKeywordReaders
	hiddenRowsFullReaders
	hiddenRowsMeaningReaders
)

func hiddenRowsSearchFamily(shape hiddenRowsSearchShape) hiddenRowsReaderFamily {
	switch shape {
	case hiddenRowsKeywords:
		return hiddenRowsKeywordReaders
	case hiddenRowsFused:
		return hiddenRowsFullReaders
	case hiddenRowsMeaningList:
		return hiddenRowsMeaningReaders
	}
	panic("unknown hidden-rows search shape")
}

type hiddenRowsRoutes int

const (
	hiddenRowsEveryRoute hiddenRowsRoutes = iota
	hiddenRowsResultsRoute
	hiddenRowsOtherRoutes
)

func (routes hiddenRowsRoutes) of(reads []hiddenRowsRead) []hiddenRowsRead {
	if routes == hiddenRowsEveryRoute {
		return reads
	}
	return slices.DeleteFunc(reads, func(read hiddenRowsRead) bool {
		return (read.route == "/api/v1/search/results") != (routes == hiddenRowsResultsRoute)
	})
}

const hiddenMeaningTest = "TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers"

type hiddenMeaningSQLProfile struct {
	mu       sync.Mutex
	requests []*hiddenMeaningRequest
}

type hiddenMeaningRequest struct {
	Phase   string
	Target  string
	Reader  string
	WallNS  int64
	Calls   []hiddenMeaningSQLCall
	started time.Time
	mu      sync.Mutex
}

type hiddenMeaningSQLCall struct {
	Group   string
	StartNS int64
	EndNS   int64
}

type hiddenMeaningRequestKey struct{}
type hiddenMeaningSQLStartKey struct{}

type hiddenMeaningSQLStart struct {
	request *hiddenMeaningRequest
	group   string
	at      time.Time
}

type hiddenMeaningSQLTracer struct{}

func hiddenMeaningSQLGroup(query string) string {
	query = strings.TrimSpace(query)
	switch {
	case strings.HasPrefix(query, "with q as not materialized (") && strings.Contains(query, "p.passage_score is null"):
		return "present-result-page"
	case strings.HasPrefix(query, "with bm25_probe as materialized ("):
		return "keyword-bm25"
	case strings.HasPrefix(query, "with author_issue as materialized ("):
		return "keyword-author"
	case strings.HasPrefix(query, "select set_config"):
		return "set-config"
	case strings.Contains(query, "meaning_item") && (strings.HasPrefix(query, "savepoint") || strings.HasPrefix(query, "rollback to") || strings.HasPrefix(query, "release")):
		return "meaning-item-savepoint"
	case strings.HasPrefix(query, "/* meaning ") || strings.Contains(query, "meaning_vectors") || strings.Contains(query, "meaning_walk"):
		return "meaning-statement"
	case query == "begin" || query == "commit" || query == "rollback":
		return "transaction-control"
	default:
		return "other-sql"
	}
}

func hiddenMeaningStart(ctx context.Context, query string, batch bool) context.Context {
	request, ok := ctx.Value(hiddenMeaningRequestKey{}).(*hiddenMeaningRequest)
	if !ok {
		return ctx
	}
	group := hiddenMeaningSQLGroup(query)
	if batch && group == "other-sql" {
		group = "other-batch"
	}
	return context.WithValue(ctx, hiddenMeaningSQLStartKey{}, hiddenMeaningSQLStart{request, group, time.Now()})
}

func hiddenMeaningEnd(ctx context.Context) {
	end := time.Now()
	start, ok := ctx.Value(hiddenMeaningSQLStartKey{}).(hiddenMeaningSQLStart)
	if !ok {
		return
	}
	request := start.request
	call := hiddenMeaningSQLCall{start.group, start.at.Sub(request.started).Nanoseconds(), end.Sub(request.started).Nanoseconds()}
	request.mu.Lock()
	request.Calls = append(request.Calls, call)
	request.mu.Unlock()
}

func (hiddenMeaningSQLTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return hiddenMeaningStart(ctx, data.SQL, false)
}

func (hiddenMeaningSQLTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	hiddenMeaningEnd(ctx)
}

func (hiddenMeaningSQLTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil || len(data.Batch.QueuedQueries) == 0 {
		return ctx
	}
	return hiddenMeaningStart(ctx, data.Batch.QueuedQueries[0].SQL, true)
}

func (hiddenMeaningSQLTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (hiddenMeaningSQLTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	hiddenMeaningEnd(ctx)
}

func (p *hiddenMeaningSQLProfile) report(t *testing.T, side string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) != 84 {
		t.Errorf("HIDDEN MEANING %s: traced %d of 84 requests", side, len(p.requests))
		return
	}
	out := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "hidden-meaning-"+side+".jsonl")
	file, err := os.Create(out)
	if err != nil {
		t.Errorf("create meaning trace: %v", err)
		return
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close meaning trace: %v", err)
		}
	}()
	encoder := json.NewEncoder(file)
	for _, request := range p.requests {
		request.mu.Lock()
		err := encoder.Encode(request)
		request.mu.Unlock()
		if err != nil {
			t.Errorf("write meaning trace: %v", err)
			return
		}
	}
}

func (w *hiddenTwinWorld) searchAnswer(t *testing.T, target, login string, shape hiddenRowsSearchShape, path string) hiddenTwinAnswer {
	t.Helper()
	what := w.side + ": GET " + target + " as " + login
	handler := w.handler
	if w.sql != nil {
		trace := &hiddenMeaningRequest{Phase: t.Name(), Target: target, Reader: login}
		handler = http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			trace.started = time.Now()
			w.handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), hiddenMeaningRequestKey{}, trace)))
			trace.WallNS = time.Since(trace.started).Nanoseconds()
			w.sql.mu.Lock()
			w.sql.requests = append(w.sql.requests, trace)
			w.sql.mu.Unlock()
		})
	}
	response := apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login), http.StatusOK)
	var results []displaymodel.SearchResult
	var total, reachable int
	var capped bool
	var degraded string
	if strings.HasPrefix(target, "/api/v2/") {
		page := apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
		results, total, reachable, capped, degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		results, total, reachable, capped, degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	answer := hiddenTwinAnswer{path: searchReadPath(t, w.database, w.served, what, response)}
	if want := pathOf(w.lists, path); answer.path != want {
		t.Errorf("%s read its keywords on the path %q, want %q", what, answer.path, want)
	}
	ranked := make([]string, len(results))
	for index, result := range results {
		item := result.Kind + " " + result.ID
		answer.named = append(answer.named, item)
		ranked[index] = fmt.Sprintf("%s %.9f", item, result.Rank)
	}
	counts := fmt.Sprintf("total=%d total_capped=%t reachable=%d degraded=%q", total, capped, reachable, degraded)
	if shape != hiddenRowsKeywords {
		if degraded != "" {
			t.Errorf("%s: %s as %s answered degraded %q, want a full answer with its meaning list", w.side, target, login, degraded)
		}
		if w.meaning != hiddenRowsArmsOff {
			if ran := oneSearchRecord(t, w.database, "id = $1::uuid", apitest.SearchIDOf(t, what, response)).Shape; !strings.HasSuffix(ran, searchkit.SearchShapeVectorsForTest) {
				t.Errorf("%s ran the shape %q, want one ending in %s: its vector arms did not run", what, ran, searchkit.SearchShapeVectorsForTest)
			}
		}
	}
	switch shape {
	case hiddenRowsMeaningList:
		if len(results) == 0 {
			t.Errorf("%s: %s as %s answered no meaning hit, so it compares no meaning list", w.side, target, login)
		}
		answer.exact = counts + " hits=" + strings.Join(ranked, ", ")
	default:
		answer.exact = counts
		if total <= len(results) {
			answer.set = slices.Sorted(slices.Values(answer.named))
		}
		if shape == hiddenRowsKeywords {
			answer.pair = w.pairOrder(answer.named)
		}
	}
	return answer
}

func (w *hiddenTwinWorld) pairOrder(named []string) string {
	a, b := slices.Index(named, "comment "+w.base.commentA), slices.Index(named, "comment "+w.base.commentB)
	switch {
	case a < 0 || b < 0:
		return ""
	case a < b:
		return "A before b"
	}
	return "b before A"
}

func (w *hiddenTwinWorld) relatedAnswer(t *testing.T, method, target string, body any, login string) hiddenTwinAnswer {
	t.Helper()
	w.takeRead()
	response := apitest.WantStatus(t, w.side+": "+method+" "+target+" as "+login, apitest.DispatchRequest(t, w.handler, method, target, body, login), http.StatusOK)
	want := []string{"issue of HOME", "ask of HOME", "message of HOME"}
	if method == http.MethodPost {
		want = append(want, "ask of SIDE")
	}
	if read := w.requireRead(t, method+" "+target, want...); method == http.MethodGet && read["ask of SIDE"] {
		t.Errorf("%s: %s %s read SIDE's questions by the vector arms, want no other project's", w.side, method, target)
	}
	offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
	var answer hiddenTwinAnswer
	var related, others []string
	for _, item := range offered.Related {
		related = append(related, item.Kind+" "+item.ID)
	}
	for _, item := range offered.OtherProjects {
		others = append(others, item.Kind+" "+item.ID)
	}
	answer.named = append(slices.Clone(related), others...)
	answer.set = slices.Sorted(slices.Values(related))
	answer.exact = fmt.Sprintf("outcome=%s search=%s search_query=%q missing=%q other_projects=%v",
		offered.Outcome, offered.Search, offered.SearchQuery, offered.Missing, others)
	return answer
}

func (w *hiddenTwinWorld) viewer(t *testing.T, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("%s: resolve what %s may read: %v", w.side, login, err)
	}
	return viewer
}

func (w *hiddenTwinWorld) termsAnswer(t *testing.T, login, title, text string, drop bool) hiddenTwinAnswer {
	t.Helper()
	picked, err := api.ServerPickRelatedTermsForTest(w.served, t.Context(), w.database.Pool, "HOME", text, title, *searchkit.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{}), w.viewer(t, login), drop)
	if err != nil {
		t.Fatalf("%s: pick the terms of %q as %s: %v", w.side, title, login, err)
	}
	terms := make([]string, len(picked.Terms))
	for index, term := range picked.Terms {
		terms[index] = fmt.Sprintf("%s/%s df=%d idf=%.12f score=%.12f", term.Lexeme, term.Surface, term.DF, term.IDF, term.Score)
	}
	return hiddenTwinAnswer{exact: fmt.Sprintf("items=%d text_lexemes=%d no_lexemes=%t terms=%v",
		picked.Items, picked.TextLexemes, picked.NoLexemes, terms)}
}

func (w *hiddenTwinWorld) gateAnswer(t *testing.T, login, title, spec string) hiddenTwinAnswer {
	t.Helper()
	gate := graphkit.ServerDuplicateGateForTest(w.served.Server, core.WithHeldViewerForTest(t.Context(), w.viewer(t, login)), model.Actor{Kind: "user", ID: login}, "HOME", title, spec, nil)
	var answer hiddenTwinAnswer
	candidates := make([]string, len(gate.Candidates))
	for index, candidate := range gate.Candidates {
		answer.named = append(answer.named, "issue "+candidate.Key)
		candidates[index] = fmt.Sprintf("%s %.9f", candidate.Key, candidate.Score)
	}
	var refused []string
	for _, refusal := range graphkit.DuplicateGateResultRefusalsForTest(gate) {
		refused = append(refused, refusal.Key)
	}
	nudged := ""
	if nudge := graphkit.DuplicateGateResultNudgeForTest(gate); nudge != nil {
		nudged = nudge.Key
	}
	answer.exact = fmt.Sprintf("not_made=%q refused=%v nudged=%q candidates=%v", gate.NotMade, refused, nudged, candidates)
	return answer
}

func (w *hiddenTwinWorld) refusedCreateAnswer(t *testing.T) hiddenTwinAnswer {
	t.Helper()
	response := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec}, hiddenRowsReader)
	if response.Code != http.StatusConflict {
		t.Fatalf("%s: the reader's create of a readable near copy answered status=%d body=%s, want 409; a create let in writes an issue on one side", w.side, response.Code, response.Body.String())
	}
	refusal := apitest.RequireDuplicateRefusal(t, response)
	answer := hiddenTwinAnswer{body: response.Body.String()}
	var named []string
	for _, candidate := range refusal.Candidates {
		answer.named = append(answer.named, "issue "+candidate.Key)
		named = append(named, candidate.Key)
	}
	answer.exact = fmt.Sprintf("code=%s error=%q candidates=%v", refusal.Code, refusal.Error, named)
	return answer
}

func (w *hiddenTwinWorld) replayAnswer(t *testing.T, write hiddenRowsKeyedWrite) hiddenTwinAnswer {
	t.Helper()
	response := apitest.KeyedRequest(t, w.handler, write.method, write.target(w.base), write.body(w.base), hiddenRowsReader, write.key)
	if !apitest.Replayed(response) || response.Code != write.status {
		t.Fatalf("%s: the repeat of %s answered status=%d replayed=%t body=%s, want its kept %d replayed",
			w.side, write.name, response.Code, apitest.Replayed(response), response.Body.String(), write.status)
	}
	return hiddenTwinAnswer{body: response.Body.String(), exact: fmt.Sprintf("status=%d body=%s", response.Code, response.Body.String())}
}

func (w *hiddenTwinWorld) answererAnswer(t *testing.T, login, project string) hiddenTwinAnswer {
	t.Helper()
	asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
	w.takeRead()
	found, err := api.ServerGoingSearchForTest(w.served, searchorigin.ForAnswerRun(asking), project, model.Actor{Kind: "user", ID: login}, model.BrowserActor(login))(t.Context(), hiddenTwinQuery)
	if err != nil {
		t.Fatalf("%s: the answerer's search as %s: %v", w.side, login, err)
	}
	w.requireRead(t, "the answerer's search as "+login, "issue of HOME", "ask of HOME", "message of HOME", "document of HOME", "comment of HOME")
	answer := hiddenTwinAnswer{exact: fmt.Sprintf("incomplete=%t", found.Incomplete)}
	for _, hit := range found.Hits {
		answer.named = append(answer.named, hit.Kind+" "+hit.ID)
	}
	if len(found.Hits) < searchkit.SearchDefaultLimitForTest {
		answer.set = slices.Sorted(slices.Values(answer.named))
	}
	return answer
}

func hiddenRowsReads(family hiddenRowsReaderFamily) []hiddenRowsRead {
	query := url.QueryEscape(hiddenTwinQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	limit := fmt.Sprintf("&limit=%d", apiMoveSearch.SearchMaxLimitForTest)
	search := func(name, target string, shape hiddenRowsSearchShape, login, path string) hiddenRowsRead {
		route, _, _ := strings.Cut(target, "?")
		return hiddenRowsRead{name: name, reader: login, route: route, family: hiddenRowsSearchFamily(shape),
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.searchAnswer(t, target, login, shape, path)
			}}
	}
	baseSearch := func(name, target string, shape hiddenRowsSearchShape, path string) hiddenRowsRead {
		read := search(name, target, shape, hiddenRowsReader, path)
		read.beforeSteps = func(t *testing.T, w *hiddenTwinWorld, answer hiddenTwinAnswer) {
			t.Helper()
			b := w.base
			want := []string{"issue " + b.issue, "document " + b.document, "comment " + b.commentA, "ask " + b.ask, "message " + b.message}
			if shape == hiddenRowsMeaningList && w.meaning == hiddenRowsArmsOff {
				want = []string{"issue " + b.issue, "ask " + b.ask, "message " + b.message}
			}
			requireHiddenRowsSearchHolds(t, w, target, "before the steps", answer, want)
		}
		return read
	}
	var reads []hiddenRowsRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		since := hiddenRowsSince(route)
		reads = append(reads,
			baseSearch(route+", keywords_only", route+"?q="+query+"&keywords_only=true"+limit, hiddenRowsKeywords, hiddenRowsWide),
			baseSearch(route+", full", route+"?q="+query+limit, hiddenRowsFused, hiddenRowsWide),
			baseSearch(route+", the meaning list of every project", route+"?q="+meaning+limit, hiddenRowsMeaningList, hiddenRowsWide),
			baseSearch(route+", keywords_only, of the items updated since 2000", route+"?q="+query+"&keywords_only=true"+since+limit,
				hiddenRowsKeywords, hiddenRowsNarrow),
			baseSearch(route+", full, of the items updated since 2000", route+"?q="+query+since+limit, hiddenRowsFused, hiddenRowsNarrow),
			search(route+", rita's keywords_only search of every project", route+"?q="+query+"&keywords_only=true"+limit,
				hiddenRowsKeywords, hiddenRowsRestrictedReader, hiddenRowsNarrow),
			search(route+", rita's full search of every project", route+"?q="+query+limit, hiddenRowsFused, hiddenRowsRestrictedReader, hiddenRowsNarrow),
		)
	}
	results := "/api/v1/search/results?q="
	reads = append(reads,
		search("the meaning list of one project", results+meaning+"&project=HOME"+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsNarrow),
		search("the meaning list with status set", results+meaning+"&status=triage"+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsNarrow),
		search("the meaning list with author set", results+meaning+"&author=alice"+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsAuthor),
		search("the meaning list with updated_since set", results+meaning+"&updated_since=2000-01-01T00:00:00Z"+limit, hiddenRowsMeaningList,
			hiddenRowsReader, hiddenRowsNarrow),
		search("the meaning list of two projects", "/api/v2/search-results?q="+meaning+"&project=HOME&project=SIDE"+limit, hiddenRowsMeaningList,
			hiddenRowsReader, hiddenRowsNarrow),
		search("keywords_only, one project", results+query+"&project=HOME&keywords_only=true"+limit, hiddenRowsKeywords, hiddenRowsReader, hiddenRowsNarrow),
		search("keywords_only, two projects", "/api/v2/search-results?q="+query+"&project=HOME&project=SIDE&keywords_only=true"+limit, hiddenRowsKeywords,
			hiddenRowsReader, hiddenRowsNarrow),
	)
	check := map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
	checkQuery := url.Values{"title": {hiddenRowsCheckTitle}, "text": {hiddenRowsCheckText}}.Encode()
	related := func(name, method, target string, body any) hiddenRowsRead {
		return hiddenRowsRead{name: name, reader: hiddenRowsReader,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.relatedAnswer(t, method, target, body, hiddenRowsReader)
			}}
	}
	answerer := func(name string, family hiddenRowsReaderFamily) hiddenRowsRead {
		return hiddenRowsRead{name: name, reader: hiddenRowsReader, family: family,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.answererAnswer(t, hiddenRowsReader, "HOME")
			}}
	}
	reads = append(reads,
		related("the related-item check, POST /api/v1/projects/{key}/related", http.MethodPost, "/api/v1/projects/HOME/related", check),
		related("the related-item check, GET /api/v1/projects/{key}/related", http.MethodGet, "/api/v1/projects/HOME/related?"+checkQuery, nil),
		related("the related-item check, POST /api/v2/projects/{key}/related-searches", http.MethodPost, "/api/v2/projects/HOME/related-searches?include=other_projects", check),
		answerer("the answerer's search of HOME", hiddenRowsOtherReaders),
		answerer("the answerer's search of HOME, beside the full searches", hiddenRowsFullReaders),
		hiddenRowsRead{name: "the refused create through POST /api/v1/issues", reader: hiddenRowsReader,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer { return w.refusedCreateAnswer(t) }},
	)
	for _, login := range []string{hiddenRowsReader, hiddenRowsScopedReader} {
		reads = append(reads, hiddenRowsTermsAndGateReads(login)...)
	}
	scoped := hiddenRowsScopedReader
	reads = append(reads,
		search("carol's keywords_only search of HOME", results+query+"&project=HOME&keywords_only=true"+limit, hiddenRowsKeywords, scoped, hiddenRowsNarrow),
		search("carol's full search of HOME", results+query+"&project=HOME"+limit, hiddenRowsFused, scoped, hiddenRowsNarrow),
		search("carol's meaning list of HOME", results+meaning+"&project=HOME"+limit, hiddenRowsMeaningList, scoped, hiddenRowsNarrow),
	)
	for _, write := range hiddenRowsKeyedWrites() {
		reads = append(reads, hiddenRowsRead{name: "the replay of " + write.name, reader: hiddenRowsReader,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer { return w.replayAnswer(t, write) }})
	}
	return slices.DeleteFunc(reads, func(read hiddenRowsRead) bool { return read.family != family })
}

func hiddenRowsTermsAndGateReads(login string) []hiddenRowsRead {
	return []hiddenRowsRead{
		{name: login + "'s related-item check's terms", reader: login,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.termsAnswer(t, login, hiddenRowsCheckTitle, hiddenRowsCheckTitle+"\n"+hiddenRowsCheckText, searchkit.DropUnheldTermsForTest)
			}},
		{name: login + "'s near-copy gate's terms", reader: login,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.termsAnswer(t, login, hiddenRowsLetInTitle, graphkit.DuplicateGateTextForTest(hiddenRowsLetInTitle, hiddenRowsLetInSpec), searchkit.PriceUnheldTermsForTest)
			}},
		{name: login + "'s near-copy gate, the create no readable row copies", reader: login,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.gateAnswer(t, login, hiddenRowsLetInTitle, hiddenRowsLetInSpec)
			}},
		{name: login + "'s near-copy gate, the create a readable issue copies", reader: login,
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.gateAnswer(t, login, hiddenRowsRefusedTitle, hiddenRowsRefusedSpec)
			}},
	}
}

func hiddenRowsPastReads(cut func(w *hiddenTwinWorld) asof.Cut, family hiddenRowsReaderFamily) []hiddenRowsRead {
	query := url.QueryEscape(hiddenTwinQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	past := func(name, target string, shape hiddenRowsSearchShape) hiddenRowsRead {
		route, _, _ := strings.Cut(target, "?")
		return hiddenRowsRead{name: "at the cut, " + name, reader: hiddenRowsReader, route: route, family: hiddenRowsSearchFamily(shape),
			read: func(t *testing.T, w *hiddenTwinWorld) hiddenTwinAnswer {
				return w.searchAnswer(t, testserver.WithAsOf(t, target, cut(w)), hiddenRowsReader, shape, hiddenRowsNoRead)
			}}
	}
	limit := fmt.Sprintf("&limit=%d", apiMoveSearch.SearchMaxLimitForTest)
	reads := []hiddenRowsRead{
		past("keywords_only", "/api/v1/search/results?q="+query+"&keywords_only=true"+limit, hiddenRowsKeywords),
		past("full", "/api/v1/search/results?q="+query+limit, hiddenRowsFused),
		past("the meaning list", "/api/v1/search/results?q="+meaning+limit, hiddenRowsMeaningList),
		past("the meaning list of one project", "/api/v1/search/results?q="+meaning+"&project=HOME"+limit, hiddenRowsMeaningList),
	}
	return slices.DeleteFunc(reads, func(read hiddenRowsRead) bool { return read.family != family })
}

func (w *hiddenTwinWorld) requireNoHiddenItem(t *testing.T, read hiddenRowsRead, answer hiddenTwinAnswer) {
	t.Helper()
	hidden := w.hidden[read.reader]
	for _, item := range answer.named {
		if hidden[item] {
			t.Errorf("%s: %s answered %s, which %s may not read", w.side, read.name, w.label(item), read.reader)
		}
	}
	if answer.body == "" {
		return
	}
	for item := range hidden {
		id := strings.SplitN(item, " ", 2)[1]
		if namesID(answer.body, id) {
			t.Errorf("%s: %s names %s, which %s may not read: %s", w.side, read.name, w.label(item), read.reader, answer.body)
		}
	}
}

func namesID(text, id string) bool {
	word := func(r byte) bool {
		return r == '-' || r == '_' || ('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
	}
	for from := 0; ; {
		at := strings.Index(text[from:], id)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(id)
		if (start == 0 || !word(text[start-1])) && (end == len(text) || !word(text[end])) {
			return true
		}
		from = start + 1
	}
}

type hiddenRowsWalk struct {
	beforeSteps   bool
	fixture, twin *hiddenTwinWorld
	reads         []hiddenRowsRead
	pastReads     []hiddenRowsRead
	paths         map[string]int
}

func onBothSides(t *testing.T, fixture, twin func(t *testing.T)) {
	t.Helper()
	var sides sync.WaitGroup
	sides.Go(func() { t.Run("fixture", fixture) })
	sides.Go(func() { t.Run("twin", twin) })
	sides.Wait()
}

func (walk *hiddenRowsWalk) onBoth(t *testing.T, what string, run func(t *testing.T, w *hiddenTwinWorld)) {
	t.Helper()
	if !t.Run(what, func(t *testing.T) {
		onBothSides(t, func(t *testing.T) { run(t, walk.fixture) }, func(t *testing.T) { run(t, walk.twin) })
	}) {
		t.FailNow()
	}
}

func (walk *hiddenRowsWalk) read(t *testing.T, phase string, reads []hiddenRowsRead, settled bool) {
	t.Helper()
	t.Run(phase, func(t *testing.T) {
		var answered, wanted []hiddenTwinAnswer
		onBothSides(t,
			func(t *testing.T) {
				for _, read := range reads {
					answered = append(answered, read.read(t, walk.fixture))
				}
			},
			func(t *testing.T) {
				for _, read := range reads {
					wanted = append(wanted, read.read(t, walk.twin))
				}
			})
		for index := range min(len(answered), len(wanted)) {
			read, got, want := reads[index], answered[index], wanted[index]
			walk.fixture.requireNoHiddenItem(t, read, got)
			walk.twin.requireNoHiddenItem(t, read, want)
			if walk.beforeSteps && read.beforeSteps != nil {
				read.beforeSteps(t, walk.fixture, got)
				read.beforeSteps(t, walk.twin, want)
			}
			if got.path != hiddenRowsNoRead {
				walk.paths[got.path]++
			}
			if got.exact != want.exact {
				t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", read.name, got.exact, want.exact)
			}
			if got.set != nil && want.set != nil && !slices.Equal(got.set, want.set) {
				t.Errorf("%s answered the hits %s, where the twin answered %s", read.name,
					walk.fixture.labelled(got.set), walk.twin.labelled(want.set))
			}
			if (got.set == nil) != (want.set == nil) {
				t.Errorf("%s's page holds every hit on one side and not on the other: fixture %v, twin %v", read.name, got.set != nil, want.set != nil)
			}
			if got.pair == want.pair {
				continue
			}
			if settled {
				t.Errorf("%s orders the reversal pair %s once both sides rewrote search_items, where the twin orders it %s", read.name, got.pair, want.pair)
			} else {
				t.Logf("%s orders the reversal pair %s where the twin orders it %s: word statistics count the fixture's hidden rows", read.name, got.pair, want.pair)
			}
		}
	})
}

type hiddenRowsStep struct {
	name          string
	fixture, twin func(w *hiddenTwinWorld, t *testing.T)
	copied        func(w *hiddenTwinWorld, t *testing.T)
	vacuumed      bool
}

func hiddenRowsSteps() []hiddenRowsStep {
	return []hiddenRowsStep{
		{name: "add rows of another project", fixture: (*hiddenTwinWorld).addRowsOfAnotherProject,
			copied: func(w *hiddenTwinWorld, t *testing.T) { w.requireAddedVectors(t, false) }},
		{name: "change their text", fixture: (*hiddenTwinWorld).changeRowsOfAnotherProject,
			copied: func(w *hiddenTwinWorld, t *testing.T) { w.requireAddedVectors(t, true) }},
		{name: "take REVK away from the reader", vacuumed: true,
			fixture: func(w *hiddenTwinWorld, t *testing.T) {
				testserver.MakeProjectPrivate(t, w.database, w.deps, "REVK")
				w.hideFromBoth("hidden: a row of REVK, taken away", "issue "+w.base.relayHost, "comment "+w.base.relayComment, "message "+w.base.relayMessage)
			},
			twin: func(w *hiddenTwinWorld, t *testing.T) {
				w.deletePosts(t, []string{w.base.relayComment}, []string{w.base.relayMessage}, true)
				w.hideFromBoth("hidden: a row of REVK, deleted", "comment "+w.base.relayComment, "message "+w.base.relayMessage)
			}},
		{name: "delete them, and a readable comment and message", vacuumed: true,
			fixture: func(w *hiddenTwinWorld, t *testing.T) {
				w.deleteHiddenRows(t)
				w.deleteReadablePosts(t)
			},
			twin: (*hiddenTwinWorld).deleteReadablePosts},
	}
}

func (w *hiddenTwinWorld) deleteHiddenRows(t *testing.T) {
	t.Helper()
	id := func(item string) string { return strings.SplitN(item, " ", 2)[1] }
	comments := []string{id(w.added.comment)}
	for _, item := range w.added.tidewaterOnly {
		comments = append(comments, id(item))
	}
	w.deletePosts(t, comments, []string{id(w.added.message)}, true)
	w.markDocumentDeleted(t, id(w.added.document))
}

// markDocumentDeleted deletes a document by the mark that an earlier build wrote and every read still
// honours: DELETE /api/v1/artifacts/{id} refuses a project's document, and an issue's document that
// ever held text.
func (w *hiddenTwinWorld) markDocumentDeleted(t *testing.T, id string) {
	t.Helper()
	if w.meaningCopies(t, "document_block", id) == 0 {
		t.Errorf("%s: %s held no meaning_vectors copy before its delete, so the delete's check proves nothing", w.side, w.label("document "+id))
	}
	apitest.MarkDeleted(t, w.database, id, 1)
	if copies := w.meaningCopies(t, "document_block", id); copies != 0 {
		t.Errorf("%s: %s left %d live meaning_vectors rows once its delete committed, want none in any partition", w.side, w.label("document "+id), copies)
	}
}

func (w *hiddenTwinWorld) deleteReadablePosts(t *testing.T) {
	t.Helper()
	w.deletePosts(t, []string{w.base.deletedComment}, []string{w.base.deletedMessage}, true)
	w.hideFromBoth("hidden: deleted", "comment "+w.base.deletedComment, "message "+w.base.deletedMessage)
}

// rewriteDropsDeletes rewrites search_items (VACUUM, then VACUUM FULL) until the rewrite takes as
// many row versions into the table and its indexes as there are live rows. A snapshot taken in its
// database, by an automatic ANALYZE or any other backend, can reach back to a transaction that
// another database holds, and both vacuums then keep the deleted versions while it lasts
// (docs/testing/a-vacuum-keeps-the-rows-that-an-older-snapshot-may-read.md): so the rewrite is
// tried again, and a snapshot of its database that never ends fails the wait at its bound. The
// count reads reltuples, which an autovacuum pass would write again from the live rows alone, so
// it holds only while autovacuum is off for the table (storetest's searchItemsStatistics).
func (w *hiddenTwinWorld) rewriteDropsDeletes(t *testing.T) {
	t.Helper()
	var autovacuumOff bool
	if err := w.database.Pool.QueryRow(t.Context(), `
		select coalesce(reloptions @> array['autovacuum_enabled=false'], false) or current_setting('autovacuum') = 'off'
		  from pg_class where oid = 'search_items'::regclass`).Scan(&autovacuumOff); err != nil {
		t.Fatalf("%s: read whether autovacuum may run on search_items: %v", w.side, err)
	}
	if !autovacuumOff {
		t.Fatalf("%s: autovacuum may run on search_items, and its pass writes reltuples from the live rows alone, so the count of the row versions the rewrite takes cannot see a kept one", w.side)
	}
	began, tries, first := time.Now(), 0, ""
	testwait.Until(t, w.side+": a rewrite of search_items that keeps no deleted version", func() (string, bool) {
		tries++
		for _, statement := range []string{`vacuum search_items`, `vacuum full search_items`} {
			if _, err := w.database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %s: %v", w.side, statement, err)
			}
		}
		var taken float64
		var live int64
		var holders []string
		if err := w.database.Pool.QueryRow(t.Context(), `
			select c.reltuples, (select count(*) from search_items),
			       coalesce((select array_agg(format('pid %s (%s) at xmin %s', a.pid, coalesce(a.backend_type, 'type not visible'), a.backend_xmin) order by a.pid)
			                   from pg_stat_activity a
			                  where a.pid <> pg_backend_pid() and a.datname = current_database() and a.backend_xmin is not null), '{}')
			  from pg_class c where c.oid = 'search_items'::regclass`).Scan(&taken, &live, &holders); err != nil {
			t.Fatalf("%s: read the row versions the rewrite of search_items took: %v", w.side, err)
		}
		reading := fmt.Sprintf("the rewrite took %.0f row versions into the table and its indexes, and %d rows are live; the backends of its database holding a snapshot: %v", taken, live, holders)
		done := taken == float64(live)
		if !done && first == "" {
			first = reading
		}
		return reading, done
	})
	if first != "" {
		t.Logf("%s: the rewrite of search_items kept a deleted version until try %d, %v in; first: %s", w.side, tries, time.Since(began).Round(time.Millisecond), first)
	}
}

func runHiddenRowsWalk(t *testing.T, family hiddenRowsReaderFamily, routes hiddenRowsRoutes, stopped bool, lists core.SearchKeywordListsForTest) {
	meaning := hiddenRowsArmsOff
	if family != hiddenRowsKeywordReaders {
		meaning = hiddenRowsExactSlices
		if stopped || routes == hiddenRowsResultsRoute {
			meaning = hiddenRowsWholeGraphs
		}
	}
	walk := &hiddenRowsWalk{beforeSteps: true, fixture: newHiddenTwinWorld(t, "fixture", meaning, lists), twin: newHiddenTwinWorld(t, "twin", meaning, lists),
		reads: routes.of(hiddenRowsReads(family)), paths: map[string]int{}}
	hiddenRowsMeaningBounds(t, walk.fixture, walk.twin)
	walk.read(t, "before the steps", walk.reads, true)
	walk.beforeSteps = false
	if !stopped {
		walk.pastReads = routes.of(hiddenRowsPastReads(func(w *hiddenTwinWorld) asof.Cut { return w.cut }, family))
	}
	vacuum := func(step hiddenRowsStep) {
		if !step.vacuumed || family != hiddenRowsMeaningReaders || routes != hiddenRowsResultsRoute {
			return
		}
		walk.onBoth(t, step.name+", vacuum the meaning vector partitions", func(t *testing.T, w *hiddenTwinWorld) {
			vacuumMeaningCopies(t, w.database)
		})
		walk.read(t, step.name+", after VACUUM", walk.reads, false)
		walk.read(t, step.name+", at the cut after VACUUM", walk.pastReads, false)
	}
	for index, step := range hiddenRowsSteps() {
		walk.onBoth(t, step.name, func(t *testing.T, w *hiddenTwinWorld) {
			write := step.fixture
			if w == walk.twin {
				write = step.twin
			}
			if write != nil {
				write(w, t)
			}
			w.settle(t)
			if w == walk.fixture && meaning != hiddenRowsArmsOff && step.copied != nil {
				step.copied(w, t)
			}
		})
		if stopped {
			walk.read(t, step.name+", with the search items worker stopped", walk.reads, false)
			vacuum(step)
			continue
		}
		walk.read(t, step.name+", before the search items worker takes it", walk.reads, false)
		vacuum(step)
		walk.onBoth(t, step.name+", the search items worker takes it", func(t *testing.T, w *hiddenTwinWorld) {
			apitest.DrainSearchItems(t, t.Context(), w.database)
		})
		walk.read(t, step.name+", after the search items worker takes it", walk.reads, false)
		if index == 0 {
			walk.onBoth(t, "take the cut", func(t *testing.T, w *hiddenTwinWorld) {
				testserver.AwaitBackgroundWrites(t, w.served)
				testserver.SafeHorizon(t, w.served)
				w.cut = apitest.DatabaseCut(t, w.database)
				apitest.FillTextVersionsPast(t, w.database, w.cut)
			})
		}
		if len(walk.pastReads) > 0 {
			walk.read(t, step.name+", a search at the cut taken after the first step", walk.pastReads, false)
		}
	}
	walk.fixture.requireWholeGraphsWalked(t)
	walk.twin.requireWholeGraphsWalked(t)
	if family != hiddenRowsOtherReaders {
		requireBothPathsOf(t, "the walk's compared searches", walk.paths, lists)
	}
	if stopped {
		return
	}
	walk.onBoth(t, "both sides rewrite search_items", func(t *testing.T, w *hiddenTwinWorld) {
		w.rewriteDropsDeletes(t)
	})
	walk.read(t, "after both sides rewrite search_items", walk.reads, true)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswers compares keyword answers and counts through
// private-project writes, project revocation and deletes, before the search items worker takes each
// step and after, and once both sides have rewritten search_items, on every search route but
// /api/v1/search/results. TestHiddenRowsMadeReadableAppearInTheReadersAnswers is its readable
// control.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswers(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsKeywordReaders, hiddenRowsOtherRoutes, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswersOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswersOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsKeywordReaders, hiddenRowsOtherRoutes, false, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRoute compares the keyword answers
// and counts of /api/v1/search/results through the same steps, and at a past time.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRoute(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsKeywordReaders, hiddenRowsResultsRoute, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRouteOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRouteOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsKeywordReaders, hiddenRowsResultsRoute, false, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStopped compares the keyword answers
// and counts of every route through the same steps while the search items worker takes none of them.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStopped(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsKeywordReaders, hiddenRowsEveryRoute, true, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStoppedOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStoppedOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsKeywordReaders, hiddenRowsEveryRoute, true, oneList)
}

// TestHiddenRowsMadeReadableAppearInTheReadersAnswers makes the hidden rows of the comparisons
// readable on a copy: every search must then answer each searchable kind of them, with the vector
// arms walking the whole small graphs and with small slices read exactly, so an empty fixture cannot
// satisfy the visibility checks.
func TestHiddenRowsMadeReadableAppearInTheReadersAnswers(t *testing.T) {
	t.Parallel()
	hiddenRowsMadeReadableAppear(t, kindLists)
}

// TestHiddenRowsMadeReadableAppearInTheReadersAnswersOnTheOneKeywordList is the control of the
// comparisons with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestHiddenRowsMadeReadableAppearInTheReadersAnswersOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	hiddenRowsMadeReadableAppear(t, oneList)
}

func hiddenRowsMadeReadableAppear(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	w := newHiddenTwinWorld(t, "control", hiddenRowsWholeGraphs, lists)
	hiddenRowsMeaningBounds(t, w)
	w.addRowsOfAnotherProject(t)
	w.settle(t)
	w.requireAddedVectors(t, false)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	apitest.AccessWrite(t, w.database, "make PRIV public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	graphs(t, w.database)
	markMeaningVectorGraphsResident(t, w.database)
	added := w.added
	every := append([]string{added.issue, added.issueSpec, added.document, added.comment, added.ask, added.openAsk, added.message}, added.tidewaterOnly...)
	requireSearchesHold(t, w, "once the rows are readable", every, every)
	w.requireWholeGraphsWalked(t)
	answered := w.relatedAnswer(t, http.MethodPost, "/api/v1/projects/HOME/related", map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}, hiddenRowsReader)
	if !slices.Contains(answered.named, added.ask) {
		t.Errorf("the related-item check offers %s once PRIV is public, want PRIV's answered question %s among them", w.labelled(answered.named), added.ask)
	}
	found := w.answererAnswer(t, hiddenRowsReader, "")
	if !slices.ContainsFunc(found.named, func(item string) bool { return slices.Contains(every, item) }) {
		t.Errorf("the answerer finds %s once PRIV is public, want a row of PRIV among them", w.labelled(found.named))
	}
	w.served.ForceMeaningVectorWalk = false
	requireSearchesHold(t, w, "once the rows are readable, with small slices read exactly", every, every)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswers compares fused keyword and meaning
// answers with the vector arms on and small slices read exactly, on every search route but
// /api/v1/search/results.
func TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswers(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsFullReaders, hiddenRowsOtherRoutes, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsFullReaders, hiddenRowsOtherRoutes, false, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRoute compares the fused
// answers of /api/v1/search/results with the vector arms walking the whole small graphs, and at a past time.
func TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRoute(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsFullReaders, hiddenRowsResultsRoute, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRouteOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRouteOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsFullReaders, hiddenRowsResultsRoute, false, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStopped compares the fused
// answers with the vector arms walking the whole small graphs while the search items worker takes no step.
func TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStopped(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsFullReaders, hiddenRowsEveryRoute, true, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsFullReaders, hiddenRowsEveryRoute, true, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers compares items, order and ranks
// without keyword hits that could conceal a change in the meaning list. The vector arms walk the
// whole small graphs on /api/v1/search/results and at a past time.
func TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsMeaningReaders, hiddenRowsResultsRoute, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsMeaningReaders, hiddenRowsResultsRoute, false, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutes compares the
// meaning lists with the vector arms on and small slices read exactly, on every other search route.
func TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutes(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsMeaningReaders, hiddenRowsOtherRoutes, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutesOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutesOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsMeaningReaders, hiddenRowsOtherRoutes, false, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStopped compares the
// meaning lists with the vector arms walking the whole small graphs while the search items worker
// takes no step.
func TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStopped(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsMeaningReaders, hiddenRowsEveryRoute, true, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList compares the same answers with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsMeaningReaders, hiddenRowsEveryRoute, true, oneList)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers keeps picker statistics, duplicate verdicts,
// related offers, answerer hits and replay bytes independent of unreadable rows, with the vector arms on.
func TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsOtherReaders, hiddenRowsEveryRoute, false, kindLists)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswersWithTheWorkerStopped keeps the same answers
// independent of unreadable rows with the vector arms walking the whole small graphs while the search
// items worker takes no step.
func TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswersWithTheWorkerStopped(t *testing.T) {
	t.Parallel()
	runHiddenRowsWalk(t, hiddenRowsOtherReaders, hiddenRowsEveryRoute, true, kindLists)
}
func requireSearchesHold(t *testing.T, w *hiddenTwinWorld, state string, matched, near []string) {
	t.Helper()
	query := url.QueryEscape(hiddenTwinQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	limit := fmt.Sprintf("&limit=%d", apiMoveSearch.SearchMaxLimitForTest)
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		since := hiddenRowsSince(route)
		for _, search := range []struct {
			target string
			shape  hiddenRowsSearchShape
			path   string
			want   []string
		}{
			{route + "?q=" + query + "&keywords_only=true" + limit, hiddenRowsKeywords, hiddenRowsWide, matched},
			{route + "?q=" + query + limit, hiddenRowsFused, hiddenRowsWide, matched},
			{route + "?q=" + meaning + limit, hiddenRowsMeaningList, hiddenRowsWide, near},
			{route + "?q=" + query + "&keywords_only=true" + since + limit, hiddenRowsKeywords, hiddenRowsNarrow, matched},
			{route + "?q=" + query + since + limit, hiddenRowsFused, hiddenRowsNarrow, matched},
		} {
			answer := w.searchAnswer(t, search.target, hiddenRowsReader, search.shape, search.path)
			requireHiddenRowsSearchHolds(t, w, search.target, state, answer, search.want)
		}
	}
}

func requireHiddenRowsSearchHolds(t *testing.T, w *hiddenTwinWorld, target, state string, answer hiddenTwinAnswer, want []string) {
	t.Helper()
	for _, item := range want {
		if !slices.Contains(answer.named, item) {
			t.Errorf("%s: %s answers %s %s, want %s among them", w.side, target, w.labelled(answer.named), state, w.label(item))
		}
	}
}

func searchReadPath(t *testing.T, database *store.Store, served *api.ServerForTest, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := apitest.SearchIDOf(t, what, response)
	api.ServerDetachedForTest(served).Wait()
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `select steps from search_records where id = $1::uuid`, id).Scan(&raw); err != nil {
		t.Fatalf("%s: read the steps of its record %s: %v", what, id, err)
	}
	var steps []struct{ Name, Path string }
	if err := json.Unmarshal(raw, &steps); err != nil {
		t.Fatalf("%s: decode the steps of its record %s: %v", what, raw, err)
	}
	path, reads, fallback := hiddenRowsNoRead, 0, false
	for _, step := range steps {
		if step.Name == searchkit.SearchStepBM25ReadForTest {
			if reads == 0 {
				path = step.Path
			}
			reads++
		}
		fallback = fallback || step.Name == searchkit.SearchStepKeywordFallbackForTest
	}
	most := 1
	if fallback {
		most = 2
	}
	if reads > most {
		t.Errorf("%s: its record holds %d bm25_read steps, want at most %d: %s", what, reads, most, raw)
	}
	return path
}

func requireBothPathsOf(t *testing.T, searches string, paths map[string]int, lists core.SearchKeywordListsForTest) {
	t.Helper()
	wide, narrow := pathOf(lists, hiddenRowsWide), pathOf(lists, hiddenRowsNarrow)
	if paths[wide] == 0 || paths[narrow] == 0 {
		t.Errorf("%s read their keywords on the path %s %d times and on the path %s %d times, want each path at least once",
			searches, wide, paths[wide], narrow, paths[narrow])
	}
}
