package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// hiddenRowsEmbedder returns deterministic unit vectors for TestRowsAReaderMayNotReadChangeNoneOfItsResults:
// every query embeds as queryVector(), any document holding hiddenMarker scores 0.95 cosine with
// it (above every readable row, so any hidden row leaking into the meaning leg would rank above
// every readable row and shift their fused ranks too), and readable texts carrying distinct
// markers score distinct cosines so readable rows have a strict, tie-free meaning order.
type hiddenRowsEmbedder struct {
	hiddenMarker string
	readable     []struct {
		marker string
		cosine float64
		axis   int
	}
}

func (e hiddenRowsEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if inputType == embed.InputQuery {
			out[i] = queryVector()
			continue
		}
		lower := strings.ToLower(text)
		if e.hiddenMarker != "" && strings.Contains(lower, e.hiddenMarker) {
			out[i] = angledVector(0.95, 2)
			continue
		}
		vec := defaultVector()
		for _, r := range e.readable {
			if strings.Contains(lower, r.marker) {
				vec = angledVector(r.cosine, r.axis)
				break
			}
		}
		out[i] = vec
	}
	return out, nil
}

func (hiddenRowsEmbedder) Identity() string     { return embed.BedrockModel }
func (hiddenRowsEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type hiddenSearchHit struct {
	kind string
	id   string
	rank float64
}

type hiddenTierSnapshot struct {
	hits      []hiddenSearchHit
	total     int
	broadened bool
}

type hiddenBothTiers struct {
	full      hiddenTierSnapshot
	keystroke hiddenTierSnapshot
}

func snapshotFromResponse(t *testing.T, label string, resp model.SearchResponse) hiddenTierSnapshot {
	t.Helper()
	if resp.Total == nil {
		t.Fatalf("%s answered nil total, want a count", label)
	}
	hits := make([]hiddenSearchHit, len(resp.Results))
	for i, r := range resp.Results {
		hits[i] = hiddenSearchHit{kind: r.Kind, id: r.ID, rank: r.Rank}
	}
	return hiddenTierSnapshot{hits: hits, total: *resp.Total, broadened: resp.Query.Broadened}
}

func runSearchForLogin(t *testing.T, handler http.Handler, login string, query url.Values) model.SearchResponse {
	t.Helper()
	rec := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+query.Encode(), nil, login)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/search/results?%s as %s: status=%d body=%s", query.Encode(), login, rec.Code, rec.Body.String())
	}
	return decodeBody[model.SearchResponse](t, rec)
}

func captureBothTiers(t *testing.T, handler http.Handler, login string, base url.Values) hiddenBothTiers {
	t.Helper()
	fullQuery := url.Values{}
	for k, v := range base {
		fullQuery[k] = slices.Clone(v)
	}
	fullResp := runSearchForLogin(t, handler, login, fullQuery)
	if fullResp.Degraded != "" {
		t.Fatalf("full search degraded (%q), want a real fused meaning+keyword run", fullResp.Degraded)
	}
	keyQuery := url.Values{}
	for k, v := range base {
		keyQuery[k] = slices.Clone(v)
	}
	keyQuery.Set("keywords_only", "true")
	keyResp := runSearchForLogin(t, handler, login, keyQuery)
	return hiddenBothTiers{
		full:      snapshotFromResponse(t, "full search", fullResp),
		keystroke: snapshotFromResponse(t, "keystroke search", keyResp),
	}
}

func snapshotsEqual(a, b hiddenTierSnapshot) bool {
	return a.total == b.total && a.broadened == b.broadened && slices.Equal(a.hits, b.hits)
}

func requireSameSnapshot(t *testing.T, label string, want, got hiddenTierSnapshot) {
	t.Helper()
	if !snapshotsEqual(want, got) {
		t.Fatalf("%s changed:\n  want: total=%d broadened=%t hits=%+v\n  got:  total=%d broadened=%t hits=%+v",
			label, want.total, want.broadened, want.hits, got.total, got.broadened, got.hits)
	}
}

func requireSameBothTiers(t *testing.T, phase string, want, got hiddenBothTiers) {
	t.Helper()
	requireSameSnapshot(t, phase+" (full search)", want.full, got.full)
	requireSameSnapshot(t, phase+" (keystroke search)", want.keystroke, got.keystroke)
}

// artifactRefKey reads an artifact's ref_key, the node id graph_nodes and search_items use for a
// document.
func artifactRefKey(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	var refKey string
	if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read ref_key for artifact %s: %v", artifactID, err)
	}
	return refKey
}

// createIssueInExistingProject creates an issue in an already-created project as alice.
func createIssueInExistingProject(t *testing.T, handler http.Handler, project, title, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": title, "spec": spec,
	}, "alice")
	if resp.Code != http.StatusCreated {
		t.Fatalf("create issue in %s: status=%d body=%s", project, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, resp)
}

// settleHiddenRowsRig brings every search index (windows, embeddings, search_items) up to date with
// the writes made so far.
func settleHiddenRowsRig(t *testing.T, database *store.Store, deps Deps, embedder embed.Embedder) {
	t.Helper()
	windowOwedOwners(t, deps)
	if embedder != nil {
		processAllPending(t, database, embedder)
	}
	drainSearchItems(t, database)
}

// fiveKindsFixture holds one item of each of the five searchable kinds created inside a project,
// used both for author-private rows and for other-project rows.
type fiveKindsFixture struct {
	issueKey   string
	documentID string
	commentID  string
	askID      string
	messageID  string
}

func seedFiveKinds(t *testing.T, handler http.Handler, database *store.Store, project, hostIssue, text string, reserveForAlice bool) fiveKindsFixture {
	t.Helper()
	hiddenIssue := createIssueInExistingProject(t, handler, project, text, "")
	hiddenDoc := createProjectDocument(t, handler, project, "Private note "+project, "# Note\n\n"+text+"\n")
	hiddenComment := searchComment(t, handler, hostIssue, "alice", text)
	hiddenAsk := createSearchAsk(t, handler, hostIssue, text+"?", "Yes")
	hiddenMessage := searchIssueMessage(t, handler, hostIssue, "alice", text)
	if reserveForAlice {
		reserveForItsAuthor(t, database, graphstore.KindIssue, hiddenIssue.Key)
		if hiddenIssue.PrimaryArtifactID != "" {
			reserveForItsAuthor(t, database, graphstore.KindArtifact, artifactRefKey(t, database, hiddenIssue.PrimaryArtifactID))
		}
		reserveForItsAuthor(t, database, graphstore.KindArtifact, artifactRefKey(t, database, hiddenDoc.ID))
		reserveForItsAuthor(t, database, graphstore.KindComment, hiddenComment)
		reserveForItsAuthor(t, database, graphstore.KindAsk, hiddenAsk)
		reserveForItsAuthor(t, database, graphstore.KindMessage, hiddenMessage)
	}
	return fiveKindsFixture{
		issueKey:   hiddenIssue.Key,
		documentID: hiddenDoc.ID,
		commentID:  hiddenComment,
		askID:      hiddenAsk,
		messageID:  hiddenMessage,
	}
}

func editCommentAndDeleteMessage(t *testing.T, handler http.Handler, commentID, messageID, newBody string) {
	t.Helper()
	if patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID,
		map[string]any{"body": newBody}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("edit hidden comment %s: status=%d body=%s", commentID, patch.Code, patch.Body.String())
	}
	if del := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+messageID, nil, "alice"); del.Code != http.StatusOK && del.Code != http.StatusNoContent {
		t.Fatalf("delete hidden message %s: status=%d body=%s", messageID, del.Code, del.Body.String())
	}
}

