package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The words of the hidden-rows fixture. hiddenRowsQuery is what every keyword reader searches;
// hiddenRowsMeaningQuery matches no word of any row, so a full search of it answers the meaning
// list alone; hiddenRowsMarker is in the text of every row the fixture's reader may not read.
const (
	hiddenRowsQuery        = "aurora tidewater"
	hiddenRowsMeaningQuery = "nebulaprobe"
	hiddenRowsMarker       = "concealed"

	hiddenRowsReader = "bob"
	// hiddenRowsScopedReader may read HOME and PRIV, and is the reader who searches HOME alone while
	// PRIV's rows change.
	hiddenRowsScopedReader = "carol@example.com"
	// hiddenRowsRestrictedReader is a restricted member on the lists of HOME and SIDE alone, whose
	// search of every project reads its keywords on the narrow path (searchBM25PathFor).
	hiddenRowsRestrictedReader = "rita@example.com"

	hiddenRowsHostTitle  = "Neutral thread"
	hiddenRowsIssueTitle = "Aurora survey ledger"
	// The reversal pair, comments of one length: the comment kind's word statistics order them, b
	// first while "tidewater" is the rarer word and A first once it is the commoner.
	hiddenRowsCommentA = "Aurora aurora aurora tidewater almanac."
	hiddenRowsCommentB = "Tidewater tidewater tidewater aurora compass."
	// hiddenRowsCommentC holds "aurora" alone, so that among the readable rows "tidewater" is the
	// rarer word and the twin orders b before A.
	hiddenRowsCommentC        = "Aurora note quadrant."
	hiddenRowsAsk             = "Is the aurora lantern lit?"
	hiddenRowsMessage         = "The tidewater gauge reads high."
	hiddenRowsDocumentName    = "Tidewater handbook"
	hiddenRowsDocumentContent = "# Tidewater handbook\n\nThe tidewater handbook, beacon edition.\n"
	hiddenRowsDeletedComment  = "Aurora tidewater withdrawn plover."
	hiddenRowsDeletedMessage  = "Tidewater aurora withdrawn heron."
	hiddenRowsReservedComment = "Aurora tidewater reserved osprey."
	hiddenRowsReservedMessage = "Tidewater aurora reserved egret."
	hiddenRowsSideTitle       = "Side notes"
	hiddenRowsSideAskA        = "Where is the aurora weir kept?"
	hiddenRowsSideAskB        = "When does the tidewater sluice open?"
	hiddenRowsRelayTitle      = "Relay host"
	hiddenRowsRelayComment    = "Aurora tidewater relay kittiwake."
	hiddenRowsRelayMessage    = "Tidewater aurora relay puffin."
	hiddenRowsPrivateTitle    = "Private host"

	// The related-item check's text: its words are the reversal pair's and the readable issue's.
	hiddenRowsCheckTitle = "Aurora tidewater survey"
	hiddenRowsCheckText  = "Notes on the aurora over the tidewater for the survey."

	// The near-copy gate's two creates. No readable row copies the first, so it is let in naming
	// nothing; a readable issue copies the second, so it is refused naming that issue.
	hiddenRowsLetInTitle   = "Kestrel winch cable frays at the drum"
	hiddenRowsLetInSpec    = "The kestrel winch's cable frays where it wraps the drum, so every haul past the third layer snags the fairlead. Rewind the cable under tension and replace the worn drum liner."
	hiddenRowsRefusedTitle = "Zephyr turbine bearing seizes after a cold start"
	hiddenRowsRefusedSpec  = "The zephyr turbine's main bearing seizes whenever the nacelle cools below freezing, so every restart after a cold night trips the vibration alarm. Preheat the bearing housing before the first spin of the rotor."
)

// The path a compared search's record names for its bm25 read (searchStep.Path), written in each
// request's row: wide or narrow, and none for a search at a cut, which runs no bm25 read.
const (
	hiddenRowsWide   = "wide"
	hiddenRowsNarrow = "narrow"
	hiddenRowsNoRead = ""
)

// hiddenRowsSince is a date filter every item of the hidden-rows fixtures is newer than, on each
// search route: it narrows a search by more than its projects, which reads the narrow path, and
// leaves out no row.
func hiddenRowsSince(route string) string {
	if strings.HasPrefix(route, "/api/v2/") {
		return "&from=2000-01-01T00:00:00Z"
	}
	return "&updated_since=2000-01-01T00:00:00Z"
}

// hiddenRowsVectors is what hiddenRowsEmbedder answers for a document text: the vector of the
// first marker the text holds, in this order, or defaultVector, cosine 0 with every query and so
// below searchMeaningFloor. Every query sits nearer a hidden row than any readable row, so a hidden
// row a meaning arm let through would lead its list. Each readable row holds a marker of its own,
// at a cosine and an axis of its own, so the readable meaning order holds no tie.
var hiddenRowsVectors = []struct {
	marker string
	vector []float32
}{
	{hiddenRowsMarker, angledVector(0.95, 2)},
	{"ledger", angledVector(0.80, 3)},
	{"almanac", angledVector(0.78, 4)},
	{"compass", angledVector(0.76, 5)},
	{"quadrant", angledVector(0.74, 6)},
	{"lantern", angledVector(0.72, 7)},
	{"gauge", angledVector(0.70, 8)},
	{"beacon", angledVector(0.68, 9)},
	{"plover", angledVector(0.66, 10)},
	{"heron", angledVector(0.64, 11)},
	{"osprey", angledVector(0.62, 12)},
	{"egret", angledVector(0.60, 13)},
	{"weir", angledVector(0.58, 14)},
	{"sluice", angledVector(0.56, 15)},
	{"kittiwake", angledVector(0.54, 16)},
	{"puffin", angledVector(0.52, 17)},
}

// hiddenRowsEmbedder embeds every query as queryVector and every document text by
// hiddenRowsVectors. It holds no state, so the servers of a fixture, of its twin and of the base
// they copy embed alike, and a write a server makes beside a read races nothing.
type hiddenRowsEmbedder struct{}

func (hiddenRowsEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = defaultVector()
		if inputType == embed.InputQuery {
			out[index] = queryVector()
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

// hiddenRowsServerOptions is the server of every database of the hidden-rows checks: searches
// that drain no queue (searchItemsWorkerRuns), so a read before the worker takes a write sees the
// index as the write left it; a held clock and the gate's and the check's bounds at the shared
// wait, so a verdict is the read's and not the machine's speed.
func hiddenRowsServerOptions(t *testing.T, database *store.Store) testServerOptions {
	t.Helper()
	return testServerOptions{
		store: database, embedder: hiddenRowsEmbedder{}, searchItemsWorkerRuns: true, clock: clocktest.Held(),
		relatedBound: meaningVerdictBound(t), duplicateBound: nearCopyVerdictBound(t),
	}
}

// hiddenRowsKeyedWrite is one write the base makes under an Idempotency-Key, which every step
// repeats on the fixture and on its twin. gate marks the near-copy gate's kept answers, which
// carry no meaning result and are compared on the author-only state too.
type hiddenRowsKeyedWrite struct {
	name, method, key string
	target            func(base hiddenRowsBase) string
	body              func(base hiddenRowsBase) any
	status            int
	gate              bool
}

// hiddenRowsLikelyTitle and hiddenRowsLikelySpec are the create newDuplicateVocabulary answers for
// project LIKE: the whole vocabulary, which its candidate shares at a nudge's score.
func hiddenRowsLikelyTitle() string { return "New " + duplicateWords[0] }
func hiddenRowsLikelySpec() string  { return strings.Join(duplicateWords, " ") + "." }

func hiddenRowsKeyedWrites() []hiddenRowsKeyedWrite {
	fixed := func(target string) func(hiddenRowsBase) string { return func(hiddenRowsBase) string { return target } }
	body := func(value any) func(hiddenRowsBase) any { return func(hiddenRowsBase) any { return value } }
	check := map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
	return []hiddenRowsKeyedWrite{
		{name: "a refused create's kept 409 POSSIBLE_DUPLICATE", method: http.MethodPost, key: "hidden-rows-refused",
			target: fixed("/api/v1/issues"), status: http.StatusConflict, gate: true,
			body: body(map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec})},
		{name: "a forced create's kept title_matches", method: http.MethodPost, key: "hidden-rows-forced",
			target: fixed("/api/v1/issues"), status: http.StatusCreated, gate: true,
			body: body(map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec, "force": true})},
		{name: "a create's kept likely_duplicate", method: http.MethodPost, key: "hidden-rows-likely",
			target: fixed("/api/v1/issues"), status: http.StatusCreated, gate: true,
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
			body: body(insertAtEnd(":::ask{#survey}\nIs the aurora tidewater survey due?\n:::"))},
		{name: "an issue create's kept advice", method: http.MethodPost, key: "hidden-rows-create",
			target: fixed("/api/v1/issues"), status: http.StatusCreated,
			body: body(map[string]any{"project": "SIDE", "title": "Aurora tidewater side survey", "force": true})},
	}
}

