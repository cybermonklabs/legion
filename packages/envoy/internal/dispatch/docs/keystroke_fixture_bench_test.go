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

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keystrokeFixtureFootnote is what the benchmark appends to the 1 MiB prose fixture: a paragraph
// holding a footnote reference, and the footnote's definition, the block the footnote rows edit.
const keystrokeFixtureFootnote = "A footnote reference.[^fixture]\n\n[^fixture]: Footnote definition.\n"

// keystrokeFixtureEdits is how many edits a row of the benchmark makes, keystrokeFixtureGap apart.
const (
	keystrokeFixtureEdits = 120
	keystrokeFixtureGap   = 20 * time.Millisecond
)

// BenchmarkKeystrokeOnTheFixtureBesideReads measures how long a browser's edit of the 1 MiB prose
// fixture (proseMarkdown, with a footnote reference and its definition appended) holds up the
// room's other browsers while a reader reads the room back to back, through Service.Text or
// Service.Blocks. Each row seeds a document of its own, serves it from a service of its own and
// connects two socket peers to its room: the writer, whose edits are measured, and a watcher. ygo
// broadcasts a peer's update only once the room's update observer has returned, so an edit's
// latency, from the writer's send to the watcher holding the edit, is its commit on the live
// document, under whose write lock the room's commit note classifies it, the observer's turn, and
// the two sockets. The edits are a keystroke at the end of one paragraph (keystroke), an Enter that
// splits a paragraph, a block inserted after the one it shortens (enter), and a keystroke in the
// footnote definition (footnote), a block a guard of pmdoc.Layout.Splice declines, so the room
// renders the document whole. The benchmark reaches the room only through a socket peer,
// Service.Text and Service.Blocks, so it builds and runs unchanged on a tree whose room keeps a
// rendered copy of its document beside the live one, and its rows compare the two. 120 edits 20 ms
// apart; each row reports the latencies' percentiles in milliseconds.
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
		// edit is the index'th edit of the writer's document, made by the transaction it answers.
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

// reportLatencyPercentiles sorts latencies, reports p50, p90, p99 and p100 in milliseconds on b,
// and returns p50.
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

// keystrokeFixtureRoom is one row's room: the service that serves it, its document, and the two
// browsers connected to it, with what the writer's edits reach in its copy of the document.
type keystrokeFixtureRoom struct {
	service    *Service
	artifactID string
	writer     *docstest.Peer
	watcher    *docstest.Peer
	targets    keystrokeFixtureTargets
	// changed is closed, and replaced, each time the watcher's document applies an update; mu
	// guards it.
	mu      sync.Mutex
	changed chan struct{}
}

// openKeystrokeFixtureRoom seeds document number of database with markdown, whose live state is
// state (encodeDocumentTree), owing no settlement, serves it from a service of its own whose
// settlements wait an hour, and connects the writer and the watcher to its room, each holding the
// document. A socket joins its room read-only, and the room applies nothing it sends until the
// answer to its token makes it writable (Service.authorizeSchemaVersion), so the writer sends its
// token as the dashboard's provider does and the row fails unless the room grants it read-write;
// the watcher only receives, so it sends none. When the row ends, the room makes the writer's
// edits durable before the browsers leave and the service shuts down.
func openKeystrokeFixtureRoom(b *testing.B, database *store.Store, number int, markdown string, state []byte) *keystrokeFixtureRoom {
	b.Helper()
	ctx := context.Background()
	artifactID := createIssueDocument(b, database, number, markdown)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // After the commit the rollback does nothing; before it, it undoes the seed.
	if _, err := NewPgVersioned(database).AppendUpdateTx(withUnowedAppend(ctx), tx, artifactID, state, true); err != nil {
		b.Fatalf("store the fixture's state: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		b.Fatal(err)
	}
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(b, func() {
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
	// Registered after the browsers' connections, so it runs before they close.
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

// edit makes keystrokeFixtureEdits edits of the writer's document, keystrokeFixtureGap apart, each
// the one change answers for its index, while read runs back to back on a goroutine of its own,
// and answers how long each took from the writer's send to the watcher holding it.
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
		time.Sleep(keystrokeFixtureGap)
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

// keystrokeFixtureTargets is what the benchmark's edits reach in the writer's copy of the fixture:
// its fragment, its top-level paragraphs in document order, and the text of the footnote
// definition's paragraph.
type keystrokeFixtureTargets struct {
	fragment   *crdt.YXmlFragment
	paragraphs []keystrokeFixtureParagraph
	footnote   *crdt.YXmlText
}

// keystrokeFixtureParagraph is a top-level paragraph and the text it opens with, which holds the
// whole of a fixture paragraph's inline content.
type keystrokeFixtureParagraph struct {
	element *crdt.YXmlElement
	text    *crdt.YXmlText
}

// keystrokeTargetsOf finds the benchmark's targets in doc, a browser's copy of the fixture, inside
// a transaction of its own that changes nothing, so the browser's reader applies nothing while the
// walk runs. The enter rows split one paragraph each, from the middle of the document on.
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

// keystrokeOpeningText is the text element opens with, nil when its first child is no text.
func keystrokeOpeningText(element *crdt.YXmlElement) *crdt.YXmlText {
	var text *crdt.YXmlText
	element.EachChild(func(_ int, child crdt.XMLNode) bool {
		text, _ = child.(*crdt.YXmlText)
		return false
	})
	return text
}

// split is an Enter two characters before the end of p, as a browser's editor writes it: the text
// after the cursor leaves p, and a paragraph holding it is inserted after p in fragment. split
// reads that text when it is called, outside any transaction (ToString takes the document's lock).
// A fixture paragraph ends in its padding's plain ASCII words, so the text moved carries no marks
// and its length in the document is its length in bytes.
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
