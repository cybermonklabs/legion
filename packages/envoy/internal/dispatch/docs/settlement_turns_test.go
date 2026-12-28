package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const settlementLimit = 4

// settlementGate holds each settlement of a service once it has its room, and counts how many
// stand there together.
type settlementGate struct {
	mu       sync.Mutex
	standing []chan struct{}
	most     int
	open     bool
}

func holdSettlements(t *testing.T, service *Service) *settlementGate {
	t.Helper()
	gate := &settlementGate{}
	service.afterSettleWarm = func(string) {
		gate.mu.Lock()
		if gate.open {
			gate.mu.Unlock()
			return
		}
		let := make(chan struct{})
		gate.standing = append(gate.standing, let)
		gate.most = max(gate.most, len(gate.standing))
		gate.mu.Unlock()
		<-let
	}
	testcleanup.Add(t, gate.letAll)
	return gate
}

func (g *settlementGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.standing)
}

func (g *settlementGate) letOne() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.standing[0])
	g.standing = g.standing[1:]
}

func (g *settlementGate) letAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = true
	for _, let := range g.standing {
		close(let)
	}
	g.standing = nil
}

// requireFewRunning lets count settlements go one after another, each once as many stand together
// as the limit and what is left allow, and requires that no more than the limit ever did.
func (g *settlementGate) requireFewRunning(t *testing.T, started string, count int) {
	t.Helper()
	for left := count; left > 0; left-- {
		want := min(settlementLimit, left)
		testwait.Until(t, fmt.Sprintf("%d settlements to run, with %d of %d left", want, left, count), func() (int, bool) {
			standing := g.count()
			return standing, standing >= want
		})
		g.letOne()
	}
	g.requireNeverMoreThanTheLimit(t, started)
}

func (g *settlementGate) requireNeverMoreThanTheLimit(t *testing.T, started string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.most > settlementLimit {
		t.Errorf("%d settlements ran at once in one process, started by %s; want at most %d", g.most, started, settlementLimit)
	}
}

func oweSettlement(t *testing.T, service *Service, database *store.Store, issue int) string {
	t.Helper()
	artifactID := createIssueDocument(t, database, issue, "before")
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ReplaceText(ctx, artifactID, "after\n", model.Actor{Kind: "user", ID: "alice"}, nil)
		return err
	}); err != nil {
		t.Fatalf("write document %s: %v", artifactID, err)
	}
	owes, err := settlementPending(context.Background(), database.Pool, artifactID)
	if err != nil || !owes {
		t.Fatalf("document %s owes a settlement = %t, %v; want true", artifactID, owes, err)
	}
	return artifactID
}

// If this test fails because it is brittle, delete it.
func TestAProcessRunsFourSettlementsAtMostHoweverTheyStart(t *testing.T) {
	t.Parallel()
	const each, closingIssues = 50, 10
	database := storetest.Open(t)
	service, _ := newHeldAppendsService(t, database)
	service.issueSettleBudget = time.Hour
	holdRoomsResident(t, service)

	var timed, left, closed []string
	for index := range each {
		timed = append(timed, oweSettlement(t, service, database, 1))
		left = append(left, oweSettlement(t, service, database, 2))
		closed = append(closed, oweSettlement(t, service, database, 10+index%closingIssues))
	}
	gate := holdSettlements(t, service)

	var running sync.WaitGroup
	for _, artifactID := range timed {
		service.settleAfter(artifactID, time.Millisecond)
	}
	for _, artifactID := range left {
		running.Go(func() { service.settleLastPeer(context.Background(), artifactID) })
	}
	for issue := range closingIssues {
		running.Go(func() {
			if err := service.SettleIssueDocuments(context.Background(), fmt.Sprintf("DOC-%d", 10+issue)); err != nil {
				t.Errorf("settle the documents of DOC-%d as it closes: %v", 10+issue, err)
			}
		})
	}
	gate.requireFewRunning(t, "timers, last browsers leaving and closing issues", len(timed)+len(left)+len(closed))
	testwait.Returns(t, "the settlements that a caller waits for", running.Wait)
	awaitVersionsOwed(t, database, slices.Concat(timed, left, closed))
}

// awaitVersionsOwed waits until each document that oweSettlement wrote has the version that it owed.
func awaitVersionsOwed(t *testing.T, database *store.Store, documents []string) {
	t.Helper()
	testwait.Until(t, "every document to have the version that it owed (those without)", func() ([]string, bool) {
		without := documentsWhere(t, database, documents, `not exists (
			select 1 from artifact_versions v where v.artifact_id = owed.id and v.number > 1)`)
		return without, len(without) == 0
	})
}

