package docs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type readinessWire struct {
	Node      map[string]any    `json:"node"`
	Ask       *model.TextAsk    `json:"ask"`
	Document  string            `json:"document"`
	Admission map[string]string `json:"admission"`
}

var readinessDocumentVersion = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func blockReadinessOf(service *Service, artifactID, blockID string, query url.Values) (readinessWire, error) {
	var creatable *string
	if query.Has("schema_creatable") {
		creatable = new(query.Get("schema_creatable"))
	}
	answer, err := service.BlockReadiness(context.Background(), PersonCaller("alice"), artifactID, blockID, query.Get("schema_version"), creatable)
	if err != nil {
		return readinessWire{}, err
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		return readinessWire{}, err
	}
	var wire readinessWire
	err = json.Unmarshal(encoded, &wire)
	return wire, err
}

func readBlockReadiness(t *testing.T, service *Service, artifactID, blockID string, query url.Values) readinessWire {
	t.Helper()
	wire, err := blockReadinessOf(service, artifactID, blockID, query)
	if err != nil {
		t.Fatalf("read readiness of %s: %v", blockID, err)
	}
	if !readinessDocumentVersion.MatchString(wire.Document) {
		t.Fatalf("document = %q, want the authoritative tree's SHA-256", wire.Document)
	}
	return wire
}

func currentReadiness(t *testing.T, service *Service, artifactID, blockID string) readinessWire {
	t.Helper()
	return readBlockReadiness(t, service, artifactID, blockID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
}

func requireAdmission(t *testing.T, wire readinessWire, state, code, otherwise string) {
	t.Helper()
	want := map[string]string{"state": state}
	if code != "" {
		want["code"] = code
	}
	if otherwise != "" {
		want["otherwise"] = otherwise
	}
	if !maps.Equal(wire.Admission, want) {
		t.Fatalf("admission = %v, want exactly %v", wire.Admission, want)
	}
}

func readinessAttrs(wire readinessWire) map[string]any {
	attrs, _ := wire.Node["attrs"].(map[string]any)
	return attrs
}

func TestBlockReadinessKeepsTheLiveNodeAndServedAskTogether(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	answer := currentReadiness(t, service, artifactID, "ship")
	attrs := readinessAttrs(answer)
	if answer.Node["type"] != "ask" || attrs["blockId"] != "ship" || attrs["multiple"] != false || attrs["urgency"] != "med" {
		t.Fatalf("node = %#v, want ship's authoritative ProseMirror node", answer.Node)
	}
	if _, flagged := attrs["invalid"]; flagged {
		t.Fatalf("well-formed block carries invalid %v", attrs["invalid"])
	}
	if answer.Ask == nil || answer.Ask.BlockID != "ship" || answer.Ask.State != "open" {
		t.Fatalf("readiness ask = %+v, want the selected block's open ask", answer.Ask)
	}
	requireAdmission(t, answer, "writable", "", "")
	if repeated := currentReadiness(t, service, artifactID, "ship"); repeated.Document != answer.Document {
		t.Fatalf("unchanged document answered %q then %q", answer.Document, repeated.Document)
	}
}

func TestBlockReadinessPreservesSettlementInvalidAndItsReason(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	before := currentReadiness(t, service, artifactID, "ship")
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Defer: Wait a week\n")))
	settleCurrentGeneration(t, service, artifactID)
	answer := currentReadiness(t, service, artifactID, "ship")
	const reason = `ask block "ship", asking "Should we ship?", holds a second bullet list where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last`
	if got := readinessAttrs(answer)["invalid"]; got != reason || answer.Ask == nil || answer.Ask.State != "open" {
		t.Fatalf("invalid=%v ask=%+v, want the settlement's reason and the existing open ask", got, answer.Ask)
	}
	if answer.Document == before.Document {
		t.Fatalf("document stayed %q across the settlement's change", answer.Document)
	}
	requireAdmission(t, answer, "writable", "", "")
	text, err := service.TextWithAsks(context.Background(), artifactID, false)
	if err != nil || strings.Contains(text.Markdown, "invalid=") {
		t.Fatalf("text=%q err=%v, want text to keep its stripped contract", text.Markdown, err)
	}
}

func TestBlockReadinessPreservesEmptyQuestionsAndOptions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, reason string
		edit         func(*pmdoc.Node) *pmdoc.Node
		held         func(t *testing.T, node map[string]any)
	}{{
		name: "empty question", reason: `ask block "ship" has an empty question`,
		edit: func(tree *pmdoc.Node) *pmdoc.Node {
			firstAsk(tree).Children[0].Children = nil
			return tree
		},
		held: func(t *testing.T, node map[string]any) {
			question := node["content"].([]any)[0].(map[string]any)
			if question["type"] != "paragraph" || question["content"] != nil {
				t.Fatalf("question = %#v, want its empty paragraph", question)
			}
		},
	}, {
		name: "blank option", reason: `ask block "ship" has an option without a label`,
		edit: func(tree *pmdoc.Node) *pmdoc.Node {
			firstAsk(tree).Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": Release it"}}
			return tree
		},
		held: func(t *testing.T, node map[string]any) {
			item := node["content"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
			text := item["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
			if text != ": Release it" {
				t.Fatalf("blank option text = %v, want it as the live tree holds it", text)
			}
		},
	}} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ship")
			editLiveTree(t, service, artifactID, test.edit)
			settleCurrentGeneration(t, service, artifactID)
			answer := currentReadiness(t, service, artifactID, "ship")
			if got := readinessAttrs(answer)["invalid"]; got != test.reason {
				t.Fatalf("node invalid=%v, want %q", got, test.reason)
			}
			test.held(t, answer.Node)
		})
	}
}

