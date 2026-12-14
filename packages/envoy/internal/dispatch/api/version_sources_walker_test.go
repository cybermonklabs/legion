package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The bootstrap_walker group of the capture harness: the lease-free walker
// (docs.Service.RunCaptureBootstrap), its per-document visit and the on-demand visit
// (docs.Service.VisitCaptureInputs), over the Keeps the release before wrote. Each cell has a
// database of its own, whose documents the API server writes as an agent's session does; the
// release before's Keeps are plain decision_keeps rows, which the Keep invalidation triggers leave
// owed. Each walker process is a document service of its own on that database, on a fake clock the
// cell moves, so no cell waits on the wall clock. A version unit has no recovery route in this
// build, so every cell here is about Keeps.

func TestVersionSourceBootstrapWalkerGroup(t *testing.T) {
	t.Parallel()
	versionSourceGroupBootstrapWalker(t)
}

func versionSourceGroupBootstrapWalker(t *testing.T) {
	for _, cell := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"legacy Keeps reach a terminal class by their bytes, never by changed_version", walkerCellLegacyKeepClasses},
		{"two processes never claim one page", walkerCellPagesAreClaimedOnce},
		{"a stop between batches leaves the unrecorded units owed and records none twice", walkerCellStopBetweenBatches},
		{"a unit cut after another of its batch is recorded in the next batch with no over-bound row", walkerCellCutInsideABatch},
		{"a lone unit cut at the unit deadline stays owed with one over-bound row until it is due again", walkerCellLoneUnitOverBound},
		{"a lone unit whose unlocked read passes its bound stays owed with an over-bound row", walkerCellSnapshotOverBound},
		{"a cut during the owner lock wait or after a late lock writes no over-bound row", walkerCellLockWaitIsContention},
		{"two walkers and an on-demand visit record one unit once", walkerCellOneRecordAcrossVisits},
		{"a Keep replaced after the unlocked read is not recorded by that visit", walkerCellReplacedAfterRead},
		{"a Keep the release before writes after the walker rested is visited at its recheck", walkerCellRecheckVisitsNewKeep},
		{"a held walker claims no page and an on-demand visit still records", walkerCellHeldWalker},
		{"a removed document's capture rows go at the next timed retirement page", walkerCellRetirementOfARemovedDocument},
		{"a removal that deletes its capture rows in its own transaction commits and leaves none", walkerCellRemovalInItsTransaction},
		{"the source view answers the stored record or an unvisited version", walkerCellSourceView},
	} {
		t.Run(cell.name, func(t *testing.T) {
			t.Parallel()
			cell.run(t)
		})
	}
}

// walkerStart is the moment every walker process's fake clock starts at.
var walkerStart = time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC)

// walkerRig is a cell's database, the API server that writes its documents, and its issue.
type walkerRig struct {
	handler  http.Handler
	database *store.Store
	issue    model.Issue
}

// newWalkerRig builds a cell's rig. No settlement runs on its server: one would take the issue's
// owner lock, and the cells that hold that lock count the sessions waiting on it as their visits.
func newWalkerRig(t *testing.T) walkerRig {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	return hookRig(t, handler, database)
}

// decisionsMarkdown is an agent's document of one decision for each of words, d1 holding the
// first.
func decisionsMarkdown(words ...string) string {
	var markdown strings.Builder
	for index, said := range words {
		fmt.Fprintf(&markdown, ":::decision{#d%d}\n%s\n:::\n\n", index+1, said)
	}
	return markdown.String()
}

