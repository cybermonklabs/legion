//go:build !race && testhooks

package plain_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//nolint:paralleltest // the document holds about a million CRDT items.
func TestAnIssueClosesBesideNewBlocksAtTheItemLimit(t *testing.T) {
	closeBesideAFullDocument(t, "Typed first.\n\n"+itemLimitQuestion, false)
}

//nolint:paralleltest // the document holds about a million CRDT items.
func TestAnIssueClosesBesideADocumentAtTheItemLimit(t *testing.T) {
	closeBesideAFullDocument(t, itemLimitQuestion, true)
}

func closeBesideAFullDocument(t *testing.T, typed string, settled bool) {
	t.Helper()
	routes := []struct {
		method string
		path   func(key string) string
		body   func(status string) map[string]string
	}{
		{http.MethodPut, apitest.IssueStatePath, func(status string) map[string]string { return map[string]string{"state": status} }},
		{http.MethodPatch, func(key string) string { return "/api/v1/issues/" + key }, func(status string) map[string]string { return map[string]string{"status": status} }},
	}
	pauses := &closePauseClock{Clock: clock.Real()}
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour, func(input *api.DepsInput) { input.Clock = pauses })
	issue := apitest.CreateInteractionIssue(t, handler, "FULL", "Close beside a full document", "Context\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes\n").ID
	settle := func() {
		t.Helper()
		if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
			t.Fatal(err)
		}
		if err := documents.Evict(t.Context(), notes); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	typeWithoutBlockIDs(t, database, notes, typed)
	if settled {
		settle()
	}
	full := fillToItemLimit(t, database, notes)
	question := func() string {
		t.Helper()
		return apitest.FindBlockAsk(t, handler, issue.Key, notes, "full-question")
	}
	reads := func(when, text, state string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes+"/text", nil, "alice")
		apitest.RequireTaken(t, "read the document "+when, response, http.StatusOK)
		read := apitest.DecodeBody[struct {
			Markdown string `json:"markdown"`
			Asks     []struct {
				BlockID string `json:"block_id"`
				State   string `json:"state"`
			} `json:"asks"`
		}](t, response)
		if read.Markdown != text {
			t.Errorf("the document reads %q %s, want %q", read.Markdown, when, text)
		}
		if state != "" && (len(read.Asks) != 1 || read.Asks[0].BlockID != "full-question" || read.Asks[0].State != state) {
			t.Errorf("the document's asks are %+v %s, want its question %s", read.Asks, when, state)
		}
	}
	asked := question()
	if (asked != "") != settled {
		t.Fatalf("before the close the question has the ask %q, want one: %t", asked, settled)
	}
	closed, reopened := "", ""
	if settled {
		closed, reopened = "resolved", "open"
	}

	for _, route := range routes {
		move := func(status string) {
			t.Helper()
			apitest.RequireTaken(t, route.method+" moves the issue to "+status, apitest.DispatchRequest(t, pauses.during(handler), route.method, route.path(issue.Key), route.body(status), "alice"), http.StatusOK)
		}
		move("done")
		if paused := pauses.count.Swap(0); paused != 0 {
			t.Errorf("the close with %s paused %d times to try the full document again, want no pause: no room comes from waiting", route.method, paused)
		}
		if err := documents.Evict(t.Context(), notes); err != nil {
			t.Fatal(err)
		}
		if count := storedItems(t, database, notes); count != full {
			t.Errorf("the close with %s left the document %d items, want the %d it held", route.method, count, full)
		}
		if owes := apitest.DocumentOwesSettlement(t, database, notes); owes == settled {
			t.Errorf("after the close with %s the document owes a settlement: %t, want %t", route.method, owes, !settled)
		}
		if settled {
			testserver.RequireWithdrawn(t, handler, issue.Key, asked, model.Actor{Kind: "user", ID: "alice", Proven: true})
		}
		reads("after the close with "+route.method, "Notes\n\n"+typed, closed)
		move("todo")
		reads("after the reopen with "+route.method, "Notes\n\n"+typed, reopened)
	}

	apitest.RequireTaken(t, "edit the full document", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "replace", "find": "Notes", "with": "Edited"}},
	}), http.StatusOK)
	settle()
	if apitest.DocumentOwesSettlement(t, database, notes) {
		t.Error("the document still owes a settlement after an edit rebuilt its history")
	}
	if now := question(); now == "" || settled && now != asked {
		t.Errorf("once the document has room its question has the ask %q, want one, and the one before the close, %q, where there was one", now, asked)
	}
	reads("once it has room again", "Edited\n\n"+typed, "open")
}