// hiddenRowsBaseFilled is the template every fixture of the step walk and its twin copy, so the
// two start from one database file: the same ids, the same index pages and the same HNSW graphs,
// whose levels pgvector draws at random per element and which two databases written apart would
// not share. Its rows are all readable to the fixture's reader but PRIV's host issue, and no
// hidden row is ever written into it.
func hiddenRowsBaseFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "the readable rows every hidden-rows fixture and its twin copy (writeHiddenRowsBase)",
		Fill: func(_ context.Context, database *store.Store) error {
			options := hiddenRowsServerOptions(t, database)
			options.searchItemsWorkerRuns = false
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer stop()
			writeHiddenRowsBase(t, handler, database, deps, served)
			return nil
		},
	}
}

// writeHiddenRowsBase writes the readable rows through the routes, in this order, as alice:
//
//   - HOME, the reader's project: its host issue, the issue I1, the reversal pair A and b with C,
//     an answered ask and a message on the host, a project document, the comment and message the
//     delete step deletes on both sides, the comment and message the author-only state takes
//     from the reader, and the near copy of the refused create;
//   - SIDE, read by the reader: two answered questions, the related-item check's cross-project
//     offers;
//   - REVK, read by the reader until the step that takes access away: a comment and a message;
//   - PRIV, private to alice with carol on its list: its host issue alone;
//   - LIKE, newDuplicateVocabulary's project, whose candidate the likely create is nudged at.
//
// Then bob and carol are full members, rita a restricted member on the lists of HOME and SIDE,
// every window is embedded, and bob makes each keyed write of hiddenRowsKeyedWrites, whose kept
// answers name readable items alone.
func writeHiddenRowsBase(t *testing.T, handler http.Handler, database *store.Store, deps Deps, served *server) {
	t.Helper()
	host := createInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	createSearchIssue(t, handler, "HOME", hiddenRowsIssueTitle, "")
	for _, body := range []string{hiddenRowsCommentA, hiddenRowsCommentB, hiddenRowsCommentC, hiddenRowsDeletedComment, hiddenRowsReservedComment} {
		createThreadComment(t, handler, host, map[string]any{"body": body}, "alice")
	}
	ask := createSearchAsk(t, handler, host, hiddenRowsAsk, "Yes", "No")
	answerSearchAsk(t, handler, ask, map[string]any{"text": "Yes, the lantern is lit."})
	for _, body := range []string{hiddenRowsMessage, hiddenRowsDeletedMessage, hiddenRowsReservedMessage} {
		createIssueMessage(t, handler, host, map[string]any{"body": body}, "alice")
	}
	document := createProjectDocument(t, handler, "HOME", hiddenRowsDocumentName, hiddenRowsDocumentContent).ID
	createSearchIssue(t, handler, "HOME", hiddenRowsRefusedTitle, hiddenRowsRefusedSpec)

	side := createInteractionIssue(t, handler, "SIDE", hiddenRowsSideTitle, "").Key
	for question, answer := range map[string]string{hiddenRowsSideAskA: "In the north shed.", hiddenRowsSideAskB: "At dawn."} {
		id := createSearchAsk(t, handler, side, question, "North", "South")
		answerSearchAsk(t, handler, id, map[string]any{"text": answer})
	}
	relay := createInteractionIssue(t, handler, "REVK", hiddenRowsRelayTitle, "").Key
	createThreadComment(t, handler, relay, map[string]any{"body": hiddenRowsRelayComment}, "alice")
	createIssueMessage(t, handler, relay, map[string]any{"body": hiddenRowsRelayMessage}, "alice")
	createInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "")
	makeProjectPrivate(t, database, deps, "PRIV")
	newDuplicateVocabulary(t, handler, "LIKE", (duplicateNudgeScore+duplicateRefuseScore)/2)

	seedMember(t, database, deps, hiddenRowsReader, "full", "")
	seedMember(t, database, deps, hiddenRowsScopedReader, "full", "PRIV")
	seedMember(t, database, deps, hiddenRowsRestrictedReader, "restricted", "HOME")
	seedMember(t, database, deps, hiddenRowsRestrictedReader, "restricted", "SIDE")
	awaitBackgroundWrites(t, served)
	windowOwedOwners(t, deps)
	processAllPending(t, database, hiddenRowsEmbedder{})

	targets := hiddenRowsBase{host: host, document: document}
	for _, write := range hiddenRowsKeyedWrites() {
		response := keyedRequest(t, handler, write.method, write.target(targets), write.body(targets), hiddenRowsReader, write.key)
		if response.Code != write.status {
			t.Fatalf("the base's %s: status=%d body=%s, want %d", write.name, response.Code, response.Body.String(), write.status)
		}
	}
	awaitBackgroundWrites(t, served)
	settleDocumentNow(t, deps.Docs.(*docs.Service), database, document)
	windowOwedOwners(t, deps)
	processAllPending(t, database, hiddenRowsEmbedder{})
	drainSearchItems(t, context.Background(), database)
}

// hiddenRowsBase is the id of each readable row of the base, read again from a copy by the words
// only that row holds.
type hiddenRowsBase struct {
	host, issue, nearCopy, forcedCopy                                   string
	commentA, commentB, commentC, ask, message, document                string
	deletedComment, deletedMessage, reservedComment, reservedMessage    string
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
		reservedComment: comment("osprey"), reservedMessage: message("egret"),
		sideHost: issue(hiddenRowsSideTitle, "alice"), sideAskA: ask("weir"), sideAskB: ask("sluice"),
		relayHost: issue(hiddenRowsRelayTitle, "alice"), relayComment: comment("kittiwake"), relayMessage: message("puffin"),
		privateHost:     issue(hiddenRowsPrivateTitle, "alice"),
		likelyCandidate: one("LIKE's candidate", `select key from issues where project_key = 'LIKE' and title = $1`, "Candidate "+duplicateWords[0]),
	}
}

// hiddenRowsAdded is each hidden row a fixture wrote, as "<kind> <id>", by its role in the steps.
type hiddenRowsAdded struct {
	issue, issueSpec, document, comment, ask, openAsk, message, fileComment, fileAsk string
	tidewaterOnly                                                                    []string
	nearCopies                                                                       []hiddenRowsNearCopy
}

// hiddenRowsNearCopy is a near copy of one of the gate's creates that its reader may not read: its
// issue's key and its spec's artifact id.
type hiddenRowsNearCopy struct{ key, spec, title string }

// hiddenRowsWorld is one database of a step walk, the fixture or its twin or a control copy, with
// the server that reads it and what its reader may not read on it now.
type hiddenRowsWorld struct {
	side     string
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	base     hiddenRowsBase
	added    hiddenRowsAdded
	// hidden is, by reader, each item that reader may not read on this database now, as "<kind>
	// <id>", an issue's spec as "document <id>" beside it.
	hidden map[string]map[string]bool
	labels map[string]string
	cut    asof.Cut
}

func newHiddenRowsWorld(t *testing.T, side string) *hiddenRowsWorld {
	t.Helper()
	database := storetest.OpenFilled(t, hiddenRowsBaseFilled(t))
	database.TextVersionsReachMargin = asOfReachMargin
	handler, _, deps, served := newRegisteredTestServer(t, hiddenRowsServerOptions(t, database))
	w := &hiddenRowsWorld{
		side: side, handler: handler, database: database, deps: deps, served: served, base: readHiddenRowsBase(t, database),
		hidden: map[string]map[string]bool{hiddenRowsReader: {}, hiddenRowsScopedReader: {}, hiddenRowsRestrictedReader: {}},
		labels: map[string]string{},
	}
	b := w.base
	for item, label := range map[string]string{
		"issue " + b.host: "HOME's host issue", "issue " + b.issue: "readable issue I1",
		"issue " + b.nearCopy: "the readable near copy", "issue " + b.forcedCopy: "bob's forced near copy",
		"comment " + b.commentA: "readable comment A", "comment " + b.commentB: "readable comment b",
		"comment " + b.commentC: "readable comment C", "ask " + b.ask: "readable ask", "message " + b.message: "readable message",
		"document " + b.document: "readable document", "comment " + b.deletedComment: "the comment the delete step deletes",
		"message " + b.deletedMessage:  "the message the delete step deletes",
		"comment " + b.reservedComment: "the comment the author-only state takes away",
		"message " + b.reservedMessage: "the message the author-only state takes away",
		"issue " + b.sideHost:          "SIDE's host issue", "ask " + b.sideAskA: "SIDE's answered question A",
		"ask " + b.sideAskB: "SIDE's answered question B", "issue " + b.relayHost: "REVK's host issue",
		"comment " + b.relayComment: "REVK's comment", "message " + b.relayMessage: "REVK's message",
		"issue " + b.privateHost: "PRIV's host issue",
	} {
		w.labels[item] = label
	}
	w.hide(hiddenRowsReader, "hidden: PRIV's host issue", "issue "+b.privateHost)
	// REVK's list never names rita, so she may read none of its rows from the start; bob reads them,
	// under the labels above, until a step takes REVK away.
	for _, item := range []string{"issue " + b.relayHost, "comment " + b.relayComment, "message " + b.relayMessage} {
		w.hidden[hiddenRowsRestrictedReader][item] = true
	}
	return w
}

