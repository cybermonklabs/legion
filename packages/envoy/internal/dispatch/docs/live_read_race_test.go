package docs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func rules(count int) string { return strings.Repeat("***\n\n", count) }

func TestColdReadsRunBesideStoredWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	versioned := NewPgVersioned(database)
	reader := newReadCacheService(t, database, versioned)
	seedServiceText(t, reader, artifactID, "# Heading\n\nwrite 0\n")
	headingID := firstBlockID(t, reader, artifactID)
	if reader.srv.GetDoc(artifactID) != nil {
		t.Fatal("seeding and the first cold read made the reader's room resident")
	}

	loaded, err := versioned.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load writer state: %v", err)
	}
	writer := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(writer, loaded.Update, nil); err != nil {
		t.Fatalf("open writer state: %v", err)
	}
	texts := paragraphTexts(writer)
	if len(texts) == 0 {
		t.Fatal("writer document has no paragraph")
	}

	const writes = 20
	var readCount atomic.Int64
	errs := make(chan error, writes*4)
	for write := 1; write <= writes; write++ {
		before := writer.StateVector()
		text := texts[0]
		previous := text.ToString()
		value := fmt.Sprintf("write %d", write)
		writer.Transact(func(txn *crdt.Transaction) {
			text.Delete(txn, 0, len(previous))
			text.Insert(txn, 0, value, nil)
		})
		update := crdt.EncodeStateAsUpdateV1(writer, before)
		appended := make(chan error, 1)
		go func() {
			_, err := versioned.AppendUpdate(context.Background(), artifactID, update)
			appended <- err
		}()

		var readers sync.WaitGroup
		for range 4 {
			readers.Add(1)
			go func() {
				defer readers.Done()
				markdown, _, err := reader.TextWithToken(context.Background(), artifactID)
				if err == nil && !strings.HasPrefix(markdown, "# Heading\n\nwrite ") {
					err = fmt.Errorf("text = %q, want one complete written state", markdown)
				}
				if err == nil {
					blocks, blockErr := reader.Blocks(context.Background(), artifactID)
					if blockErr != nil {
						err = blockErr
					} else if len(blocks) == 0 || blocks[0].ID != headingID {
						err = fmt.Errorf("blocks = %#v, want heading %q", blocks, headingID)
					} else {
						blocks[0].References.Comments++
						_, err = reader.BlockPath(context.Background(), artifactID, headingID)
					}
				}
				if err == nil {
					_, err = reader.Text(context.Background(), artifactID)
				}
				if err != nil {
					errs <- err
					return
				}
				readCount.Add(1)
			}()
		}
		readers.Wait()
		if err := <-appended; err != nil {
			t.Fatalf("append write %d: %v", write, err)
		}
	}
	select {
	case err := <-errs:
		t.Fatalf("cold read beside stored write: %v", err)
	default:
	}
	if got := readCount.Load(); got == 0 {
		t.Fatal("cold readers completed no reads")
	}
	if reader.srv.GetDoc(artifactID) != nil {
		t.Fatal("cold readers loaded the document room")
	}
	want := fmt.Sprintf("# Heading\n\nwrite %d\n", writes)
	if text, err := reader.Text(context.Background(), artifactID); err != nil || text != want {
		t.Fatalf("final cold read = %q (%v), want %q", text, err, want)
	}
}

func overlapping(t *testing.T, read func() bool) {
	t.Helper()
	deadline := time.Now().Add(testwait.Remaining(t, overlapMargin))
	runs := 0
	for overlapped := 0; overlapped < overlapsWanted; runs++ {
		if t.Failed() {
			t.Fatalf("%d of %d runs overlapped a peer's update before the test failed, want %d", overlapped, runs, overlapsWanted)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d runs overlapped a peer's update with %s left before the test binary's deadline, want %d", overlapped, runs, overlapMargin, overlapsWanted)
		}
		if read() {
			overlapped++
		}
	}
	t.Logf("%d runs, %d of them beside a peer's update", runs, overlapsWanted)
}

const (
	overlapsWanted = 50
	overlapMargin  = 90 * time.Second
)

func peerApplied(service *Service, artifactID string, peer crdt.ClientID) uint64 {
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		return 0
	}
	return room.StateVector().Clock(peer)
}

// peeredDocument is the template of each peered service's database: Open's, with the "# First"
// document newTestService writes. Each caller still gets a new database of its own, cloned from
// it, and seeds it. The clone spares each caller that document's first write, which on the new
// database's first backend runs the issue triggers' first plans, about a quarter of a second under
// the race detector, and which no reader here exercises.
var peeredDocument = storetest.Filled{Key: "peered document", Fill: func(ctx context.Context, database *store.Store) error {
	_, err := writeIssueDocument(ctx, database, 1, "", "# First", peeredDocumentSlug)
	return err
}}

const peeredDocumentSlug = "document-peered"