// oldSearchTermStatsRarestWords runs the pre-D6 statement that read document frequencies from
// search_term_stats, used only as the negative control in TestRowsAReaderMayNotReadChangeNoneOfItsResults.
func oldSearchTermStatsRarestWords(ctx context.Context, tx pgx.Tx, parameters searchParameters, limit int) ([]string, error) {
	scope := parameters.projectScope()
	statement := `
with words as (
  select distinct on (w.lexeme) w.word, w.at, w.lexeme
    from (select t.word, t.at,
                 (select l.lexeme from unnest(to_tsvector('english', t.word)) l limit 1) as lexeme
            from unnest($1::text[]) with ordinality as t(word, at)) w
   where w.lexeme is not null
   order by w.lexeme, w.at
),
df as (
  select s.lexeme, sum(s.ndoc) as ndoc
    from search_term_stats s
   where s.lexeme in (select lexeme from words) and ` + scope.of("s.project_key") + `
   group by s.lexeme
)
select w.word from words w left join df on df.lexeme = w.lexeme
 order by df.ndoc nulls last, w.at
 limit $3`
	rows, err := tx.Query(ctx, statement, parameters.queryReading().words, parameters.projectArgument(), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// runHiddenRowSteps compares two readable items matching a two-term query while rows hidden
// from that reader change. The fixture can reverse the readable rows' default BM25 order when
// ten hidden rows change. Each case includes the reader allowed to see its hidden class,
// a broadened query, the related-item check and the near-copy gate; then ten
// hidden rows added, changed and deleted, each step read before the keyword index takes it and
// again after; and last one readable item's access taken away by a change of visibility alone,
// read against a twin fixture that never held that item (runHiddenRowSteps).
//
// The reversal: readable issue A holds "aurora" three times and "tidewater" once, readable
// comment b the reverse, and the ten hidden comments hold "aurora" three times when the step adds
// them and "tidewater" four times when it changes them. Those ten match the two-term query, which
// is an AND, so each of them holds both words and moves the two words' document counts together:
// alone, they leave the two words' weights equal, and A and b keep their order whatever a
// ranking's statistics count. So the add and change steps also write ten hidden comments of the
// same class that hold "tidewater" alone of the two words (hiddenStepsTidewaterAdd and
// hiddenStepsTidewaterChange), which match no query of the steps. A ranking whose term statistics
// count the hidden rows (default BM25 over the whole table) counts "tidewater" in ten more rows
// than "aurora" after the add and after the change, weighs "tidewater" below "aurora", and so
// swaps A and b; one whose statistics count no hidden row keeps their order.
//
// The broadened query is the eight words of the broadening rows above, which match nothing
// together. The readable rows give each of its first seven words one match but "chronometer",
// which the item whose access the last step takes away also holds, so broadening keeps
// "alidade quadrant astrolabe sextant mooring" and answers the readable ask and comment. The
// hidden rows hold "mooring harbour" when added and "alidade quadrant" when changed: counted, they
// move those words behind "chronometer" and pull the revoked item in or the comment out. Once the
// revoked item's access is gone, "chronometer" counts one match again and broadening answers the
// ask alone, as on the twin.
//
// The related-item check's text holds the two query words, "chronometer", "alidade" and "quill":
// hidden rows the statistics counted would take "aurora" and "tidewater" past the common floor
// (relatedCommonFloor) and change the terms the check picks (search_query) and the items it
// offers. "quill" is held by the revoked item alone, so once that item's access is gone the check
// picks it only where the statistics or the check's live probe still read that item.
const (
	hiddenStepsProject        = "HIDN"
	hiddenStepsPrivate        = "PRIV"
	hiddenStepsOther          = "OTHR"
	hiddenStepsGate           = "GATE"
	hiddenStepsRevokedProject = "RVKD"
	// hiddenStepsReader is the reader whose answers the steps hold.
	hiddenStepsReader = "bob"

	hiddenStepsQuery   = "aurora tidewater"
	hiddenStepsBroaden = "chronometer alidade quadrant astrolabe sextant mooring harbour zzzabsent"
	// hiddenStepsMarker is in every hidden row's text: hiddenRowsEmbedder embeds such a text at
	// cosine 0.95 with every query, above every readable row, so a hidden row any meaning leg let
	// through would lead it.
	hiddenStepsMarker = "concealed"
	hiddenStepsItems  = 10
	hiddenStepsAdd    = "Concealed aurora aurora aurora tidewater mooring harbour entry %d."
	hiddenStepsChange = "Concealed tidewater tidewater tidewater tidewater aurora alidade quadrant revised entry %d."
	// hiddenStepsTidewaterItems hidden comments hold "tidewater" alone of the two query words:
	// once when the add step writes them, twice with "brackish" when the change step edits them.
	// BM25 with statistics over every row swaps A and b from five such rows in the private-project
	// class and from seven in the author-only class (its near copies raise the mean length); ten,
	// as many as the matching comments, swap them in both with room to spare.
	hiddenStepsTidewaterItems  = 10
	hiddenStepsTidewaterAdd    = "Concealed tidewater estuary entry %d."
	hiddenStepsTidewaterChange = "Concealed tidewater tidewater brackish estuary entry %d."

	hiddenStepsRelatedTitle = "Aurora tidewater chronometer alidade quill"
	hiddenStepsRelatedText  = "The aurora over the tidewater, timed by chronometer, sighted by alidade and logged by quill."

	hiddenStepsRevokedTitle = "Aurora tidewater chronometer aurora tidewater kestrel quill"

	hiddenStepsNearCopies    = 2
	hiddenStepsNearCopyTitle = "Zephyr turbine bearing seizes after a cold start"
	// hiddenStepsNearCopyRetitle is the change step's title of each near copy: it keeps every word
	// of hiddenStepsNearCopyTitle that is no stopword and adds one, so a retitled near copy still
	// holds every word of the reader's create and stays a near copy of it.
	hiddenStepsNearCopyRetitle = "Zephyr turbine bearing seizes after every cold start"
	hiddenStepsNearCopySpec    = "The zephyr turbine's main bearing seizes whenever the nacelle cools below freezing, " +
		"so every restart after a cold night trips the vibration alarm. " +
		"Preheat the bearing housing before the first spin of the rotor."
	// hiddenStepsGateLetIn is the gate's answer to the reader's create where the reader may read
	// no near copy of it: let in, naming nothing.
	hiddenStepsGateLetIn = `let in, likely_duplicate=none, title_matches=[], near_copy_check=""`

	hiddenStepsKeyedTitle = "Kestrel plumage survey"
	hiddenStepsKeyedKey   = "hidden-rows-keyed-create"
)

// hiddenStepsClass is one class of rows the reader may not read: its name, the person who may
// read them (observer), and whether they are author-only rows of alice's in the reader's project
// (authorOnly) or rows of a private project the reader is not on, whose access list names the
// observer.
type hiddenStepsClass struct {
	name       string
	observer   string
	authorOnly bool
}

var (
	hiddenInAPrivateProject = hiddenStepsClass{name: "rows of a project the reader may not read", observer: "carol@example.com"}
	hiddenAuthorOnly        = hiddenStepsClass{name: "author-only rows of another person in the reader's project", observer: "alice", authorOnly: true}
)

// hiddenStepsWorld is one server of the steps and what its fixture wrote.
type hiddenStepsWorld struct {
	class    hiddenStepsClass
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	embedder hiddenRowsEmbedder
	horizon  *events.Horizon
	// labels names each item an answer can hold by "kind id", the same in a world and its twin, so
	// an answer is compared by its labels. A label starts with "hidden" for an item the reader may
	// not read.
	labels map[string]string
	// hiddenHost is the issue the hidden comments are posted on, hidden the comments that match the
	// two-term query, and tidewaterOnly the comments that hold "tidewater" alone of its words.
	hiddenHost    string
	hidden        []string
	tidewaterOnly []string
	// nearCopies are the author-only issues of the gate's project whose title and spec are near
	// copies of the reader's create, each with its spec's artifact id.
	nearCopies []hiddenNearCopy
	// crossAsk is the answered question of another project the related-item check must not offer:
	// in the private project, or author-only in a public one.
	crossAsk string
	// revoked is the issue whose access the last step takes away, empty in the twin.
	revoked string
	// keyedFirst is the labels the keyed create's first answer offered (suggestions.related).
	keyedFirst []string
}

// newHiddenStepsWorld writes the fixture of class, with the item whose access the last step takes
// away where holdsRevoked, and brings every index up to date with it.
func newHiddenStepsWorld(t *testing.T, class hiddenStepsClass, holdsRevoked bool) *hiddenStepsWorld {
	t.Helper()
	embedder := hiddenRowsEmbedder{hiddenMarker: hiddenStepsMarker, readable: []struct {
		marker string
		cosine float64
		axis   int
	}{{"ledger", 0.80, 3}, {"almanac", 0.70, 4}, {"quill", 0.60, 5}}}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		embedder: embedder, relatedBound: meaningVerdictBound(t), duplicateBound: nearCopyVerdictBound(t),
	})
	database.TextVersionsReachMargin = asOfReachMargin
	w := &hiddenStepsWorld{
		class: class, handler: handler, database: database, deps: deps, served: served, embedder: embedder,
		horizon: events.NewHorizon(database.Pool), labels: map[string]string{},
	}
	seedPeople(t, database, "carol@example.com")
	seedExec(t, database, "alice, bob and carol, full members",
		`update people set member_kind = 'full' where email in ('alice', 'bob', 'carol@example.com')`)

	readable := createInteractionIssue(t, handler, hiddenStepsProject, "Aurora aurora aurora tidewater kestrel ledger", "")
	w.name("issue", readable.Key, "readable issue A")
	host := createIssueInExistingProject(t, handler, hiddenStepsProject, "Neutral thread", "")
	w.name("issue", host.Key, "the readable posts' host issue")
	w.name("comment", searchComment(t, handler, host.Key, "bob", "Tidewater tidewater tidewater aurora almanac note."), "readable comment b")
	w.name("ask", createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?", "Yes"), "broadening's readable ask")
	w.name("comment", searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear."), "broadening's readable comment")
	if class.authorOnly {
		w.hiddenHost = createIssueInExistingProject(t, handler, hiddenStepsProject, "Quiet host", "").Key
		w.name("issue", w.hiddenHost, "the steps' host issue")
		other := createInteractionIssue(t, handler, hiddenStepsOther, "Other neutral", "")
		w.name("issue", other.Key, "the other project's host issue")
		w.crossAsk = w.answeredCrossAsk(t, other.Key)
		w.writeVisibility(t, graphstore.KindAsk, w.crossAsk, graphstore.VisibilityAuthor, "ask", w.crossAsk)
		createDuplicateTestProject(t, handler, hiddenStepsGate)
	} else {
		w.hiddenHost = createInteractionIssue(t, handler, hiddenStepsPrivate, "Private host", "").Key
		w.name("issue", w.hiddenHost, "the steps' host issue")
		w.crossAsk = w.answeredCrossAsk(t, w.hiddenHost)
		w.makePrivate(t, hiddenStepsPrivate, class.observer)
	}
	// The revoked item is written last, so every issue before it takes the same key in the world
	// and in its twin.
	switch {
	case holdsRevoked && class.authorOnly:
		w.revoked = createIssueInExistingProject(t, handler, hiddenStepsProject, hiddenStepsRevokedTitle, "").Key
	case holdsRevoked:
		w.revoked = createInteractionIssue(t, handler, hiddenStepsRevokedProject, hiddenStepsRevokedTitle, "").Key
	case !class.authorOnly:
		createDuplicateTestProject(t, handler, hiddenStepsRevokedProject)
	}
	if w.revoked != "" {
		w.name("issue", w.revoked, "the readable item whose access the last step takes away")
	}
	w.index(t)
	return w
}

// name labels the item kind id.
func (w *hiddenStepsWorld) name(kind, id, label string) { w.labels[kind+" "+id] = label }

// label is the label of the item kind id, or what names it where the fixture labelled none.
func (w *hiddenStepsWorld) label(kind, id string) string {
	if label, held := w.labels[kind+" "+id]; held {
		return label
	}
	return "unlabelled " + kind + " " + id
}

// answeredCrossAsk writes an answered question on issueKey, which embeds next to every query
// (hiddenStepsMarker), so the related-item check's cross-project part ranks it first where it
// reads it at all.
func (w *hiddenStepsWorld) answeredCrossAsk(t *testing.T, issueKey string) string {
	t.Helper()
	id := createSearchAsk(t, w.handler, issueKey, "Concealed weir sluice question?", "Yes", "No")
	answerSearchAsk(t, w.handler, id, map[string]any{"text": "Concealed answer: open the weir sluice at dawn."})
	w.name("ask", id, "hidden answered ask of another project")
	return id
}

// writeVisibility seeds controlled author-only read states through graphseedtest.SeedAuthorOnly.
// It uses the production writer when restoring project visibility. Where markKind is set,
// it writes the fixture's explicit keyword mark in the same transaction (store.MarkSearchItem).
// Seeding author-only visibility writes no automatic mark.
func (w *hiddenStepsWorld) writeVisibility(t *testing.T, nodeKind, nodeID, visibility, markKind, markID string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode(ctx, tx, nodeKind, nodeID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("graph_nodes holds no node for %s %s", nodeKind, nodeID)
		}
		written, err := graphstoretest.VisibilityFor(visibility, graphstore.ProvesAuthor(node.MadeBy))
		if err != nil {
			return err
		}
		node.Visibility = written
		if written == graphstore.VisibilityAuthor {
			if err := graphseedtest.SeedAuthorOnly(ctx, tx, node); err != nil {
				return err
			}
		} else if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
			return err
		}
		if markKind == "" {
			return nil
		}
		return store.MarkSearchItem(ctx, tx, markKind, markID)
	}); err != nil {
		t.Fatalf("give %s %s the visibility %s: %v", nodeKind, nodeID, visibility, err)
	}
}

