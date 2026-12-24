package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	costBenchBlocks       = 5000
	costBenchManyClients  = 1000
	costBenchYoungRows    = 15
	costBenchCatchUpRows  = 100
	costBenchRefusedRows  = 20
	costBenchRefusedBlock = 1001
	costBenchPendingBlock = 3001
)

const (
	costBenchClient            crdt.ClientID = 600_000_000
	costBenchYoungClient       crdt.ClientID = 700_000_001
	costBenchWriterClient      crdt.ClientID = 700_000_002
	costBenchPageClient        crdt.ClientID = 700_000_003
	costBenchRefusedClient     crdt.ClientID = 700_000_004
	costBenchPredecessorClient crdt.ClientID = 700_000_005
	costBenchGuardedClient     crdt.ClientID = 700_000_006
)

type pageUpdateCheckPage struct{ name string }

func BenchmarkPageUpdateCheck(b *testing.B) {
	database := storetest.Open(b)
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(b, database.Pool, counter, nil)}
	service := &Service{store: traced, logger: slog.New(slog.DiscardHandler)}
	for _, blocks := range []int{50, costBenchBlocks} {
		seed := costBenchSeedOf(b, blocks)
		b.Run(fmt.Sprintf("blocks=%d", blocks), func(b *testing.B) {
			for _, check := range []bool{true, false} {
				name := "none"
				if check {
					name = "check"
				}
				b.Run(name, func(b *testing.B) {
					runPageUpdateCheck(b, service, traced, counter, seed, blocks, check)
				})
			}
		})
	}
}

func runPageUpdateCheck(b *testing.B, service *Service, traced *store.Store, counter *storetest.StatementCounter, seed []byte, blocks int, check bool) {
	room := fmt.Sprintf("page-update-check-%d", blocks)
	doc := newDocumentCopy()
	testcleanup.Add(b, doc.Destroy)
	if err := decodeStoredState(doc, seed); err != nil {
		b.Fatal(err)
	}
	writer := doc.Clone(crdt.WithClientID(costBenchPageClient))
	testcleanup.Add(b, writer.Destroy)
	if check {
		service.installPageUpdateCheck(room, doc)
	}
	typed := blocks/10*5 + 1
	requirement := costBenchBlock(b, writer, typed)
	if requirement.NodeName != "requirement" {
		b.Fatalf("block %d is a %s, want a requirement", typed, requirement.NodeName)
	}
	targets := []*crdt.YXmlText{costBenchText(b, writer, typed), costBenchText(b, writer, typed+1)}
	updates := make([][]byte, b.N)
	for index := range updates {
		text := targets[index%len(targets)]
		updates[index] = docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, text.Len(), "x", nil) })
	}
	invalid := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		requirement.InsertElement(tx, requirement.Len(), crdt.NewYXmlElement("bullet_list"))
	})
	page := &pageUpdateCheckPage{name: room}
	info := websocket.PeerUpdateInfo{Room: room, Doc: doc, Origin: page, Context: context.Background()}
	send := func(update []byte) error {
		info.Update = update
		return service.onPeerUpdate(info, func() error {
			_, err := crdt.ApplyUpdateV1Outcome(doc, update, page)
			return err
		})
	}
	runtime.GC()
	before := counter.Count()
	b.ReportAllocs()
	b.ResetTimer()
	for _, update := range updates {
		if err := send(update); err != nil {
			b.Fatalf("page update refused: %v", err)
		}
	}
	b.StopTimer()
	if got := doc.StateVector()[costBenchPageClient]; got != uint64(b.N) {
		b.Fatalf("the document holds %d of the page's %d characters", got, b.N)
	}
	err := send(invalid)
	var refusal *websocket.PeerClose
	if refused := errors.As(err, &refusal); refused != check || (!check && err != nil) {
		b.Fatalf("a list in a requirement with check=%t: %v", check, err)
	}
	queries := counter.Count() - before
	b.ReportMetric(float64(queries)/float64(b.N), "queries/op")
	if queries != 0 {
		b.Fatalf("the page updates made %d database queries, want none", queries)
	}
	if _, err := traced.Pool.Exec(context.Background(), `select 1`); err != nil {
		b.Fatal(err)
	}
	if counter.Count() != before+1 {
		b.Fatal("the statement counter did not count its control query")
	}
}

type durableFixture struct {
	service    *Service
	other      *PgVersioned
	artifactID string
	rows       int
	markers    int
	live       *crdt.Doc
	writer     *crdt.Doc
	texts      []*crdt.YXmlText
	next       int
}

func (f *durableFixture) edits(count int, text string) []BrowserUpdate {
	updates := make([]BrowserUpdate, count)
	for index := range updates {
		target := f.texts[(f.next*997+13)%len(f.texts)]
		f.next++
		updates[index] = BrowserUpdate{
			Update:         docspeer.Transact(f.writer, func(tx *crdt.Transaction) { target.Insert(tx, target.Len(), text, nil) }),
			ContentChanged: true,
		}
	}
	return updates
}