// hide records items as rows reader may not read on this database from now on, under label. A row
// bob may not read rita may not read either: her projects are some of his, and the reservations
// and deletes hold for her alike.
func (w *hiddenRowsWorld) hide(reader, label string, items ...string) {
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

// hideFromBoth records items as rows neither bob nor carol may read.
func (w *hiddenRowsWorld) hideFromBoth(label string, items ...string) {
	w.hide(hiddenRowsReader, label, items...)
	w.hide(hiddenRowsScopedReader, label, items...)
}

func (w *hiddenRowsWorld) label(item string) string {
	if label, named := w.labels[item]; named {
		return label + " (" + item + ")"
	}
	return item
}

func (w *hiddenRowsWorld) labelled(items []string) string {
	labels := make([]string, len(items))
	for index, item := range items {
		labels[index] = w.label(item)
	}
	return "[" + strings.Join(labels, ", ") + "]"
}

// settle brings the windows and the embeddings up to date with every write so far, and runs no
// batch of the search items worker.
func (w *hiddenRowsWorld) settle(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, hiddenRowsEmbedder{})
}

func (w *hiddenRowsWorld) documents() *docs.Service { return w.deps.Docs.(*docs.Service) }

// write sends a write as login and fails the test on any answer but status.
func (w *hiddenRowsWorld) write(t *testing.T, method, target string, body any, login string, status int) *httptest.ResponseRecorder {
	t.Helper()
	return wantStatus(t, w.side+": "+method+" "+target+" as "+login, dispatchRequest(t, w.handler, method, target, body, login), status)
}

func (w *hiddenRowsWorld) createIssue(t *testing.T, project, title, spec string) model.Issue {
	t.Helper()
	return requireCreatedIssue(t, dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, "alice"))
}

func (w *hiddenRowsWorld) refKey(t *testing.T, artifactID string) string {
	t.Helper()
	var refKey string
	if err := w.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref_key of artifact %s: %v", artifactID, err)
	}
	return refKey
}

// writeVisibility gives the node of kind and id visibility through the store's own writer.
func (w *hiddenRowsWorld) writeVisibility(t *testing.T, kind, id, visibility string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadAnyNode(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("graph_nodes holds no node for %s %s", kind, id)
		}
		node.Visibility = visibility
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("give %s %s the visibility %s: %v", kind, id, visibility, err)
	}
}