// makePrivate gives project to alice and makes it private, its access list naming listed alone.
func (w *hiddenStepsWorld) makePrivate(t *testing.T, project string, listed ...string) {
	t.Helper()
	makeProjectPrivate(t, w.database, w.deps, project, listed...)
}

// embed brings the windows and the embeddings up to date with every write so far, and runs no
// batch of the keyword index's worker: what a step reads before the index takes it.
func (w *hiddenStepsWorld) embed(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, w.embedder)
}

// index brings every index up to date with every write so far: the windows and the embeddings,
// and the keyword index's worker run to the horizon (store.IndexToHorizon), which also keeps the
// term statistics the near-copy gate and the related-item check read.
func (w *hiddenStepsWorld) index(t *testing.T) {
	t.Helper()
	w.embed(t)
	if err := w.database.IndexToHorizon(t.Context(), w.horizon); err != nil {
		t.Fatalf("run the keyword index's worker to the horizon: %v", err)
	}
}

// addHidden posts the ten hidden comments and the hidden comments that hold "tidewater" alone,
// each reserved for alice with its `keyword` mark where the class is author-only, and, in that
// class, the gate's author-only near copies.
func (w *hiddenStepsWorld) addHidden(t *testing.T) {
	t.Helper()
	post := func(text, label string) string {
		id := searchComment(t, w.handler, w.hiddenHost, "alice", text)
		w.name("comment", id, label)
		if w.class.authorOnly {
			w.writeVisibility(t, graphstore.KindComment, id, graphstore.VisibilityAuthor, "comment", id)
		}
		return id
	}
	for index := range hiddenStepsItems {
		w.hidden = append(w.hidden, post(fmt.Sprintf(hiddenStepsAdd, index+1), fmt.Sprintf("hidden comment %d", index+1)))
	}
	for index := range hiddenStepsTidewaterItems {
		w.tidewaterOnly = append(w.tidewaterOnly, post(fmt.Sprintf(hiddenStepsTidewaterAdd, index+1),
			fmt.Sprintf("hidden tidewater-only comment %d", index+1)))
	}
	if !w.class.authorOnly {
		return
	}
	for index := range hiddenStepsNearCopies {
		// Forced, so the second near copy is not refused as a copy of the first, which alice reads.
		issue := requireCreatedIssue(t, dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": hiddenStepsGate, "title": hiddenStepsNearCopyTitle, "spec": hiddenStepsNearCopySpec, "force": true,
		}, "alice"))
		w.name("issue", issue.Key, fmt.Sprintf("hidden near copy %d", index+1))
		w.writeVisibility(t, graphstore.KindIssue, issue.Key, graphstore.VisibilityAuthor, "issue", issue.Key)
		w.writeVisibility(t, graphstore.KindArtifact, artifactRefKey(t, w.database, issue.PrimaryArtifactID),
			graphstore.VisibilityAuthor, "document", issue.PrimaryArtifactID)
		w.nearCopies = append(w.nearCopies, hiddenNearCopy{key: issue.Key, spec: issue.PrimaryArtifactID})
	}
}

// changeHidden edits each hidden comment to more matches and other words, each "tidewater"-only
// comment to more "tidewater" and another word, still without "aurora", and retitles each near
// copy, still a near copy.
func (w *hiddenStepsWorld) changeHidden(t *testing.T) {
	t.Helper()
	for index, id := range w.hidden {
		wantStatus(t, "edit "+w.label("comment", id), dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/comments/"+id,
			map[string]any{"body": fmt.Sprintf(hiddenStepsChange, index+1)}, "alice"), http.StatusOK)
	}
	for index, id := range w.tidewaterOnly {
		wantStatus(t, "edit "+w.label("comment", id), dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/comments/"+id,
			map[string]any{"body": fmt.Sprintf(hiddenStepsTidewaterChange, index+1)}, "alice"), http.StatusOK)
	}
	for _, copied := range w.nearCopies {
		wantStatus(t, "retitle "+w.label("issue", copied.key), dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/issues/"+copied.key,
			map[string]any{"title": hiddenStepsNearCopyRetitle}, "alice"), http.StatusOK)
	}
}

// deleteHidden deletes each hidden comment, the "tidewater"-only ones too. The near copies stay: no
// route deletes an issue.
func (w *hiddenStepsWorld) deleteHidden(t *testing.T) {
	t.Helper()
	for _, id := range slices.Concat(w.hidden, w.tidewaterOnly) {
		if response := dispatchRequest(t, w.handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice"); response.Code != http.StatusOK && response.Code != http.StatusNoContent {
			t.Fatalf("delete %s: status=%d body=%s", w.label("comment", id), response.Code, response.Body.String())
		}
	}
}