// writeDecisions writes, as an agent's session, the issue's document name (whose slug is slug)
// holding one decision for each of words, a new version of it where the issue already holds it.
func (rig walkerRig) writeDecisions(t *testing.T, name, slug string, words ...string) decisionDocument {
	t.Helper()
	path := "/api/v1/issues/" + rig.issue.Key + "/artifacts"
	body := map[string]any{"name": name, "content": decisionsMarkdown(words...), "actor": sessionActor()}
	want := http.StatusCreated
	if base := uploadBaseNamed(t, rig.handler, path, name); base != nil {
		body["precondition"], want = base, http.StatusOK
	}
	response := sessionRequest(t, rig.handler, http.MethodPost, path, body)
	if response.Code != http.StatusCreated && response.Code != want {
		t.Fatalf("write %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return readDecisionDocument(t, rig.database, rig.issue.Key, slug)
}

// served is the decision at block of document as every read of it answers it
// (decisionread.Decisions): its words and the text sum a Keep of it posts.
func (rig walkerRig) served(t *testing.T, document decisionDocument, block string) (words, sum string) {
	t.Helper()
	decisions, err := decisionread.Decisions(context.Background(), rig.database.Pool, model.Actor{Kind: "user", ID: "alice"},
		[]decisionread.Node{{Kind: refs.BlockNodeKind, ID: document.address(block)}})
	if err != nil || len(decisions) != 1 {
		t.Fatalf("read the decision %s: %d decisions, %v", document.address(block), len(decisions), err)
	}
	return decisions[0].Text, decisions[0].TextSHA256
}

// keepAsTheReleaseBefore keeps block of artifactID at sum as the release before this one does: a
// decision_keeps row alone, which the Keep invalidation triggers leave owed its input. It answers
// the row as written.
func (rig walkerRig) keepAsTheReleaseBefore(t *testing.T, artifactID, block, sum, keeper string) store.OwedKeep {
	t.Helper()
	keep := store.OwedKeep{ArtifactID: artifactID, BlockID: block}
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, 1, $4)
		on conflict (artifact_id, block_id) do update
			set text_sha256 = excluded.text_sha256, kept_by = excluded.kept_by, kept_at = now()
		returning text_sha256, changed_version, kept_by, kept_at`, artifactID, block, sum, keeper).
		Scan(&keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt); err != nil {
		t.Fatalf("keep %s of %s as the release before: %v", block, artifactID, err)
	}
	keep.KeptAt = keep.KeptAt.UTC()
	return keep
}

// input is the current input of block's Keep, and whether one stands.
func (rig walkerRig) input(t *testing.T, artifactID, block string) (store.KeepInput, bool) {
	t.Helper()
	input, found, err := store.ReadKeepInput(context.Background(), rig.database.Pool, artifactID, block)
	if err != nil {
		t.Fatalf("read the input of %s of %s: %v", block, artifactID, err)
	}
	return input, found
}

// awaitInput waits until block's Keep holds an input, and answers it.
func (rig walkerRig) awaitInput(t *testing.T, artifactID, block string) store.KeepInput {
	t.Helper()
	return testwait.Until(t, "the input of "+block, func() (store.KeepInput, bool) {
		return rig.input(t, artifactID, block)
	})
}

// requireOwed fails unless block's Keep holds no input.
func (rig walkerRig) requireOwed(t *testing.T, what, artifactID, block string) {
	t.Helper()
	if input, found := rig.input(t, artifactID, block); found {
		t.Errorf("%s: the Keep of %s holds a %s input, want it owed", what, block, input.Basis)
	}
}

// overBound is the over-bound attempt row of each Keep of artifactID, by block id.
type overBoundRow struct {
	bound, build string
	at           time.Time
}

func (rig walkerRig) overBound(t *testing.T, artifactID string) map[string]overBoundRow {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		select unit_key, bound, recording_build, attempted_at from capture_over_bound_attempts
		where artifact_id = $1::uuid and unit_kind = 'keep'`, artifactID)
	if err != nil {
		t.Fatalf("read the over-bound attempts of %s: %v", artifactID, err)
	}
	held := map[string]overBoundRow{}
	for rows.Next() {
		var key string
		var row overBoundRow
		if err := rows.Scan(&key, &row.bound, &row.build, &row.at); err != nil {
			t.Fatalf("read an over-bound attempt of %s: %v", artifactID, err)
		}
		row.at = row.at.UTC()
		held[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the over-bound attempts of %s: %v", artifactID, err)
	}
	return held
}

// exec runs statement on the cell's database, failing t on its error.
func (rig walkerRig) exec(t *testing.T, what, statement string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// count is the one number statement answers.
func (rig walkerRig) count(t *testing.T, statement string, args ...any) int {
	t.Helper()
	var n int
	if err := rig.database.Pool.QueryRow(context.Background(), statement, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", statement, err)
	}
	return n
}

// walkerProcess is one process of a cell: a document service of its own on the cell's database,
// on its own fake clock, with the log it writes as JSON lines.
type walkerProcess struct {
	service *docs.Service
	clock   *clocktest.Fake
	logs    *logtest.Buffer
}

func (rig walkerRig) process(t *testing.T, build string, start time.Time, holds ...*visitHold) walkerProcess {
	t.Helper()
	logs := &logtest.Buffer{}
	fake := clocktest.New(start)
	service := docs.New(docs.Deps{
		Store: rig.database, Clock: fake, BuildCommit: build, Logger: slog.New(slog.NewJSONHandler(logs, nil)),
		NoCompactionQueue: true,
		CaptureVisitPause: func(ctx context.Context, point docs.CaptureVisitPoint) {
			for _, hold := range holds {
				hold.pause(ctx, point)
			}
		},
	})
	shutDownAtEnd(t, service)
	return walkerProcess{service: service, clock: fake, logs: logs}
}

// walk runs the process's walker until the cell ends or stop is called, which returns once the
// walker has.
func (p walkerProcess) walk(t *testing.T, options docs.CaptureBootstrap) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.service.RunCaptureBootstrap(ctx, options)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, "the walker to return", done)
		})
	}
	testcleanup.Add(t, stop)
	return stop
}

// visit runs an on-demand visit of artifactID on a goroutine of its own and answers the channel
// its answer arrives on.
func (p walkerProcess) visit(ctx context.Context, artifactID string) <-chan visitAnswer {
	answered := make(chan visitAnswer, 1)
	go func() {
		visit, err := p.service.VisitCaptureInputs(ctx, artifactID)
		answered <- visitAnswer{visit: visit, err: err}
	}()
	return answered
}

type visitAnswer struct {
	visit docs.CaptureVisit
	err   error
}

// awaitRest waits until the walker has armed its next pass, and answers the moment it is armed
// for. A pass's due time is MinGap from the fake's present or past every deadline a visit arms
// on the fake, each of which is at most 5 s after the present; the fake moves only when the cell
// moves it.
func (p walkerProcess) awaitRest(t *testing.T) time.Time {
	t.Helper()
	now := p.clock.Now()
	isPass := func(at time.Time) bool { return at.Equal(now.Add(time.Second)) || at.After(now.Add(5*time.Second)) }
	armed := p.clock.AwaitArmedWhere(t, "the walker's next pass", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, isPass)
	})
	return armed[slices.IndexFunc(armed, isPass)]
}

// lines is each JSON line the process logged that holds every one of keys.
func (p walkerProcess) lines(t *testing.T, keys ...string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(logtest.JSONLines(t, p.logs.String()), func(line map[string]any) bool {
		for _, key := range keys {
			if _, held := line[key]; !held {
				return true
			}
		}
		return false
	})
}

// batches is each committed batch line the process logged: one holding its units and its commit.
func (p walkerProcess) batches(t *testing.T) []map[string]any {
	return p.lines(t, "units", "committed_at")
}

// batchUnits is the units of each committed batch line of the processes, in order.
func batchUnits(t *testing.T, processes ...walkerProcess) [][]string {
	t.Helper()
	var units [][]string
	for _, process := range processes {
		for _, line := range process.batches(t) {
			var held []string
			for _, unit := range line["units"].([]any) {
				held = append(held, unit.(string))
			}
			units = append(units, held)
		}
	}
	return units
}

// visitHold holds a visit at the nth call of point on its process, until the cell releases it or
// the visit's context ends.
type visitHold struct {
	point    docs.CaptureVisitPoint
	nth      int32
	calls    atomic.Int32
	reached  chan struct{}
	released chan struct{}
}

func holdAt(point docs.CaptureVisitPoint, nth int32) *visitHold {
	return &visitHold{point: point, nth: nth, reached: make(chan struct{}), released: make(chan struct{})}
}

func (h *visitHold) pause(ctx context.Context, point docs.CaptureVisitPoint) {
	if point != h.point || h.calls.Add(1) != h.nth {
		return
	}
	close(h.reached)
	select {
	case <-h.released:
	case <-ctx.Done():
	}
}

func (h *visitHold) await(t *testing.T) {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("a visit at call %d of %s", h.nth, h.point), h.reached)
}

func (h *visitHold) release() { close(h.released) }

