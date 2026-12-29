package docs

import (
	"context"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roomLoadComments = 25

const roomLoadYoung = 15

const roomLoadCommentCreatedAt = "2026-10-28T00:00:00Z"

var roomLoadActor = model.Actor{Kind: "user", ID: "alice"}

func BenchmarkRoomLoad(b *testing.B) {
	for _, versions := range []int{1, 30, 60, 120, 240} {
		for _, young := range []int{0, roomLoadYoung} {
			name := fmt.Sprintf("versions=%d/compacted", versions)
			if young > 0 {
				name = fmt.Sprintf("versions=%d/compacted+%dyoung", versions, young)
			}
			var fixture *roomLoadFixture
			var cleanups []func()
			b.Run(name, func(b *testing.B) {
				if fixture == nil {
					fixture = newRoomLoadFixture(roomLoadFixtureTB{TB: b, cleanups: &cleanups}, versions, young)
				}
				fixture.run(b)
			})
			for index := len(cleanups) - 1; index >= 0; index-- {
				cleanups[index]()
			}
		}
	}
}

// BenchmarkColdHeadingInserts grows one document by 16 inserts of a thousand headings each, each a
// write with no room of the document open: it forks the stored document (coldFork) and judges its
// published text at the stored head (lostAtStoredHead). Nothing settles, so each load folds every
// stored update. cpu-ms/op is this process's user and system time over the 16 inserts.
func BenchmarkColdHeadingInserts(b *testing.B) {
	const inserts = 16
	insert := []model.EditOp{{Op: "insert", After: "end", Markdown: strings.Repeat("# a\n", 1_000)}}
	database := storetest.Open(b)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: stagedAhead})
	testcleanup.Add(b, func() {
		if err := docstest.Shutdown(b, context.Background(), service); err != nil {
			b.Errorf("shutdown cold insert benchmark service: %v", err)
		}
	})
	b.ReportAllocs()
	var cpu time.Duration
	for run := range b.N {
		b.StopTimer()
		artifactID := createIssueDocument(b, database, run+1, "# First")
		if _, err := joinedReplaceText(service, artifactID, "Before sentinel.\n", roomLoadActor); err != nil {
			b.Fatalf("seed the document: %v", err)
		}
		if service.roomHeld(artifactID) {
			evictRoomLoadRoom(b, service, artifactID)
		}
		b.StartTimer()
		started := processCPU(b)
		for index := range inserts {
			if _, err := joinedApplyOps(service, artifactID, insert, roomLoadActor, nil); err != nil {
				b.Fatalf("insert %d: %v", index+1, err)
			}
			if service.roomHeld(artifactID) {
				b.Fatalf("insert %d loaded a room of the document, and the inserts after it are not cold", index+1)
			}
		}
		cpu += processCPU(b) - started
	}
	b.ReportMetric(float64(cpu.Milliseconds())/float64(b.N), "cpu-ms/op")
}