// requireObserverSees holds the class's observer's search for query to answer every comment of
// comments where want, and none of them otherwise.
func (w *hiddenStepsWorld) requireObserverSees(t *testing.T, query string, comments []string, want bool) {
	t.Helper()
	answer := runSearchForLogin(t, w.handler, w.class.observer, url.Values{"q": {query}, "limit": {fmt.Sprint(searchMaxLimit)}})
	held := map[string]bool{}
	for _, hit := range answer.Results {
		held[hit.Kind+" "+hit.ID] = true
	}
	for _, id := range comments {
		if held["comment "+id] != want {
			t.Errorf("%s's search for %q answered %s: %t, want %t (hits %s)",
				w.class.observer, query, w.label("comment", id), !want, want, w.resultLabels(answer.Results))
		}
	}
}

// read sends a read as the reader and fails the test on any answer but 200.
func (w *hiddenStepsWorld) read(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, w.handler, method, target, body, hiddenStepsReader)
	if response.Code != http.StatusOK {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, hiddenStepsReader, response.Code, response.Body.String())
	}
	return response
}

func (w *hiddenStepsWorld) resultLabels(results []model.SearchResult) string {
	labels := make([]string, len(results))
	for index, result := range results {
		labels[index] = w.label(result.Kind, result.ID)
	}
	return "[" + strings.Join(labels, ", ") + "]"
}

func (w *hiddenStepsWorld) suggestionLabels(items []model.WriteSuggestion) []string {
	labels := make([]string, len(items))
	for index, item := range items {
		labels[index] = w.label(item.Kind, item.ID)
	}
	return labels
}

// countText is a count an answer carries, "null" for none.
func countText(count *int) string {
	if count == nil {
		return "null"
	}
	return fmt.Sprint(*count)
}

// searchLine is a search's answer as the steps compare it: its counts, whether it broadened, why
// it degraded, and its hits by label in their order, last.
func (w *hiddenStepsWorld) searchLine(results []model.SearchResult, total, reachable *int, broadened bool, degraded string) string {
	return fmt.Sprintf("total=%s reachable=%s broadened=%t degraded=%q hits=%s",
		countText(total), countText(reachable), broadened, degraded, w.resultLabels(results))
}

func (w *hiddenStepsWorld) searchV1(t *testing.T, target string) string {
	t.Helper()
	answer := decodeBody[model.SearchResponse](t, w.read(t, http.MethodGet, target, nil))
	return w.searchLine(answer.Results, answer.Total, answer.Reachable, answer.Query.Broadened, answer.Degraded)
}

func (w *hiddenStepsWorld) searchV2(t *testing.T, target string) string {
	t.Helper()
	answer := decodeBody[searchResultsV2](t, w.read(t, http.MethodGet, target, nil))
	return w.searchLine(answer.Items, answer.Total, answer.Reachable, answer.Query.Broadened, answer.Degraded)
}

// relatedLine is the related-item check's answer as the steps compare it: how it went, the terms
// it picked as it names them (search_query), and what it offered of the project and of the other
// projects, by label in their order.
func (w *hiddenStepsWorld) relatedLine(t *testing.T, method, target string, body any) string {
	t.Helper()
	answer := decodeBody[model.Suggestions](t, w.read(t, method, target, body))
	return fmt.Sprintf("outcome=%s search=%s search_query=%q missing=%q related=[%s] other_projects=[%s]",
		answer.Outcome, answer.Search, answer.SearchQuery, answer.Missing,
		strings.Join(w.suggestionLabels(answer.Related), ", "), strings.Join(w.suggestionLabels(answer.OtherProjects), ", "))
}

// hiddenStepsRequest is one read the steps hold the reader's answer of.
type hiddenStepsRequest struct {
	name string
	// broadened is the broadened query, whose every answer must hold a visible hit.
	broadened bool
	answer    func(t *testing.T, w *hiddenStepsWorld) string
}

// hiddenStepsRequests are the reads each step and the last step compare: present search on each
// route, the broadened query, and the related-item check in each of its three forms.
func hiddenStepsRequests() []hiddenStepsRequest {
	query := url.Values{"q": {hiddenStepsQuery}}.Encode()
	broaden := url.Values{"q": {hiddenStepsBroaden}, "keywords_only": {"true"}}.Encode()
	related := map[string]any{"title": hiddenStepsRelatedTitle, "text": hiddenStepsRelatedText}
	relatedQuery := url.Values{"title": {hiddenStepsRelatedTitle}, "text": {hiddenStepsRelatedText}}.Encode()
	return []hiddenStepsRequest{
		{name: "GET /api/v1/search", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.searchV1(t, "/api/v1/search?"+query)
		}},
		{name: "GET /api/v1/search/results", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.searchV1(t, "/api/v1/search/results?"+query)
		}},
		{name: "GET /api/v2/search-results", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.searchV2(t, "/api/v2/search-results?"+query)
		}},
		{name: "the broadened query on GET /api/v1/search/results", broadened: true, answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.searchV1(t, "/api/v1/search/results?"+broaden)
		}},
		{name: "related-item check POST /api/v1/projects/{key}/related in question form", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.relatedLine(t, http.MethodPost, "/api/v1/projects/"+hiddenStepsProject+"/related", related)
		}},
		{name: "related-item check GET /api/v1/projects/{key}/related", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.relatedLine(t, http.MethodGet, "/api/v1/projects/"+hiddenStepsProject+"/related?"+relatedQuery, nil)
		}},
		{name: "related-item check POST /api/v2/projects/{key}/related-searches?include=other_projects", answer: func(t *testing.T, w *hiddenStepsWorld) string {
			return w.relatedLine(t, http.MethodPost, "/api/v2/projects/"+hiddenStepsProject+"/related-searches?include=other_projects", related)
		}},
	}
}

// answers is the reader's answer to each request, by name.
func (w *hiddenStepsWorld) answers(t *testing.T) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for _, request := range hiddenStepsRequests() {
		answers[request.name] = request.answer(t, w)
	}
	return answers
}

// requireVisibleBroadenedHit holds a broadened query's answer to have broadened and to hold a hit.
func requireVisibleBroadenedHit(t *testing.T, answer string) {
	t.Helper()
	if !strings.Contains(answer, "broadened=true") || strings.HasSuffix(answer, "hits=[]") {
		t.Errorf("the broadened query answered no visible hit: %s", answer)
	}
}

// requireAnswers holds the reader's answer to each request to want's, which of names.
func (w *hiddenStepsWorld) requireAnswers(t *testing.T, want map[string]string, of string) {
	t.Helper()
	for _, request := range hiddenStepsRequests() {
		t.Run(request.name, func(t *testing.T) {
			got := request.answer(t, w)
			if got != want[request.name] {
				t.Errorf("%s answered\n  %s\nwant %s\n  %s", request.name, got, of, want[request.name])
			}
			if request.broadened {
				requireVisibleBroadenedHit(t, got)
			}
		})
	}
}

// unorderedAnswer is an answer as its set of hits compares it: each list of labels in brackets
// sorted, the counts and every other field kept. A keyword index's word statistics may still count
// a row that left the reader's access until the index's scheduled rebuild (R2's exception), which
// may move the order of the readable keyword hits but never which they are or what is counted.
func unorderedAnswer(answer string) string {
	var out strings.Builder
	for {
		open := strings.IndexByte(answer, '[')
		if open < 0 {
			out.WriteString(answer)
			return out.String()
		}
		closing := strings.IndexByte(answer[open:], ']')
		if closing < 0 {
			out.WriteString(answer)
			return out.String()
		}
		labels := strings.Split(answer[open+1:open+closing], ", ")
		slices.Sort(labels)
		out.WriteString(answer[:open+1] + strings.Join(labels, ", ") + "]")
		answer = answer[open+closing+1:]
	}
}

// requireAnswersUnordered holds the reader's answer to each request to want's in its set of hits,
// its total and its reachable (unorderedAnswer), which of names.
func (w *hiddenStepsWorld) requireAnswersUnordered(t *testing.T, want map[string]string, of string) {
	t.Helper()
	for _, request := range hiddenStepsRequests() {
		t.Run(request.name, func(t *testing.T) {
			got := request.answer(t, w)
			if unorderedAnswer(got) != unorderedAnswer(want[request.name]) {
				t.Errorf("%s answered, in its set of hits and its counts,\n  %s\nwant %s\n  %s", request.name, got, of, want[request.name])
			}
			if request.broadened {
				requireVisibleBroadenedHit(t, got)
			}
		})
	}
}