//nolint:paralleltest // the document holds about a million CRDT items.
func TestACloseBesideAFullVerificationReadsTheWordsOfItsChecks(t *testing.T) {
	closeBesideAFullVerification(t, ":::check{#edited "+apitest.CiCheckOrdinary+"}\nThe server refuses a request without a key.\n:::\n\n"+
		apitest.CiCheckBlock("kept", apitest.CiCheckOrdinary), `at the head\.`, false)
}

//nolint:paralleltest // the document holds about a million CRDT items.
func TestACloseBesideAFullVerificationTakesOtherBranches(t *testing.T) {
	closeBesideAFullVerification(t, fullVerificationChecks(apitest.CiCheckOrdinary+` branches="legion/work"`), "", true)
}

func fullVerificationChecks(attributes string) string {
	return apitest.CiCheckBlock("edited", attributes) + "\n" + apitest.CiCheckBlock("kept", attributes)
}

func closeBesideAFullVerification(t *testing.T, edited, respelled string, closes bool) {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.Settle = time.Hour
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	documents := deps.Docs.(*docs.Service)
	rig := &testserver.AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served}
	issue := rig.Issue(t, "Close beside a full Verification", fullVerificationChecks(apitest.CiCheckOrdinary))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseRepo, 31, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, database, apitest.CloseRepo, 31)
	apitest.SettleIssue(t, documents, issue)
	if respelled != "" {
		apitest.RespellText(t, database, apitest.ReadResults(t, handler, issue).VerificationArtifactID, 1, "at the head.", respelled)
	}
	rig.Record(t, issue, "edited", "tester", "pass", apitest.HeadCommit)
	rig.Record(t, issue, "kept", "tester", "pass", apitest.HeadCommit)
	read := apitest.ReadResults(t, handler, issue)
	for _, check := range []string{"edited", "kept"} {
		if stands := apitest.CheckOf(t, read, check).PassStands; stands.Answer != "yes" {
			t.Fatalf("before the edit the check %s stands as %+v, want a pass", check, stands)
		}
	}
	if err := documents.Evict(t.Context(), read.VerificationArtifactID); err != nil {
		t.Fatal(err)
	}
	writeStoredBlocks(t, database, read.VerificationArtifactID, func(*pmdoc.Node) []*pmdoc.Node {
		typed := parseTyped(t, edited+"\nTyped last.\n")
		typed[2].Attrs.BlockID = pmdoc.Attr[string]{}
		return typed
	})
	full := fillToItemLimit(t, database, read.VerificationArtifactID)

	for _, route := range []struct {
		method, path string
		body         func() map[string]any
	}{
		{http.MethodPut, apitest.IssueStatePath(issue), func() map[string]any { return map[string]any{"state": "done"} }},
		{http.MethodPatch, "/api/v1/issues/" + issue, func() map[string]any { return map[string]any{"status": "done"} }},
		{http.MethodPost, "/api/v2/issues/" + issue + "/close", func() map[string]any {
			return map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, database, issue).LastSeq}
		}},
	} {
		response := apitest.DispatchRequest(t, handler, route.method, route.path, route.body(), "alice")
		if !closes {
			if text := response.Body.String(); response.Code != http.StatusConflict || !strings.Contains(text, "edited (") || strings.Contains(text, "kept (") {
				t.Errorf("%s %s = %d %s, want a refusal for the edited check alone", route.method, route.path, response.Code, text)
			}
			continue
		}
		if response.Code != http.StatusOK {
			t.Errorf("%s %s = %d %s, want the issue closed", route.method, route.path, response.Code, response.Body)
			continue
		}
		apitest.SetIssueStatus(t, handler, issue, "todo")
	}
	if count := storedItems(t, database, read.VerificationArtifactID); count != full {
		t.Errorf("the closes left the Verification %d items, want the %d it held", count, full)
	}
}