func processCPU(tb testing.TB) time.Duration {
	tb.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		tb.Fatalf("read this process's CPU time: %v", err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

type roomLoadFixtureTB struct {
	testing.TB
	cleanups *[]func()
}

func (tb roomLoadFixtureTB) Cleanup(cleanup func()) {
	*tb.cleanups = append(*tb.cleanups, cleanup)
}

type roomLoadFixture struct {
	service    *Service
	artifactID string
	rows       int
}

func newRoomLoadFixture(tb testing.TB, versions, young int) *roomLoadFixture {
	tb.Helper()
	database := storetest.Open(tb)
	ctx := context.Background()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(tb, func() {
		drainToGiveUp(tb, service)
		if err := docstest.Shutdown(tb, context.Background(), service); err != nil {
			tb.Errorf("shutdown room load benchmark service: %v", err)
		}
	})
	versioned, ok := service.persistence.(*PgVersioned)
	if !ok {
		tb.Fatalf("service persistence = %T, want *PgVersioned", service.persistence)
	}
	artifactID := createIssueDocument(tb, database, 1, roomLoadMarkdown(0))

	comments := 0
	if versions >= 30 {
		comments = roomLoadComments
	}
	next := 0
	for version := 1; version <= versions; version++ {
		writeRoomLoadVersion(tb, service, artifactID, version)
		for next < comments && 1+next*(versions-1)/comments == version {
			writeRoomLoadComment(tb, service, artifactID, next)
			next++
		}
	}
	if next != comments {
		tb.Fatalf("wrote %d comments, want %d", next, comments)
	}
	evictRoomLoadRoom(tb, service, artifactID)

	if _, err := database.Pool.Exec(ctx, `update doc_updates set created_at = created_at - interval '1 hour' where artifact_id = $1`, artifactID); err != nil {
		tb.Fatalf("backdate document updates: %v", err)
	}
	if _, err := versioned.Compact(ctx, artifactID, 1); err != nil {
		tb.Fatalf("compact document: %v", err)
	}
	if rows := storedUpdateCount(tb, database, artifactID); rows != 1 {
		tb.Fatalf("compacted document holds %d rows, want 1", rows)
	}

	for version := versions + 1; version <= versions+young; version++ {
		writeRoomLoadVersion(tb, service, artifactID, version)
	}
	evictRoomLoadRoom(tb, service, artifactID)
	fixture := &roomLoadFixture{service: service, artifactID: artifactID, rows: storedUpdateCount(tb, database, artifactID)}
	if fixture.rows != 1+young {
		tb.Fatalf("document holds %d rows after %d young versions, want %d", fixture.rows, young, 1+young)
	}
	return fixture
}

func (fixture *roomLoadFixture) run(b *testing.B) {
	if live := fixture.service.srv.GetDoc(fixture.artifactID); live != nil {
		b.Fatal("the document's room is resident")
	}
	if rows := storedUpdateCount(b, fixture.service.store, fixture.artifactID); rows != fixture.rows {
		b.Fatalf("document holds %d rows, want %d", rows, fixture.rows)
	}
	b.ReportAllocs()
	b.ResetTimer()
	var stateBytes int
	for range b.N {
		_, state := loadStoredRoom(b, fixture.service, fixture.artifactID)
		stateBytes = len(state)
	}
	b.StopTimer()
	b.ReportMetric(float64(fixture.rows), "rows/op")
	b.ReportMetric(float64(stateBytes), "state-bytes/op")
}

func roomLoadMarkdown(version int) string {
	var b strings.Builder
	b.WriteString("# Spec\n\n")
	for p := range 400 {
		if p%20 == 0 {
			fmt.Fprintf(&b, "## Section %d\n\n", p/20)
		}
		rev := 0
		if version > 0 && (p+version)%20 == 0 {
			rev = version
		}
		fmt.Fprintf(&b, "Paragraph %d revision %d: %s\n\n", p, rev, strings.Repeat("lorem ipsum dolor sit amet ", 8))
	}
	return b.String()
}

func writeRoomLoadVersion(tb testing.TB, service *Service, artifactID string, version int) {
	tb.Helper()
	if _, err := joinedReplaceText(service, artifactID, roomLoadMarkdown(version), roomLoadActor); err != nil {
		tb.Fatalf("write version %d: %v", version, err)
	}
}

func writeRoomLoadComment(tb testing.TB, service *Service, artifactID string, index int) {
	tb.Helper()
	markID := fmt.Sprintf("comment-%02d", index)
	quote := fmt.Sprintf("Paragraph %d revision", 8+16*index)
	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: roomLoadActor}, quote, nil); err != nil {
			return err
		}
		return service.ProjectMark(ctx, artifactID, markID, MarkRecord{
			Kind:      "comment",
			By:        ActorRef(roomLoadActor),
			CreatedAt: roomLoadCommentCreatedAt,
			Text:      fmt.Sprintf("Comment %d on this paragraph.", index),
			Replies:   []MarkReply{},
		}, roomLoadActor)
	})
	if err != nil {
		tb.Fatalf("write comment %d: %v", index, err)
	}
}

func evictRoomLoadRoom(tb testing.TB, service *Service, artifactID string) {
	tb.Helper()
	unlock := holdDocumentLock(tb, service.store, artifactID)
	ctx := testwait.Context(tb)
	var evicted error
	testwait.Returns(tb, "the room's eviction to return", func() { evicted = service.Evict(ctx, artifactID) })
	unlock()
	if evicted != nil {
		tb.Fatalf("evict document room: %v", evicted)
	}
	if live := service.srv.GetDoc(artifactID); live != nil {
		tb.Fatal("the document's room is still resident after its eviction")
	}
}