// awaitLockWaiters waits until n sessions of the cell's database wait on an advisory lock.
func (rig walkerRig) awaitLockWaiters(t *testing.T, n int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d sessions waiting on an owner lock", n), func() bool {
		return rig.count(t, `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())`) >= n
	})
}

// holdOwnerLock takes the issue's owner lock in a transaction of the cell's own, and answers the
// function that ends it.
func (rig walkerRig) holdOwnerLock(t *testing.T) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the issue's owner lock: %v", err)
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(rig.issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("end the holder of the issue's owner lock: %v", err)
			}
		})
	}
	testcleanup.Add(t, release)
	return release
}

// requireRecordedText fails unless input is the recorded text of keep read off words: byte
// provenance, never a native source, bound to keep's row, under its selector and identities, with
// the DecisionContentDigest of the decision those bytes are.
func requireRecordedText(t *testing.T, what string, input store.KeepInput, keep store.OwedKeep, words, readFrom string) {
	t.Helper()
	if input.Basis != store.KeepInputRecordedText {
		t.Fatalf("%s: basis %s, want %s", what, input.Basis, store.KeepInputRecordedText)
	}
	if string(input.ConsumedBytes) != words || decisionread.TextSum(string(input.ConsumedBytes)) != keep.TextSHA256 {
		t.Errorf("%s: consumed %q, want %q, whose sum the Keep holds", what, input.ConsumedBytes, words)
	}
	if input.SourceBytes != nil || input.SourceCodecRevision != 0 {
		t.Errorf("%s: holds a native source of %d bytes, want none", what, len(input.SourceBytes))
	}
	if input.ReaderIdentity == "" || input.RendererIdentity == "" {
		t.Errorf("%s: reader %q and renderer %q, want both named", what, input.ReaderIdentity, input.RendererIdentity)
	}
	var selector struct {
		BlockID  string `json:"block_id"`
		ReadFrom string `json:"read_from"`
	}
	if err := json.Unmarshal(input.Selector, &selector); err != nil || selector.BlockID != keep.BlockID || selector.ReadFrom != readFrom {
		t.Errorf("%s: selector %s (%v), want block %s read from %s", what, input.Selector, err, keep.BlockID, readFrom)
	}
	tree, err := pmdoc.ParseRendering(words)
	if err != nil || len(tree.Children) != 1 {
		t.Fatalf("%s: the consumed bytes do not read back as one decision: %v", what, err)
	}
	digest, err := pmdoc.DecisionContentDigest(tree.Children[0])
	if err != nil || input.ContentDigest == nil || *input.ContentDigest != digest ||
		input.ContentRevisionP != pmdoc.FirstContentRevision.P || input.ContentRevisionS != pmdoc.FirstContentRevision.S {
		t.Errorf("%s: digest %x at (%d, %d), want the decision's %x at %+v (%v)", what, input.ContentDigest,
			input.ContentRevisionP, input.ContentRevisionS, digest, pmdoc.FirstContentRevision, err)
	}
	requireBound(t, what, input, keep)
}

// requireBound fails unless input is bound to keep's row.
func requireBound(t *testing.T, what string, input store.KeepInput, keep store.OwedKeep) {
	t.Helper()
	if input.TextSHA256 != keep.TextSHA256 || input.KeptBy != keep.KeptBy || !input.KeptAt.Equal(keep.KeptAt) ||
		input.ChangedVersion != keep.ChangedVersion {
		t.Errorf("%s: bound to sum %s, kept by %s at %s, version %d; want the Keep's row %+v", what, input.TextSHA256,
			input.KeptBy, input.KeptAt, input.ChangedVersion, keep)
	}
}

func walkerCellLegacyKeepClasses(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.", "We cache reads.", "We log every write.")
	currentWords, currentSum := rig.served(t, choices, "d1")
	earlierWords, earlierSum := rig.served(t, choices, "d2")
	current := rig.keepAsTheReleaseBefore(t, choices.id, "d1", currentSum, "alice")
	earlier := rig.keepAsTheReleaseBefore(t, choices.id, "d2", earlierSum, "bob")
	nobodys := rig.keepAsTheReleaseBefore(t, choices.id, "d3", decisionread.TextSum("Words no version held."), "carol")
	rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.", "We cache nothing.", "We log every write.")
	if _, sum := rig.served(t, choices, "d2"); sum == earlierSum {
		t.Fatal("the second version left d2's words as they were")
	}

	process := rig.process(t, "walker-a", walkerStart)
	visit, err := process.service.VisitCaptureInputs(context.Background(), choices.id)
	if err != nil {
		t.Fatalf("visit the document: %v", err)
	}
	if len(visit.Recorded) != 3 || len(visit.Owed) != 0 {
		t.Fatalf("the visit recorded %v and left %v owed, want every Keep recorded", visit.Recorded, visit.Owed)
	}

	input, _ := rig.input(t, choices.id, "d1")
	requireRecordedText(t, "the Keep whose words stand as kept", input, current, currentWords, "stored_head")
	input, _ = rig.input(t, choices.id, "d2")
	requireRecordedText(t, "the Keep whose words an earlier version holds", input, earlier, earlierWords, "version")
	input, _ = rig.input(t, choices.id, "d3")
	if input.Basis != store.KeepInputUnconfirmedShownChanged || input.ConsumedBytes != nil || input.ContentDigest != nil ||
		input.Selector != nil || input.ReaderIdentity != "" {
		t.Errorf("the Keep whose sum no version's words hold, though its row names version 1: basis %s, %d bytes, digest %v, selector %s; want %s with no input and no digest",
			input.Basis, len(input.ConsumedBytes), input.ContentDigest, input.Selector, store.KeepInputUnconfirmedShownChanged)
	}
	requireBound(t, "the unconfirmed Keep", input, nobodys)
	if owed := rig.count(t, `select count(*) from decision_keep_owed where artifact_id = $1::uuid`, choices.id); owed != 0 {
		t.Errorf("%d Keeps of the document are owed after the visit, want none", owed)
	}
}