// meaningCopies counts the live meaning_vectors rows of the item owner of kind, a window kind, in
// every partition, in a snapshot of its own.
func (w *hiddenRowsWorld) meaningCopies(t *testing.T, kind, owner string) int {
	t.Helper()
	var copies int
	if err := w.database.Pool.QueryRow(t.Context(),
		`select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, kind, owner).Scan(&copies); err != nil {
		t.Fatalf("count the meaning_vectors rows of %s %s: %v", kind, owner, err)
	}
	return copies
}

// deletePosts deletes each comment and message through its route as alice, holding that none has
// a live copy in any partition of meaning_vectors once its delete commits. copied says the posts
// are of a project and windowed, so each had a copy before its delete, or the check proves nothing.
func (w *hiddenRowsWorld) deletePosts(t *testing.T, comments, messages []string, copied bool) {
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

// addRowsOfAnotherProject writes, as alice, a row of each searchable kind in PRIV, which the reader
// may not read and carol may: an issue with its spec, a project document, a comment, an answered
// question and an open one, a message, and ten comments that hold "tidewater" alone of the query's
// words, which make it the commoner word in the comment kind's statistics. Then a comment and an
// ask of no project, on an agent conversation's file, which no route makes, seeded as
// TestASearchReadsARowOfNoProjectByItsOwnersRule seeds them, with windows nearer every query than
// any readable row: their owner's rule admits no open reader while PRIV is private.
func (w *hiddenRowsWorld) addRowsOfAnotherProject(t *testing.T) {
	t.Helper()
	issue := w.createIssue(t, "PRIV", "Concealed aurora tidewater private issue", "Concealed aurora tidewater private spec.")
	w.added.issue, w.added.issueSpec = "issue "+issue.Key, "document "+issue.PrimaryArtifactID
	w.added.document = "document " + createProjectDocument(t, w.handler, "PRIV", "Concealed tidewater manual",
		"# Concealed tidewater manual\n\nConcealed aurora tidewater manual.\n").ID
	host := w.base.privateHost
	w.added.comment = "comment " + createThreadComment(t, w.handler, host, map[string]any{"body": "Concealed aurora tidewater private comment."}, "alice").ID
	ask := createSearchAsk(t, w.handler, host, "Concealed aurora tidewater question?", "Yes", "No")
	answerSearchAsk(t, w.handler, ask, map[string]any{"text": "Concealed answer, kept in the vault."})
	w.added.ask = "ask " + ask
	w.added.openAsk = "ask " + createSearchAsk(t, w.handler, host, "Concealed aurora tidewater open question?", "Yes", "No")
	w.added.message = "message " + createIssueMessage(t, w.handler, host, map[string]any{"body": "Concealed tidewater aurora private message."}, "alice").ID
	for index := range 10 {
		w.added.tidewaterOnly = append(w.added.tidewaterOnly, "comment "+createThreadComment(t, w.handler, host,
			map[string]any{"body": fmt.Sprintf("Concealed tidewater estuary entry %d.", index+1)}, "alice").ID)
	}
	w.seedRowsOfNoProject(t)
	w.hide(hiddenRowsReader, "hidden: a row of PRIV", w.added.issue, w.added.issueSpec, w.added.document, w.added.comment,
		w.added.ask, w.added.openAsk, w.added.message)
	w.hide(hiddenRowsReader, "hidden: a comment of PRIV holding tidewater alone", w.added.tidewaterOnly...)
	w.hideFromBoth("hidden: a row of no project whose owner's rule admits no open reader", w.added.fileComment, w.added.fileAsk)
}

func (w *hiddenRowsWorld) seedRowsOfNoProject(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	var file, comment, ask string
	if err := w.database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'chart-png', 'chart.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	if err := w.database.Pool.QueryRow(ctx, `
		insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Concealed aurora tidewater conversation note.')
		returning id::text
	`, file).Scan(&comment); err != nil {
		t.Fatalf("store a comment on the conversation's file: %v", err)
	}
	if err := w.database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Concealed aurora tidewater conversation question?')
		returning id::text
	`, file).Scan(&ask); err != nil {
		t.Fatalf("store an ask on the conversation's file: %v", err)
	}
	seedExec(t, w.database, "the windows of the rows of no project, nearer every query than any readable row", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('comment_block', 'comment/' || $1 || '#b1', 'Concealed conversation note', 'hidden-c', 'hidden-c', $3, $4::vector, now(), array['b1']),
		       ('ask_part', 'ask/' || $2 || '#b1', 'Concealed conversation question', 'hidden-a', 'hidden-a', $3, $4::vector, now(), array['b1'])
		on conflict do nothing
	`, comment, ask, hiddenRowsEmbedder{}.Identity(), embed.Literal(angledVector(0.95, 2)))
	w.added.fileComment, w.added.fileAsk = "comment "+comment, "ask "+ask
}

// changeRowsOfAnotherProject gives each row addRowsOfAnotherProject wrote other text, each still
// holding the query's words or "tidewater" alone as it did.
func (w *hiddenRowsWorld) changeRowsOfAnotherProject(t *testing.T) {
	t.Helper()
	id := func(item string) string { return strings.SplitN(item, " ", 2)[1] }
	w.write(t, http.MethodPatch, "/api/v1/issues/"+id(w.added.issue), map[string]any{"title": "Concealed aurora tidewater private issue revised"}, "alice", http.StatusOK)
	w.write(t, http.MethodPost, "/api/v1/artifacts/"+id(w.added.document)+"/edits", insertAtEnd("Concealed tidewater tidewater revised paragraph."), "alice", http.StatusOK)
	settleDocumentNow(t, w.documents(), w.database, id(w.added.document))
	w.write(t, http.MethodPatch, "/api/v1/comments/"+id(w.added.comment), map[string]any{"body": "Concealed tidewater tidewater aurora revised comment."}, "alice", http.StatusOK)
	w.write(t, http.MethodPatch, "/api/v1/asks/"+id(w.added.openAsk), map[string]any{"question": "Concealed aurora tidewater open question, revised?"}, "alice", http.StatusOK)
	w.write(t, http.MethodPatch, "/api/v1/messages/"+id(w.added.message), map[string]any{"body": "Concealed aurora tidewater revised message."}, "alice", http.StatusOK)
	for index, item := range w.added.tidewaterOnly {
		w.write(t, http.MethodPatch, "/api/v1/comments/"+id(item), map[string]any{"body": fmt.Sprintf("Concealed tidewater tidewater brackish entry %d.", index+1)}, "alice", http.StatusOK)
	}
	seedExec(t, w.database, "the comment of no project, its text changed", `update comments set body = 'Concealed aurora tidewater conversation note, revised.', edited_at = now() where id = $1`, id(w.added.fileComment))
	seedExec(t, w.database, "the ask of no project, its text changed", `update asks set question = 'Concealed aurora tidewater conversation question, revised?' where id = $1`, id(w.added.fileAsk))
}

// addAuthorOnlyRows writes, as alice in HOME, a row of each searchable kind and reserves each for
// its author (graphseedtest.SeedAuthorOnly, through reserveForItsAuthor), since no production write
// reserves a row of a searchable kind: an issue together with its spec, since reserving an issue
// reserves its content, a project document, a comment, an open ask, a message and ten comments
// holding "tidewater" alone; and the near copies of the gate's creates, two of the create the gate
// lets in and one of the one it refuses, each reserved with its spec.
func (w *hiddenRowsWorld) addAuthorOnlyRows(t *testing.T) {
	t.Helper()
	reserveIssue := func(issue model.Issue) {
		reserveForItsAuthor(t, w.database, graphstore.KindIssue, issue.Key)
		reserveForItsAuthor(t, w.database, graphstore.KindArtifact, w.refKey(t, issue.PrimaryArtifactID))
	}
	issue := w.createIssue(t, "HOME", "Concealed aurora tidewater reserved issue", "Concealed aurora tidewater reserved spec.")
	reserveIssue(issue)
	w.added.issue, w.added.issueSpec = "issue "+issue.Key, "document "+issue.PrimaryArtifactID
	document := createProjectDocument(t, w.handler, "HOME", "Concealed tidewater reserved manual", "# Concealed tidewater reserved manual\n\nConcealed aurora tidewater reserved manual.\n")
	reserveForItsAuthor(t, w.database, graphstore.KindArtifact, w.refKey(t, document.ID))
	w.added.document = "document " + document.ID
	host := w.base.host
	comment := createThreadComment(t, w.handler, host, map[string]any{"body": "Concealed aurora tidewater reserved comment."}, "alice").ID
	reserveForItsAuthor(t, w.database, graphstore.KindComment, comment)
	w.added.comment = "comment " + comment
	ask := createSearchAsk(t, w.handler, host, "Concealed aurora tidewater reserved question?", "Yes", "No")
	reserveForItsAuthor(t, w.database, graphstore.KindAsk, ask)
	w.added.openAsk = "ask " + ask
	message := createIssueMessage(t, w.handler, host, map[string]any{"body": "Concealed tidewater aurora reserved message."}, "alice").ID
	reserveForItsAuthor(t, w.database, graphstore.KindMessage, message)
	w.added.message = "message " + message
	for index := range 10 {
		id := createThreadComment(t, w.handler, host, map[string]any{"body": fmt.Sprintf("Concealed tidewater estuary entry %d.", index+1)}, "alice").ID
		reserveForItsAuthor(t, w.database, graphstore.KindComment, id)
		w.added.tidewaterOnly = append(w.added.tidewaterOnly, "comment "+id)
	}
	for _, copied := range []struct{ title, spec string }{
		{hiddenRowsLetInTitle, hiddenRowsLetInSpec}, {hiddenRowsLetInTitle, hiddenRowsLetInSpec}, {hiddenRowsRefusedTitle, hiddenRowsRefusedSpec},
	} {
		near := w.createIssue(t, "HOME", copied.title, copied.spec)
		reserveIssue(near)
		w.added.nearCopies = append(w.added.nearCopies, hiddenRowsNearCopy{key: near.Key, spec: near.PrimaryArtifactID, title: copied.title})
		w.hideFromBoth("hidden: an author-only near copy of a gate's create", "issue "+near.Key, "document "+near.PrimaryArtifactID)
	}
	w.hideFromBoth("hidden: an author-only row of alice's", w.added.issue, w.added.issueSpec, w.added.document,
		w.added.comment, w.added.openAsk, w.added.message)
	w.hideFromBoth("hidden: an author-only comment holding tidewater alone", w.added.tidewaterOnly...)
}

// changeAuthorOnlyRows gives each row addAuthorOnlyRows wrote other text, and each near copy a
// title that keeps every word of its create's and adds one, so it stays a near copy.
func (w *hiddenRowsWorld) changeAuthorOnlyRows(t *testing.T) {
	t.Helper()
	id := func(item string) string { return strings.SplitN(item, " ", 2)[1] }
	w.write(t, http.MethodPatch, "/api/v1/issues/"+id(w.added.issue), map[string]any{"title": "Concealed aurora tidewater reserved issue revised"}, "alice", http.StatusOK)
	w.write(t, http.MethodPost, "/api/v1/artifacts/"+id(w.added.document)+"/edits", insertAtEnd("Concealed tidewater tidewater revised paragraph."), "alice", http.StatusOK)
	settleDocumentNow(t, w.documents(), w.database, id(w.added.document))
	w.write(t, http.MethodPatch, "/api/v1/comments/"+id(w.added.comment), map[string]any{"body": "Concealed tidewater tidewater aurora revised comment."}, "alice", http.StatusOK)
	w.write(t, http.MethodPatch, "/api/v1/asks/"+id(w.added.openAsk), map[string]any{"question": "Concealed aurora tidewater reserved question, revised?"}, "alice", http.StatusOK)
	w.write(t, http.MethodPatch, "/api/v1/messages/"+id(w.added.message), map[string]any{"body": "Concealed aurora tidewater revised message."}, "alice", http.StatusOK)
	for index, item := range w.added.tidewaterOnly {
		w.write(t, http.MethodPatch, "/api/v1/comments/"+id(item), map[string]any{"body": fmt.Sprintf("Concealed tidewater tidewater brackish entry %d.", index+1)}, "alice", http.StatusOK)
	}
	for _, near := range w.added.nearCopies {
		w.write(t, http.MethodPatch, "/api/v1/issues/"+near.key, map[string]any{"title": near.title + " again"}, "alice", http.StatusOK)
	}
}

// hiddenRowsAnswer is one reader's answer as the hidden-rows checks hold it.
type hiddenRowsAnswer struct {
	// named is each item the answer names, as "<kind> <id>".
	named []string
	// body is the answer's bytes where it names items in its text as well (a replay, a refusal):
	// no id of an item its reader may not read may stand in it.
	body string
	// exact must equal the twin's.
	exact string
	// set must equal the twin's as a set: the hits of a page that holds every hit, which word
	// statistics may order otherwise.
	set []string
	// pair is the order of the reversal pair in a keyword list, which must equal the twin's once a
	// rewrite of search_items leaves the statistics counting live rows alone.
	pair string
	// path is the path a search's record names for its bm25 read, hiddenRowsNoRead for a search
	// that ran none and for every read that is no search.
	path string
}

// hiddenRowsRead is one read the walk holds: compared says whether its answer is compared with
// the twin's in this state, beside being held to name no row its reader may not read.
type hiddenRowsRead struct {
	name, reader string
	compared     bool
	read         func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer
}

// hiddenRowsSearchShape is how a search's answer is compared with the twin's.
type hiddenRowsSearchShape int

const (
	// hiddenRowsKeywords is a keywords_only search of words rows hold: its counts, and its hits as
	// a set, since word statistics that count rows the reader may not read may order them.
	hiddenRowsKeywords hiddenRowsSearchShape = iota
	// hiddenRowsFused is a full search of the same words, compared as hiddenRowsKeywords is.
	hiddenRowsFused
	// hiddenRowsMeaningList is a full search of words no row holds, which answers the meaning list
	// alone: its items, their order and their ranks.
	hiddenRowsMeaningList
)

// searchAnswer is login's answer to the search target, which must have read its keywords on path
// as its record names it.
func (w *hiddenRowsWorld) searchAnswer(t *testing.T, target, login string, shape hiddenRowsSearchShape, path string) hiddenRowsAnswer {
	t.Helper()
	what := w.side + ": GET " + target + " as " + login
	response := wantStatus(t, what, dispatchRequest(t, w.handler, http.MethodGet, target, nil, login), http.StatusOK)
	var results []displaymodel.SearchResult
	var total, reachable int
	var capped bool
	var degraded string
	if strings.HasPrefix(target, "/api/v2/") {
		page := decodeBody[searchResultsV2](t, response)
		results, total, reachable, capped, degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		found := decodeBody[displaymodel.SearchResponse](t, response)
		results, total, reachable, capped, degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	answer := hiddenRowsAnswer{path: searchReadPath(t, w.database, w.served, what, response)}
	if answer.path != path {
		t.Errorf("%s read its keywords on the path %q, want %q", what, answer.path, path)
	}
	ranked := make([]string, len(results))
	for index, result := range results {
		item := result.Kind + " " + result.ID
		answer.named = append(answer.named, item)
		ranked[index] = fmt.Sprintf("%s %.9f", item, result.Rank)
	}
	counts := fmt.Sprintf("total=%d total_capped=%t reachable=%d degraded=%q", total, capped, reachable, degraded)
	if shape != hiddenRowsKeywords && degraded != "" {
		t.Errorf("%s: %s as %s answered degraded %q, want a full answer with its meaning list", w.side, target, login, degraded)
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

// pairOrder is the order of the reversal pair among named.
func (w *hiddenRowsWorld) pairOrder(named []string) string {
	a, b := slices.Index(named, "comment "+w.base.commentA), slices.Index(named, "comment "+w.base.commentB)
	switch {
	case a < 0 || b < 0:
		return ""
	case a < b:
		return "A before b"
	}
	return "b before A"
}

func (w *hiddenRowsWorld) relatedAnswer(t *testing.T, method, target string, body any, login string) hiddenRowsAnswer {
	t.Helper()
	response := wantStatus(t, w.side+": "+method+" "+target+" as "+login, dispatchRequest(t, w.handler, method, target, body, login), http.StatusOK)
	offered := decodeBody[displaymodel.Suggestions](t, response)
	var answer hiddenRowsAnswer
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

func (w *hiddenRowsWorld) viewer(t *testing.T, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("%s: resolve what %s may read: %v", w.side, login, err)
	}
	return viewer
}

// termsAnswer is the terms pickRelatedTerms chooses in HOME for text, with the df, idf and score it
// gives each and the count of rows it read them over: as the related-item check picks them, read
// as nobody (who empty, drop), or as the near-copy gate picks them, read as its creator.
func (w *hiddenRowsWorld) termsAnswer(t *testing.T, login, title, text string, who model.Actor, drop bool) hiddenRowsAnswer {
	t.Helper()
	picked, err := w.served.pickRelatedTerms(t.Context(), w.database.Pool, "HOME", text, title, relatedExclusion{}, who, w.viewer(t, login), drop)
	if err != nil {
		t.Fatalf("%s: pick the terms of %q as %s: %v", w.side, title, login, err)
	}
	terms := make([]string, len(picked.Terms))
	for index, term := range picked.Terms {
		terms[index] = fmt.Sprintf("%s/%s df=%d idf=%.12f score=%.12f", term.Lexeme, term.Surface, term.DF, term.IDF, term.Score)
	}
	return hiddenRowsAnswer{exact: fmt.Sprintf("items=%d text_lexemes=%d no_lexemes=%t terms=%v",
		picked.Items, picked.TextLexemes, picked.NoLexemes, terms)}
}

// gateAnswer is the near-copy gate's answer to login's create of title and spec in HOME, as both
// create routes run it (duplicateGate): whether it answered, the candidates it scored with their
// scores, which of them a 409 names and the one it nudges at. It is read from the gate itself,
// not through a create, because a create the gate lets in writes a readable issue, which would
// write a vector into one side's HNSW graph and not the other's.
func (w *hiddenRowsWorld) gateAnswer(t *testing.T, login, title, spec string) hiddenRowsAnswer {
	t.Helper()
	gate := w.served.duplicateGate(t.Context(), model.Actor{Kind: "user", ID: login}, w.viewer(t, login), "HOME", title, spec, nil)
	var answer hiddenRowsAnswer
	candidates := make([]string, len(gate.Candidates))
	for index, candidate := range gate.Candidates {
		answer.named = append(answer.named, "issue "+candidate.Key)
		candidates[index] = fmt.Sprintf("%s %.9f", candidate.Key, candidate.Score)
	}
	var refused []string
	for _, refusal := range gate.refusals() {
		refused = append(refused, refusal.Key)
	}
	nudged := ""
	if nudge := gate.nudge(); nudge != nil {
		nudged = nudge.Key
	}
	answer.exact = fmt.Sprintf("not_made=%q refused=%v nudged=%q candidates=%v", gate.NotMade, refused, nudged, candidates)
	return answer
}

// refusedCreateAnswer sends the reader's create the gate refuses through POST /api/v1/issues and
// answers the refusal. A refusal writes no issue, so the create stays a read of both sides.
func (w *hiddenRowsWorld) refusedCreateAnswer(t *testing.T) hiddenRowsAnswer {
	t.Helper()
	response := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec}, hiddenRowsReader)
	if response.Code != http.StatusConflict {
		t.Fatalf("%s: the reader's create of a readable near copy answered status=%d body=%s, want 409; a create let in writes an issue on one side", w.side, response.Code, response.Body.String())
	}
	refusal := requireDuplicateRefusal(t, response)
	answer := hiddenRowsAnswer{body: response.Body.String()}
	var named []string
	for _, candidate := range refusal.Candidates {
		answer.named = append(answer.named, "issue "+candidate.Key)
		named = append(named, candidate.Key)
	}
	answer.exact = fmt.Sprintf("code=%s error=%q candidates=%v", refusal.Code, refusal.Error, named)
	return answer
}

// replayAnswer repeats a keyed write of the base under its key. A repeat that is no replay ran the
// write again, a readable write on one side, so it ends the test.
func (w *hiddenRowsWorld) replayAnswer(t *testing.T, write hiddenRowsKeyedWrite) hiddenRowsAnswer {
	t.Helper()
	response := keyedRequest(t, w.handler, write.method, write.target(w.base), write.body(w.base), hiddenRowsReader, write.key)
	if !replayed(response) || response.Code != write.status {
		t.Fatalf("%s: the repeat of %s answered status=%d replayed=%t body=%s, want its kept %d replayed",
			w.side, write.name, response.Code, replayed(response), response.Body.String(), write.status)
	}
	return hiddenRowsAnswer{body: response.Body.String(), exact: fmt.Sprintf("status=%d body=%s", response.Code, response.Body.String())}
}

// answererAnswer is what the answerer's one search (goingSearch) finds in HOME for login.
func (w *hiddenRowsWorld) answererAnswer(t *testing.T, login, project string) hiddenRowsAnswer {
	t.Helper()
	asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
	hits, err := w.served.goingSearch(searchorigin.ForAnswerRun(asking), project, model.Actor{Kind: "user", ID: login}, model.BrowserActor(login))(t.Context(), hiddenRowsQuery)
	if err != nil {
		t.Fatalf("%s: the answerer's search as %s: %v", w.side, login, err)
	}
	var answer hiddenRowsAnswer
	for _, hit := range hits {
		answer.named = append(answer.named, hit.Kind+" "+hit.ID)
	}
	if len(hits) < searchDefaultLimit {
		answer.set = slices.Sorted(slices.Values(answer.named))
	}
	return answer
}

// hiddenRowsState is the class of hidden rows a walk writes.
type hiddenRowsState int

const (
	// hiddenRowsMainState holds rows of a project the reader may not read, rows of no project its
	// owner's rule keeps from the reader, rows whose project access is taken away and rows that are
	// deleted: every reader is compared with the twin's.
	hiddenRowsMainState hiddenRowsState = iota
	// hiddenRowsAuthorOnlyState holds author-only rows of alice's in the reader's project, rows the
	// author-only reservation takes from the reader, and rows that are deleted. No searchable kind
	// takes an author-only node into a meaning partition, so only the answers that carry no meaning
	// result are compared with the twin's.
	hiddenRowsAuthorOnlyState
)

// hiddenRowsReads is every read a step walk makes of a side, in each state. Each search names the
// path its keywords must be read on: bob's searches of every project read wide, an open reader's
// search narrowed by its projects alone; a search with a status, author or date filter, rita's
// searches of every project, a restricted member's, and a search naming projects read narrow. A
// named project reads narrow here because search_items holds no statistics in these databases
// (every storetest template turns its autovacuum off, and nothing analyzes it), so the project's
// share of the items reads as none.
func hiddenRowsReads(state hiddenRowsState) []hiddenRowsRead {
	main := state == hiddenRowsMainState
	query := url.QueryEscape(hiddenRowsQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	limit := fmt.Sprintf("&limit=%d", searchMaxLimit)
	search := func(name, target string, shape hiddenRowsSearchShape, login, path string) hiddenRowsRead {
		return hiddenRowsRead{name: name, reader: login, compared: main || shape == hiddenRowsKeywords,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.searchAnswer(t, target, login, shape, path)
			}}
	}
	var reads []hiddenRowsRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		since := hiddenRowsSince(route)
		reads = append(reads,
			search(route+", keywords_only", route+"?q="+query+"&keywords_only=true"+limit, hiddenRowsKeywords, hiddenRowsReader, hiddenRowsWide),
			search(route+", full", route+"?q="+query+limit, hiddenRowsFused, hiddenRowsReader, hiddenRowsWide),
			search(route+", the meaning list of every project", route+"?q="+meaning+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsWide),
			search(route+", keywords_only, of the items updated since 2000", route+"?q="+query+"&keywords_only=true"+since+limit,
				hiddenRowsKeywords, hiddenRowsReader, hiddenRowsNarrow),
			search(route+", full, of the items updated since 2000", route+"?q="+query+since+limit, hiddenRowsFused, hiddenRowsReader, hiddenRowsNarrow),
			search(route+", rita's keywords_only search of every project", route+"?q="+query+"&keywords_only=true"+limit,
				hiddenRowsKeywords, hiddenRowsRestrictedReader, hiddenRowsNarrow),
			search(route+", rita's full search of every project", route+"?q="+query+limit, hiddenRowsFused, hiddenRowsRestrictedReader, hiddenRowsNarrow),
		)
	}
	results := "/api/v1/search/results?q="
	reads = append(reads,
		search("the meaning list of one project", results+meaning+"&project=HOME"+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsNarrow),
		search("the meaning list with status set", results+meaning+"&status=triage"+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsNarrow),
		search("the meaning list with author set", results+meaning+"&author=alice"+limit, hiddenRowsMeaningList, hiddenRowsReader, hiddenRowsNarrow),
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
		return hiddenRowsRead{name: name, reader: hiddenRowsReader, compared: main,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.relatedAnswer(t, method, target, body, hiddenRowsReader)
			}}
	}
	reads = append(reads,
		related("the related-item check, POST /api/v1/projects/{key}/related", http.MethodPost, "/api/v1/projects/HOME/related", check),
		related("the related-item check, GET /api/v1/projects/{key}/related", http.MethodGet, "/api/v1/projects/HOME/related?"+checkQuery, nil),
		related("the related-item check, POST /api/v2/projects/{key}/related-searches", http.MethodPost, "/api/v2/projects/HOME/related-searches?include=other_projects", check),
		hiddenRowsRead{name: "the answerer's search of HOME", reader: hiddenRowsReader, compared: main,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.answererAnswer(t, hiddenRowsReader, "HOME")
			}},
		hiddenRowsRead{name: "the refused create through POST /api/v1/issues", reader: hiddenRowsReader, compared: true,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer { return w.refusedCreateAnswer(t) }},
	)
	for _, login := range []string{hiddenRowsReader, hiddenRowsScopedReader} {
		reads = append(reads, hiddenRowsTermsAndGateReads(login)...)
	}
	if main {
		scoped := hiddenRowsScopedReader
		reads = append(reads,
			search("carol's keywords_only search of HOME", results+query+"&project=HOME&keywords_only=true"+limit, hiddenRowsKeywords, scoped, hiddenRowsNarrow),
			search("carol's full search of HOME", results+query+"&project=HOME"+limit, hiddenRowsFused, scoped, hiddenRowsNarrow),
			search("carol's meaning list of HOME", results+meaning+"&project=HOME"+limit, hiddenRowsMeaningList, scoped, hiddenRowsNarrow),
		)
	}
	for _, write := range hiddenRowsKeyedWrites() {
		reads = append(reads, hiddenRowsRead{name: "the replay of " + write.name, reader: hiddenRowsReader, compared: main || write.gate,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer { return w.replayAnswer(t, write) }})
	}
	return reads
}

// hiddenRowsTermsAndGateReads are the terms both pickers choose in HOME and the gate's answer to
// both creates, for login: each carries no meaning result, so each is compared in every state.
func hiddenRowsTermsAndGateReads(login string) []hiddenRowsRead {
	creator := model.Actor{Kind: "user", ID: login}
	return []hiddenRowsRead{
		{name: login + "'s related-item check's terms", reader: login, compared: true,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.termsAnswer(t, login, hiddenRowsCheckTitle, hiddenRowsCheckTitle+"\n"+hiddenRowsCheckText, model.Actor{}, dropUnheldTerms)
			}},
		{name: login + "'s near-copy gate's terms", reader: login, compared: true,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.termsAnswer(t, login, hiddenRowsLetInTitle, duplicateGateText(hiddenRowsLetInTitle, hiddenRowsLetInSpec), creator, priceUnheldTerms)
			}},
		{name: login + "'s near-copy gate, the create no readable row copies", reader: login, compared: true,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.gateAnswer(t, login, hiddenRowsLetInTitle, hiddenRowsLetInSpec)
			}},
		{name: login + "'s near-copy gate, the create a readable issue copies", reader: login, compared: true,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.gateAnswer(t, login, hiddenRowsRefusedTitle, hiddenRowsRefusedSpec)
			}},
	}
}

// hiddenRowsPastReads are the searches at the cut a walk takes after its first step: the
// fixture's and the twin's differ only in the hidden rows written before the cut. A search at a
// cut reads its keywords from the past's own statements, so its record names no bm25 read.
func hiddenRowsPastReads(cut func(w *hiddenRowsWorld) asof.Cut) []hiddenRowsRead {
	query := url.QueryEscape(hiddenRowsQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	past := func(name, target string, shape hiddenRowsSearchShape) hiddenRowsRead {
		return hiddenRowsRead{name: "at the cut, " + name, reader: hiddenRowsReader, compared: true,
			read: func(t *testing.T, w *hiddenRowsWorld) hiddenRowsAnswer {
				return w.searchAnswer(t, withAsOf(t, target, cut(w)), hiddenRowsReader, shape, hiddenRowsNoRead)
			}}
	}
	limit := fmt.Sprintf("&limit=%d", searchMaxLimit)
	return []hiddenRowsRead{
		past("keywords_only", "/api/v1/search/results?q="+query+"&keywords_only=true"+limit, hiddenRowsKeywords),
		past("full", "/api/v1/search/results?q="+query+limit, hiddenRowsFused),
		past("the meaning list", "/api/v1/search/results?q="+meaning+limit, hiddenRowsMeaningList),
		past("the meaning list of one project", "/api/v1/search/results?q="+meaning+"&project=HOME"+limit, hiddenRowsMeaningList),
	}
}

// requireNoHiddenItem fails t where answer names an item its reader may not read on w.
func (w *hiddenRowsWorld) requireNoHiddenItem(t *testing.T, read hiddenRowsRead, answer hiddenRowsAnswer) {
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

// namesID reports whether text holds id as a word of its own: not inside a longer key or id.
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

// hiddenRowsWalk is one fixture and its twin, and the reads it compares at each step. paths counts
// the compared searches of the fixture by the path each read its keywords on.
type hiddenRowsWalk struct {
	state         hiddenRowsState
	fixture, twin *hiddenRowsWorld
	reads         []hiddenRowsRead
	pastReads     []hiddenRowsRead
	paths         map[string]int
}

// read makes every read on both sides and holds each answer of the fixture to the twin's. settled
// is a phase after both sides rewrote search_items, where the keyword order of the reversal pair
// must be the twin's too; before it, word statistics that count the fixture's hidden rows may
// order it otherwise, and the walk says so where they do.
func (walk *hiddenRowsWalk) read(t *testing.T, phase string, reads []hiddenRowsRead, settled bool) {
	t.Helper()
	t.Run(phase, func(t *testing.T) {
		for _, read := range reads {
			got, want := read.read(t, walk.fixture), read.read(t, walk.twin)
			walk.fixture.requireNoHiddenItem(t, read, got)
			walk.twin.requireNoHiddenItem(t, read, want)
			if !read.compared {
				continue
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

// hiddenRowsStep is one step of the walk: what it writes on the fixture and on the twin.
type hiddenRowsStep struct {
	name          string
	fixture, twin func(w *hiddenRowsWorld, t *testing.T)
}

// hiddenRowsSteps are the steps of a state: add the hidden rows, change their text, take access
// away, delete them. A row whose access is taken is taken on the fixture and deleted on the twin
// by its route, so both sides carry the same dead entries; a row deleted while readable is
// deleted on both. No route deletes an issue, a document that holds text or an ask, so the rows
// that leave a reader's access and those deleted while readable are comments and messages, and the
// delete step deletes the hidden comments and messages and leaves the hidden rows of the other
// kinds standing, hidden.
func hiddenRowsSteps(state hiddenRowsState) []hiddenRowsStep {
	if state == hiddenRowsMainState {
		return []hiddenRowsStep{
			{name: "add rows of another project and of no project", fixture: (*hiddenRowsWorld).addRowsOfAnotherProject},
			{name: "change their text", fixture: (*hiddenRowsWorld).changeRowsOfAnotherProject},
			{name: "take REVK away from the reader",
				fixture: func(w *hiddenRowsWorld, t *testing.T) {
					makeProjectPrivate(t, w.database, w.deps, "REVK")
					w.hideFromBoth("hidden: a row of REVK, taken away", "issue "+w.base.relayHost, "comment "+w.base.relayComment, "message "+w.base.relayMessage)
				},
				twin: func(w *hiddenRowsWorld, t *testing.T) {
					w.deletePosts(t, []string{w.base.relayComment}, []string{w.base.relayMessage}, true)
					w.hideFromBoth("hidden: a row of REVK, deleted", "comment "+w.base.relayComment, "message "+w.base.relayMessage)
				}},
			{name: "delete them, and a readable comment and message",
				fixture: func(w *hiddenRowsWorld, t *testing.T) {
					w.deleteHiddenPosts(t)
					w.deleteReadablePosts(t)
				},
				twin: (*hiddenRowsWorld).deleteReadablePosts},
		}
	}
	return []hiddenRowsStep{
		{name: "add author-only rows of alice's", fixture: (*hiddenRowsWorld).addAuthorOnlyRows},
		{name: "change their text", fixture: (*hiddenRowsWorld).changeAuthorOnlyRows},
		{name: "keep a readable comment and message to their author",
			fixture: func(w *hiddenRowsWorld, t *testing.T) {
				reserveForItsAuthor(t, w.database, graphstore.KindComment, w.base.reservedComment)
				reserveForItsAuthor(t, w.database, graphstore.KindMessage, w.base.reservedMessage)
				w.hideFromBoth("hidden: kept to its author", "comment "+w.base.reservedComment, "message "+w.base.reservedMessage)
			},
			twin: func(w *hiddenRowsWorld, t *testing.T) {
				w.deletePosts(t, []string{w.base.reservedComment}, []string{w.base.reservedMessage}, true)
				w.hideFromBoth("hidden: deleted", "comment "+w.base.reservedComment, "message "+w.base.reservedMessage)
			}},
		{name: "delete them, and a readable comment and message",
			fixture: func(w *hiddenRowsWorld, t *testing.T) {
				w.deleteHiddenPosts(t)
				w.deleteReadablePosts(t)
			},
			twin: (*hiddenRowsWorld).deleteReadablePosts},
	}
}

// deleteHiddenPosts deletes the hidden comments and message the fixture wrote. An author-only post
// may hold no copy in meaning_vectors, so their delete is held to leaving none, and the readable
// posts the same step deletes are the ones held to having had one.
func (w *hiddenRowsWorld) deleteHiddenPosts(t *testing.T) {
	t.Helper()
	id := func(item string) string { return strings.SplitN(item, " ", 2)[1] }
	comments := []string{id(w.added.comment)}
	for _, item := range w.added.tidewaterOnly {
		comments = append(comments, id(item))
	}
	w.deletePosts(t, comments, []string{id(w.added.message)}, false)
}

// deleteReadablePosts deletes the readable comment and message the delete step deletes on both
// sides.
func (w *hiddenRowsWorld) deleteReadablePosts(t *testing.T) {
	t.Helper()
	w.deletePosts(t, []string{w.base.deletedComment}, []string{w.base.deletedMessage}, true)
	w.hideFromBoth("hidden: deleted", "comment "+w.base.deletedComment, "message "+w.base.deletedMessage)
}

// currentXid assigns database a transaction id and answers it, as text: a transaction that wrote
// before the call holds an older id, and a snapshot taken before it an xmin no newer.
func currentXid(t *testing.T, database *store.Store) string {
	t.Helper()
	var xid string
	if err := database.Pool.QueryRow(t.Context(), `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatalf("take a transaction id: %v", err)
	}
	return xid
}

