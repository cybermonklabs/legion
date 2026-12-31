//go:build !race && testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	editSmallBytes = 100 << 10
	editLargeBytes = 1 << 20

	editAllocationLimit   = 4_404_019
	editAllocationPerByte = 4
)

type editCostRow struct {
	name                    string
	warm, named, unindexed  bool
	loadsAlone, rendersOnly bool
}

var (
	warmEditRow   = editCostRow{name: "warm", warm: true}
	coldEditRow   = editCostRow{name: "cold"}
	warmNamedRow  = editCostRow{name: "warm-named", warm: true, named: true}
	coldNamedRow  = editCostRow{name: "cold-named", named: true}
	coldLoadRow   = editCostRow{name: "load", loadsAlone: true}
	coldRenderRow = editCostRow{name: "render", rendersOnly: true}
)

type editCosts struct {
	*editServer
	socket   *httptest.Server
	markdown string
	phrase   string
	made     int
}

func newEditCosts(t testing.TB, size int) *editCosts {
	t.Helper()
	server := newEditServer(t, storetest.Open(t), nil)
	costs := &editCosts{editServer: server, socket: httptest.NewServer(http.HandlerFunc(server.documents.ServeHTTP))}
	testcleanup.Add(t, costs.socket.Close)
	var text strings.Builder
	var paragraphs []string
	for n := 0; ; n++ {
		block := editedBlock(n, editedBlockBytes)
		if text.Len()+len(block)+1 > size {
			break
		}
		if strings.HasPrefix(block, "Paragraph ") {
			paragraphs = append(paragraphs, block[:len("Paragraph 00000")])
		}
		text.WriteString(block + "\n\n")
	}
	costs.markdown, costs.phrase = strings.TrimSuffix(text.String(), "\n"), paragraphs[len(paragraphs)/2]
	return costs
}

func allocatedBy(run func()) int64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return int64(after.TotalAlloc - before.TotalAlloc) //nolint:gosec // G115: the bytes of one call are far below the limit.
}

type editStep struct {
	document editedDocument
	run      func()
	ended    func()
}

func (c *editCosts) step(t testing.TB, row editCostRow) editStep {
	t.Helper()
	c.made++
	document := c.upload(t, fmt.Sprintf("edited-%d.md", c.made), c.markdown)
	if !row.unindexed {
		c.index(t)
	}
	if err := c.documents.Evict(context.Background(), document.id); err != nil {
		t.Fatalf("evict the document before the edit: %v", err)
	}
	step := editStep{document: document, ended: func() {}}
	switch {
	case row.loadsAlone:
		step.run = func() { c.load(t, document) }
		return step
	case row.rendersOnly:
		loaded := c.load(t, document)
		step.run = func() {
			if _, _, _, err := pmdoc.RenderWithLayout(readTree(t, loaded)); err != nil {
				t.Fatalf("render the stored document: %v", err)
			}
		}
		return step
	}
	leave := func() {}
	if row.warm {
		leave = c.readOnlyPage(t, document)
	}
	c.requireResident(t, row, "before")
	with := fmt.Sprintf("Edited %d", c.made)
	ops := []model.EditOp{{Op: "replace", Find: c.phrase, With: with}}
	step.run = c.editInTheService(t, document, ops)
	if row.named {
		step.run = c.editThroughTheRoute(t, document, ops)
	}
	step.ended = func() {
		c.requireResident(t, row, "after")
		leave()
		if text := pmdoc.TextContent(readTree(t, c.load(t, document))); !strings.Contains(text, with) {
			t.Fatalf("the stored document does not hold the edit %q", with)
		}
	}
	return step
}

func (c *editCosts) load(t testing.TB, document editedDocument) *crdt.Doc {
	t.Helper()
	loaded, err := docs.NewPgVersioned(c.database).LoadForEdit(context.Background(), document.id, crdt.NewClientID())
	if err != nil || loaded.Doc == nil {
		t.Fatalf("load the stored document: %v (a document: %t)", err, loaded.Doc != nil)
	}
	return loaded.Doc
}

func readTree(t testing.TB, doc *crdt.Doc) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ReadForRendering(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	return tree
}

func (c *editCosts) requireResident(t testing.TB, row editCostRow, when string) {
	t.Helper()
	if resident := c.documents.RoomFigures().ResidentRooms; (resident == 1) != row.warm || resident > 1 {
		t.Fatalf("%d rooms are resident %s the %s edit", resident, when, row.name)
	}
}

func (c *editCosts) readOnlyPage(t testing.TB, document editedDocument) (leave func()) {
	t.Helper()
	const unadmitted = "0"
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(c.socket.URL, "http")+"/ws/doc/"+document.id+"?schema_version="+unadmitted,
		http.Header{"X-Dispatch-User": {"alice"}}, document.id, crdt.New())
	if scope, err := peer.AwaitAuthentication(t, unadmitted); err != nil || scope != "readonly" {
		t.Fatalf("the page's socket is answered the scope %q (%v), want readonly", scope, err)
	}
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	testwait.Receive(t, "the room's document", peer.Answers)
	return peer.Close
}