func (f *durableFixture) loadOnce(b *testing.B) *crdt.Doc {
	doc, _ := loadStoredRoom(b, f.service, f.artifactID)
	return doc
}

func loadStoredRoom(tb testing.TB, s *Service, room string) (*crdt.Doc, []byte) {
	adapter := &servicePersistenceAdapter{store: s.persistence, service: s}
	if _, err := adapter.LoadDoc(room); err != nil {
		tb.Fatal(err)
	}
	state := s.takeLoadedState(room)
	if len(state) == 0 {
		tb.Fatal("the load read no state")
	}
	doc := newDocumentCopy()
	if err := s.bootstrapLoadedState(room, doc, state); err != nil {
		tb.Fatal(err)
	}
	return doc, state
}

func (f *durableFixture) load(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		f.loadOnce(b)
	}
	b.StopTimer()
	b.ReportMetric(float64(f.rows), "rows/op")
}

func (f *durableFixture) catchUp(b *testing.B, rows int) {
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		if _, err := f.other.AppendUpdatesWithCredit(ctx, f.artifactID, f.edits(rows, "x")); err != nil {
			b.Fatalf("store another process's rows: %v", err)
		}
		b.StartTimer()
		outcome, err := f.service.catchUpRoom(ctx, f.service.store.Pool, f.artifactID, f.live)
		if err != nil || outcome != catchUpApplied {
			b.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
		}
	}
	b.StopTimer()
	f.requireCurrent(b)
	b.ReportMetric(float64(rows), "rows/op")
}

func (f *durableFixture) requireCurrent(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != f.live {
		b.Fatal("the document's room was replaced while the benchmark applied to it")
	}
	if got, want := f.live.StateVector()[costBenchWriterClient], f.writer.StateVector()[costBenchWriterClient]; got != want {
		b.Fatalf("the room holds the writer's clocks through %d, want %d", got, want)
	}
}

func costBenchMarkdown(blocks int) string {
	var out strings.Builder
	for index := range blocks {
		switch {
		case index%5 == 1:
			fmt.Fprintf(&out, ":::requirement{#r%d}\nRequirement %d holds the text it was given.\n:::\n\n", index, index)
		case index%5 == 3:
			fmt.Fprintf(&out, ":::check{#c%d}\nCheck %d reads that text back.\n:::\n\n", index, index)
		case index%50 == 0:
			fmt.Fprintf(&out, "## Section %d\n\n", index/50)
		default:
			fmt.Fprintf(&out, "Paragraph %d keeps a plain line of text.\n\n", index)
		}
	}
	return out.String()
}

var costBenchSeeds struct {
	sync.Mutex
	bySize map[int][]byte
}

func costBenchSeedOf(tb testing.TB, blocks int) []byte {
	tb.Helper()
	costBenchSeeds.Lock()
	defer costBenchSeeds.Unlock()
	if seed, ok := costBenchSeeds.bySize[blocks]; ok {
		return seed
	}
	tree, err := pmdoc.Parse(costBenchMarkdown(blocks))
	if err != nil {
		tb.Fatalf("parse the benchmark document: %v", err)
	}
	seed, err := encodeDocumentTree(tree)
	if err != nil {
		tb.Fatalf("encode the benchmark document: %v", err)
	}
	doc := newDocumentCopy()
	defer doc.Destroy()
	if err := decodeStoredState(doc, seed); err != nil {
		tb.Fatal(err)
	}
	if got := doc.GetXmlFragment(fragmentName).Len(); got != blocks {
		tb.Fatalf("the benchmark document holds %d blocks, want %d", got, blocks)
	}
	if costBenchSeeds.bySize == nil {
		costBenchSeeds.bySize = make(map[int][]byte)
	}
	costBenchSeeds.bySize[blocks] = seed
	return seed
}

func costBenchBlock(tb testing.TB, doc *crdt.Doc, index int) *crdt.YXmlElement {
	tb.Helper()
	var found *crdt.YXmlElement
	doc.GetXmlFragment(fragmentName).EachChild(func(at int, child crdt.XMLNode) bool {
		if at != index {
			return true
		}
		found, _ = child.(*crdt.YXmlElement)
		return false
	})
	if found == nil {
		tb.Fatalf("the document has no element at block %d", index)
	}
	return found
}

func costBenchText(tb testing.TB, doc *crdt.Doc, index int) *crdt.YXmlText {
	tb.Helper()
	text := crafted.FirstText(&costBenchBlock(tb, doc, index).YXmlFragment)
	if text == nil {
		tb.Fatalf("block %d holds no text", index)
	}
	return text
}