func TestBlockReadinessDocumentVersionMovesWithAServerOwnedAttribute(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	before := currentReadiness(t, service, artifactID, "ship")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.AskOf(firstAsk(tree)).SetInvalid("This block reads malformed")
		return tree
	})
	after := currentReadiness(t, service, artifactID, "ship")
	if before.Document == after.Document {
		t.Fatalf("server-owned invalid changed but the document stayed %q", after.Document)
	}
	if got := readinessAttrs(after)["invalid"]; got != "This block reads malformed" {
		t.Fatalf("invalid = %v, want the live tree's value", got)
	}
}

func TestBlockReadinessRefusesAnUnknownBlock(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	if _, err := blockReadinessOf(service, artifactID, "missing", page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("unknown block = %v, want ErrTargetNotFound", err)
	}
}

// Comparing before retirement keeps the socket itself as the oracle for otherwise, without
// changing its refusal of a retired document.
func TestBlockReadinessAgreesWithSocketAdmission(t *testing.T) {
	// Not parallel: newAdmissionServer stages a block in pmdoc's schema manifest for the process.
	v, r := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	for _, test := range []struct {
		name     string
		query    url.Values
		future   bool
		closed   bool
		oldFleet bool
		writable bool
	}{
		{name: "admitted", query: page(v+1, r), writable: true},
		{name: "a page from before the manifest", query: page(v+1, -1), writable: true},
		{name: "an empty creatable", query: url.Values{"schema_version": {"999"}, "schema_creatable": {""}}},
		{name: "a page presenting no number", query: url.Values{"schema_version": {"two"}}},
		{name: "a process that predates the fleet columns", query: page(v+1, r), oldFleet: true},
		{name: "a document holding what the page cannot represent", query: page(v, r), future: true},
		{name: "a closed issue", query: page(v+1, r), closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID, server := newAdmissionServer(t, test.future)
			_, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
			if err != nil || len(blocks) == 0 {
				t.Fatalf("read the document's blocks: %v %v", blocks, err)
			}
			if test.closed {
				writeIssueClosed(t, service.store, "DOC-1", true)
			}
			if test.oldFleet {
				fleetProcess(t, service, 0, 0, 0)
			}
			answer := readBlockReadiness(t, service, artifactID, blocks[0].ID, test.query)
			connection := mustDialPage(t, server.URL, artifactID, test.query)
			authenticated := tokenWritable(t, connection, artifactID, test.query.Get("schema_version"))
			socket := probeWritable(t, connection, artifactID)
			_ = connection.Close()
			if socket != test.writable || authenticated != test.writable {
				t.Fatalf("socket=%t token=%t, want %t", socket, authenticated, test.writable)
			}
			want := "read_only"
			if test.writable {
				want = "writable"
			}
			requireAdmission(t, answer, want, "", "")
			retireCommitted(t, service.store, artifactID)
			retired := readBlockReadiness(t, service, artifactID, blocks[0].ID, test.query)
			requireAdmission(t, retired, "refused", "DOCUMENT_RETIRED", want)
		})
	}
}

func TestBlockReadinessDoesNotOfferWritesToReadOnlyPerson(t *testing.T) {
	service, artifactID, _ := newAdmissionServer(t, false)
	_, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("read the document's blocks: %v %v", blocks, err)
	}
	query := page(pmdoc.SchemaVersion()+1, pmdoc.SchemaCreatable())
	caller := PersonCaller("alice")
	for _, want := range []string{"writable", "read_only"} {
		caller.ReadOnly = want == "read_only"
		got, err := service.BlockReadiness(context.Background(), caller, artifactID, blocks[0].ID, query.Get("schema_version"), new(query.Get("schema_creatable")))
		if err != nil {
			t.Fatal(err)
		}
		if string(got.Admission.State) != want {
			t.Fatalf("read-only caller %t: readiness = %q, want %q", caller.ReadOnly, got.Admission.State, want)
		}
	}
}