// awaitRewriteDropsDeletes waits until a VACUUM FULL of search_items on w's database drops every
// row deleted before the transaction id drained (currentXid), and logs what it waited for. The
// rewrite keeps a deleted row that some transaction may still see, and the bm25 indexes it
// rebuilds count that row. Its own snapshot's xmin is the oldest id still running in any database
// of the server, so a write another test began on a shared server before the deletes keeps them,
// as does a snapshot a backend of this database took before them; either can outlast the reads
// between the deletes and the rewrite.
func (w *hiddenRowsWorld) awaitRewriteDropsDeletes(t *testing.T, drained string) {
	t.Helper()
	began, first := time.Now(), ""
	testwait.Until(t, w.side+": no transaction older than id "+drained+" running on the server, and no older snapshot in its database",
		func() (string, bool) {
			var running bool
			var holders []string
			if err := w.database.Pool.QueryRow(t.Context(), `
				select pg_snapshot_xmin(pg_current_snapshot()) <= $1::xid8,
				       coalesce((select array_agg(format('pid %s (%s) of %s at %s', pid, coalesce(backend_type, 'type not visible'), coalesce(datname, 'no database'),
				                                         case when age(backend_xid) > age($1::xid8::xid) then 'xid ' || backend_xid else 'xmin ' || backend_xmin end) order by pid)
				                   from pg_stat_activity
				                  where pid <> pg_backend_pid()
				                    and (age(backend_xid) > age($1::xid8::xid) or datname = current_database() and age(backend_xmin) > age($1::xid8::xid))), '{}')`,
				drained).Scan(&running, &holders); err != nil {
				t.Fatalf("%s: read the transactions older than id %s: %v", w.side, drained, err)
			}
			reading := fmt.Sprintf("an older transaction running: %t; the backends holding one or an older snapshot: %v", running, holders)
			done := !running && len(holders) == 0
			if !done && first == "" {
				first = reading
			}
			return reading, done
		})
	if first != "" {
		t.Logf("%s: the rewrite of search_items waited %v, first for %s", w.side, time.Since(began).Round(time.Millisecond), first)
	}
}