func walkerCellPagesAreClaimedOnce(t *testing.T) {
	rig := newWalkerRig(t)
	var documents []decisionDocument
	for index := range 3 {
		name := fmt.Sprintf("choices-%d.md", index)
		document := rig.writeDecisions(t, name, strings.ReplaceAll(name, ".", "-"), "We ship REST first.")
		_, sum := rig.served(t, document, "d1")
		rig.keepAsTheReleaseBefore(t, document.id, "d1", sum, "alice")
		documents = append(documents, document)
	}

	release := rig.holdRowLock(t)
	first := rig.process(t, "walker-a", walkerStart)
	first.walk(t, docs.CaptureBootstrap{PageSize: 1})
	if due := first.awaitRest(t); !due.Equal(walkerStart.Add(time.Minute)) {
		t.Fatalf("a walker whose claim met the progress row held armed its next pass for %s, want the 1-minute retry", due)
	}
	if claims := first.lines(t, "cycle", "documents"); len(claims) != 0 {
		t.Fatalf("a walker whose claim met the progress row held claimed %v", claims)
	}
	release()

	first.clock.Set(walkerStart.Add(time.Minute))
	first.awaitRest(t)
	second := rig.process(t, "walker-b", walkerStart.Add(time.Minute))
	second.walk(t, docs.CaptureBootstrap{PageSize: 1})
	second.awaitRest(t)
	first.clock.Set(first.awaitRest(t))
	first.awaitRest(t)
	second.clock.Set(second.awaitRest(t))
	second.awaitRest(t)

	claimed := map[string]string{}
	for name, process := range map[string]walkerProcess{"walker-a": first, "walker-b": second} {
		for _, line := range process.lines(t, "cycle", "documents") {
			for _, document := range line["documents"].([]any) {
				key := fmt.Sprintf("%v/%s", line["cycle"], document)
				if other, twice := claimed[key]; twice {
					t.Errorf("document %s of cycle %v was claimed by %s and %s", document, line["cycle"], other, name)
				}
				claimed[key] = name
			}
		}
	}
	if len(claimed) != len(documents) || !slices.Contains(slices.Collect(maps.Values(claimed)), "walker-b") {
		t.Errorf("the walkers claimed %v, want each of the %d documents once, by both walkers between them", claimed, len(documents))
	}
	for _, document := range documents {
		rig.awaitInput(t, document.id, "d1")
	}
}

// holdRowLock holds the walker's progress row for update in a transaction of the cell's own, and
// answers the function that ends it.
func (rig walkerRig) holdRowLock(t *testing.T) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the walker's row: %v", err)
	}
	if _, err := tx.Exec(ctx, `select 1 from capture_bootstrap_state for update`); err != nil {
		t.Fatalf("hold the walker's row: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("end the holder of the walker's row: %v", err)
			}
		})
	}
	testcleanup.Add(t, release)
	return release
}

// threeKeeps writes a document of three decisions and keeps each at the words it holds, as the
// release before does, answering the document and its Keeps.
func (rig walkerRig) threeKeeps(t *testing.T) (decisionDocument, []store.OwedKeep) {
	t.Helper()
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.", "We cache reads.", "We log every write.")
	var keeps []store.OwedKeep
	for _, block := range []string{"d1", "d2", "d3"} {
		_, sum := rig.served(t, choices, block)
		keeps = append(keeps, rig.keepAsTheReleaseBefore(t, choices.id, block, sum, "alice"))
	}
	return choices, keeps
}

func walkerCellStopBetweenBatches(t *testing.T) {
	rig := newWalkerRig(t)
	choices, _ := rig.threeKeeps(t)
	cut := holdAt(docs.CaptureVisitInsideUnitTransaction, 2)
	between := holdAt(docs.CaptureVisitBetweenBatches, 1)
	first := rig.process(t, "walker-a", walkerStart, cut, between)
	stop := first.walk(t, docs.CaptureBootstrap{})
	cut.await(t)
	first.clock.Advance(4500 * time.Millisecond)
	cut.release()
	between.await(t)
	stop()

	recorded, found := rig.input(t, choices.id, "d1")
	if !found {
		t.Fatal("the batch before the stop recorded nothing of d1")
	}
	rig.requireOwed(t, "after the stop", choices.id, "d2")
	rig.requireOwed(t, "after the stop", choices.id, "d3")

	// The first walker's page left the cursor past the document, so the restarted walker's first
	// pass ends the cycle and its next one begins the next.
	second := rig.process(t, "walker-b", walkerStart)
	second.walk(t, docs.CaptureBootstrap{})
	second.clock.Set(second.awaitRest(t))
	rig.awaitInput(t, choices.id, "d2")
	rig.awaitInput(t, choices.id, "d3")
	second.awaitRest(t)
	if again, _ := rig.input(t, choices.id, "d1"); again.WriterTxID != recorded.WriterTxID {
		t.Errorf("d1's input was written again after the restart: transaction %d, then %d", recorded.WriterTxID, again.WriterTxID)
	}
	seen := map[string]int{}
	for _, units := range batchUnits(t, first, second) {
		for _, unit := range units {
			seen[unit]++
		}
	}
	if want := map[string]int{"keep:d1": 1, "keep:d2": 1, "keep:d3": 1}; !mapsEqual(seen, want) {
		t.Errorf("the committed batches of both processes recorded %v, want each unit once: %v", seen, want)
	}
}

func mapsEqual[K comparable, V comparable](a, b map[K]V) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if held, found := b[key]; !found || held != value {
			return false
		}
	}
	return true
}

func walkerCellCutInsideABatch(t *testing.T) {
	rig := newWalkerRig(t)
	choices, _ := rig.threeKeeps(t)
	cut := holdAt(docs.CaptureVisitInsideUnitTransaction, 2)
	process := rig.process(t, "walker-a", walkerStart, cut)
	process.walk(t, docs.CaptureBootstrap{})
	cut.await(t)
	process.clock.Advance(4500 * time.Millisecond)
	cut.release()
	for _, block := range []string{"d1", "d2", "d3"} {
		rig.awaitInput(t, choices.id, block)
	}
	process.awaitRest(t)

	if rows := rig.overBound(t, choices.id); len(rows) != 0 {
		t.Errorf("a unit cut after another of its batch wrote over-bound rows %v, want none", rows)
	}
	if units, want := batchUnits(t, process), [][]string{{"keep:d1"}, {"keep:d2"}, {"keep:d3"}}; !slices.EqualFunc(units, want, slices.Equal) {
		t.Errorf("the committed batches recorded %v, want d1 in its own batch, then d2 retried alone, then d3", units)
	}
	first, _ := rig.input(t, choices.id, "d1")
	second, _ := rig.input(t, choices.id, "d2")
	if first.WriterTxID == second.WriterTxID {
		t.Errorf("d1 and d2 were written by one transaction, %d, want d1 committed in its own batch", first.WriterTxID)
	}

	for _, line := range process.batches(t) {
		if line["visit"] != "walker" || line["process"] == "" || line["build"] != "walker-a" || line["artifact_id"] != choices.id ||
			line["started_at"] == nil {
			t.Errorf("a committed batch's line %v does not name its visit kind, process, build, document and start", line)
		}
	}
	for _, words := range []string{"REST", "cache", "write."} {
		if strings.Contains(process.logs.String(), words) {
			t.Errorf("the walker's log holds the document's text %q:\n%s", words, process.logs.String())
		}
	}
}

