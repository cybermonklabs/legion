package docs

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const keystrokeFixtureFootnote = "A footnote reference.[^fixture]\n\n[^fixture]: Footnote definition.\n"

const (
	keystrokeFixtureEdits = 120
	keystrokeFixtureGap   = 20 * time.Millisecond
)

func BenchmarkKeystrokeOnTheFixtureBesideReads(b *testing.B) {
	markdown := proseMarkdown(b, 1<<20) + keystrokeFixtureFootnote
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		b.Fatal(err)
	}
	state, err := encodeDocumentTree(tree)
	if err != nil {
		b.Fatal(err)
	}
	database := storetest.Open(b)
	edits := []struct {
		name string
		edit func(targets keystrokeFixtureTargets, index int) func(*crdt.Transaction)
	}{
		{"keystroke", func(targets keystrokeFixtureTargets, _ int) func(*crdt.Transaction) {
			text := targets.paragraphs[len(targets.paragraphs)/2].text
			return func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "y", nil) }
		}},
		{"enter", func(targets keystrokeFixtureTargets, index int) func(*crdt.Transaction) {
			return targets.paragraphs[len(targets.paragraphs)/2+index].split(targets.fragment)
		}},
		{"footnote", func(targets keystrokeFixtureTargets, _ int) func(*crdt.Transaction) {
			text := targets.footnote
			return func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "n", nil) }
		}},
	}
	readers := []struct {
		name string
		read func(service *Service, artifactID string) error
	}{
		{"Text", func(service *Service, artifactID string) error {
			_, err := service.Text(context.Background(), artifactID)
			return err
		}},
		{"Blocks", func(service *Service, artifactID string) error {
			_, err := service.Blocks(context.Background(), artifactID)
			return err
		}},
	}
	issue := 0
	for _, edit := range edits {
		for _, reader := range readers {
			issue++
			number := issue
			b.Run(edit.name+"/"+reader.name, func(b *testing.B) {
				room := openKeystrokeFixtureRoom(b, database, number, markdown, state)
				if err := reader.read(room.service, room.artifactID); err != nil {
					b.Fatalf("the first read of the room: %v", err)
				}
				for b.Loop() {
					latencies := room.edit(b, func(index int) func(*crdt.Transaction) {
						return edit.edit(room.targets, index)
					}, func() error {
						return reader.read(room.service, room.artifactID)
					})
					reportLatencyPercentiles(b, latencies)
				}
			})
		}
	}
}

func reportLatencyPercentiles(b *testing.B, latencies []time.Duration) time.Duration {
	b.Helper()
	slices.Sort(latencies)
	for _, percentile := range []int{50, 90, 99, 100} {
		b.ReportMetric(float64(percentileOf(latencies, percentile))/float64(time.Millisecond), fmt.Sprintf("p%d-ms", percentile))
	}
	return percentileOf(latencies, 50)
}

// percentileOf is the percentile'th percentile of sorted, which holds at least one value.
func percentileOf(sorted []time.Duration, percentile int) time.Duration {
	return sorted[min(len(sorted)*percentile/100, len(sorted)-1)]
}

type keystrokeFixtureRoom struct {
	service    *Service
	artifactID string
	writer     *docstest.Peer
	watcher    *docstest.Peer
	targets    keystrokeFixtureTargets
	mu         sync.Mutex
	changed    chan struct{}
}