// runHiddenRowsWalk walks state's steps on a fixture and its twin, both copies of the base. Each
// step writes on the fixture and on the twin, brings both sides' windows and embeddings up to
// date, and reads every read on both: where the worker takes each step, once before the worker
// takes it and once after; where the worker is stopped, once, with no batch of it ever run. Where
// the worker takes each step, the walk also searches at a cut taken after the first step, on both
// sides, after every step; and after the delete step both sides rewrite search_items with VACUUM
// FULL, the rewrite a repack makes, once it can drop every row the steps deleted
// (awaitRewriteDropsDeletes), and the reversal pair's keyword order must then be the twin's.
func runHiddenRowsWalk(t *testing.T, state hiddenRowsState, stopped bool) {
	walk := &hiddenRowsWalk{state: state, fixture: newHiddenRowsWorld(t, "fixture"), twin: newHiddenRowsWorld(t, "twin"), reads: hiddenRowsReads(state),
		paths: map[string]int{}}
	walk.read(t, "before the steps", walk.reads, true)
	for _, w := range []*hiddenRowsWorld{walk.fixture, walk.twin} {
		b := w.base
		requireSearchesHold(t, w, "before the steps",
			[]string{"issue " + b.issue, "document " + b.document, "comment " + b.commentA, "ask " + b.ask, "message " + b.message},
			[]string{"issue " + b.issue, "ask " + b.ask, "message " + b.message})
	}
	if state == hiddenRowsMainState && !stopped {
		walk.pastReads = hiddenRowsPastReads(func(w *hiddenRowsWorld) asof.Cut { return w.cut })
	}
	var drained string
	for index, step := range hiddenRowsSteps(state) {
		step.fixture(walk.fixture, t)
		if step.twin != nil {
			step.twin(walk.twin, t)
		}
		walk.fixture.settle(t)
		walk.twin.settle(t)
		if stopped {
			walk.read(t, step.name+", with the search items worker stopped", walk.reads, false)
			continue
		}
		walk.read(t, step.name+", before the search items worker takes it", walk.reads, false)
		for _, w := range []*hiddenRowsWorld{walk.fixture, walk.twin} {
			drainSearchItems(t, t.Context(), w.database)
		}
		drained = currentXid(t, walk.fixture.database)
		walk.read(t, step.name+", after the search items worker takes it", walk.reads, false)
		if walk.pastReads == nil {
			continue
		}
		if index == 0 {
			for _, w := range []*hiddenRowsWorld{walk.fixture, walk.twin} {
				awaitBackgroundWrites(t, w.served)
				safeHorizon(t, w.served)
				w.cut = databaseCut(t, w.database)
				fillTextVersionsPast(t, w.database, w.cut)
			}
		}
		walk.read(t, step.name+", a search at the cut taken after the first step", walk.pastReads, false)
	}
	requireBothPaths(t, "the walk's compared searches", walk.paths)
	if stopped {
		return
	}
	for _, w := range []*hiddenRowsWorld{walk.fixture, walk.twin} {
		w.awaitRewriteDropsDeletes(t, drained)
		if _, err := w.database.Pool.Exec(t.Context(), `vacuum full search_items`); err != nil {
			t.Fatalf("%s: rewrite search_items: %v", w.side, err)
		}
	}
	walk.read(t, "after both sides rewrite search_items", walk.reads, true)
}