func TestBlockReadinessAnswersARetiredDocumentAsTheSocketsRefusal(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	retireCommitted(t, service.store, artifactID)
	answer := currentReadiness(t, service, artifactID, "ship")
	if answer.Node["type"] != "ask" {
		t.Fatalf("retired node = %#v, want the ask still served", answer.Node)
	}
	requireAdmission(t, answer, "refused", "DOCUMENT_RETIRED", "writable")
	server := newTestServer(t, service)
	connection, response, err := dialPage(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
	if connection != nil {
		_ = connection.Close()
	}
	if err == nil || response == nil {
		t.Fatalf("retired socket: response=%v err=%v, want a refusal", response, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusConflict || !strings.Contains(string(body), "DOCUMENT_RETIRED") {
		t.Fatalf("retired socket = %d %q (%v), want 409 DOCUMENT_RETIRED", response.StatusCode, body, err)
	}
}

// The projection reads a cold document as the text read does and leaves nothing behind: no room,
// no preload for a socket's load, no socket admission. A writable answer grants nothing, so a
// socket opened after the fleet changes is decided afresh.
func TestBlockReadinessCreatesNoRoomPreloadOrGrant(t *testing.T) {
	t.Parallel()
	writer, artifactID := seedIndexedShipAsk(t, "ship")
	service := newTestServiceOn(t, writer.store)
	requireAdmission(t, currentReadiness(t, service, artifactID, "ship"), "writable", "", "")
	if rooms := service.srv.Rooms(); len(rooms) != 0 {
		t.Fatalf("readiness opened rooms %v", rooms)
	}
	service.preloads.Range(func(room, _ any) bool {
		t.Errorf("readiness offered a preload for %v", room)
		return true
	})
	service.schemaAdmissions.mu.Lock()
	admissions := len(service.schemaAdmissions.sockets)
	service.schemaAdmissions.mu.Unlock()
	if admissions != 0 {
		t.Fatalf("readiness recorded %d socket admissions", admissions)
	}
	fleetProcess(t, service, 0, 0, 0)
	server := newTestServer(t, service)
	query := page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
	if socket, authenticated := admission(t, server.URL, artifactID, query, query.Get("schema_version")); socket || authenticated {
		t.Fatalf("a later socket took the earlier readiness as a grant: socket=%t token=%t", socket, authenticated)
	}
}

// The projection reads a cold document as the text read does: the first read of a stored state
// folds its history once into the read cache and loads it no other way, and a press after it
// decodes nothing, where a socket's admission loads the history every time it opens.
func TestBlockReadinessOfAColdDocumentReadsTheCachedRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persistence := &historyDecodeCountingStore{VersionedStore: NewPgVersioned(database)}
	artifactID := createDocument(t, database, "before")
	service := newReadCacheService(t, database, persistence)
	seedServiceText(t, service, artifactID, ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
	persistence.folds.Store(0)
	persistence.loads.Store(0)
	first := currentReadiness(t, service, artifactID, "ship")
	if folds, loads := persistence.folds.Load(), persistence.loads.Load(); folds != 1 || loads != 0 {
		t.Fatalf("the first readiness folded the history %d times and loaded it %d times, want one fold", folds, loads)
	}
	second := currentReadiness(t, service, artifactID, "ship")
	if folds, loads := persistence.folds.Load(), persistence.loads.Load(); folds != 1 || loads != 0 {
		t.Fatalf("a second readiness folded %d and loaded %d in all, want the first one's fold alone", folds, loads)
	}
	if second.Document != first.Document || second.Ask == nil || second.Ask.State != "open" {
		t.Fatalf("second readiness = %+v, want the first's document and the open ask", second)
	}
}

// A document the socket refuses for what it holds - outside the schema, or holding an element this
// build does not know - has no node to answer, so the projection fails as the text read does and
// answers no admission.
func TestBlockReadinessOfADocumentTheSocketRefusesForItsContentIsAnError(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		inject func(*Service, string) error
		want   error
	}{
		{name: "outside the schema", inject: func(service *Service, artifactID string) error {
			return service.InjectSchemaInvalidForTest(context.Background(), artifactID)
		}, want: ErrDocOutsideSchema},
		{name: "newer content", inject: func(service *Service, artifactID string) error {
			return service.InjectUnknownElementForTest(context.Background(), artifactID)
		}, want: ErrDocNewerContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ship")
			if err := test.inject(service, artifactID); err != nil {
				t.Fatalf("inject: %v", err)
			}
			if answer, err := blockReadinessOf(service, artifactID, "ship", page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())); !errors.Is(err, test.want) {
				t.Fatalf("readiness = %+v, %v, want %v", answer, err, test.want)
			}
		})
	}
}