const itemLimitQuestion = ":::ask{#full-question urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nTyped last.\n"

type closePauseKey struct{}

type closePauseClock struct {
	clock.Clock
	count atomic.Int64
}

func (c *closePauseClock) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx.Value(closePauseKey{}) != nil {
		c.count.Add(1)
	}
	return c.Clock.Sleep(ctx, delay)
}

func (c *closePauseClock) during(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), closePauseKey{}, true)))
	})
}

func typeWithoutBlockIDs(t *testing.T, database *store.Store, document, markdown string) {
	t.Helper()
	typed := parseTyped(t, markdown)
	for _, block := range typed {
		if block.ID() != "full-question" {
			block.Attrs.BlockID = pmdoc.Attr[string]{}
		}
	}
	writeStoredBlocks(t, database, document, func(stored *pmdoc.Node) []*pmdoc.Node { return append(stored.Children, typed...) })
}

func parseTyped(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return typed.Children
}

func writeStoredBlocks(t *testing.T, database *store.Store, document string, blocks func(stored *pmdoc.Node) []*pmdoc.Node) {
	t.Helper()
	if err := docs.AppendStoredChangeForTest(t.Context(), database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		tree.Children = blocks(tree)
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatal(err)
	}
}

func storedItems(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	loaded, err := docs.NewPgVersioned(database).LoadDocument(t.Context(), document)
	if err != nil {
		t.Fatalf("load the document: %v", err)
	}
	return loaded.Doc.StructCount()
}

func fillToItemLimit(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	full := docs.MaxUpdateItems()
	fill := full - storedItems(t, database, document)
	persisted := docs.NewPgVersioned(database)
	loaded, err := persisted.Load(t.Context(), document)
	if err != nil {
		t.Fatalf("load the stored document before filling it: %v", err)
	}
	writer := crdt.New()
	if err := crdt.ApplyUpdateV1(writer, loaded.Update, nil); err != nil {
		t.Fatalf("decode the document before filling it: %v", err)
	}
	update, reused, err := sharedCloseFiller.updateFor(writer, loaded.Update, fill)
	if err != nil {
		t.Fatal(err)
	}
	version, err := persisted.AppendUpdate(t.Context(), document, update)
	if err != nil {
		t.Fatalf("append the filler update: %v", err)
	}
	if reused > 0 {
		var agrees bool
		err = database.Pool.QueryRow(t.Context(), `
			select update = $3 from doc_updates where artifact_id = $1 and version = $2
		`, document, int64(version), update).Scan(&agrees)
		if err != nil || !agrees {
			t.Fatalf("the stored filler differs from the checked update: %v", err)
		}
		t.Logf("the stored update reused %d items from the live filler and wrote %d additional items", reused, fill-reused)
	} else {
		t.Logf("the live filler wrote %d items", fill)
	}
	if folded, err := persisted.Compact(t.Context(), document, 1); err != nil || folded == 0 {
		t.Fatalf("fold the stored history into one update: %d updates folded, error %v", folded, err)
	}
	if count := storedItems(t, database, document); count != full {
		t.Fatalf("the stored document holds %d items, want %d", count, full)
	}
	return full
}

type checkedCloseFiller struct {
	items []byte
	ends  []int
}

type closeFillerReference struct {
	mu    sync.Mutex
	count int
	prove func() (checkedCloseFiller, error)
}