// TestRowsAReaderMayNotReadChangeNoneOfItsAnswers holds the reader, bob, to the answers of a twin
// that never held the rows he may not read, at each step of the walk: rows of PRIV, a
// project he may not read, of each searchable kind; a comment and an ask of no project whose
// owner's rule admits no open reader while a project is private; REVK's comment and message,
// readable until the step that makes REVK private, which the twin deletes at that step; and a
// readable comment and message deleted on both sides. Every read names no row bob may not read
// on either side, nor rita, a restricted member on the lists of HOME and SIDE alone. Each search
// asserts the path its record names for its keywords' read: bob's searches of every project read
// wide; his searches of the items updated since 2000, rita's searches of every project and the
// searches naming projects read narrow; and the walk fails unless its compared searches read each
// path at least once (requireBothPaths). Present search on /api/v1/search, /api/v1/search/results
// and /api/v2 answers the twin's counts, and the twin's hits as a set where no kind reaches its
// depth; the meaning list of every meaning statement the head chooses (no project, one, two,
// status, author, updated_since) is the twin's, item for item, in order and rank. The present has
// meaning arms for issues, asks and messages alone, so a document or a comment is held through
// the keyword and full searches, whose hits of each kind the walk checks before its steps
// (requireSearchesHold);
// the related-item check's related items are the twin's as a set and its other-project offers the
// twin's exactly; the answerer's search answers the twin's hits; both pickers choose the twin's
// terms with the twin's idf; the gate answers the twin's verdicts, through the gate and through
// the refused create's route; and every keyed write's replay is the twin's byte for byte. carol,
// who may read HOME and PRIV, searches HOME alone while PRIV's rows change, and her searches of
// HOME, her picks and her gate's verdicts are the twin's. A search at a cut taken after the first
// step answers the twin's at every later step. After the delete step both sides rewrite
// search_items, and the reversal pair's keyword order is then the twin's.
//
// The walk runs once with the search items worker taking each step, read before it takes it and
// after, and once with the worker stopped.
func TestRowsAReaderMayNotReadChangeNoneOfItsAnswers(t *testing.T) {
	t.Parallel()
	t.Run("the search items worker takes each step", func(t *testing.T) {
		t.Parallel()
		runHiddenRowsWalk(t, hiddenRowsMainState, false)
	})
	t.Run("the search items worker stopped", func(t *testing.T) {
		t.Parallel()
		runHiddenRowsWalk(t, hiddenRowsMainState, true)
	})
	t.Run("control: the hidden rows made readable on a copy appear in each reader's answer", func(t *testing.T) {
		t.Parallel()
		w := newHiddenRowsWorld(t, "control")
		w.addRowsOfAnotherProject(t)
		w.settle(t)
		drainSearchItems(t, t.Context(), w.database)
		accessWrite(t, w.database, "make PRIV public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		added := w.added
		every := append([]string{added.issue, added.issueSpec, added.document, added.comment, added.ask, added.openAsk, added.message,
			added.fileComment, added.fileAsk}, added.tidewaterOnly...)
		requireSearchesHold(t, w, "once the rows are readable", every,
			[]string{added.issue, added.ask, added.openAsk, added.message, added.fileAsk})
		answered := w.relatedAnswer(t, http.MethodPost, "/api/v1/projects/HOME/related", map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}, hiddenRowsReader)
		if !slices.Contains(answered.named, added.ask) {
			t.Errorf("the related-item check offers %s once PRIV is public, want PRIV's answered question %s among them", w.labelled(answered.named), added.ask)
		}
		found := w.answererAnswer(t, hiddenRowsReader, "")
		if !slices.ContainsFunc(found.named, func(item string) bool { return slices.Contains(every, item) }) {
			t.Errorf("the answerer finds %s once PRIV is public, want a row of PRIV among them", w.labelled(found.named))
		}
	})
}