// requireScheduledKeywordRebuild runs the head's own scheduled rebuild of the keyword indexes
// (RunSearchKeywordRebuild) on database, with its interval shortened to a second, until it has
// rebuilt every keyword index of project's partition after after, and answers its record of them,
// the evidence the rebuilds completed. The test calls no rebuild itself. A rebuild that does not
// complete within testwait.Eventually's minute, as at a head whose keyword table holds no bm25
// index of the project, fails the test.
func requireScheduledKeywordRebuild(t *testing.T, database *store.Store, project string, after time.Time) []store.KeywordRebuild {
	t.Helper()
	var partition string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select format('%I.%I', n.nspname, c.relname)
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
 where c.oid = to_regclass('public.search_items_bm25_' || md5($1))), '')`, project).Scan(&partition); err != nil {
		t.Fatalf("read the keyword partition of %s: %v", project, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	close(serving)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := RunSearchKeywordRebuild(ctx, SearchKeywordRebuildConfig{Store: database, Serving: serving, Interval: time.Second}); err != nil {
			t.Errorf("start the scheduled rebuild: %v", err)
		}
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	var evidence []store.KeywordRebuild
	testwait.Eventually(t, fmt.Sprintf("the head's scheduled rebuild of every keyword index of %s's partition %q, after %s",
		project, partition, after.UTC().Format(time.RFC3339Nano)), func() bool {
		rebuilds, err := store.KeywordRebuilds(t.Context(), database.Pool)
		if err != nil || partition == "" {
			return false
		}
		evidence = evidence[:0]
		for _, rebuild := range rebuilds {
			if rebuild.Table != partition {
				continue
			}
			if rebuild.Outcome != store.KeywordRebuildDone || rebuild.FinishedAt == nil || !rebuild.FinishedAt.After(after) {
				return false
			}
			evidence = append(evidence, rebuild)
		}
		return len(evidence) > 0
	})
	for _, rebuild := range evidence {
		t.Logf("the scheduled rebuild of %s completed: started %s, finished %s", rebuild.Index,
			rebuild.StartedAt.UTC().Format(time.RFC3339Nano), rebuild.FinishedAt.UTC().Format(time.RFC3339Nano))
	}
	return evidence
}

// searchAtCut is the reader's search for the two-term query at a cut taken now, once the
// keyword table of a search at a past time has been filled past it (fillTextVersionsPast).
func (w *hiddenStepsWorld) searchAtCut(t *testing.T) string {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	safeHorizon(t, w.served)
	cut := databaseCut(t, w.database)
	fillTextVersionsPast(t, w.database, cut)
	return w.searchV1(t, withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {hiddenStepsQuery}}.Encode(), cut))
}

// nearCopyGate sends the reader's create, whose title and spec the hidden near copies copy, into
// the gate's project, and answers the gate's answer: refused, naming its candidates, or let in,
// naming its likely duplicate and title matches. A create the gate lets in is deleted at once
// (deleteNearCopyCreate), so the next send meets the project as this one did: the project's term
// statistics count a done issue as they count an open one, so a create only closed would stay in
// them, and each send would make the near copies' words commoner in the project than the one
// before. The gate's project shares no word with any other read of the steps.
func (w *hiddenStepsWorld) nearCopyGate(t *testing.T) string {
	t.Helper()
	response := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": hiddenStepsGate, "title": hiddenStepsNearCopyTitle, "spec": hiddenStepsNearCopySpec,
	}, hiddenStepsReader)
	switch response.Code {
	case http.StatusConflict:
		refusal := requireDuplicateRefusal(t, response)
		names := make([]string, len(refusal.Candidates))
		for index, candidate := range refusal.Candidates {
			names[index] = w.label("issue", candidate.Key)
		}
		return "refused, naming [" + strings.Join(names, ", ") + "]"
	case http.StatusCreated:
		issue := decodeBody[model.Issue](t, response)
		w.name("issue", issue.Key, "the reader's near-copy create")
		suggestions := createdSuggestions(t, response)
		likely := "none"
		if suggestions.LikelyDuplicate != nil {
			likely = w.label("issue", suggestions.LikelyDuplicate.Key)
		}
		matches := make([]string, len(suggestions.TitleMatches))
		for index, match := range suggestions.TitleMatches {
			matches[index] = w.label("issue", match.Key)
		}
		settleDocumentNow(t, w.deps.Docs.(*docs.Service), w.database, issue.PrimaryArtifactID)
		w.deleteNearCopyCreate(t, issue.Key)
		return fmt.Sprintf("let in, likely_duplicate=%s, title_matches=[%s], near_copy_check=%q",
			likely, strings.Join(matches, ", "), suggestions.NearCopyCheck)
	}
	t.Fatalf("the reader's near-copy create: status=%d body=%s", response.Code, response.Body.String())
	return ""
}

// nearCopyCreateDeletes delete the issue $1 and its documents with every row that names them by a
// foreign key that does not cascade: the issue's events and read state, and each document's
// reviews, versions and update log. No route deletes an issue, so these are a hand write, as the
// write test's deletes an issue row (TestEveryWriteOfASearchableKindReachesTheSearchTable).
var nearCopyCreateDeletes = []string{
	`delete from events where issue_key = $1 or artifact_id in (select id from artifacts where issue_key = $1)`,
	`delete from user_issue_state where issue_key = $1`,
	`delete from artifact_reviews where artifact_id in (select id from artifacts where issue_key = $1)`,
	`delete from doc_updates where artifact_id in (select id from artifacts where issue_key = $1)`,
	`delete from doc_snapshots where artifact_id in (select id from artifacts where issue_key = $1)`,
	`delete from doc_checkpoints where artifact_id in (select id from artifacts where issue_key = $1)`,
	`delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = $1)`,
	`delete from artifacts where issue_key = $1`,
	`delete from issues where key = $1`,
}

// deleteNearCopyCreate deletes the reader's create key that the gate let in, its issue row and its
// primary document, once the server's detached work for it has landed (awaitBackgroundWrites), in
// one transaction (nearCopyCreateDeletes), and then writes the search table again from the live
// tables (store.RefillSearchItems), which takes a hand write no event or mark carries and builds
// every project's term statistics again, so the gate's project holds the fixture's items alone.
// The gate's read is the last read of a step's phase (readEveryAnswer), so the refill takes no
// write of the step before any other read of that phase has answered.
func (w *hiddenStepsWorld) deleteNearCopyCreate(t *testing.T, key string) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range nearCopyCreateDeletes {
			if _, err := tx.Exec(t.Context(), statement, key); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("delete the reader's near-copy create %s: %v", key, err)
	}
	if err := w.database.RefillSearchItems(t.Context(), w.horizon); err != nil {
		t.Fatalf("write the search table again after the delete of %s: %v", key, err)
	}
}

// keyedCreate sends the reader's keyed create into the reader's project, under its key.
func (w *hiddenStepsWorld) keyedCreate(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": hiddenStepsProject, "title": hiddenStepsKeyedTitle}, hiddenStepsReader, hiddenStepsKeyedKey)
}

// firstKeyedCreate sends the keyed create once and keeps what it offered. In the world that holds
// the revoked item, the answer must offer that item and another readable item, or the replay
// proves nothing.
func (w *hiddenStepsWorld) firstKeyedCreate(t *testing.T) {
	t.Helper()
	response := w.keyedCreate(t)
	issue := requireCreatedIssue(t, response)
	w.name("issue", issue.Key, "the reader's keyed create")
	w.keyedFirst = w.suggestionLabels(createdSuggestions(t, response).Related)
	if w.revoked == "" {
		return
	}
	revoked := w.label("issue", w.revoked)
	if !slices.Contains(w.keyedFirst, revoked) || len(w.keyedFirst) < 2 {
		t.Fatalf("the keyed create's first answer offered %v, want %s and another readable item", w.keyedFirst, revoked)
	}
}

// revoke takes the revoked item's access away by a change of visibility alone: in the author-only
// class its node made author-only through the store's writer, which writes its `keyword` mark
// itself (no explicit mark here); in the other class its project made private, its access list
// naming nobody. The twin makes the same project private, and holds no node to change.
func (w *hiddenStepsWorld) revoke(t *testing.T) {
	t.Helper()
	if !w.class.authorOnly {
		w.makePrivate(t, hiddenStepsRevokedProject)
		return
	}
	if w.revoked != "" {
		w.writeVisibility(t, graphstore.KindIssue, w.revoked, graphstore.VisibilityAuthor, "", "")
	}
}

// hiddenRowsBoundStatements is every statement of search, the related-item check, the related
// terms, the near-copy gate and the keyed replay of a check's offers that this issue binds the
// reader's projects on (searchSees, access.VisibilityArgument), each as the package builds it:
// present search's statements in each shape (searchKinds.statements), search at a past time in
// both of its readings of the posts, broadening, the check's statements and its cross-project
// leg, the term statistics and the probe, the gate's two statements, and the replay's read.
func hiddenRowsBoundStatements() []struct{ name, sql string } {
	every := searchKinds(0).statements()
	cut := store.TextVersions{Cut: time.Now()}
	return []struct{ name, sql string }{
		{"searchQuery", every.keyword}, {"searchQuerySeveral", every.keywordSeveral},
		{"searchQueryUntil", every.keywordUntil}, {"searchQuerySeveralUntil", every.keywordSeveralUntil},
		{"searchQueryMeaning", every.meaningEvery}, {"searchQueryMeaningScoped", every.meaningScoped},
		{"searchQueryMeaningJoined", every.meaningJoined}, {"searchQueryMeaningSeveral", every.meaningSeveral},
		{"searchQueryMeaningSeveralJoined", every.meaningSeveralJoined},
		{"searchQueryMeaningJoinedUntil", every.meaningJoinedUntil}, {"searchQueryMeaningSeveralJoinedUntil", every.meaningSeveralJoinedUntil},
		{"searchAsOfQuery, ranked first", searchAsOfQuery(cut, true, 0)}, {"searchAsOfQuery, read whole", searchAsOfQuery(cut, false, 0)},
		{"searchAsOfMeaningQuery, ranked first", searchAsOfMeaningQuery(cut, true, 0)},
		{"searchAsOfMeaningQuery, read whole", searchAsOfMeaningQuery(cut, false, 0)},
		{"searchRarestWordsSQL", searchRarestWordsSQL}, {"searchRarestWordsSeveralSQL", searchRarestWordsSeveralSQL},
		{"relatedKeywordQuery", relatedKeywordQuery}, {"relatedKeywordExcludingQuery", relatedKeywordExcludingQuery},
		{"relatedMeaningQuery", relatedMeaningQuery}, {"relatedMeaningScopedQuery", relatedMeaningScopedQuery},
		{"relatedMeaningJoinedQuery", relatedMeaningJoinedQuery}, {"relatedMeaningExcludingQuery", relatedMeaningExcludingQuery},
		{"relatedMeaningScopedExcludingQuery", relatedMeaningScopedExcludingQuery},
		{"relatedMeaningJoinedExcludingQuery", relatedMeaningJoinedExcludingQuery},
		{"relatedOtherProjectsSQL", relatedOtherProjectsSQL}, {"relatedTermsSQL", relatedTermsSQL},
		{"relatedProbeSQL", relatedProbeSQL}, {"store.TextTermStatsQuery", store.TextTermStatsQuery},
		{"duplicateScoreQuery", duplicateScoreQuery}, {"duplicateEqualLexemesQuery", duplicateEqualLexemesQuery},
		{"store.ReadableOffersQuery", store.ReadableOffersQuery},
	}
}

// hiddenRowsProjectAccessRule names the rule of project access the head runs search under, and
// whether it has one: cybermonklabs/legion#6138's row-level security where the migrated catalog
// turns it on for public.issues; else this issue's binding of the viewer's projects, where a
// statement of hiddenRowsBoundStatements binds a clause of package access (access.Marker opens
// each one), naming any that binds none; and none otherwise.
func hiddenRowsProjectAccessRule(t *testing.T, database *store.Store) (string, bool) {
	t.Helper()
	var rowSecurity bool
	if err := database.Pool.QueryRow(t.Context(),
		`select relrowsecurity from pg_class where oid = 'public.issues'::regclass`).Scan(&rowSecurity); err != nil {
		t.Fatalf("read whether row-level security is on for public.issues: %v", err)
	}
	if rowSecurity {
		return "the row-level security of cybermonklabs/legion#6138 (relrowsecurity is on for public.issues)", true
	}
	var bound, unbound []string
	for _, statement := range hiddenRowsBoundStatements() {
		if strings.Contains(statement.sql, access.Marker) {
			bound = append(bound, statement.name)
		} else {
			unbound = append(unbound, statement.name)
		}
	}
	switch {
	case len(bound) == 0:
		return "none at this head: public.issues has no row-level security and no search statement binds a clause of package access", false
	case len(unbound) > 0:
		return fmt.Sprintf("this issue's binding of the viewer's projects on %d search statements (%s bind access clauses; %s bind none)",
			len(bound), strings.Join(bound, ", "), strings.Join(unbound, ", ")), true
	}
	return fmt.Sprintf("this issue's binding of the viewer's projects on each search statement (all %d bind access clauses: %s)",
		len(bound), strings.Join(bound, ", ")), true
}

// runHiddenRowSteps runs cb-hidden-rows' steps for one class of hidden rows, on a world that holds
// the item whose access the last step takes away and on its twin, which never holds it and makes
// every other write the world makes but the reads, the gate's creates and the controls.
//
// For the reader (bob) it records the answer of each request, a search at a past time, and the
// near-copy gate's answer, which is let in, naming nothing, since the reader may read no near
// copy. Then, one step at a time, it adds ten hidden comments and ten that hold "tidewater" alone
// of the query's words (in the author-only class, also the gate's two author-only near copies),
// changes them (more matches, other words; the near copies retitled) and deletes them (the near
// copies stay: no route deletes an issue). After each step it reads every request, the search at
// a past time and the gate (author-only class) before the keyword index takes the step and again
// after; each answer must equal the one before the steps. The search at a past time compares the
// two states of the one world that differ only in the hidden rows written before their cuts: the
// answer at a cut taken before the steps, and the answer at a cut taken after each step's writes.
// Each step's observer control has the class's observer find every hidden comment after the index
// took the step (the ten by the two-term query, the "tidewater"-only ones, which match no query of
// the two terms, by "tidewater"; after the change, each by a word only its changed text holds),
// and none after the delete.
//
// Last it sends the keyed create (author-only class), takes the revoked item's access away by a
// change of visibility alone, and reads every request before the keyword index takes the change
// and again after; each answer must equal the twin's to the same request in its set of hits, its
// total and its reachable, since until the keyword index's scheduled rebuild its word statistics
// may still count the item and move the readable hits' order (R2's exception). Then the head's
// own scheduler rebuilds the item's project's keyword index (requireScheduledKeywordRebuild), and
// each answer must equal the twin's in order too. Then the keyed create's replay must offer what
// its first answer offered less the revoked item (D6). The controls of the related-item check's
// author-only class (D5) and of the gate end the author-only class.
func runHiddenRowSteps(t *testing.T, class hiddenStepsClass) {
	world := newHiddenStepsWorld(t, class, true)
	twin := newHiddenStepsWorld(t, class, false)
	rule, _ := hiddenRowsProjectAccessRule(t, world.database)
	t.Logf("project access rule: %s", rule)

	expected := world.answers(t)
	expectedAtCut := world.searchAtCut(t)
	t.Run("the answers before the steps name no hidden item", func(t *testing.T) {
		for _, request := range hiddenStepsRequests() {
			if answer := expected[request.name]; strings.Contains(answer, "hidden") || strings.Contains(answer, "unlabelled") {
				t.Errorf("%s answered a row the reader may not read before the steps: %s", request.name, answer)
			}
			if request.broadened {
				requireVisibleBroadenedHit(t, expected[request.name])
			}
		}
		if strings.Contains(expectedAtCut, "hidden") || strings.Contains(expectedAtCut, "unlabelled") {
			t.Errorf("the search at a past time answered a row the reader may not read before the steps: %s", expectedAtCut)
		}
		if class.authorOnly {
			if got := world.nearCopyGate(t); got != hiddenStepsGateLetIn {
				t.Errorf("the near-copy gate answered the reader's create %s before any near copy was written, want %s", got, hiddenStepsGateLetIn)
			}
		}
	})
	readEveryAnswer := func(t *testing.T) {
		world.requireAnswers(t, expected, "the answer before the steps")
		t.Run("search at a past time (as_of)", func(t *testing.T) {
			if got := world.searchAtCut(t); got != expectedAtCut {
				t.Errorf("the search at a cut after the step answered\n  %s\nwant the answer at a cut before the steps\n  %s", got, expectedAtCut)
			}
		})
		if class.authorOnly {
			t.Run("near-copy gate", func(t *testing.T) {
				if got := world.nearCopyGate(t); got != hiddenStepsGateLetIn {
					t.Errorf("the near-copy gate answered the reader's create %s, want %s", got, hiddenStepsGateLetIn)
				}
			})
		}
	}
	for _, step := range []struct {
		name    string
		write   func(w *hiddenStepsWorld, t *testing.T)
		observe func(t *testing.T)
	}{
		{"add ten hidden items", (*hiddenStepsWorld).addHidden, func(t *testing.T) {
			world.requireObserverSees(t, hiddenStepsQuery, world.hidden, true)
			world.requireObserverSees(t, "tidewater", world.tidewaterOnly, true)
		}},
		{"change them, more matches and other words", (*hiddenStepsWorld).changeHidden, func(t *testing.T) {
			world.requireObserverSees(t, "revised", world.hidden, true)
			world.requireObserverSees(t, "brackish", world.tidewaterOnly, true)
		}},
		{"delete them", (*hiddenStepsWorld).deleteHidden, func(t *testing.T) {
			world.requireObserverSees(t, hiddenStepsQuery, world.hidden, false)
			world.requireObserverSees(t, "tidewater", world.tidewaterOnly, false)
		}},
	} {
		step.write(world, t)
		step.write(twin, t)
		world.embed(t)
		t.Run(step.name+", before the keyword index takes it", readEveryAnswer)
		world.index(t)
		twin.index(t)
		t.Run(step.name+", after the keyword index takes it", readEveryAnswer)
		t.Run(step.name+", control: "+class.observer+" sees the step once the index takes it", step.observe)
	}

	revocation := "its project made private"
	if class.authorOnly {
		revocation = "its node made author-only"
		world.firstKeyedCreate(t)
		twin.firstKeyedCreate(t)
	}
	world.index(t)
	twin.revoke(t)
	twin.index(t)
	never := twin.answers(t)
	marksBefore := world.keywordMarks(t, world.revoked)
	world.revoke(t)
	if class.authorOnly {
		marked := world.keywordMarks(t, world.revoked) - marksBefore
		t.Run("access taken away, "+revocation+": the change of visibility alone wrote the item's keyword mark", func(t *testing.T) {
			if marked == 0 {
				t.Errorf("making %s author-only wrote no `keyword` mark of it", world.label("issue", world.revoked))
			}
		})
	}
	t.Run("access taken away, "+revocation+", before the keyword index takes the change", func(t *testing.T) {
		world.requireAnswersUnordered(t, never, "the answer on a fixture that never held the item")
	})
	world.index(t)
	t.Run("access taken away, "+revocation+", after the keyword index takes the change", func(t *testing.T) {
		world.requireAnswersUnordered(t, never, "the answer on a fixture that never held the item")
	})
	revokedProject := hiddenStepsProject
	if !class.authorOnly {
		revokedProject = hiddenStepsRevokedProject
	}
	taken := time.Now()
	t.Run("access taken away, "+revocation+", after the head's scheduler rebuilt the project's keyword index", func(t *testing.T) {
		requireScheduledKeywordRebuild(t, world.database, revokedProject, taken)
		world.requireAnswers(t, never, "the answer on a fixture that never held the item")
	})
	if !class.authorOnly {
		return
	}
	t.Run("the keyed create replayed under its Idempotency-Key offers the other items and not the one whose access was taken away (D6)", func(t *testing.T) {
		response := world.keyedCreate(t)
		if response.Code != http.StatusCreated {
			t.Fatalf("the keyed create's replay: status=%d body=%s, want 201 as its first answer", response.Code, response.Body.String())
		}
		revoked := world.label("issue", world.revoked)
		want := slices.DeleteFunc(slices.Clone(world.keyedFirst), func(label string) bool { return label == revoked })
		if got := world.suggestionLabels(createdSuggestions(t, response).Related); !slices.Equal(got, want) {
			t.Errorf("the replay offered %v, want %v: the first answer's offers %v less %s", got, want, world.keyedFirst, revoked)
		}
	})
	t.Run("control: the author-only answered ask made readable to every reader appears in the related-item check (D5)", func(t *testing.T) {
		world.writeVisibility(t, graphstore.KindAsk, world.crossAsk, graphstore.VisibilityProject, "ask", world.crossAsk)
		world.index(t)
		answer := decodeBody[model.Suggestions](t, world.read(t, http.MethodPost, "/api/v1/projects/"+hiddenStepsProject+"/related",
			map[string]any{"title": hiddenStepsRelatedTitle, "text": hiddenStepsRelatedText}))
		if !slices.ContainsFunc(answer.OtherProjects, func(item model.WriteSuggestion) bool { return item.Kind == "ask" && item.ID == world.crossAsk }) {
			t.Errorf("the related-item check offered other_projects %v once the answered ask was readable to every reader, want it among them",
				world.suggestionLabels(answer.OtherProjects))
		}
	})
	t.Run("control: the hidden near copies made readable to the reader make the gate refuse the create", func(t *testing.T) {
		for _, copied := range world.nearCopies {
			world.writeVisibility(t, graphstore.KindIssue, copied.key, graphstore.VisibilityProject, "issue", copied.key)
			world.writeVisibility(t, graphstore.KindArtifact, artifactRefKey(t, world.database, copied.spec), graphstore.VisibilityProject, "document", copied.spec)
		}
		world.index(t)
		got := world.nearCopyGate(t)
		if !strings.HasPrefix(got, "refused, naming [hidden near copy") {
			t.Errorf("the near-copy gate answered the reader's create %s once the near copies were readable, want it refused naming one of them", got)
		}
	})
}

// hiddenNearCopy is one of the gate's author-only near copies: its issue's key and its spec's
// artifact id.
type hiddenNearCopy struct{ key, spec string }

// keywordMarks counts the `keyword` marks of issue key that wait for the worker, 0 for no key.
func (w *hiddenStepsWorld) keywordMarks(t *testing.T, key string) int {
	t.Helper()
	if key == "" {
		return 0
	}
	var marks int
	if err := w.database.Pool.QueryRow(t.Context(),
		`select count(*) from search_upkeep_marks where source = 'keyword' and kind = 'issue' and key = $1`, key).Scan(&marks); err != nil {
		t.Fatalf("count the keyword marks of %s: %v", key, err)
	}
	return marks
}

// TestRowsAReaderMayNotReadChangeNoneOfItsResults holds check cb-hidden-rows (RB16): rows a reader
// may not read, or that the search's scope leaves out, change none of the reader's results —
// ordered ids, ranks and total — across full search, keystroke search, and keystroke broadening,
// whether added, changed or deleted after the search table's worker drains its queue.
//
// The prefix case above 500 matches and the 64-rarest-terms case of cb-hidden-rows wait for the
// ranking scorer (t-statement) and are left out here until that scorer lands.
//
// For each class of hidden rows, runHiddenRowSteps checks present search on its three routes,
// the broadened query, a search at a past time, the related-item check in its three forms and the
// near-copy gate, each read before the keyword index takes a step and after, then one readable
// item's access taken away by a change of visibility alone and read against a twin fixture that
// never held it, and the keyed create's replay.
func TestRowsAReaderMayNotReadChangeNoneOfItsResults(t *testing.T) {
	t.Parallel()

	readableVectors := func(hiddenMarker string) hiddenRowsEmbedder {
		return hiddenRowsEmbedder{
			hiddenMarker: hiddenMarker,
			readable: []struct {
				marker string
				cosine float64
				axis   int
			}{
				{"calibration", 0.80, 3},
				{"vernier", 0.70, 4},
				{"handbook", 0.60, 5},
			},
		}
	}

	t.Run("author-private rows of each kind", func(t *testing.T) {
		t.Parallel()
		embedder := readableVectors("concealed")
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		createProjectDocument(t, handler, "HIDN", "Astrolabe handbook", "# Handbook\n\nKeep the astrolabe dry.\n")
		// Neutral host issue holding no query word so posting, editing and deleting hidden posts
		// on it does not move a readable hit's own issue updated_at.
		hiddenHost := createIssueInExistingProject(t, handler, "HIDN", "Neutral thread", "")
		settleHiddenRowsRig(t, database, deps, embedder)

		query := url.Values{"q": {"astrolabe"}}
		before := captureBothTiers(t, handler, "bob", query)
		if before.full.total == 0 || before.keystroke.total == 0 {
			t.Fatalf("baseline found no rows: full=%+v keystroke=%+v", before.full, before.keystroke)
		}

		// Add one author-private row of each of the five searchable kinds inside HIDN, authored by
		// alice and reserved for her. Each holds "astrolabe" repeatedly and the concealed marker so
		// it would outrank every readable row on both legs if leaked.
		hidden := seedFiveKinds(t, handler, database, "HIDN", hiddenHost.Key,
			"Concealed astrolabe astrolabe astrolabe private entry", true)
		settleHiddenRowsRig(t, database, deps, embedder)

		// Confirm alice herself sees all five hidden items on both tiers, so a passing check for
		// bob is not an empty fixture.
		aliceTiers := captureBothTiers(t, handler, "alice", query)
		for _, want := range []struct{ kind, id string }{
			{"issue", hidden.issueKey},
			{"document", hidden.documentID},
			{"comment", hidden.commentID},
			{"ask", hidden.askID},
			{"message", hidden.messageID},
		} {
			for tierName, snap := range map[string]hiddenTierSnapshot{"full": aliceTiers.full, "keystroke": aliceTiers.keystroke} {
				found := slices.ContainsFunc(snap.hits, func(h hiddenSearchHit) bool {
					return h.kind == want.kind && h.id == want.id
				})
				if !found {
					t.Fatalf("alice's %s search did not find her own reserved %s %s: hits=%+v", tierName, want.kind, want.id, snap.hits)
				}
			}
		}

		afterAdd := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after adding author-private rows of all five kinds", before, afterAdd)

		// Change one hidden row and delete another, then drain the worker queue and re-embed.
		editCommentAndDeleteMessage(t, handler, hidden.commentID, hidden.messageID,
			"Concealed astrolabe astrolabe revised private comment")
		settleHiddenRowsRig(t, database, deps, embedder)

		afterMutate := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after editing and deleting author-private rows", before, afterMutate)
	})

	t.Run("another project for a one-project search", func(t *testing.T) {
		t.Parallel()
		embedder := readableVectors("otherproj")
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		settleHiddenRowsRig(t, database, deps, embedder)

		query := url.Values{"q": {"astrolabe"}, "project": {"HIDN"}}
		before := captureBothTiers(t, handler, "bob", query)
		if before.full.total == 0 || before.keystroke.total == 0 {
			t.Fatalf("baseline found no rows: full=%+v keystroke=%+v", before.full, before.keystroke)
		}

		otherHost := createInteractionIssue(t, handler, "OTHR", "Otherproj astrolabe astrolabe issue", "")
		other := seedFiveKinds(t, handler, database, "OTHR", otherHost.Key,
			"Otherproj astrolabe astrolabe astrolabe entry", false)
		settleHiddenRowsRig(t, database, deps, embedder)

		afterAdd := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after adding rows in another project", before, afterAdd)

		editCommentAndDeleteMessage(t, handler, other.commentID, other.messageID,
			"Otherproj astrolabe astrolabe revised comment")
		settleHiddenRowsRig(t, database, deps, embedder)

		afterMutate := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after editing and deleting rows in another project", before, afterMutate)
	})

	t.Run("private project the reader is not in", func(t *testing.T) {
		t.Parallel()
		embedder := readableVectors("privproj")
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		settleHiddenRowsRig(t, database, deps, embedder)

		// A private project owned by alice that bob is not in. Its issue is one more private row of
		// the fixture; it decides nothing about whether the row runs.
		privHost := createInteractionIssue(t, handler, "PRIV", "Privprobe isolated issue", "")
		if _, err := database.Pool.Exec(t.Context(),
			`update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Fatalf("mark PRIV private: %v", err)
		}
		settleHiddenRowsRig(t, database, deps, embedder)

		// Whether the row runs is read from the head, never from search's answer: a head that
		// carries cybermonklabs/legion#6138 turns on row-level security for public.issues (its
		// migration 20261128165630_row_security_issue_rows), and a head that carries this issue's
		// binding of the viewer's projects binds a clause of package access on each search
		// statement (hiddenRowsProjectAccessRule). A probe of search's answer would skip the row
		// exactly where a keyword list leaks private rows, which is where it must fail.
		rule, ruled := hiddenRowsProjectAccessRule(t, database)
		if !ruled {
			t.Logf("the private-project row did not run: project access rule: %s", rule)
			return
		}
		t.Logf("project access rule: %s", rule)

		query := url.Values{"q": {"astrolabe"}}
		before := captureBothTiers(t, handler, "bob", query)
		if before.full.total == 0 || before.keystroke.total == 0 {
			t.Fatalf("baseline found no rows: full=%+v keystroke=%+v", before.full, before.keystroke)
		}

		priv := seedFiveKinds(t, handler, database, "PRIV", privHost.Key,
			"Privproj astrolabe astrolabe astrolabe entry", false)
		settleHiddenRowsRig(t, database, deps, embedder)

		afterAdd := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after adding rows in a private project bob is not in", before, afterAdd)

		editCommentAndDeleteMessage(t, handler, priv.commentID, priv.messageID,
			"Privproj astrolabe astrolabe revised comment")
		settleHiddenRowsRig(t, database, deps, embedder)

		afterMutate := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after editing and deleting rows in a private project bob is not in", before, afterMutate)
	})

	// Broadening fixture shared by the real check and the search_term_stats negative control:
	// an 8-word keystroke query (> searchBroadenWords) whose AND matches nothing. Readable rows
	// give every word in positions 1..7 count 1, so ties go to query order and broadening chooses
	// positions 1..5 (chronometer, alidade, quadrant, astrolabe, sextant), returning only the ask
	// (total 1). Adding hidden rows holding "chronometer" — one of each of the five kinds — would
	// push "chronometer" past count 1 if even a single hidden row were counted, causing broadening
	// to pick "mooring" instead and pull in the readable comment (total 2).
	const broadenQuery = "chronometer alidade quadrant astrolabe sextant mooring harbour zzzabsent"

	runBroadeningScenario := func(t *testing.T, opts testServerOptions, refreshStats bool) (before, afterAdd, afterMutate hiddenTierSnapshot) {
		t.Helper()
		handler, database, _ := newTestServer(t, opts)
		host := createInteractionIssue(t, handler, "BRDN", "Instrument notes", "")
		ask := createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?")
		searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear.")
		hiddenHost := createIssueInExistingProject(t, handler, "BRDN", "Neutral thread", "")
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}

		query := url.Values{"q": {broadenQuery}, "keywords_only": {"true"}}
		beforeResp := runSearchForLogin(t, handler, "bob", query)
		before = snapshotFromResponse(t, "broadening baseline", beforeResp)
		if !before.broadened || before.total != 1 || len(before.hits) != 1 || before.hits[0].kind != "ask" || before.hits[0].id != ask {
			t.Fatalf("broadening baseline = %+v, want only ask %s (broadened)", before, ask)
		}

		hidden := seedFiveKinds(t, handler, database, "BRDN", hiddenHost.Key,
			"Chronometer private calibration note", true)
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}

		afterAdd = snapshotFromResponse(t, "broadening after adding hidden rows",
			runSearchForLogin(t, handler, "bob", query))

		editCommentAndDeleteMessage(t, handler, hidden.commentID, hidden.messageID,
			"Chronometer revised private calibration note")
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}

		afterMutate = snapshotFromResponse(t, "broadening after editing and deleting hidden rows",
			runSearchForLogin(t, handler, "bob", query))
		return before, afterAdd, afterMutate
	}

	t.Run("broadening ignores hidden rows", func(t *testing.T) {
		t.Parallel()
		before, afterAdd, afterMutate := runBroadeningScenario(t, testServerOptions{}, false)
		requireSameSnapshot(t, "broadening after adding author-private rows of all five kinds", before, afterAdd)
		requireSameSnapshot(t, "broadening after editing and deleting author-private rows", before, afterMutate)

		// Also check another project does not affect a one-project broadened search.
		handler, database, _ := newTestServer(t, testServerOptions{})
		host := createInteractionIssue(t, handler, "BRDN", "Instrument notes", "")
		ask := createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?")
		searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear.")
		drainSearchItems(t, database)

		scopedQuery := url.Values{"q": {broadenQuery}, "project": {"BRDN"}, "keywords_only": {"true"}}
		scopedBefore := snapshotFromResponse(t, "one-project broadening baseline",
			runSearchForLogin(t, handler, "bob", scopedQuery))
		if !scopedBefore.broadened || scopedBefore.total != 1 || scopedBefore.hits[0].id != ask {
			t.Fatalf("one-project broadening baseline = %+v, want only ask %s (broadened)", scopedBefore, ask)
		}

		otherHost := createInteractionIssue(t, handler, "OTHR", "Chronometer other project issue", "")
		other := seedFiveKinds(t, handler, database, "OTHR", otherHost.Key, "Chronometer other project note", false)
		drainSearchItems(t, database)

		scopedAfterAdd := snapshotFromResponse(t, "one-project broadening after other-project rows",
			runSearchForLogin(t, handler, "bob", scopedQuery))
		requireSameSnapshot(t, "one-project broadening after adding other-project rows", scopedBefore, scopedAfterAdd)

		editCommentAndDeleteMessage(t, handler, other.commentID, other.messageID, "Chronometer other project revised note")
		drainSearchItems(t, database)

		scopedAfterMutate := snapshotFromResponse(t, "one-project broadening after mutating other-project rows",
			runSearchForLogin(t, handler, "bob", scopedQuery))
		requireSameSnapshot(t, "one-project broadening after editing and deleting other-project rows", scopedBefore, scopedAfterMutate)
	})

	t.Run("control: search_term_stats leaks hidden rows into broadening", func(t *testing.T) {
		t.Parallel()
		before, afterAdd, _ := runBroadeningScenario(t, testServerOptions{
			rarestWordsQuery: oldSearchTermStatsRarestWords,
		}, true)
		if snapshotsEqual(before, afterAdd) {
			t.Fatalf("negative control unexpectedly passed: reading search_term_stats should have changed bob's broadened results after hidden rows were added (got %+v)", afterAdd)
		}
		if afterAdd.total <= before.total {
			t.Fatalf("negative control: expected search_term_stats to pull in the mooring/harbour comment (total > %d), got %+v", before.total, afterAdd)
		}
	})

	for _, class := range []hiddenStepsClass{hiddenInAPrivateProject, hiddenAuthorOnly} {
		t.Run(class.name, func(t *testing.T) {
			t.Parallel()
			runHiddenRowSteps(t, class)
		})
	}
}