func openKeystrokeFixtureRoom(b *testing.B, database *store.Store, number int, markdown string, state []byte) *keystrokeFixtureRoom {
	b.Helper()
	ctx := context.Background()
	artifactID := createIssueDocument(b, database, number, markdown)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := NewPgVersioned(database).AppendUpdateTx(ctx, tx, artifactID, state, true); err != nil {
		b.Fatalf("store the fixture's state: %v", err)
	}
	if err := clearSettlementPendingRow(ctx, tx, artifactID); err != nil {
		b.Fatalf("take back the settlement the fixture's state owes: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		b.Fatal(err)
	}
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(b, func() {
		drainToGiveUp(b, service)
		if err := docstest.Shutdown(b, context.Background(), service); err != nil {
			b.Errorf("shut the document service down: %v", err)
		}
	})
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(b, server.Close)
	room := &keystrokeFixtureRoom{service: service, artifactID: artifactID, changed: make(chan struct{})}
	room.writer = docstest.Dial(b, socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
	testwait.Receive(b, "the room's document to reach the writer", room.writer.Answers)
	scope, err := room.writer.AwaitAuthentication(b, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil {
		b.Fatalf("authenticate the writer's browser: %v", err)
	}
	if scope != "read-write" {
		b.Fatalf("the room granted the writer's browser %q, want read-write", scope)
	}
	room.watcher = docstest.Dial(b, socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"bob"}}, artifactID, crdt.New())
	testwait.Receive(b, "the room's document to reach the watcher", room.watcher.Answers)
	testcleanup.Add(b, room.watcher.Doc.OnUpdate(func([]byte, any) {
		room.mu.Lock()
		close(room.changed)
		room.changed = make(chan struct{})
		room.mu.Unlock()
	}))
	stored := testwait.Context(b)
	testcleanup.Add(b, func() {
		if err := service.waitForPendingUpdates(stored, artifactID); err != nil {
			b.Errorf("wait for the writer's edits to reach persistence: %v", err)
		}
		if err := service.waitForDurableAppends(stored, artifactID); err != nil {
			b.Errorf("wait for the writer's edits to become durable: %v", err)
		}
	})
	room.targets = keystrokeTargetsOf(b, room.writer.Doc)
	return room
}

func (r *keystrokeFixtureRoom) edit(b *testing.B, change func(index int) func(*crdt.Transaction), read func() error) []time.Duration {
	b.Helper()
	stop := make(chan struct{})
	var reading sync.WaitGroup
	defer func() {
		close(stop)
		testwait.Returns(b, "the reader beside the edits to stop", reading.Wait)
	}()
	reading.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := read(); err != nil {
				b.Errorf("read the room beside the edits: %v", err)
				return
			}
		}
	})
	client := r.writer.Doc.ClientID()
	latencies := make([]time.Duration, 0, keystrokeFixtureEdits)
	for index := range keystrokeFixtureEdits {
		testwait.Span(b, keystrokeFixtureGap, "the span is the benchmark's load, the typist's pause between two edits")
		update := docspeer.Transact(r.writer.Doc, change(index))
		if update == nil {
			b.Fatalf("edit %d changed nothing", index)
		}
		clock := r.writer.Doc.StateVector().Clock(client)
		start := time.Now()
		if err := r.writer.Write(ygsync.EncodeUpdate(update)); err != nil {
			b.Fatalf("send edit %d: %v", index, err)
		}
		testwait.UntilChanged(b, fmt.Sprintf("the watcher to hold the writer's edit %d", index), func() (uint64, bool, <-chan struct{}) {
			r.mu.Lock()
			changed := r.changed
			r.mu.Unlock()
			held := r.watcher.Doc.StateVector().Clock(client)
			return held, held >= clock, changed
		})
		latencies = append(latencies, time.Since(start))
	}
	return latencies
}

type keystrokeFixtureTargets struct {
	fragment   *crdt.YXmlFragment
	paragraphs []keystrokeFixtureParagraph
	footnote   *crdt.YXmlText
}

type keystrokeFixtureParagraph struct {
	element *crdt.YXmlElement
	text    *crdt.YXmlText
}

func keystrokeTargetsOf(b *testing.B, doc *crdt.Doc) keystrokeFixtureTargets {
	b.Helper()
	targets := keystrokeFixtureTargets{fragment: doc.GetXmlFragment(fragmentName)}
	doc.Transact(func(*crdt.Transaction) {
		targets.fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				return true
			}
			switch element.NodeName {
			case "paragraph":
				if text := keystrokeOpeningText(element); text != nil {
					targets.paragraphs = append(targets.paragraphs, keystrokeFixtureParagraph{element: element, text: text})
				}
			case "footnote_definition":
				element.EachChild(func(_ int, child crdt.XMLNode) bool {
					if paragraph, ok := child.(*crdt.YXmlElement); ok && paragraph.NodeName == "paragraph" {
						targets.footnote = keystrokeOpeningText(paragraph)
					}
					return targets.footnote == nil
				})
			}
			return true
		})
	})
	if targets.footnote == nil {
		b.Fatal("the writer's document holds no footnote definition")
	}
	if len(targets.paragraphs)-len(targets.paragraphs)/2 < keystrokeFixtureEdits {
		b.Fatalf("the writer's document holds %d paragraphs, too few for %d splits from its middle", len(targets.paragraphs), keystrokeFixtureEdits)
	}
	return targets
}

func keystrokeOpeningText(element *crdt.YXmlElement) *crdt.YXmlText {
	var text *crdt.YXmlText
	element.EachChild(func(_ int, child crdt.XMLNode) bool {
		text, _ = child.(*crdt.YXmlText)
		return false
	})
	return text
}

func (p keystrokeFixtureParagraph) split(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
	written := p.text.ToString()
	tail := written[len(written)-2:]
	return func(txn *crdt.Transaction) {
		at := -1
		fragment.EachChild(func(index int, child crdt.XMLNode) bool {
			if child == crdt.XMLNode(p.element) {
				at = index
			}
			return at < 0
		})
		p.text.Delete(txn, p.text.Len()-len(tail), len(tail))
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, at+1, paragraph)
		moved := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, moved)
		moved.Insert(txn, 0, tail, nil)
	}
}