// requireSearchesHold fails t unless each keywords_only and full search of the query on every
// route, of every project on the wide path and of the items updated since 2000 on the narrow one,
// answers each of matched, and each meaning list each of near, in state. The present runs no
// document or comment meaning arm: it reads a document's or a comment's own windows only for the
// candidates its keyword arms keep (searchMeaningUnindexedKinds, searchOwnWindowLegs), so a
// meaning list of words no row holds answers no document and no comment, and those two kinds are
// held through the keyword and full searches. Before the steps it is the walk's proof that each
// kind's no-leak assertion reads hits of that kind on each path; on a control copy, that the
// searches of each path see the rows the walk holds them to leave out.
func requireSearchesHold(t *testing.T, w *hiddenRowsWorld, state string, matched, near []string) {
	t.Helper()
	query := url.QueryEscape(hiddenRowsQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	limit := fmt.Sprintf("&limit=%d", searchMaxLimit)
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
			for _, item := range search.want {
				if !slices.Contains(answer.named, item) {
					t.Errorf("%s: %s answers %s %s, want %s among them", w.side, search.target, w.labelled(answer.named), state, w.label(item))
				}
			}
		}
	}
}

// searchReadPath is the path the bm25 read of the search that answered response took, as the
// search's record names it (searchStep.Path), or hiddenRowsNoRead where the record holds no
// bm25_read step. It waits for the server's detached work, which stores the record.
func searchReadPath(t *testing.T, database *store.Store, served *server, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := searchIDOf(t, what, response)
	served.detached.Wait()
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `select steps from search_records where id = $1::uuid`, id).Scan(&raw); err != nil {
		t.Fatalf("%s: read the steps of its record %s: %v", what, id, err)
	}
	var steps []struct{ Name, Path string }
	if err := json.Unmarshal(raw, &steps); err != nil {
		t.Fatalf("%s: decode the steps of its record %s: %v", what, raw, err)
	}
	path, reads := hiddenRowsNoRead, 0
	for _, step := range steps {
		if step.Name == searchStepBM25Read {
			path, reads = step.Path, reads+1
		}
	}
	if reads > 1 {
		t.Errorf("%s: its record holds %d bm25_read steps, want one at most: %s", what, reads, raw)
	}
	return path
}

// requireBothPaths fails t unless paths, the compared searches counted by the path each read its
// keywords on, holds the wide path and the narrow path at least once each, so no change to either
// path's scans can pass on the other path's coverage.
func requireBothPaths(t *testing.T, searches string, paths map[string]int) {
	t.Helper()
	if paths[hiddenRowsWide] == 0 || paths[hiddenRowsNarrow] == 0 {
		t.Errorf("%s read their keywords on the wide path %d times and on the narrow path %d times, want each path at least once",
			searches, paths[hiddenRowsWide], paths[hiddenRowsNarrow])
	}
}

// TestAuthorOnlyRowsChangeNoneOfAReadersAnswersWithoutAMeaningResult walks the steps on the
// author-only state: author-only rows of alice's of each searchable kind in HOME, the reader's
// project, with near copies of both of the gate's creates; a readable comment and message the
// author-only reservation takes from the reader, which the twin deletes; and a readable comment and
// message deleted on both sides. Every read names no row bob may not read, the meaning lists, the
// related-item check and the answerer among them. The answers that carry no meaning result are
// the twin's: the keywords_only searches with their counts, the terms both pickers choose with
// their idf, the gate's verdicts on both creates (let in naming nothing, refused naming the
// readable copies alone), the refused create's refusal, and the replays of what the gate kept.
// Each search asserts the path its record names for its keywords' read, as the main state's walk
// does, and the walk fails unless its compared keywords_only searches read each path at least once.
// The walk runs with the worker taking each step and with it stopped. The control makes the
// author-only rows readable on a copy: they then appear in each search of either path, the
// related-item check offers them, the check's pick counts them, and the gate refuses the create
// they copy, naming them.
func TestAuthorOnlyRowsChangeNoneOfAReadersAnswersWithoutAMeaningResult(t *testing.T) {
	t.Parallel()
	t.Run("the search items worker takes each step", func(t *testing.T) {
		t.Parallel()
		runHiddenRowsWalk(t, hiddenRowsAuthorOnlyState, false)
	})
	t.Run("the search items worker stopped", func(t *testing.T) {
		t.Parallel()
		runHiddenRowsWalk(t, hiddenRowsAuthorOnlyState, true)
	})
	t.Run("control: the author-only rows made readable on a copy appear in each reader's answer", func(t *testing.T) {
		t.Parallel()
		w := newHiddenRowsWorld(t, "control")
		w.addAuthorOnlyRows(t)
		w.settle(t)
		drainSearchItems(t, t.Context(), w.database)
		before := w.termsAnswer(t, hiddenRowsReader, hiddenRowsCheckTitle, hiddenRowsCheckTitle+"\n"+hiddenRowsCheckText, model.Actor{}, dropUnheldTerms)
		added := w.added
		id := func(item string) string { return strings.SplitN(item, " ", 2)[1] }
		for _, node := range []struct{ kind, id string }{
			{graphstore.KindIssue, id(added.issue)}, {graphstore.KindArtifact, w.refKey(t, id(added.issueSpec))},
			{graphstore.KindArtifact, w.refKey(t, id(added.document))}, {graphstore.KindComment, id(added.comment)},
			{graphstore.KindAsk, id(added.openAsk)}, {graphstore.KindMessage, id(added.message)},
		} {
			w.writeVisibility(t, node.kind, node.id, graphstore.VisibilityProject)
		}
		for _, item := range added.tidewaterOnly {
			w.writeVisibility(t, graphstore.KindComment, id(item), graphstore.VisibilityProject)
		}
		for _, near := range added.nearCopies {
			w.writeVisibility(t, graphstore.KindIssue, near.key, graphstore.VisibilityProject)
			w.writeVisibility(t, graphstore.KindArtifact, w.refKey(t, near.spec), graphstore.VisibilityProject)
		}
		every := append([]string{added.issue, added.issueSpec, added.document, added.comment, added.openAsk, added.message}, added.tidewaterOnly...)
		requireSearchesHold(t, w, "once alice's rows are readable", every, []string{added.issue, added.openAsk, added.message})
		answered := w.relatedAnswer(t, http.MethodPost, "/api/v1/projects/HOME/related", map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}, hiddenRowsReader)
		if !slices.Contains(answered.named, added.issue) {
			t.Errorf("the related-item check offers %s once alice's rows are readable, want her issue %s among them", w.labelled(answered.named), added.issue)
		}
		if after := w.termsAnswer(t, hiddenRowsReader, hiddenRowsCheckTitle, hiddenRowsCheckTitle+"\n"+hiddenRowsCheckText, model.Actor{}, dropUnheldTerms); after.exact == before.exact {
			t.Errorf("the related-item check's pick reads %s once alice's rows are readable, as it read while they were hers alone", after.exact)
		}
		gate := w.gateAnswer(t, hiddenRowsReader, hiddenRowsLetInTitle, hiddenRowsLetInSpec)
		for _, near := range added.nearCopies[:2] {
			if !strings.Contains(gate.exact, near.key) || strings.Contains(gate.exact, "refused=[]") {
				t.Errorf("the gate answers the create alice's near copies copy %s once they are readable, want it refused naming %s", gate.exact, near.key)
			}
		}
		response := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "HOME", "title": hiddenRowsLetInTitle, "spec": hiddenRowsLetInSpec}, hiddenRowsReader)
		if response.Code != http.StatusConflict {
			t.Fatalf("the reader's create of alice's readable near copies: status=%d body=%s, want 409", response.Code, response.Body.String())
		}
		refusal := requireDuplicateRefusal(t, response)
		if !slices.ContainsFunc(refusal.Candidates, func(candidate model.DuplicateCandidate) bool { return candidate.Key == added.nearCopies[0].key }) {
			t.Errorf("the refusal names %+v, want alice's near copy %s", refusal.Candidates, added.nearCopies[0].key)
		}
	})
}
