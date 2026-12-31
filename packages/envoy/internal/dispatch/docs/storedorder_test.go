package docs

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var storedOrderRounds = flag.Int("stored-order-rounds", 12, "rounds of agent writes TestStoredOrderSoak runs under typing peers")

var (
	storedOrderAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	storedOrderBob   = model.Actor{Kind: "user", ID: "bob"}
)

type craftedHistory struct {
	t          *testing.T
	database   *store.Store
	artifactID string
	doc        *crdt.Doc
	next       int64
}

func newCraftedHistory(t *testing.T, markdown string) *craftedHistory {
	t.Helper()
	database := storetest.Open(t)
	history := &craftedHistory{t: t, database: database, artifactID: createDocument(t, database, "# First"), doc: crdt.New(crdt.WithClientID(7)), next: 1}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the history's document: %v", err)
	}
	history.store(history.change(func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			t.Errorf("write the history's document: %v", err)
		}
	}), true)
	return history
}

func (h *craftedHistory) change(write func(txn *crdt.Transaction, fragment *crdt.YXmlFragment)) []byte {
	h.t.Helper()
	var update []byte
	unsubscribe := h.doc.OnUpdate(func(made []byte, _ any) { update = append([]byte(nil), made...) })
	defer unsubscribe()
	fragment := h.doc.GetXmlFragment(fragmentName)
	h.doc.Transact(func(txn *crdt.Transaction) { write(txn, fragment) })
	if update == nil {
		h.t.Fatal("the history's change made no update")
	}
	return update
}

func (h *craftedHistory) edit(edit func(*pmdoc.Node) *pmdoc.Node) []byte {
	h.t.Helper()
	tree, err := treeOf(h.doc)
	if err != nil {
		h.t.Fatalf("read the history's document: %v", err)
	}
	next := edit(tree)
	return h.change(func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
		if err := pmdoc.Update(txn, fragment, next); err != nil {
			h.t.Errorf("edit the history's document: %v", err)
		}
	})
}

func (h *craftedHistory) store(update []byte, contentChanged bool) int64 {
	h.t.Helper()
	return h.storeAt(update, contentChanged, time.Now())
}

func (h *craftedHistory) storeAt(update []byte, contentChanged bool, createdAt time.Time) int64 {
	h.t.Helper()
	version := h.next
	h.next++
	if _, err := h.database.Pool.Exec(context.Background(), `
		insert into doc_updates (artifact_id, version, update, content_changed, created_at) values ($1, $2, $3, $4, $5)
	`, h.artifactID, version, update, contentChanged, createdAt); err != nil {
		h.t.Fatalf("store update %d: %v", version, err)
	}
	return version
}

func (h *craftedHistory) markdown() string {
	h.t.Helper()
	markdown, err := renderDocument(h.doc)
	if err != nil {
		h.t.Fatalf("render the history's document: %v", err)
	}
	return markdown
}