func (c *editCosts) editInTheService(t testing.TB, document editedDocument, ops []model.EditOp) func() {
	t.Helper()
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	return func() {
		ctx := context.Background()
		tx, err := c.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the edit's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := c.documents.Join(ctx, tx)
		defer ledger.Discard()
		if outcome, err := c.documents.ApplyOps(joined, document.id, ops, actor, nil); err != nil || !outcome.Changed {
			t.Fatalf("the edit changed the document: %t (%v)", outcome.Changed, err)
		}
		if _, err := c.documents.SnapshotVersion(joined, document.id, actor); err != nil {
			t.Fatalf("store the edit's version: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the edit: %v", err)
		}
	}
}

func (c *editCosts) editThroughTheRoute(t testing.TB, document editedDocument, ops []model.EditOp) func() {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits",
		map[string]any{"actor": apitest.SessionActor(), "ops": ops, "summary": "Edit one paragraph"}, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return func() {
		response := httptest.NewRecorder()
		c.handler.ServeHTTP(response, request)
		var answer struct {
			Changed bool           `json:"changed"`
			Version *model.Version `json:"version"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK {
			t.Fatalf("the edit was answered %d (%v)", response.Code, err)
		}
		if !answer.Changed || answer.Version == nil || !answer.Version.Named {
			t.Fatalf("the edit changed the document: %t, with the version %+v, want a named one", answer.Changed, answer.Version)
		}
	}
}

func (c *editCosts) settle(t testing.TB, document editedDocument) {
	t.Helper()
	ctx := testwait.Context(t)
	c.documents.SettleNow(document.id)
	testwait.Until(t, "the document to owe no settlement and its service to run none", func() (string, bool) {
		var owed bool
		if err := c.database.Pool.QueryRow(ctx,
			`select exists (select from doc_settlements_pending where artifact_id = $1)`, document.id).Scan(&owed); err != nil || owed {
			return fmt.Sprintf("owed %t (%v)", owed, err), false
		}
		err := c.documents.IdleForTest(ctx)
		return fmt.Sprint(err), err == nil
	})
}

func (c *editCosts) quiesce(t testing.TB) {
	t.Helper()
	if err := c.documents.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce the document service: %v", err)
	}
}

func (c *editCosts) measure(b *testing.B, row editCostRow) {
	var settled, indexed, compacted int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		step := c.step(b, row)
		b.StartTimer()
		step.run()
		b.StopTimer()
		step.ended()
		if !row.loadsAlone && !row.rendersOnly {
			settled += allocatedBy(func() { c.settle(b, step.document) })
			indexed += allocatedBy(func() { c.index(b) })
		}
		c.quiesce(b)
		compacted += allocatedBy(func() {
			if _, err := docs.NewPgVersioned(c.database).Compact(context.Background(), step.document.id, 1); err != nil {
				b.Fatalf("compact the edited document: %v", err)
			}
		})
		b.StartTimer()
	}
	b.StopTimer()
	b.ReportMetric(float64(len(c.markdown)), "markdown-bytes")
	b.ReportMetric(float64(settled)/float64(b.N), "settle-B/op")
	b.ReportMetric(float64(indexed)/float64(b.N), "index-B/op")
	b.ReportMetric(float64(compacted)/float64(b.N), "compact-B/op")
}

func measureEditRows(b *testing.B, rows ...editCostRow) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"100KiB", editSmallBytes}, {"1MiB", editLargeBytes}} {
		b.Run(size.name, func(b *testing.B) {
			costs := newEditCosts(b, size.bytes)
			for _, row := range rows {
				b.Run(row.name, func(b *testing.B) { costs.measure(b, row) })
			}
		})
	}
}

func BenchmarkAgentEdit(b *testing.B) {
	measureEditRows(b, warmEditRow, coldEditRow, coldLoadRow, coldRenderRow,
		editCostRow{name: "warm-unindexed", warm: true, unindexed: true})
}

func BenchmarkAgentEditRoute(b *testing.B) {
	measureEditRows(b, warmNamedRow, coldNamedRow, coldLoadRow, coldRenderRow)
}

//nolint:paralleltest // it reads the allocations of the whole process, which a test beside it would add to.
func TestAnAgentEditAllocatesForItsBlockAlone(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	costs := map[string][2]int64{}
	var lengths [2]int64
	for at, size := range []int{editSmallBytes, editLargeBytes} {
		sized := newEditCosts(t, size)
		lengths[at] = int64(len(sized.markdown))
		for _, row := range []editCostRow{warmEditRow, coldEditRow, warmNamedRow, coldNamedRow, coldLoadRow, coldRenderRow} {
			step := sized.step(t, row)
			cost := costs[row.name]
			cost[at] = allocatedBy(step.run)
			costs[row.name] = cost
			step.ended()
			sized.quiesce(t)
		}
	}
	t.Logf("the documents hold %v bytes of Markdown, and the rows allocated %v", lengths, costs)
	for _, row := range []editCostRow{warmEditRow, coldEditRow, warmNamedRow, coldNamedRow} {
		edit := costs[row.name]
		if !row.warm {
			for at := range edit {
				edit[at] -= costs[coldLoadRow.name][at] + costs[coldRenderRow.name][at]
			}
		}
		if edit[0] > editAllocationLimit {
			t.Errorf("the %s edit of the small document allocates %d bytes beside its load and render, want at most %d", row.name, edit[0], editAllocationLimit)
		}
		if limit := edit[0] + editAllocationPerByte*(lengths[1]-lengths[0]); edit[1] > limit {
			t.Errorf("the %s edit of the large document allocates %d bytes beside its load and render, want at most %d", row.name, edit[1], limit)
		}
	}
}