func newPeeredService(t *testing.T, markdown string) (*Service, string, string) {
	t.Helper()
	if useIndependentFixtures.Load() {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, markdown)
		server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
		testcleanup.Add(t, server.Close)
		return service, artifactID, server.URL
	}
	filled := peeredDocument
	_, suffix, _ := strings.Cut(t.Name(), "/")
	pair, _, _ := strings.Cut(suffix, "/")
	filled.Key += "/" + pair
	database := storetest.OpenFilled(t, filled)
	var artifactID string
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where slug = $1`, peeredDocumentSlug).Scan(&artifactID); err != nil {
		t.Fatalf("read the template's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return service, artifactID, server.URL
}

// TestAPeeredServicesTemplateHoldsTheRowsCreateDocumentWrites holds newPeeredService's start to
// newTestService's: a database cloned from peeredDocument holds what createDocument writes on a
// new database, every column of the document's project, issue, artifact and version but the ones
// each write draws afresh, and as many rows in every table, the issue triggers' included.
func TestAPeeredServicesTemplateHoldsTheRowsCreateDocumentWrites(t *testing.T) {
	t.Parallel()
	made := storetest.Open(t)
	createDocument(t, made, "# First")
	cloned := storetest.OpenFilled(t, peeredDocument)
	want, got := peeredStartRows(t, made), peeredStartRows(t, cloned)
	if !slices.Equal(got, want) {
		t.Fatalf("a database cloned from the peered template holds\n%s\nwant what createDocument writes:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// peeredStartRows reads, in database, the count of rows of every table, then each row of the tables
// createDocument writes, without the artifact's slug, the ref_key made of it, and the columns of a
// type each write draws afresh (a uuid or a time).
func peeredStartRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `
		select c.relname, (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from %I.%I', n.nspname, c.relname), false, true, '')))[1]::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		order by c.relname`)
	if err != nil {
		t.Fatalf("count the rows of each table: %v", err)
	}
	var lines []string
	for rows.Next() {
		var table, count string
		if err := rows.Scan(&table, &count); err != nil {
			t.Fatalf("read a table's row count: %v", err)
		}
		lines = append(lines, table+" holds "+count)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the rows of each table: %v", err)
	}
	if len(lines) == 0 {
		t.Fatal("the database lists no table")
	}
	for _, table := range []string{"projects", "issues", "artifacts", "artifact_versions"} {
		var held string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(jsonb_agg(kept order by kept::text), '[]')::text
			from (select (select coalesce(jsonb_object_agg(field.key, field.value), '{}')
			              from jsonb_each(to_jsonb(t)) as field
			              where field.key not in ('slug', 'ref_key') and field.key not in (
			                  select attname from pg_attribute
			                  where attrelid = $1::text::regclass
			                    and atttypid in ('uuid'::regtype, 'timestamptz'::regtype, 'timestamp'::regtype))) as kept
			      from `+table+` t) held`, table).Scan(&held); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		lines = append(lines, table+" "+held)
	}
	return lines
}

func firstBlockID(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	blocks, err := service.Blocks(context.Background(), artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("blocks = %v, %v; want the seeded heading", blocks, err)
	}
	return blocks[0].ID
}

var typists sync.Map

func registerTypist(service *Service, artifactID string) func() bool {
	room := struct {
		service    *Service
		artifactID string
	}{service: service, artifactID: artifactID}
	value, _ := typists.LoadOrStore(room, new(atomic.Int64))
	typing := value.(*atomic.Int64)
	typing.Add(1)
	return func() bool {
		if typing.Add(-1) > 0 {
			return false
		}
		typists.Delete(room)
		return true
	}
}

func TestEachServiceDrainsItsOwnTypingPeers(t *testing.T) {
	t.Parallel()
	first, second := new(Service), new(Service)
	const document = "cloned document"
	stopFirst := registerTypist(first, document)
	stopSecond := registerTypist(first, document)
	stopOtherService := registerTypist(second, document)
	if stopFirst() {
		t.Error("the first service started draining while one of its peers was still typing")
	}
	if !stopSecond() {
		t.Error("the first service did not drain after its last peer stopped")
	}
	if !stopOtherService() {
		t.Error("the second service did not drain after its last peer stopped")
	}
}

func typeIntoDocument(t *testing.T, service *Service, serverURL, artifactID string) crdt.ClientID {
	t.Helper()
	return runPeerRounds(t, service, serverURL, artifactID, "update", func(fragment *crdt.YXmlFragment) []func(*crdt.Transaction) {
		var paragraph *crdt.YXmlElement
		var run *crdt.YXmlText
		return []func(*crdt.Transaction){
			func(txn *crdt.Transaction) {
				paragraph = crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(txn, 0, paragraph)
				run = crdt.NewYXmlText()
				paragraph.InsertText(txn, 0, run)
			},
			func(txn *crdt.Transaction) { run.Insert(txn, 0, "typed", nil) },
			func(txn *crdt.Transaction) {
				for index, child := range fragment.Children() {
					if any(child) == any(paragraph) {
						fragment.Delete(txn, index, 1)
						return
					}
				}
			},
		}
	})
}

func runPeerRounds(t *testing.T, service *Service, serverURL, artifactID string, label string, round func(*crdt.YXmlFragment) []func(*crdt.Transaction)) crdt.ClientID {
	t.Helper()
	peer := connectWriter(t, serverURL, artifactID, "alice")
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	stopped := make(chan struct{})
	first, ended := make(chan struct{}), make(chan struct{})
	var wrote sync.Once
	var done sync.WaitGroup
	stoppedTyping := registerTypist(service, artifactID)
	done.Go(func() {
		defer close(ended)
		for {
			for _, change := range round(fragment) {
				select {
				case <-stopped:
					return
				default:
				}
				update := docspeer.Transact(peer.Doc, change)
				if update == nil {
					continue
				}
				if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
					t.Errorf("send peer %s: %v", label, err)
					return
				}
				wrote.Do(func() { close(first) })
				keepUp(service, artifactID, peer.Doc, stopped)
				time.Sleep(rand.N(2 * time.Millisecond))
			}
		}
	})
	testcleanup.Add(t, func() {
		close(stopped)
		done.Wait()
		awaitPeerApplied(t, service, artifactID, peer)
		if !stoppedTyping() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
			t.Errorf("wait for the peer's updates to reach persistence: %v", err)
		}
		if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
			t.Errorf("wait for the peer's updates to become durable: %v", err)
		}
	})
	select {
	case <-first:
	case <-ended:
		t.Fatalf("the peer stopped writing before it sent a %s", label)
	case <-testwait.Context(t).Done():
		t.Fatalf("the peer sent no %s by the test's give-up", label)
	}
	waitFor(t, 10*time.Second, "the room to load", func() bool {
		return service.srv.GetDoc(artifactID) != nil
	})
	return peer.Doc.ClientID()
}

const (
	typingLead    = 16
	typingBacklog = 16
)

func keepUp(service *Service, artifactID string, peer *crdt.Doc, stopped <-chan struct{}) {
	client := peer.ClientID()
	sent := peer.StateVector().Clock(client)
	state := service.room(artifactID)
	for {
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			return
		}
		state.mu.Lock()
		unstored := int64(state.pendingUpdates)
		state.mu.Unlock()
		unstored += state.durableAppends.Load()
		if sent <= room.StateVector().Clock(client)+typingLead && unstored <= typingBacklog {
			return
		}
		select {
		case <-stopped:
			return
		case <-time.After(100 * time.Microsecond):
		}
	}
}

func awaitPeerApplied(t *testing.T, service *Service, artifactID string, peer *docstest.Peer) {
	t.Helper()
	client := peer.Doc.ClientID()
	sent := peer.Doc.StateVector().Clock(client)
	held := func() (clock uint64, present bool) {
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			return 0, false
		}
		return room.StateVector().Clock(client), true
	}
	ended := false
	waitFor(t, 0, "the room to apply the peer's last update, or the peer's reader to end", func() bool {
		select {
		case <-peer.Ended:
			ended = true
			return true
		default:
		}
		clock, present := held()
		return present && clock >= sent
	})
	if !ended {
		for drained := false; !drained; {
			select {
			case <-peer.Answers:
			default:
				drained = true
			}
		}
		if err := peer.AskForDocument(); err != nil {
			return
		}
		waitFor(t, 0, "the room to answer the peer's ask sent after its last update, or the peer's reader to end", func() bool {
			select {
			case <-peer.Answers:
				return true
			case <-peer.Ended:
				return true
			default:
				return false
			}
		})
		return
	}
	clock, present := held()
	if present && clock >= sent {
		return
	}
	room := fmt.Sprintf("the room holds clock %d of the peer's %d", clock, sent)
	if !present {
		room = fmt.Sprintf("the room is gone, and the peer had made clock %d", sent)
	}
	if gaveUp, err := peer.ReaderGaveUp(); gaveUp {
		t.Errorf("the peer's reader stopped at %s with its socket still open, before the room applied its last update: %v; %s",
			peer.EndedAt().Format(time.RFC3339Nano), err, room)
		return
	}
	dropped, readErr := peer.DroppedWithoutCloseFrame()
	t.Errorf("the peer's connection ended at %s before the room applied its last update: %s; close frame %d, close code %d, dropped without a close frame %t, read error: %v",
		peer.EndedAt().Format(time.RFC3339Nano), room, peer.CloseFrame(), peer.CloseCode(), dropped, readErr)
}

var useIndependentFixtures atomic.Bool

func compareIndependentFixtures(t *testing.T, run func(*testing.T)) {
	t.Helper()
	t.Cleanup(func() { useIndependentFixtures.Store(false) })
	for pair := range 3 {
		arms := []bool{false, true}
		if pair%2 != 0 {
			arms[0], arms[1] = arms[1], arms[0]
		}
		for _, independent := range arms {
			name := "reused"
			if independent {
				name = "independent"
			}
			useIndependentFixtures.Store(independent)
			started := time.Now()
			if !t.Run(fmt.Sprintf("pair_%d_%s", pair+1, name), run) {
				t.FailNow()
			}
			t.Logf("fixture pair %d: %s %v", pair+1, name, time.Since(started))
		}
	}
}