func walkerCellLoneUnitOverBound(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	words, sum := rig.served(t, choices, "d1")
	keep := rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	cut := holdAt(docs.CaptureVisitInsideUnitTransaction, 1)
	first := rig.process(t, "walker-a", walkerStart, cut)
	first.walk(t, docs.CaptureBootstrap{})
	cut.await(t)
	first.clock.Advance(4500 * time.Millisecond)
	cut.release()
	cutAt := walkerStart.Add(4500 * time.Millisecond)
	if due := first.awaitRest(t); due.Before(walkerStart.Add(5 * time.Minute)) {
		t.Errorf("the walker whose only owed unit is over its bound armed its next pass for %s, before its 5-minute recheck and its retirement page", due)
	}
	rig.requireOwed(t, "after the cut", choices.id, "d1")
	if rows, want := rig.overBound(t, choices.id), map[string]overBoundRow{"d1": {bound: "recording", build: "walker-a", at: cutAt}}; !mapsEqual(rows, want) {
		t.Fatalf("the over-bound attempts after a lone unit's cut are %v, want %v", rows, want)
	}

	second := rig.process(t, "walker-b", cutAt.Add(time.Minute))
	second.walk(t, docs.CaptureBootstrap{})
	if due := second.awaitRest(t); !due.Equal(cutAt.Add(6 * time.Minute)) {
		t.Errorf("a second process armed its next pass for %s while the attempt is a minute old, want its 5-minute recheck", due)
	}
	if units := batchUnits(t, second); len(units) != 0 {
		t.Fatalf("a second process attempted the unit a minute after its over-bound attempt: %v", units)
	}
	rig.requireOwed(t, "a minute after the cut", choices.id, "d1")

	second.clock.Set(second.awaitRest(t))
	input := rig.awaitInput(t, choices.id, "d1")
	requireRecordedText(t, "the unit attempted again once its attempt was 5 minutes old", input, keep, words, "stored_head")
	second.awaitRest(t)
	if rows := rig.overBound(t, choices.id); len(rows) != 0 {
		t.Errorf("recording the unit left its over-bound attempt %v", rows)
	}
}

func walkerCellSnapshotOverBound(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	read := holdAt(docs.CaptureVisitInsideUnlockedRead, 1)
	process := rig.process(t, "walker-a", walkerStart, read)
	answer := process.visit(context.Background(), choices.id)
	read.await(t)
	process.clock.Advance(5 * time.Second)
	read.release()
	visited := testwait.Receive(t, "the visit's answer", answer)
	if visited.err != nil || !slices.Contains(visited.visit.OverBound, docs.CaptureUnit{Kind: "keep", Key: "d1"}) {
		t.Fatalf("the visit whose read passed its bound answered %+v, %v; want d1 over its bound", visited.visit, visited.err)
	}
	rig.requireOwed(t, "after the read's cut", choices.id, "d1")
	if rows, want := rig.overBound(t, choices.id), map[string]overBoundRow{"d1": {bound: "unlocked_read", build: "walker-a", at: walkerStart.Add(5 * time.Second)}}; !mapsEqual(rows, want) {
		t.Fatalf("the over-bound attempts after the read's cut are %v, want %v", rows, want)
	}
	if _, err := process.service.VisitCaptureInputs(context.Background(), choices.id); err != nil {
		t.Fatalf("visit again on demand: %v", err)
	}
	rig.awaitInput(t, choices.id, "d1")
	if rows := rig.overBound(t, choices.id); len(rows) != 0 {
		t.Errorf("the on-demand visit recorded the unit and left its over-bound attempt %v", rows)
	}
}

func walkerCellLockWaitIsContention(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")

	release := rig.holdOwnerLock(t)
	waiting := rig.process(t, "walker-a", walkerStart)
	answer := waiting.visit(context.Background(), choices.id)
	rig.awaitLockWaiters(t, 1)
	waiting.clock.Advance(4500 * time.Millisecond)
	visited := testwait.Receive(t, "the visit cut while it waited for the owner lock", answer)
	if visited.err != nil || len(visited.visit.OverBound) != 0 || !slices.Contains(visited.visit.Owed, docs.CaptureUnit{Kind: "keep", Key: "d1"}) {
		t.Errorf("the visit cut in its lock wait answered %+v, %v; want d1 left owed with no over-bound attempt", visited.visit, visited.err)
	}
	release()

	release = rig.holdOwnerLock(t)
	cut := holdAt(docs.CaptureVisitInsideUnitTransaction, 1)
	late := rig.process(t, "walker-b", walkerStart, cut)
	answer = late.visit(context.Background(), choices.id)
	rig.awaitLockWaiters(t, 1)
	late.clock.Advance(time.Second)
	release()
	cut.await(t)
	late.clock.Advance(3500 * time.Millisecond)
	cut.release()
	visited = testwait.Receive(t, "the visit that took the lock late", answer)
	if visited.err != nil || len(visited.visit.OverBound) != 0 || !slices.Contains(visited.visit.Owed, docs.CaptureUnit{Kind: "keep", Key: "d1"}) {
		t.Errorf("the lone unit cut after a late lock answered %+v, %v; want d1 left owed with no over-bound attempt", visited.visit, visited.err)
	}
	rig.requireOwed(t, "after both cuts", choices.id, "d1")
	if rows := rig.overBound(t, choices.id); len(rows) != 0 {
		t.Errorf("contention wrote over-bound attempts %v, want none", rows)
	}
}