var sharedCloseFiller closeFillerReference

const closeFillerRoot = "item-limit-filler"

func checkCloseFiller(update, deletes []byte, first, count int, client crdt.ClientID) (checkedCloseFiller, error) {
	encoded := encoding.NewEncoder()
	writeFillerHeader(encoded, count, client)
	if !bytes.HasPrefix(update, encoded.Bytes()) {
		return checkedCloseFiller{}, fmt.Errorf("the shared filler header differs from the live %d-item transaction", count)
	}
	body := update[len(encoded.Bytes()):]
	key := append(make([]byte, 0, 32), "stored"...)
	ends := make([]int, count+1)
	for item := range count {
		const namedParentWithKeyAndAny, namedRoot = 0x28, 1
		encoded.Reset()
		encoded.WriteUint8(namedParentWithKeyAndAny)
		encoded.WriteUint8(namedRoot)
		encoded.WriteVarString(closeFillerRoot)
		encoded.WriteVarBytes(strconv.AppendInt(key, int64(first+item), 10))
		encoded.WriteVarUint(1)
		encoded.WriteAny(true)
		if (first == 0 && item == count/2) || !bytes.HasPrefix(body[ends[item]:], encoded.Bytes()) {
			return checkedCloseFiller{}, fmt.Errorf("the shared filler item %d differs from the live %d-item transaction", first+item, count)
		}
		ends[item+1] = ends[item] + len(encoded.Bytes())
	}
	items := body[:ends[count]]
	if !bytes.Equal(body[len(items):], deletes) {
		return checkedCloseFiller{}, fmt.Errorf("the shared filler delete set differs from the live %d-item transaction", count)
	}
	return checkedCloseFiller{items: items, ends: ends}, nil
}

func writeFillerHeader(enc *encoding.Encoder, items int, client crdt.ClientID) {
	enc.WriteVarUint(1)
	enc.WriteVarUint(uint64(items))
	enc.WriteVarUint(uint64(client))
	enc.WriteVarUint(0)
}

func (r *closeFillerReference) updateFor(doc *crdt.Doc, stored []byte, items int) ([]byte, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	before := doc.StateVector()
	client := doc.ClientID()
	if items <= 0 {
		return nil, 0, fmt.Errorf("the document cannot take the checked %d-item filler", items)
	}
	delta := crdt.EncodeStateAsUpdateV1(doc, before)
	canReuse := before.Clock(client) == 0 && !bytes.Contains(stored, []byte(closeFillerRoot)) &&
		len(delta) != 0 && delta[0] == 0
	if !canReuse || r.prove == nil {
		doc.Transact(func(tx *crdt.Transaction) { docs.FillItemsForTest(tx, "stored", items) })
		update := crdt.EncodeStateAsUpdateV1(doc, before)
		if canReuse {
			r.count = items
			r.prove = sync.OnceValues(func() (checkedCloseFiller, error) {
				return checkCloseFiller(update, delta[1:], 0, items, client)
			})
		}
		return update, 0, nil
	}
	deletes := delta[1:]
	filler, err := r.prove()
	if err != nil {
		return nil, 0, err
	}

	reused := min(items, r.count)
	var tail []byte
	if reused < items {
		doc.Transact(func(tx *crdt.Transaction) {
			filler := tx.GetMap(closeFillerRoot)
			for item := reused; item < items; item++ {
				filler.Set(tx, "stored"+strconv.Itoa(item), true)
			}
		})
		checkedTail, err := checkCloseFiller(crdt.EncodeStateAsUpdateV1(doc, before), deletes, reused, items-reused, client)
		if err != nil {
			return nil, 0, err
		}
		tail = checkedTail.items
	}

	header := encoding.NewEncoder()
	writeFillerHeader(header, items, client)
	update := bytes.Join([][]byte{header.Bytes(), filler.items[:filler.ends[reused]], tail, deletes}, nil)
	return update, reused, nil
}
