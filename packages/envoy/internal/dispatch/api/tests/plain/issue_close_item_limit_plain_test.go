//go:build !race && testhooks

package plain_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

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
	profilePlainClose(t)
	tracePlainCloseDecodes(t)
	phaseDone := startPlainClosePhases(t)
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
	phaseDone("server_and_document")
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
	phaseDone("type_and_settle")
	full := fillToItemLimit(t, database, notes)
	phaseDone("fill_window")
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
	phaseDone("question_before")

	for _, route := range routes {
		move := func(status string) {
			t.Helper()
			apitest.RequireTaken(t, route.method+" moves the issue to "+status, apitest.DispatchRequest(t, pauses.during(handler), route.method, route.path(issue.Key), route.body(status), "alice"), http.StatusOK)
		}
		move("done")
		phaseDone(route.method + "_close")
		if paused := pauses.count.Swap(0); paused != 0 {
			t.Errorf("the close with %s paused %d times to try the full document again, want no pause: no room comes from waiting", route.method, paused)
		}
		if err := documents.Evict(t.Context(), notes); err != nil {
			t.Fatal(err)
		}
		if count := storedItems(t, database, notes); count != full {
			t.Errorf("the close with %s left the document %d items, want the %d it held", route.method, count, full)
		}
		phaseDone(route.method + "_evict_and_count")
		if owes := apitest.DocumentOwesSettlement(t, database, notes); owes == settled {
			t.Errorf("after the close with %s the document owes a settlement: %t, want %t", route.method, owes, !settled)
		}
		if settled {
			testserver.RequireWithdrawn(t, handler, issue.Key, asked, model.Actor{Kind: "user", ID: "alice", Proven: true})
		}
		reads("after the close with "+route.method, "Notes\n\n"+typed, closed)
		phaseDone(route.method + "_closed_checks")
		move("todo")
		phaseDone(route.method + "_reopen")
		reads("after the reopen with "+route.method, "Notes\n\n"+typed, reopened)
		phaseDone(route.method + "_reopened_checks")
	}

	apitest.RequireTaken(t, "edit the full document", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "replace", "find": "Notes", "with": "Edited"}},
	}), http.StatusOK)
	phaseDone("edit_full")
	settle()
	if apitest.DocumentOwesSettlement(t, database, notes) {
		t.Error("the document still owes a settlement after an edit rebuilt its history")
	}
	if now := question(); now == "" || settled && now != asked {
		t.Errorf("once the document has room its question has the ask %q, want one, and the one before the close, %q, where there was one", now, asked)
	}
	reads("once it has room again", "Edited\n\n"+typed, "open")
	phaseDone("settle_and_read_after_edit")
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
	profilePlainClose(t)
	tracePlainCloseDecodes(t)
	phaseDone := startPlainClosePhases(t)
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.Settle = time.Hour
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	documents := deps.Docs.(*docs.Service)
	rig := &testserver.AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served}
	issue := rig.Issue(t, "Close beside a full Verification", fullVerificationChecks(apitest.CiCheckOrdinary))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseRepo, 31, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, database, apitest.CloseRepo, 31)
	apitest.SettleIssue(t, documents, issue)
	phaseDone("server_and_verification")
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
	phaseDone("before_edit_checks")
	writeStoredBlocks(t, database, read.VerificationArtifactID, func(*pmdoc.Node) []*pmdoc.Node {
		typed := parseTyped(t, edited+"\nTyped last.\n")
		typed[2].Attrs.BlockID = pmdoc.Attr[string]{}
		return typed
	})
	phaseDone("type_checks")
	full := fillToItemLimit(t, database, read.VerificationArtifactID)
	phaseDone("fill_window")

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
		phaseDone(route.method + "_close")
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
		phaseDone(route.method + "_reopen")
	}
	if count := storedItems(t, database, read.VerificationArtifactID); count != full {
		t.Errorf("the closes left the Verification %d items, want the %d it held", count, full)
	}
	phaseDone("last_count")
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
	phaseDone := startPlainClosePhases(t)
	full := docs.MaxUpdateItems()
	fill := full - storedItems(t, database, document)
	phaseDone("limit_count_before")
	if err := docs.AppendStoredChangeForTest(t.Context(), database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		docs.FillItemsForTest(transaction, "stored", fill)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	phaseDone("limit_fill")
	if folded, err := docs.NewPgVersioned(database).Compact(t.Context(), document, 1); err != nil || folded == 0 {
		t.Fatalf("fold the stored history into one update: %d updates folded, error %v", folded, err)
	}
	phaseDone("limit_compact")
	if count := storedItems(t, database, document); count != full {
		t.Fatalf("the stored document holds %d items, want %d", count, full)
	}
	phaseDone("limit_count_after")
	return full
}