func (h *craftedHistory) version(markdown string, docUpdateVersion int64) {
	h.t.Helper()
	if _, err := h.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
		select $1, coalesce(max(number), 0) + 1, $2, '[]', $3 from artifact_versions where artifact_id = $1
	`, h.artifactID, markdown, docUpdateVersion); err != nil {
		h.t.Fatalf("record a version at update %d: %v", docUpdateVersion, err)
	}
}

func (h *craftedHistory) compactThrough(version int64) {
	h.t.Helper()
	ageUpdatesThrough(h.t, h.database, h.artifactID, version, time.Hour)
	if result := compactUnderTail(h.t, NewPgVersioned(h.database), h.artifactID); result.outcome != compactCompacted {
		h.t.Fatalf("compaction through update %d = %+v, want the rows below it folded", version, result)
	}
}

func (h *craftedHistory) check(since time.Time) StoredOrderReport {
	h.t.Helper()
	report, err := CheckStoredOrder(context.Background(), h.database.Pool, h.artifactID, since)
	if err != nil {
		h.t.Fatalf("check the stored order: %v", err)
	}
	return report
}

func onlyMismatch(t *testing.T, report StoredOrderReport, kind StoredOrderMismatchKind) StoredOrderMismatch {
	t.Helper()
	if report.Refused != "" || len(report.Mismatches) != 1 || report.Mismatches[0].Kind != kind {
		t.Fatalf("report = %+v, want exactly one %s mismatch", report, kind)
	}
	return report.Mismatches[0]
}

// If this test fails because it is brittle, delete it.
func TestStoredOrderChecker(t *testing.T) {
	t.Parallel()
	const seed = "First.\n\nSecond.\n"

	t.Run("a history that replays passes", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		edited := history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		history.version(history.markdown(), edited)
		marks := history.doc.GetMap(marksMapName)
		marked := history.store(history.change(func(txn *crdt.Transaction, _ *crdt.YXmlFragment) {
			marks.Set(txn, "m1", map[string]any{"kind": "comment"})
		}), false)
		history.version(history.markdown(), marked)
		// Version 2 is stored as a delta of version 3, stamped as this renderer version's: the
		// checker hashes the text it reconstructs (versions.TextOf), and a read of its null markdown
		// would hash no text at all, a mismatch this build's own stamp leaves no respelled reading
		// to excuse (judgeRespelledVersions reads only another renderer's or an unstamped version).
		if _, err := history.database.Pool.Exec(context.Background(),
			`update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = 2`,
			history.artifactID, pmdoc.RendererVersion); err != nil {
			t.Fatalf("stamp version 2 with this renderer version: %v", err)
		}
		turnIntoDelta(t, history.database, history.artifactID, 2)
		report := history.check(time.Time{})
		if !report.Clean() || report.Base != 1 || report.UpdatesChecked != 2 || report.UpdatesSkipped != 0 || report.VersionsChecked != 2 || report.VersionsSkipped != 1 {
			t.Fatalf("report = %+v, want a clean check of two updates and two versions, the fixture version skipped", report)
		}
	})

	t.Run("a check that compares nothing is not clean", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		if report := history.check(time.Time{}); report.Checked() || report.Clean() || len(report.Mismatches) != 0 {
			t.Fatalf("report of a history holding only its base = %+v, want unchecked and not clean", report)
		}
		history.version(history.markdown(), history.store(history.edit(replaceRun("Second.", "Second, edited.")), true))
		if report := history.check(time.Now().Add(time.Hour)); report.Checked() || report.Clean() || report.UpdatesSkipped != 1 {
			t.Fatalf("report with every row before since = %+v, want one update skipped, unchecked and not clean", report)
		}
	})

	t.Run("a wrong class", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		edited := history.store(history.edit(replaceRun("Second.", "Second, edited.")), false)
		mismatch := onlyMismatch(t, history.check(time.Time{}), StoredOrderClass)
		if mismatch.Update != edited || mismatch.StoredClass || !mismatch.ExpectedClass {
			t.Fatalf("mismatch = %+v, want update %d stored false, expected true", mismatch, edited)
		}
	})

	t.Run("a version at the wrong update", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		history.version(history.markdown(), 1)
		mismatch := onlyMismatch(t, history.check(time.Time{}), StoredOrderVersion)
		if mismatch.DocUpdateVersion != 1 || !mismatch.FoldRenders || mismatch.FoldMD5 == mismatch.StoredMD5 {
			t.Fatalf("mismatch = %+v, want the version at update 1 holding other text than the fold there", mismatch)
		}
	})

	t.Run("an unrenderable prefix", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		before := history.markdown()
		outside := history.store(history.change(func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
			fragment.InsertElement(txn, 0, crdt.NewYXmlElement("callout"))
		}), false)
		history.version(before, outside)
		report := history.check(time.Time{})
		if report.Refused != "" || len(report.Mismatches) != 2 {
			t.Fatalf("report = %+v, want a class and a version mismatch", report)
		}
		class, version := report.Mismatches[0], report.Mismatches[1]
		if class.Kind != StoredOrderClass || class.Update != outside || !class.ExpectedClass {
			t.Fatalf("class mismatch = %+v, want update %d expected true: a side that does not render is a change", class, outside)
		}
		if version.Kind != StoredOrderVersion || version.FoldRenders {
			t.Fatalf("version mismatch = %+v, want a fold that does not render", version)
		}
	})

	t.Run("an update stored ahead of one it depends on", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		dependency := history.edit(replaceRun("Second.", "Second, edited."))
		dependent := history.store(history.edit(replaceRun("edited", "edited again")), false)
		history.store(dependency, true)
		mismatch := onlyMismatch(t, history.check(time.Time{}), StoredOrderPending)
		if mismatch.Update != dependent || mismatch.ParkedItems == 0 {
			t.Fatalf("mismatch = %+v, want update %d leaving parked items", mismatch, dependent)
		}
	})

	t.Run("a parked edit a later update carries again", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		before := history.doc.StateVector()
		history.edit(replaceRun("Second.", "Second, edited."))
		history.store(history.edit(replaceRun("edited", "edited again")), false)
		history.version(history.markdown(), history.store(crdt.EncodeStateAsUpdateV1(history.doc, before), true))
		report := history.check(time.Time{})
		if !report.Clean() || report.UpdatesAwaitingPredecessor != 0 {
			t.Fatalf("report = %+v, want a clean check with nothing awaiting", report)
		}
	})

	t.Run("an update whose predecessor is not stored", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		history.edit(replaceRun("Second.", "Second, edited."))
		history.store(history.edit(replaceRun("edited", "edited again")), false)
		report := history.check(time.Time{})
		if !report.Clean() || report.UpdatesAwaitingPredecessor != 1 {
			t.Fatalf("report = %+v, want a clean check with one update awaiting its predecessor", report)
		}
	})

	t.Run("a compacted base", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		edited := history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		history.version(history.markdown(), edited)
		again := history.store(history.edit(replaceRun("First.", "First, edited.")), true)
		history.version(history.markdown(), again)
		if _, err := NewPgVersioned(history.database).Compact(context.Background(), history.artifactID, 2); err != nil {
			t.Fatalf("compact the history: %v", err)
		}
		if report := history.check(time.Time{}); !report.Clean() || report.Base != edited || report.UpdatesChecked != 1 || report.VersionsChecked != 2 || report.VersionsSkipped != 1 {
			t.Fatalf("report = %+v, want a clean check from base %d", report, edited)
		}
		wrong := history.store(history.edit(replaceRun("Second, edited.", "Second.")), false)
		if mismatch := onlyMismatch(t, history.check(time.Time{}), StoredOrderClass); mismatch.Update != wrong {
			t.Fatalf("mismatch = %+v, want update %d", mismatch, wrong)
		}
	})

	t.Run("versions on both sides of a base compacted inside the window", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		since := time.Now().Add(-time.Minute)
		history.version(history.markdown(), 1)
		edited := history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		history.version(history.markdown(), edited)
		again := history.store(history.edit(replaceRun("First.", "First, edited.")), true)
		history.version(history.markdown(), again)
		history.compactThrough(edited)
		report := history.check(since)
		if !report.Clean() || report.Base != edited || report.UpdatesChecked != 1 || report.VersionsChecked != 2 || report.VersionsCompacted != 1 || report.VersionsSkipped != 1 {
			t.Fatalf("report = %+v, want a clean check from base %d of one update and the two versions at or above it, the one below it counted", report, edited)
		}
	})

	t.Run("every version inside the window below the base", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		since := time.Now().Add(-time.Minute)
		history.version(history.markdown(), 1)
		folded := history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		history.store(history.edit(replaceRun("First.", "First, edited.")), true)
		history.store(history.edit(replaceRun("Second, edited.", "Second, again.")), true)
		history.compactThrough(folded)
		report := history.check(since)
		if report.Checked() || report.Clean() || report.UpdatesChecked != 2 || report.VersionsChecked != 0 || report.VersionsCompacted != 1 {
			t.Fatalf("report = %+v, want two updates measured, no version compared, and the document unchecked: its only version inside the window is below base %d", report, folded)
		}
	})

	t.Run("a prune checkpoint", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		if _, err := history.database.Pool.Exec(context.Background(), `
			insert into doc_checkpoints (artifact_id, ceiling) values ($1, 1)
		`, history.artifactID); err != nil {
			t.Fatalf("checkpoint a prune: %v", err)
		}
		if report := history.check(time.Time{}); report.Refused == "" || report.Clean() {
			t.Fatalf("report = %+v, want the document refused", report)
		}
	})

	t.Run("a finished prune", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		edited := history.edit(replaceRun("Second.", "Second, edited."))
		history.store(edited, true)
		again := history.edit(replaceRun("First.", "First, edited."))
		history.version(history.markdown(), history.store(again, true))
		if err := NewPgVersioned(history.database).PruneAfter(context.Background(), history.artifactID, 1, nil); err != nil {
			t.Fatalf("prune the history: %v", err)
		}
		if report := history.check(time.Time{}); report.Refused == "" {
			t.Fatalf("report = %+v, want the document refused: a version names an update the prune removed", report)
		}
		history.next = 2
		history.version(seed, history.store(edited, true))
		history.store(again, true)
		if report := history.check(time.Time{}); report.Refused == "" {
			t.Fatalf("report = %+v, want the document refused: a later version records an earlier update", report)
		}
	})

	t.Run("rows before the since time", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		old := history.storeAt(history.edit(replaceRun("Second.", "Second, edited.")), false, time.Now().Add(-time.Hour))
		history.store(history.edit(replaceRun("First.", "First, edited.")), true)
		if report := history.check(time.Now().Add(-time.Minute)); !report.Clean() || report.UpdatesSkipped != 1 || report.UpdatesChecked != 1 {
			t.Fatalf("report = %+v, want a clean check that skipped update %d", report, old)
		}
		if mismatch := onlyMismatch(t, history.check(time.Time{}), StoredOrderClass); mismatch.Update != old {
			t.Fatalf("mismatch = %+v, want update %d once nothing is skipped", mismatch, old)
		}
	})
}

func TestStoredOrderReadsAVersionOfAnotherRendererVersionAsTheTreeItSpells(t *testing.T) {
	t.Parallel()
	another := pmdoc.RendererVersion - 1
	for _, test := range []struct {
		name     string
		renderer *int
		stored   string
		clean    bool
		delta    bool
	}{
		{"another renderer version's spelling of the fold's tree", &another, respelledLooseList, true, false},
		{"an unstamped version's spelling of the fold's tree", nil, respelledLooseList, true, false},
		{"another renderer version's version of other text", &another, "- first\n- second\n\n- fourth\n", false, false},
		// The respelled version is stored as a delta of a later one, which the check reconstructs
		// (versions.TextOf) before it renders it again; its null markdown would read as no text.
		{"another renderer version's spelling stored as a delta", &another, respelledLooseList, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			history := newCraftedHistory(t, looseList)
			history.version(test.stored, 1)
			versionsAfterFixture := 1
			if test.delta {
				history.version(test.stored, 1)
				versionsAfterFixture = 2
			}
			if _, err := history.database.Pool.Exec(context.Background(), `
				update artifact_versions set renderer_version = $2
				where artifact_id = $1 and number > (select max(number) from artifact_versions where artifact_id = $1) - $3
			`, history.artifactID, test.renderer, versionsAfterFixture); err != nil {
				t.Fatalf("stamp the versions' renderer version: %v", err)
			}
			if test.delta {
				turnIntoDelta(t, history.database, history.artifactID, 2)
			}
			report := history.check(time.Time{})
			if test.clean {
				if !report.Clean() || report.VersionsChecked != versionsAfterFixture {
					t.Fatalf("report = %+v, want a clean check of the %d versions", report, versionsAfterFixture)
				}
				return
			}
			if mismatch := onlyMismatch(t, report, StoredOrderVersion); mismatch.Version != 2 || mismatch.DocUpdateVersion != 1 || !mismatch.FoldRenders {
				t.Fatalf("mismatch = %+v, want version 2 at update 1 holding other text than the fold", mismatch)
			}
		})
	}
}

type storedOrderQuery struct {
	sql  string
	args []any
}

type storedOrderQueryRecorder struct {
	mu      sync.Mutex
	queries []storedOrderQuery
}

func (r *storedOrderQueryRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.queries = append(r.queries, storedOrderQuery{sql: data.SQL, args: slices.Clone(data.Args)})
	r.mu.Unlock()
	return ctx
}

func (r *storedOrderQueryRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *storedOrderQueryRecorder) Queries() []storedOrderQuery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.queries)
}

func TestStoredOrderPagesVersionTextReadsBy128(t *testing.T) {
	t.Parallel()
	history := newCraftedHistory(t, looseList)
	const totalAdded = 140
	another := pmdoc.RendererVersion - 1
	if _, err := history.database.Pool.Exec(context.Background(), `
		with inserted as (
			insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version, renderer_version)
			select $1, n, $2, '[]'::jsonb, 1, $3
			from generate_series(2, $4) n
			returning id
		)
		insert into artifact_version_forms (version_id, schema_version)
		select id, 1 from inserted`,
		history.artifactID, respelledLooseList, another, totalAdded+1); err != nil {
		t.Fatalf("seed 140 respelled versions: %v", err)
	}

	recorder := &storedOrderQueryRecorder{}
	traced := storetest.Traced(t, history.database.Pool, recorder, nil)
	report, err := CheckStoredOrder(context.Background(), traced, history.artifactID, time.Time{})
	if err != nil {
		t.Fatalf("CheckStoredOrder: %v", err)
	}
	if !report.Clean() || report.VersionsChecked != totalAdded {
		t.Fatalf("report = %+v, want clean check of %d versions", report, totalAdded)
	}

	readPages, respelledPages, begins := 0, 0, 0
	for _, q := range recorder.Queries() {
		switch {
		case strings.HasPrefix(strings.ToLower(strings.TrimSpace(q.sql)), "begin"):
			begins++
		case strings.Contains(q.sql, "v.doc_update_version") && strings.Contains(q.sql, "artifact_versions"):
			readPages++
		case strings.Contains(q.sql, "v.number = any($2::int[])"):
			respelledPages++
			if len(q.args) < 2 {
				t.Fatalf("respelled query missing numbers arg: %v", q.args)
			}
			nums, ok := q.args[1].([]int)
			if !ok {
				t.Fatalf("respelled numbers arg type = %T, want []int", q.args[1])
			}
			if len(nums) > 128 {
				t.Errorf("judgeRespelledVersions queried %d versions in one statement, want at most 128", len(nums))
			}
		}
	}
	if begins != 1 {
		t.Errorf("CheckStoredOrder opened %d transactions, want 1", begins)
	}
	if readPages < 2 {
		t.Errorf("readStoredVersions issued %d queries for %d versions, want at least 2 at 128 rows per page", readPages, totalAdded+1)
	}
	if respelledPages < 2 {
		t.Errorf("judgeRespelledVersions issued %d queries for %d respelled versions, want at least 2 at 128 rows per page", respelledPages, totalAdded)
	}
}

func assertStoredOrder(t *testing.T, service *Service, artifactID string) StoredOrderReport {
	t.Helper()
	waitForLandedAppends(t, service, artifactID)
	report, err := CheckStoredOrder(context.Background(), service.store.Pool, artifactID, time.Time{})
	if err != nil {
		t.Fatalf("check the stored order: %v", err)
	}
	if report.Refused != "" {
		t.Errorf("the stored history is refused: %s", report.Refused)
	}
	for _, mismatch := range report.Mismatches {
		t.Errorf("the stored history does not replay: %s", mismatch)
	}
	return report
}

func storedOrderService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	return service, artifactID
}

func heldAppendService(t *testing.T) (service *Service, artifactID string, entered <-chan struct{}, release func()) {
	t.Helper()
	database := storetest.Open(t)
	artifactID = createDocument(t, database, "# First")
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	held := &blockingFirstAppendStore{VersionedStore: NewPgVersioned(database), entered: enteredCh, release: releaseCh}
	service = New(Deps{
		Store:       database,
		Persistence: held,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      time.Hour,
	})
	release = func() {
		if held.released.CompareAndSwap(false, true) {
			close(releaseCh)
		}
	}
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	testcleanup.Add(t, release)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	return service, artifactID, enteredCh, release
}

func awaitHeldAppend(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "bob's append to reach the store", entered)
}

func onFirst(room string, do func()) func(string) {
	var once sync.Once
	return func(name string) {
		if name == room {
			once.Do(do)
		}
	}
}

func TestStoredOrderHeldBrowserEditUnderAnAgentVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	awaitHeldAppend(t, entered)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, agent."}}, storedOrderAgent, nil); err != nil {
			return err
		}
		_, err := service.NamedVersion(ctx, artifactID, "agent's version", storedOrderAgent)
		return err
	}); err != nil {
		t.Fatalf("agent's edit and version: %v", err)
	}
	release()
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderHeldBrowserEditInAParagraphTheAgentDeletes(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	awaitHeldAppend(t, entered)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Find: "Second, bob."}}, storedOrderAgent, nil); err != nil {
		t.Fatalf("agent's deletion: %v", err)
	}
	release()
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderEditAfterTheForkReadIsNotInTheWritesVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	_, token, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document token: %v", err)
	}
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	_, bob := peerEdit(t, room, replaceRun("Second.", "Second, bob."))
	landed := commitAtTheForkRead(t, service, artifactID, room, bob)
	defer func() { service.afterForkRead = nil }()
	var named int
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, agent."}}, storedOrderAgent, &model.EditPrecondition{Document: token}); err != nil {
			return err
		}
		if err := testwait.Receive(t, "bob's commit", landed); err != nil {
			return fmt.Errorf("bob's commit: %w", err)
		}
		result, err := service.NamedVersion(ctx, artifactID, "agent's version", storedOrderAgent)
		named = result.Version.Number
		return err
	}); err != nil {
		t.Fatalf("agent's edit and version: %v", err)
	}
	service.afterForkRead = nil
	if markdown := versionMarkdown(t, service.store, artifactID, named); markdown != "First, agent.\n\nSecond.\n" {
		t.Errorf("the agent's version renders %q, want its edit without bob's later commit", markdown)
	}
	assertStoredOrder(t, service, artifactID)
}

func commitAtTheForkRead(t *testing.T, service *Service, room string, live *crdt.Doc, update []byte) <-chan error {
	t.Helper()
	commit, landed := commitWhenCalled(t, live, update)
	service.afterForkRead = onFirst(room, commit)
	return landed
}

func commitWhenCalled(t *testing.T, live *crdt.Doc, update []byte) (func(), <-chan error) {
	t.Helper()
	landed := make(chan error, 1)
	return func() {
		writer := make(chan uint64, 1)
		go commitAsWaitingWriter(live, update, writer, landed)
		id := testwait.Receive(t, "the peer commit's goroutine to start", writer)
		testwait.Eventually(t, "the peer commit to land or wait on the document's write lock", func() bool {
			return len(landed) > 0 || parkedInDocumentWrite(id)
		})
	}, landed
}

func onFirstSpeculation(t *testing.T, service *Service, run func()) {
	t.Helper()
	once := sync.OnceFunc(run)
	service.afterFirstSpeculation.Store(&once)
	testcleanup.Add(t, func() { service.afterFirstSpeculation.Store(nil) })
}

func removeSecondUnderBob(t *testing.T, service *Service, artifactID string, hook *func(string)) {
	t.Helper()
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	*hook = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	defer func() { *hook = nil }()
	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); err != nil {
		t.Fatalf("agent's replacement: %v", err)
	}
}

func TestStoredOrderEditAfterTheForkReadIntoADeletedParagraph(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	versions := latestVersionNumber(t, service, artifactID)
	service.addConnection(artifactID, 1, storedOrderBob)
	service.afterForkRead = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	_, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent)
	service.afterForkRead = nil
	service.removeConnection(artifactID, 1)
	if !errors.Is(err, errForkReleased) || !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("the agent's replacement answered %v, want errForkReleased (503)", err)
	}
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left the document at version %d, want it still at %d", now, versions)
	}
	assertStoredOrder(t, service, artifactID)
	const want = "First.\n\nSecond, bob.\n"
	if stored := storedMarkdown(t, service.store, artifactID); stored != want {
		t.Errorf("the stored document renders %q, want Bob's edit and nothing of the released write: %q", stored, want)
	}
	if live := residentRoomMarkdown(t, service, artifactID); live != want {
		t.Errorf("the room renders %q, want Bob's edit and nothing of the released write: %q", live, want)
	}
}

func TestStoredOrderEditBetweenCommitAndPublishIntoADeletedParagraph(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	removeSecondUnderBob(t, service, artifactID, &service.afterLiveCommit)
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderSnapshotOverAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	service.addConnection(artifactID, 1, storedOrderBob)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	var release func()
	service.afterCaptureAuthorsTake = onFirst(artifactID, func() {
		release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
	})
	snapshot, err := service.SnapshotVersion(joined, artifactID, alice)
	if err != nil {
		t.Fatalf("snapshot document: %v", err)
	}
	if !snapshot.Wrote || release == nil {
		t.Fatalf("snapshot = %#v, release=%t, want a version and the author-to-copy window", snapshot, release != nil)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit snapshot: %v", err)
	}
	service.afterCaptureAuthorsTake = nil
	release()
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderTwoBrowsersOutOfOrder(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	head := func() persistence.Version {
		version, err := service.persistence.Head(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("read the stored head: %v", err)
		}
		return version
	}
	before := head()
	releaseFirst := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	editAsPeer(t, service, artifactID, replaceRun("bob", "bob and carol"))
	waitFor(t, roomWait(t), "the second peer's update to be stored", func() bool { return head() > before })
	releaseFirst()
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderAcceptWithABrowserEditBetweenItsOperations(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: storedOrderAgent}, "First", nil); err != nil {
		t.Fatalf("mark the suggestion: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	service.addConnection(artifactID, 1, storedOrderBob)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := service.AcceptSuggestion(ctx, artifactID, "", "s1", "Primary", alice); err != nil {
			return fmt.Errorf("accept: %w", err)
		}
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		record := MarkRecord{Kind: "suggestion", By: MarkAuthorOf(storedOrderAgent), CreatedAt: time.Now().UTC().Format(time.RFC3339), Text: "Primary", Resolved: true}
		if err := service.ProjectMark(ctx, artifactID, "s1", record, alice); err != nil {
			return fmt.Errorf("project the margin record: %w", err)
		}
		_, err := service.NamedVersion(ctx, artifactID, "Accepted suggestion", alice)
		return err
	}); err != nil {
		t.Fatalf("accept the suggestion: %v", err)
	}
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderRemeasuredClassMovesCreditAndSettlement(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	removeSecondUnderBob(t, service, artifactID, &service.afterLiveCommit)
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", after, before+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{storedOrderAgent}) {
		t.Errorf("the settlement's version names %+v, want the agent alone: bob's stored update changes nothing", authors)
	}
	assertStoredOrder(t, service, artifactID)
}

func soakTyping(t *testing.T, service *Service, serverURL, artifactID string, gap time.Duration, paused *atomic.Bool) {
	t.Helper()
	peer := connectWriter(t, serverURL, artifactID, "alice")
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	stopped := make(chan struct{})
	var done sync.WaitGroup
	value, _ := typists.LoadOrStore(artifactID, new(atomic.Int64))
	typing := value.(*atomic.Int64)
	typing.Add(1)
	done.Go(func() {
		for {
			var paragraph *crdt.YXmlElement
			var run *crdt.YXmlText
			for _, change := range []func(*crdt.Transaction){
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
			} {
				for paused.Load() {
					select {
					case <-stopped:
						return
					case <-time.After(time.Millisecond):
					}
				}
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
					t.Errorf("send peer update: %v", err)
					return
				}
				keepUp(service, artifactID, peer.Doc, stopped)
				time.Sleep(rand.N(gap))
			}
		}
	})
	testcleanup.Add(t, func() {
		close(stopped)
		done.Wait()
		awaitPeerApplied(t, service, artifactID, peer)
		if typing.Add(-1) > 0 {
			return
		}
		typists.Delete(artifactID)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
			t.Errorf("wait for the peer's updates to reach persistence: %v", err)
		}
		if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
			t.Errorf("wait for the peer's updates to become durable: %v", err)
		}
	})
}

type soakWriteKey struct{}

type soakStore struct {
	VersionedStore
	service  atomic.Pointer[Service]
	unstored atomic.Bool
}

func (s *soakStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	if ctx.Value(soakWriteKey{}) != nil && s.service.Load().unstoredRoomUpdates(room) > 0 {
		s.unstored.Store(true)
	}
	return s.VersionedStore.AppendUpdateTx(ctx, tx, room, update, contentChanged)
}

func (s *Service) unstoredRoomUpdates(room string) int {
	state := s.room(room)
	state.mu.Lock()
	unstored := state.pendingUpdates
	state.mu.Unlock()
	unstored += int(state.durableAppends.Load())
	if live := s.srv.GetDoc(room); live != nil {
		if rendering := s.renderingOf(live); rendering != nil {
			unstored += rendering.log.Pending()
		}
	}
	return unstored
}

func soakWrite(service *Service, write func(ctx context.Context) error) error {
	ctx := context.WithValue(context.Background(), soakWriteKey{}, true)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write's transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// If this test fails because it is brittle, delete it.
func TestStoredOrderSoak(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	watched := &soakStore{VersionedStore: NewPgVersioned(database)}
	service := New(Deps{
		Store:       database,
		Persistence: watched,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      30 * time.Millisecond,
	})
	watched.service.Store(service)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)

	type soakDocument struct {
		id             string
		alpha, charlie string
	}
	var paused atomic.Bool
	paused.Store(true)
	documents := make([]*soakDocument, 2)
	for index := range documents {
		document := &soakDocument{
			id:      createIssueDocument(t, database, index+1, "# Soak"),
			alpha:   "Alpha line.",
			charlie: "Charlie line.",
		}
		seedServiceText(t, service, document.id, "# Soak\n\nAlpha line.\n\nBravo line.\n\nCharlie line.\n")
		documents[index] = document
		for range 2 {
			soakTyping(t, service, server.URL, document.id, 10*time.Millisecond, &paused)
		}
	}

	var latencies []time.Duration
	write := func(write func(ctx context.Context) error) {
		t.Helper()
		started := time.Now()
		if err := soakWrite(service, write); err != nil {
			t.Fatalf("agent write: %v", err)
		}
		latencies = append(latencies, time.Since(started))
	}
	rounds := *storedOrderRounds
	seen := map[string]bool{}
	var mismatches []string
	check := func(when string, since time.Time) bool {
		t.Helper()
		found := false
		for _, document := range documents {
			report, err := CheckStoredOrder(context.Background(), database.Pool, document.id, since)
			if err != nil {
				t.Fatalf("check the stored order: %v", err)
			}
			lines := make([]string, 0, len(report.Mismatches)+1)
			if report.Refused != "" {
				lines = append(lines, "refused: "+report.Refused)
			}
			for _, mismatch := range report.Mismatches {
				lines = append(lines, mismatch.String())
			}
			for _, line := range lines {
				key := document.id + " " + line
				if !seen[key] {
					seen[key] = true
					found = true
					mismatches = append(mismatches, when+": "+key)
				}
			}
		}
		return found
	}
	var counted, mismatching, mismatchingCounted int
	started := time.Now()
	checkedFrom := time.Time{}
	for round := range rounds {
		watched.unstored.Store(false)
		paused.Store(false)
		time.Sleep(5 * time.Millisecond)
		for index, document := range documents {
			switch round % 4 {
			case 0:
				next := fmt.Sprintf("Alpha line %d.", round)
				write(func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, document.id, []model.EditOp{{Op: "replace", Find: document.alpha, With: next}}, storedOrderAgent, nil); err != nil {
						return err
					}
					_, err := service.SnapshotVersion(ctx, document.id, storedOrderAgent)
					return err
				})
				document.alpha = next
			case 1:
				write(func(ctx context.Context) error {
					_, err := service.MarkQuote(ctx, document.id, MarkSpec{Kind: MarkComment, ID: fmt.Sprintf("soak-%d-%d", index, round), By: storedOrderAgent}, "Bravo line.", nil)
					return err
				})
			case 2:
				ask := fmt.Sprintf(":::ask{#soak-ask-%d urgency=\"med\" multiple=\"false\"}\nWhich option in round %d?\n:::\n", round, round)
				write(func(ctx context.Context) error {
					_, err := service.ApplyOps(ctx, document.id, []model.EditOp{{Op: "insert", After: "end", Markdown: ask}}, storedOrderAgent, nil)
					return err
				})
			case 3:
				charlie, alpha := fmt.Sprintf("Charlie line %d.", round), fmt.Sprintf("Alpha line %d, again.", round)
				write(func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, document.id, []model.EditOp{{Op: "replace", Find: document.charlie, With: charlie}}, storedOrderAgent, nil); err != nil {
						return err
					}
					if _, err := service.ApplyOps(ctx, document.id, []model.EditOp{{Op: "replace", Find: document.alpha, With: alpha}}, storedOrderAgent, nil); err != nil {
						return err
					}
					_, err := service.SnapshotVersion(ctx, document.id, storedOrderAgent)
					return err
				})
				document.charlie, document.alpha = charlie, alpha
			}
		}
		paused.Store(true)
		unstored := watched.unstored.Load()
		if unstored {
			counted++
		}
		checking := time.Now()
		if check(fmt.Sprintf("round %d", round), checkedFrom) {
			mismatching++
			if unstored {
				mismatchingCounted++
			}
		}
		checkedFrom = checking.Add(-2 * time.Second)
	}
	check("after the last round", time.Time{})
	elapsed := time.Since(started)
	sorted := slices.Clone(latencies)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	percentile := func(p float64) time.Duration {
		if len(sorted) == 0 {
			return 0
		}
		return sorted[min(len(sorted)-1, int(p*float64(len(sorted))))]
	}
	t.Logf("stored-order soak: rounds=%d counted=%d mismatching_rounds=%d mismatching_counted_rounds=%d mismatches=%d writes=%d write_p50=%s write_p99=%s elapsed=%s",
		rounds, counted, mismatching, mismatchingCounted, len(mismatches), len(latencies), percentile(0.50), percentile(0.99), elapsed.Round(time.Millisecond))
	for index, line := range mismatches {
		if index == 20 {
			t.Logf("... and %d more", len(mismatches)-index)
			break
		}
		t.Logf("%s", line)
	}
	if len(mismatches) > 0 {
		t.Errorf("%d stored rows do not replay over %d rounds (%d counted)", len(mismatches), rounds, counted)
	}
}

func commitAsWaitingWriter(live *crdt.Doc, update []byte, writer chan<- uint64, done chan<- error) {
	writer <- goroutinetest.ID()
	done <- crdt.ApplyUpdateV1(live, update, "peer")
}

func parkedInDocumentWrite(id uint64) bool {
	header := fmt.Sprintf("goroutine %d ", id)
	for _, stack := range goroutinetest.Traces() {
		if !strings.HasPrefix(stack, header) {
			continue
		}
		lock := strings.Index(stack, "sync.(*RWMutex).Lock(")
		return lock >= 0 && strings.Contains(stack[lock:], "crdt.(*Doc).transactInternal(")
	}
	return false
}

func topBlockIDs(tree *pmdoc.Node) []string {
	ids := make([]string, len(tree.Children))
	for index, child := range tree.Children {
		ids[index] = child.ID()
	}
	return ids
}