func walkerCellOneRecordAcrossVisits(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")

	holding := holdAt(docs.CaptureVisitInsideUnitTransaction, 1)
	first := rig.process(t, "walker-a", walkerStart, holding)
	first.walk(t, docs.CaptureBootstrap{})
	holding.await(t)
	onDemand := rig.process(t, "on-demand", walkerStart)
	answer := onDemand.visit(context.Background(), choices.id)
	rig.awaitLockWaiters(t, 1)
	second := rig.process(t, "walker-b", walkerStart)
	second.walk(t, docs.CaptureBootstrap{})
	second.clock.Set(second.awaitRest(t))
	rig.awaitLockWaiters(t, 2)
	holding.release()

	visited := testwait.Receive(t, "the on-demand visit's answer", answer)
	if visited.err != nil || len(visited.visit.Recorded) != 0 || !slices.Contains(visited.visit.Changed, docs.CaptureUnit{Kind: "keep", Key: "d1"}) {
		t.Errorf("the on-demand visit behind the walker's batch answered %+v, %v; want d1 found recorded and nothing written", visited.visit, visited.err)
	}
	second.awaitRest(t)
	recorded := 0
	for _, units := range batchUnits(t, first, second, onDemand) {
		recorded += len(units)
	}
	if recorded != 1 || rig.count(t, `select count(*) from decision_keep_inputs where artifact_id = $1::uuid`, choices.id) != 1 {
		t.Errorf("the three visits recorded %d units in their batches, want d1 once", recorded)
	}
}

func walkerCellReplacedAfterRead(t *testing.T) {
	rig := newWalkerRig(t)
	choices, _ := rig.threeKeeps(t)
	read := holdAt(docs.CaptureVisitAfterUnlockedRead, 1)
	process := rig.process(t, "walker-a", walkerStart, read)
	answer := process.visit(context.Background(), choices.id)
	read.await(t)
	_, sum := rig.served(t, choices, "d2")
	replaced := rig.keepAsTheReleaseBefore(t, choices.id, "d2", sum, "bob")
	read.release()
	visited := testwait.Receive(t, "the visit's answer", answer)
	if visited.err != nil || !slices.Equal(visited.visit.Recorded, []docs.CaptureUnit{{Kind: "keep", Key: "d1"}, {Kind: "keep", Key: "d3"}}) ||
		!slices.Contains(visited.visit.Changed, docs.CaptureUnit{Kind: "keep", Key: "d2"}) {
		t.Fatalf("the visit held across d2's replacement answered %+v, %v; want d1 and d3 recorded and d2 left changed", visited.visit, visited.err)
	}
	rig.requireOwed(t, "after the visit its read had passed", choices.id, "d2")

	if _, err := process.service.VisitCaptureInputs(context.Background(), choices.id); err != nil {
		t.Fatalf("visit again: %v", err)
	}
	input, found := rig.input(t, choices.id, "d2")
	if !found || input.KeptBy != "bob" {
		t.Fatalf("the next visit recorded %+v (%t) for d2, want the input of bob's Keep", input, found)
	}
	requireBound(t, "d2's input", input, replaced)
}

func walkerCellRecheckVisitsNewKeep(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	process := rig.process(t, "walker-a", walkerStart)
	process.walk(t, docs.CaptureBootstrap{})
	due := process.awaitRest(t)
	if due.Before(walkerStart.Add(time.Minute)) {
		t.Fatalf("a walker that found nothing to record armed its next pass for %s, before its recheck", due)
	}
	words, sum := rig.served(t, choices, "d1")
	keep := rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	rig.requireOwed(t, "before the recheck", choices.id, "d1")
	process.clock.Set(due)
	requireRecordedText(t, "the Keep written after the walker rested", rig.awaitInput(t, choices.id, "d1"), keep, words, "stored_head")
}

func walkerCellHeldWalker(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	process := rig.process(t, "walker-a", walkerStart)
	process.walk(t, docs.CaptureBootstrap{Hold: true})
	process.clock.Set(process.awaitRest(t))
	process.awaitRest(t)
	rig.requireOwed(t, "under the hold", choices.id, "d1")
	if claims := process.lines(t, "cycle", "documents"); len(claims) != 0 {
		t.Errorf("the held walker claimed %v", claims)
	}
	if rig.count(t, `select count(*) from capture_bootstrap_state where page_cursor is null and orphan_cursor is null and cycle = 0`) != 1 {
		t.Errorf("the held walker moved the walker's progress row")
	}
	if _, err := process.service.VisitCaptureInputs(context.Background(), choices.id); err != nil {
		t.Fatalf("visit on demand under the hold: %v", err)
	}
	rig.awaitInput(t, choices.id, "d1")
}