func startPlainClosePhases(t *testing.T) func(string) {
	start := time.Now()
	samples := []metrics.Sample{
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/gc/heap/allocs:bytes"},
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/scan/heap:bytes"},
		{Name: "/cpu/classes/gc/mark/assist:cpu-seconds"},
		{Name: "/cpu/classes/gc/mark/dedicated:cpu-seconds"},
		{Name: "/cpu/classes/gc/mark/idle:cpu-seconds"},
	}
	return func(name string) {
		now := time.Now()
		t.Logf("plain-close-phase %s %d", name, now.Sub(start).Nanoseconds())
		metrics.Read(samples)
		t.Logf("plain-close-heap %s cycles=%d allocated=%d live=%d objects=%d scan=%d assist=%.6f dedicated=%.6f idle=%.6f",
			name, samples[0].Value.Uint64(), samples[1].Value.Uint64(), samples[2].Value.Uint64(),
			samples[3].Value.Uint64(), samples[4].Value.Uint64(), samples[5].Value.Float64(),
			samples[6].Value.Float64(), samples[7].Value.Float64())
		if name == "fill_window" {
			snapshotPlainCloseHeap(t)
		}
		start = now
	}
}

func snapshotPlainCloseHeap(t *testing.T) {
	t.Helper()
	path := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), t.Name()+"-before-close-heap.pprof")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := pprof.Lookup("heap").WriteTo(file, 0)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write the pre-close heap profile: %v, close: %v", writeErr, closeErr)
	}
}

func tracePlainCloseDecodes(t *testing.T) {
	const dispatch = "github.com/sjawhar/envoy/internal/dispatch/"
	stop := docs.CountStoredWorkForTest(func(work docs.StoredWork) {
		if work.Kind != docs.StoredDecode {
			return
		}
		var pcs [96]uintptr
		n := runtime.Callers(2, pcs[:])
		frames := runtime.CallersFrames(pcs[:n])
		var callers []string
		for more := true; more; {
			var frame runtime.Frame
			frame, more = frames.Next()
			if function, ok := strings.CutPrefix(frame.Function, dispatch); ok {
				callers = append(callers, fmt.Sprintf("%s:%d", function, frame.Line))
			}
		}
		t.Logf("plain-close-decode %d %s", work.Bytes, strings.Join(callers, " "))
	})
	t.Cleanup(stop)
}

func profilePlainClose(t *testing.T) {
	t.Helper()
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		t.Fatal("Bazel did not supply a directory for the close profiles")
	}
	cpu, err := os.Create(filepath.Join(directory, t.Name()+"-cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(cpu); err != nil {
		_ = cpu.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		if err := cpu.Close(); err != nil {
			t.Error(err)
		}
		allocations, err := os.Create(filepath.Join(directory, t.Name()+"-allocs.pprof"))
		if err != nil {
			t.Fatal(err)
		}
		if err := pprof.Lookup("allocs").WriteTo(allocations, 0); err != nil {
			t.Error(err)
		}
		if err := allocations.Close(); err != nil {
			t.Error(err)
		}
	})
}