func documentsWhere(t *testing.T, database *store.Store, documents []string, condition string) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.ReadingContext(t),
		`select owed.id::text from unnest($1::uuid[]) as owed(id) where `+condition, documents)
	if err != nil {
		t.Fatalf("read the documents: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the documents: %v", err)
	}
	return found
}

// If this test fails because it is brittle, delete it.
func TestAStoppingProcessRunsFourSettlementsAtMostAndLeavesTheRestOwed(t *testing.T) {
	t.Parallel()
	const owing = 50
	database := storetest.Open(t)
	service, _ := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	documents := make([]string, owing)
	for index := range documents {
		documents[index] = oweSettlement(t, service, database, 1)
	}
	gate := holdSettlements(t, service)

	stopped := make(chan error, 1)
	go func() { stopped <- service.Shutdown(context.Background()) }()
	testwait.Until(t, "the stop to run as many settlements as the limit allows", func() (int, bool) {
		standing := gate.count()
		return standing, standing >= settlementLimit
	})
	for returned := false; !returned; {
		testwait.Until(t, "another settlement of the stop to run, or the stop to return", func() (int, bool) {
			select {
			case err := <-stopped:
				returned = true
				if err != nil {
					t.Errorf("stop the service: %v", err)
				}
				return 0, true
			default:
			}
			standing := gate.count()
			return standing, standing > 0
		})
		if !returned {
			gate.letOne()
		}
	}
	gate.requireNeverMoreThanTheLimit(t, "the stop")

	if lost := documentsWhere(t, database, documents, `
		not exists (select 1 from artifact_versions v where v.artifact_id = owed.id and v.number > 1)
		and not exists (select 1 from doc_settlements_pending p where p.artifact_id = owed.id)`); len(lost) > 0 {
		t.Errorf("%d documents have neither the version that they owed nor a row that says they owe it: %v", len(lost), lost)
	}
	next := newTestServiceOn(t, database)
	if err := next.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("run the next process's pass over what is owed: %v", err)
	}
	awaitVersionsOwed(t, database, documents)
}

const settlementsLongestWait = 60 * time.Second

func typeWord(t *testing.T, browser *docstest.Peer, word string) {
	t.Helper()
	fragment := browser.Doc.GetXmlFragment(fragmentName)
	if _, err := browser.Send(func(txn *crdt.Transaction) {
		insertParagraphIn(txn, fragment, len(fragment.Children()), "typed-"+word, word)
	}); err != nil {
		t.Fatalf("type %s: %v", word, err)
	}
}

func newestVersion(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	return nextVersionNumber(t, database, artifactID) - 1
}

// If this test fails because it is brittle, delete it.
func TestADocumentEditedWithoutAPauseGetsAVersion(t *testing.T) {
	t.Parallel()
	const gap = time.Second
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	fake := clocktest.New(time.Now())
	service, server := newTestServiceInstanceOnClock(t, database, nil, fake)
	service.settle = DefaultSettle
	seedServiceText(t, service, artifactID, "before")
	browser := connectBrowser(t, server.URL, artifactID, "alice")

	before := newestVersion(t, database, artifactID)
	first := fake.Now()
	latest := first.Add(settlementsLongestWait)
	var typed []string
	versionAt := time.Duration(-1)
	for elapsed := time.Duration(0); elapsed <= settlementsLongestWait+DefaultSettle; elapsed += gap {
		word := fmt.Sprintf("word%03d", len(typed))
		typed = append(typed, word)
		typeWord(t, browser, word)
		quiet := fake.Now().Add(DefaultSettle)
		fake.AwaitArmedWhere(t, fmt.Sprintf("the settlement to be armed after %s", word), func(armed []time.Time) bool {
			return slices.ContainsFunc(armed, quiet.Equal) || slices.ContainsFunc(armed, latest.Equal)
		})
		waitForLandedAppends(t, service, artifactID)
		if elapsed == settlementsLongestWait/2 {
			if err := service.resumeOwedSettlements(context.Background(), 0); err != nil {
				t.Fatalf("run the pass that resumes owed settlements: %v", err)
			}
		}
		fake.Advance(gap)
		if versionAt < 0 && newestVersion(t, database, artifactID) > before {
			versionAt = fake.Now().Sub(first)
		}
	}
	if versionAt < 0 {
		t.Errorf("a document edited each %v has no new version %v after the first edit, want one within %v",
			gap, fake.Now().Sub(first), settlementsLongestWait)
	}

	fake.Advance(DefaultSettle)
	version := testwait.Until(t, "the document to get a version once the edits stop", func() (int, bool) {
		version := newestVersion(t, database, artifactID)
		return version, version > before
	})
	text := storedMarkdown(t, database, artifactID)
	for _, word := range typed {
		if strings.Count(text, word) != 1 {
			t.Errorf("version %d's document holds %s %d times, want once", version, word, strings.Count(text, word))
		}
	}
}