// removableDocument writes a document of the cell's issue as the release before writes one, rows
// alone: the document, its two versions, a review of the second and the Keep of decision d1, at
// the words both versions hold. It answers the document's id and the review's.
func (rig walkerRig) removableDocument(t *testing.T, slug string) (artifactID, reviewID string) {
	t.Helper()
	ctx := context.Background()
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'WALK', $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`,
		rig.issue.Key, slug).Scan(&artifactID); err != nil {
		t.Fatalf("write the document %s: %v", slug, err)
	}
	markdown := decisionsMarkdown("We remove this.")
	rig.exec(t, "write its versions", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, $2), ($1, 2, $2)`,
		artifactID, markdown)
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifact_reviews (artifact_id, version, state, kind, actor)
		values ($1, 2, 'approved', 'person', '{"kind":"user","id":"alice"}') returning id::text`, artifactID).Scan(&reviewID); err != nil {
		t.Fatalf("write a review of %s: %v", slug, err)
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read the document's decision: %v", err)
	}
	words, err := refs.DecisionWords(tree.Children[0])
	if err != nil {
		t.Fatalf("read the decision's words: %v", err)
	}
	rig.keepAsTheReleaseBefore(t, artifactID, "d1", decisionread.TextSum(words), "alice")
	return artifactID, reviewID
}

// writeCaptureRows writes, on the document and its review, a classification of version 1, a carry
// capture, a witness and one retention copy of each kind.
func (rig walkerRig) writeCaptureRows(t *testing.T, artifactID, reviewID string) {
	t.Helper()
	rig.exec(t, "classify version 1", `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state,
			attempts, display_binding_status, classifying_build, display_mode, observer_context)
		values ($1, 1, sha256('one'::bytea), 'pre_migration', 'no retained cut',
			'[{"route":"auth_direct_cut","failure":"no retained cut"}]', 'bound', 'walker-test', 'version', '{}')`, artifactID)
	rig.exec(t, "capture the review's carry", `
		insert into artifact_review_capture (review_id, mechanism, structural_cases, compared_version)
		values ($1, 'structural', '{answerCase}', 1)`, reviewID)
	rig.exec(t, "witness the carry", `
		insert into artifact_review_carry_witness (review_id, witness_revision, witness) values ($1, 1, '{"cases":["answerCase"]}')`, reviewID)
	rig.exec(t, "copy a history row", `
		insert into capture_retention_doc_updates (artifact_id, version, update, content_changed, created_at)
		values ($1, 1, 'row 1'::bytea, true, now())`, artifactID)
	rig.exec(t, "copy a snapshot", `
		insert into capture_retention_doc_snapshots (artifact_id, name, version, state, created_at)
		values ($1, 'named', 1, 'snapshot'::bytea, now())`, artifactID)
	rig.exec(t, "copy an upload key", `
		insert into capture_retention_request_keys (artifact_id, version_number, recovery, login, idempotency_key,
			request_digest, method, path, attempt, committed_at, created_at)
		values ($1::uuid, 1, jsonb_build_object('artifact_id', ($1::uuid)::text, 'version', 1), 'alice', 'walker-upload',
			'digest', 'POST', '/api/v1/issues/WALK-1/artifacts', 1, now(), now())`, artifactID)
}

// captureRowsOf is how many capture rows and retention copies stand for the document and its
// review.
func (rig walkerRig) captureRowsOf(t *testing.T, artifactID, reviewID string) int {
	t.Helper()
	return rig.count(t, `
		select (select count(*) from artifact_version_sources where artifact_id = $1::uuid)
			+ (select count(*) from version_source_classifications where artifact_id = $1::uuid)
			+ (select count(*) from decision_keep_inputs where artifact_id = $1::uuid)
			+ (select count(*) from decision_keep_owed where artifact_id = $1::uuid)
			+ (select count(*) from artifact_review_capture where review_id = $2::uuid)
			+ (select count(*) from artifact_review_carry_witness where review_id = $2::uuid)
			+ (select count(*) from capture_retention_doc_updates where artifact_id = $1::uuid)
			+ (select count(*) from capture_retention_doc_snapshots where artifact_id = $1::uuid)
			+ (select count(*) from capture_retention_request_keys where artifact_id = $1::uuid)
			+ (select count(*) from capture_over_bound_attempts where artifact_id = $1::uuid)`, artifactID, reviewID)
}

// removeAsTheReleaseBefore removes the document's rows as a build that runs no capture code does,
// in one transaction, after statements run first in it.
func (rig walkerRig) removeAsTheReleaseBefore(t *testing.T, artifactID string, first func(tx pgx.Tx) error) error {
	t.Helper()
	return pgx.BeginFunc(context.Background(), rig.database.Pool, func(tx pgx.Tx) error {
		if err := first(tx); err != nil {
			return err
		}
		for _, statement := range []string{
			`delete from artifact_reviews where artifact_id = $1::uuid`,
			`delete from artifact_versions where artifact_id = $1::uuid`,
			`delete from artifacts where id = $1::uuid`,
		} {
			if _, err := tx.Exec(context.Background(), statement, artifactID); err != nil {
				return err
			}
		}
		return nil
	})
}

func walkerCellRetirementOfARemovedDocument(t *testing.T) {
	rig := newWalkerRig(t)
	removed, review := rig.removableDocument(t, "removed")
	process := rig.process(t, "walker-a", walkerStart)
	process.walk(t, docs.CaptureBootstrap{})
	rig.awaitInput(t, removed, "d1")
	process.awaitRest(t)
	rig.writeCaptureRows(t, removed, review)
	if err := rig.removeAsTheReleaseBefore(t, removed, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatalf("remove the document as the release before: %v", err)
	}
	held := rig.captureRowsOf(t, removed, review)
	if held != 7 {
		t.Fatalf("the removed document holds %d capture rows and copies before any retirement page, want its 7", held)
	}

	retirementDue := walkerStart.Add(5 * time.Minute)
	for {
		due := process.awaitRest(t)
		if !due.Before(retirementDue) {
			break
		}
		process.clock.Set(due)
		if n := rig.captureRowsOf(t, removed, review); n != held {
			t.Fatalf("a pass at %s before the timed retirement page left %d of the removed document's %d rows", due, n, held)
		}
	}
	process.clock.Set(retirementDue)
	testwait.Eventually(t, "the removed document's capture rows to go", func() bool {
		return rig.captureRowsOf(t, removed, review) == 0
	})
	if lines := process.lines(t, "removed_documents"); len(lines) != 1 {
		t.Errorf("the walker logged %d retirement lines, want the one page that removed the document's rows", len(lines))
	}
}

func walkerCellRemovalInItsTransaction(t *testing.T) {
	rig := newWalkerRig(t)
	removed, review := rig.removableDocument(t, "removed")
	process := rig.process(t, "walker-a", walkerStart)
	if _, err := process.service.VisitCaptureInputs(context.Background(), removed); err != nil {
		t.Fatalf("visit the document: %v", err)
	}
	rig.writeCaptureRows(t, removed, review)

	if err := rig.removeAsTheReleaseBefore(t, removed, func(tx pgx.Tx) error {
		return docs.RemoveDocumentCaptureRows(context.Background(), tx, removed)
	}); err != nil {
		t.Fatalf("the removal that deletes the document's capture rows in its own transaction: %v", err)
	}
	if n := rig.captureRowsOf(t, removed, review); n != 0 {
		t.Errorf("the removal left %d capture rows and copies of the document", n)
	}

	standing, standingReview := rig.removableDocument(t, "standing")
	if _, err := process.service.VisitCaptureInputs(context.Background(), standing); err != nil {
		t.Fatalf("visit the standing document: %v", err)
	}
	rig.writeCaptureRows(t, standing, standingReview)
	err := pgx.BeginFunc(context.Background(), rig.database.Pool, func(tx pgx.Tx) error {
		return docs.RemoveDocumentCaptureRows(context.Background(), tx, standing)
	})
	if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != "23000" {
		t.Errorf("deleting the capture rows of a document whose rows stand = %v, want the lifetime guards to refuse it at the commit", err)
	}
	if n := rig.captureRowsOf(t, standing, standingReview); n != 7 {
		t.Errorf("the refused delete left %d of the standing document's 7 capture rows and copies", n)
	}
}

func walkerCellSourceView(t *testing.T) {
	rig := newWalkerRig(t)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST later.")
	rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST never.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	rig.exec(t, "store a source of version 1", `
		insert into artifact_version_sources (artifact_id, version_number, markdown_sha256, codec_revision, source_bytes,
			content_digest, content_revision_p, content_revision_s, basis, recording_build)
		values ($1, 1, sha256('one'::bytea), 1, 'proof-source'::bytea, sha256('one content'::bytea), 1, 1, 'written', 'walker-test')
		on conflict do nothing`, choices.id)
	rig.exec(t, "classify version 2", `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state,
			attempts, display_binding_status, classifying_build, display_mode, observer_context)
		select $1, 2, sha256('two'::bytea), 'pre_migration', 'no retained cut',
			'[{"route":"auth_direct_cut","failure":"no retained cut"}]', 'bound', 'walker-test', 'version', '{}'
		where not exists (select 1 from artifact_version_sources where artifact_id = $1::uuid and version_number = 2)`, choices.id)
	process := rig.process(t, "walker-a", walkerStart)
	ctx := context.Background()

	view, err := process.service.ReadVersionSource(ctx, choices.id, 1)
	stored, _, readErr := store.ReadVersionSource(ctx, rig.database.Pool, choices.id, 1)
	if err != nil || readErr != nil || view.State != docs.VersionSourceAvailable || view.Source.InsertTxID != stored.InsertTxID ||
		string(view.Source.SourceBytes) != string(stored.SourceBytes) {
		t.Errorf("version 1's view is %s with source %+v (%v), want the stored source row %+v", view.State, view.Source, err, stored)
	}
	if view, err := process.service.ReadVersionSource(ctx, choices.id, 2); err != nil ||
		(view.State != docs.VersionSourceClassified && view.State != docs.VersionSourceAvailable) {
		t.Errorf("version 2's view is %s (%v), want its stored record", view.State, err)
	}
	if view, err := process.service.ReadVersionSource(ctx, choices.id, 3); err != nil || view.State != docs.VersionSourceAvailable {
		t.Errorf("version 3, whose writer captured its source, answers %s (%v), want %s", view.State, err, docs.VersionSourceAvailable)
	}
	rig.exec(t, "write version 4 as the release before writes it, with no source", `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 4, 'We ship REST never.', '[]')`, choices.id)
	if view, err := process.service.ReadVersionSource(ctx, choices.id, 4); err != nil || view.State != docs.VersionSourceUnvisited {
		t.Errorf("version 4, with neither a source nor a classification, answers %s (%v), want %s", view.State, err, docs.VersionSourceUnvisited)
	}
	rig.awaitInput(t, choices.id, "d1")
	if _, err := process.service.ReadVersionSource(ctx, choices.id, 9); !errors.Is(err, docs.ErrNoMarkdownVersion) {
		t.Errorf("a version the document does not hold answers %v, want %v", err, docs.ErrNoMarkdownVersion)
	}
}

// The capture visit hook is mounted with the test hooks, but reaches the visit only through the
// document service's own test hooks: on a server whose document service carries none, it answers
// 404 TEST_HOOKS_OFF and visits nothing.
func TestCaptureVisitHookAnswersTestHooksOff(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	rig := hookRig(t, handler, database)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/_test/capture-visit", nil, "alice")
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "TEST_HOOKS_OFF") {
		t.Fatalf("the capture visit hook on a document service with no test hooks: status=%d body=%s, want 404 TEST_HOOKS_OFF",
			response.Code, response.Body.String())
	}
	rig.requireOwed(t, "after the refused hook", choices.id, "d1")
}

// On a server whose document service carries its test hooks, the capture visit hook runs one
// on-demand visit of the document and answers what it recorded.
func TestCaptureVisitHookVisitsTheDocument(t *testing.T) {
	t.Parallel()
	handler, rig := captureVisitServer(t, true)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/_test/capture-visit", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the capture visit hook: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if visit := decodeBody[docs.CaptureVisit](t, response); !slices.Equal(visit.Recorded, []docs.CaptureUnit{{Kind: "keep", Key: "d1"}}) {
		t.Errorf("the hook answered %+v, want d1 recorded", visit)
	}
	if input, found := rig.input(t, choices.id, "d1"); !found || input.Basis != store.KeepInputRecordedText {
		t.Errorf("after the hook d1 holds %+v (%t), want its recorded text", input, found)
	}
}

// Without DISPATCH_TEST_HOOKS the capture visit hook is not mounted, though the document service
// beside it carries its test hooks: the request answers 404 with no hook's code, and the Keep stays
// owed.
//
// Failing control: a hook mounted whatever the API's test hooks say visits the document and
// answers 200.
func TestCaptureVisitHookIsAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler, rig := captureVisitServer(t, false)
	choices := rig.writeDecisions(t, "choices.md", "choices-md", "We ship REST first.")
	_, sum := rig.served(t, choices, "d1")
	rig.keepAsTheReleaseBefore(t, choices.id, "d1", sum, "alice")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/_test/capture-visit", nil, "alice")
	if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "TEST_HOOKS_OFF") {
		t.Fatalf("the capture visit hook without DISPATCH_TEST_HOOKS: status=%d body=%s, want 404 and no route",
			response.Code, response.Body.String())
	}
	rig.requireOwed(t, "after the unmounted hook", choices.id, "d1")
}

// captureVisitServer is a server whose document service carries its test hooks, with the API's
// own test hooks (DISPATCH_TEST_HOOKS) where hooks is true, and a walker rig on it.
func captureVisitServer(t *testing.T, hooks bool) (http.Handler, walkerRig) {
	t.Helper()
	database := storetest.Open(t)
	documents := docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Origins: testOrigins, Settle: time.Hour, TestHooks: true})
	shutDownAtEnd(t, documents)
	seedPeople(t, database, "alice", "bob")
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs: documents, ServerURL: testServerURL, TestHooksEnabled: hooks,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler, t.Context(), deps).Wait)
	return handler, hookRig(t, handler, database)
}

// hookRig is a walker rig on a server the test built, with a project and an issue of its own.
func hookRig(t *testing.T, handler http.Handler, database *store.Store) walkerRig {
	t.Helper()
	createReferenceAPIProject(t, handler, "WALK")
	return walkerRig{handler: handler, database: database, issue: createSpecIssue(t, handler, "WALK", "A spec.\n")}
}
