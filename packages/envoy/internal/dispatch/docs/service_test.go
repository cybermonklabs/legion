package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var testSigningKey = auth.SingleSigningKey("signing-key")

var testOrigins = text.NewOrigins("https://dispatch.example")

func headerIdentity(database *store.Store) identity.HeaderIdentity {
	return identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)}
}

func testServiceDeps(database *store.Store) Deps {
	return Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   20 * time.Millisecond,
	}
}

func testLogger(level slog.Level) (*storetest.LockedLog, *slog.Logger) {
	logs := &storetest.LockedLog{}
	return logs, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: level}))
}

func linesHolding(logged, substring string) string {
	var matched strings.Builder
	for line := range strings.Lines(logged) {
		if strings.Contains(line, substring) {
			matched.WriteString(line)
		}
	}
	return matched.String()
}

func newTestServiceOn(t *testing.T, database *store.Store) *Service {
	t.Helper()
	return newTestServiceOnTo(t, database, nil)
}

func newTestServiceOnTo(t *testing.T, database *store.Store, logger *slog.Logger) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Logger = logger
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service
}

// drainToGiveUp ends the drain of service's next Shutdown where tb's waits give up, not
// ShutdownDrainBudget's 9 s after it began. A drain cut short returns Shutdown before ygo's
// Server.Shutdown, which leaves the service reachable, and the leak check then fails a run whose
// tests passed (service_leak_test.go); an append a loaded runner is slow to land is no fault. A
// row that measures the budget calls Shutdown without it.
func drainToGiveUp(tb testing.TB, service *Service) {
	service.shutdownDrain = clock.DeadlineAt(testwait.GiveUpAt(tb))
}

// readOrError is one reading of a wait whose read can fail: what the read answered, or the error
// it answered instead, which the wait's give-up prints. The fields are exported because
// testwait.Describe prints no error behind an unexported field.
type readOrError[T any] struct {
	Read T
	Err  error
}

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	return newTestServiceTo(t, nil)
}

func newTestServiceTo(t *testing.T, logger *slog.Logger) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	return newTestServiceOnTo(t, database, logger), artifactID
}

func TestRepairingAnUnreadableAskBlockCountsTheAskItOpens(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: ": 60 seconds", With: "Short: 60 seconds"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	if err != nil {
		t.Fatalf("repair edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	var open int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from asks where block_artifact_id = $1 and state = 'open'`, artifactID).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 1 || len(outcome.AddedAskBlocks) != open {
		t.Fatalf("repair opened %d ask(s), reported %d", open, len(outcome.AddedAskBlocks))
	}
	if !slices.Equal(outcome.AddedAskBlocks, []AddedAskBlock{{ID: "ttl", Question: "Which cache TTL?"}}) {
		t.Fatalf("repair named added blocks %+v, want ttl and its question", outcome.AddedAskBlocks)
	}
}

// An edit names the ask blocks it added in document order, each with its question, whatever
// their ids' order; a block already in the document is not among them.
func TestEditNamesTheAddedAskBlocksInDocumentOrder(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#held urgency=\"med\"}\nWhich region?\n:::\n")
	outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{
		Op: "insert", After: "end",
		Markdown: ":::ask{#zeta}\nWhich deployment window?\n:::\n\n> :::ask{#alpha}\n> Which cache TTL?\n> :::",
	}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	if err != nil {
		t.Fatalf("insert ask blocks: %v", err)
	}
	want := []AddedAskBlock{{ID: "zeta", Question: "Which deployment window?"}, {ID: "alpha", Question: "Which cache TTL?"}}
	if !slices.Equal(outcome.AddedAskBlocks, want) {
		t.Fatalf("edit named %+v, want %+v", outcome.AddedAskBlocks, want)
	}
}
func TestEditingBesideAnUnreadableAskBlockAddsNoAsk(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: "A plain revision."},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	if err != nil {
		t.Fatalf("edit beside unreadable ask: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	var open int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from asks where block_artifact_id = $1 and state = 'open'`, artifactID).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 || len(outcome.AddedAskBlocks) != open {
		t.Fatalf("edit beside unreadable ask opened %d ask(s), reported %d", open, len(outcome.AddedAskBlocks))
	}
}

func TestSettlementIndexesRetractsAndRestoresTypedAskBlocks(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const askMarkdown = ":::ask{#ask-block multiple=\"false\" state=\"open\" urgency=\"high\"}\nWhich transport should we expose?\n\n- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n"
	seedServiceText(t, service, artifactID, askMarkdown)

	service.settleRoom(artifactID, 0)
	var askID, question, urgency, state, blockID string
	var multiple bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select id::text, question, urgency, state, block_id, multiple
		from asks where block_artifact_id = $1
	`, artifactID).Scan(&askID, &question, &urgency, &state, &blockID, &multiple); err != nil {
		t.Fatalf("read indexed ask: %v", err)
	}
	if blockID != "ask-block" || question != "Which transport should we expose?" ||
		urgency != "high" || multiple || state != "open" {
		t.Fatalf("indexed ask = block=%q question=%q urgency=%q multiple=%t state=%q",
			blockID, question, urgency, multiple, state)
	}

	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
			Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("replacement")},
			Children: []*pmdoc.Node{{Type: "text", Text: "No decision remains."}},
		}}}
	})
	settleCurrentGeneration(t, service, artifactID)
	var resolutionKind string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select state, resolution->>'kind' from asks where id = $1
	`, askID).Scan(&state, &resolutionKind); err != nil {
		t.Fatalf("read retracted ask: %v", err)
	}
	if state != "resolved" || resolutionKind != "retracted" {
		t.Fatalf("retracted ask state=%q resolution=%q", state, resolutionKind)
	}

	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node {
		restored, err := pmdoc.Parse(askMarkdown)
		if err != nil {
			t.Fatalf("parse restored ask: %v", err)
		}
		return restored
	})
	settleCurrentGeneration(t, service, artifactID)
	if err := service.store.Pool.QueryRow(context.Background(), `
		select state from asks where id = $1
	`, askID).Scan(&state); err != nil {
		t.Fatalf("read restored ask: %v", err)
	}
	if state != "open" {
		t.Fatalf("restored ask state=%q, want open", state)
	}
}

// An ask's question and options are caller text, which the ask's edit writes into the block as
// plain text and reads back through the document's own markdown pipeline. Text holding a web
// address - after a space, after a letter and `;`, with a lowercase scheme - is written, settles,
// and its row reads back as written, whether or not a reader takes the address for a link
// (INFRA-531).
func TestAnAskWhoseTextHoldsWebAddressesSettlesAsWritten(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#hosts urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich host?\n\n- A: First\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	question := "Which host, see https://x.test\n\nx;https://x.test\n\nor see http://x.test"
	options := []model.AskOption{
		{Label: "Secure", Description: "see https://x.test"},
		{Label: "x;https://x.test"},
		{Label: "Plain", Description: "see http://x.test"},
	}
	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		stored, err = service.SetAskBlockText(ctx, artifactID, "hosts", AskBlockEdit{Question: &question, Options: &options},
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}); err != nil {
		t.Fatalf("write the ask's text: %v", err)
	}
	if stored.Question != question || !reflect.DeepEqual(stored.Options, options) {
		t.Fatalf("the block reads back question=%q options=%#v, want what was written", stored.Question, stored.Options)
	}
	settleCurrentGeneration(t, service, artifactID)
	var settled string
	var optionsJSON []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select question, options from asks where block_artifact_id = $1 and block_id = 'hosts' and state = 'open'
	`, artifactID).Scan(&settled, &optionsJSON); err != nil {
		t.Fatalf("read the settled ask: %v", err)
	}
	var settledOptions []model.AskOption
	if err := json.Unmarshal(optionsJSON, &settledOptions); err != nil {
		t.Fatalf("decode the settled options: %v", err)
	}
	if settled != question || !reflect.DeepEqual(settledOptions, options) {
		t.Fatalf("the settled ask holds question=%q options=%#v, want what was written", settled, settledOptions)
	}
}

// A spec's decisions are ask blocks, and the write that adds one already carries its words into
// a version: indexing it afterwards is bookkeeping over the same document. Settlement recording
// that bookkeeping as a version of its own wrote a byte-identical version credited to nobody,
// which staled the approval pinned to the version the agent wrote and closed Legion's design gate
// with nothing in the event log to explain it (LEGION-273). The approval carry now carries that
// approval to such a version instead, which is a version and an artifact.approved event nothing in
// the log explains, so settlement still writes none.
func TestSettlementIndexingAnAskBlockTheEditVersionedWritesNoVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	seedServiceText(t, service, artifactID, "# Spec\n\nContext\n")
	snapshotAndCommitVersion(t, service, artifactID, agent)

	written := agentEditVersion(t, service, artifactID, agent, []model.EditOp{{
		Op: "insert", After: "end", Markdown: ":::ask{#decision urgency=\"high\" multiple=\"false\"}\n" +
			"Which transport?\n\n- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n",
	}})
	settleCurrentGeneration(t, service, artifactID)

	var state string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select state from asks where block_artifact_id = $1 and block_id = 'decision'
	`, artifactID).Scan(&state); err != nil {
		t.Fatalf("read the ask settlement indexed: %v", err)
	}
	if state != "open" {
		t.Fatalf("indexed ask state = %q, want open", state)
	}
	var latest, count int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0), count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&latest, &count); err != nil {
		t.Fatalf("read document versions: %v", err)
	}
	if latest != written.Number || count != written.Number {
		t.Fatalf("after settlement the document is at version %d of %d, want the edit's %d alone",
			latest, count, written.Number)
	}
}

func agentEditVersion(t *testing.T, service *Service, artifactID string, actor model.Actor, ops []model.EditOp) model.Version {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin agent edit: %v", err)
	}
	defer tx.Rollback(ctx)
	editCtx, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	edit, err := service.ApplyOps(editCtx, artifactID, ops, actor, nil)
	if err != nil {
		t.Fatalf("agent edit: %v", err)
	}
	if !edit.Changed {
		t.Fatalf("agent edit changed nothing: %#v", edit)
	}
	written, err := service.SnapshotVersion(editCtx, artifactID, actor)
	if err != nil {
		t.Fatalf("version the agent edit: %v", err)
	}
	if !written.Wrote {
		t.Fatalf("agent edit wrote no version: %#v", written)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit agent edit: %v", err)
	}
	return written.Version
}

// The same defect from the other producer: settlement stamps a legacy document's missing block
// ids and records that as a content change, because the stored Proof state really did move. The
// rendered markdown did not - a paragraph's block id is not in it - so a version for the repair
// repeats the version before it on a document nobody edited (LEGION-229 requirement 2).
func TestSettlementStampingBlockIDsWritesNoVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

	settleCurrentGeneration(t, service, artifactID)

	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs != 0 {
		t.Fatalf("settlement left %d unstamped blocks, so it never ran its repair", repairs)
	}
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count document versions: %v", err)
	}
	if versions != 1 {
		t.Fatalf("document versions = %d, want the one the repair did not change", versions)
	}
}

// A settlement that writes no version moves no version cursor, so the row its closure appended
// stays past that cursor for good. The row therefore has to say what the closure actually
// rendered: one that claimed a content change it never made would leave `contentChanged` true on
// every later settlement of that document, and the first one after a renderer change - opening
// the document schedules one - would version a document nobody had touched, credited to nobody,
// staling its approval all over again.
func TestSettlementRepairThatRendersTheSameMarkdownRecordsNoContentChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "snake_case here")
	seedUnidentifiedProofDocument(t, database, artifactID, "snake_case here")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	alignLatestVersionWithUpdates(t, service, artifactID)

	settleCurrentGeneration(t, service, artifactID)

	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs != 0 {
		t.Fatalf("settlement left %d unstamped blocks, so it never ran its repair", repairs)
	}
	if rows := contentRowsPastLatestVersion(t, database, artifactID); rows != 0 {
		t.Fatalf("the repair left %d content-class rows past the latest version's cursor; a block id no rendering carries changed no text", rows)
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "snake\\_case here\n"); err != nil {
		t.Fatalf("store the older rendering on the latest version: %v", err)
	}

	settleCurrentGeneration(t, service, artifactID)

	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count document versions: %v", err)
	}
	if versions != 1 {
		t.Fatalf("settling an untouched document under a changed rendering wrote %d versions, want the one it found", versions)
	}
}

func contentRowsPastLatestVersion(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from doc_updates
		where artifact_id = $1 and content_changed and version > (
			select doc_update_version from artifact_versions
			where artifact_id = $1 order by number desc limit 1
		)
	`, artifactID).Scan(&rows); err != nil {
		t.Fatalf("count content updates past the latest version: %v", err)
	}
	return rows
}

const (
	looseList          = "- first\n\n- second\n\n- third\n"
	respelledLooseList = "- first\n- second\n\n- third\n"
)

func respellLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string, renderer int) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(context.Background(), `
		update artifact_versions set markdown = $2, renderer_version = $3
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
		returning number
	`, artifactID, markdown, renderer).Scan(&number); err != nil {
		t.Fatalf("store renderer version %d's spelling as the latest version: %v", renderer, err)
	}
	return number
}

func typeAndUndo(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, replaceRun("first", "first typed"))
	editLiveTree(t, service, artifactID, replaceRun("first typed", "first"))
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
	if rows := contentRowsPastLatestVersion(t, service.store, artifactID); rows == 0 {
		t.Fatal("the typed and undone edit left no content-class row past the latest version's cursor")
	}
}

func requireApprovedAt(t *testing.T, service *Service, artifactID string, number int) {
	t.Helper()
	review, err := NewestReview(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the newest review: %v", err)
	}
	if review == nil || review.State != "approved" || review.Version != number {
		t.Fatalf("newest review = %+v, want an approval of version %d", review, number)
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != number {
		t.Fatalf("the document is at version %d, so the approval of version %d reads stale", latest, number)
	}
}

// A renderer change leaves every version stored before it in its renderer's spelling, and an edit
// typed and undone since changes the content and changes it back. Settlement then renders the same
// tree in this build's spelling, which the version holds in another: it writes no version, so an
// approval of that version still reads approved. An edit that stays is still versioned.
func TestSettlementWritesNoVersionForAnotherRendererVersionsSpellingOfTheSameTree(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, looseList)
	settleCurrentGeneration(t, service, artifactID)
	approved := respellLatestVersion(t, service.store, artifactID, respelledLooseList, pmdoc.RendererVersion-1)
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	typeAndUndo(t, service, artifactID)

	settleCurrentGeneration(t, service, artifactID)

	if latest := latestVersionNumber(t, service, artifactID); latest != approved {
		t.Fatalf("settling an edit typed and undone wrote version %d, want none past version %d, which holds the same tree in another renderer version's spelling", latest, approved)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != respelledLooseList {
		t.Fatalf("the latest version holds %q, want %q as it was stored", stored, respelledLooseList)
	}
	requireApprovedAt(t, service, artifactID, approved)

	editLiveTree(t, service, artifactID, replaceRun("third", "third, edited"))
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != approved+1 {
		t.Fatalf("settling an edit that stays left the document at version %d, want %d", latest, approved+1)
	}
}

// A settlement that writes no version leaves the document at the version it found, and the
// events that name one - here `block.invalid`, whose `invalid` attribute no rendering carries -
// have to say that number rather than the one the settlement would have written.
func TestSettlementWritingNoVersionNamesTheOneItLeavesTheDocumentAt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	service.settleRoom(artifactID, 0)
	waitForDocumentVersion(t, service.store, artifactID, 2)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[1].Children[0].Children[0].Children = nil
		return tree
	})
	snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
	settleCurrentGeneration(t, service, artifactID)

	var latest int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select max(number) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&latest); err != nil {
		t.Fatalf("read document versions: %v", err)
	}
	if latest != 3 {
		t.Fatalf("document is at version %d, want the human's 3: flagging a block invalid renders no markdown", latest)
	}
	var blockID, version string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select payload->>'block_id', payload->>'version'
		from events where type = 'block.invalid' order by id desc limit 1
	`).Scan(&blockID, &version); err != nil {
		t.Fatalf("load malformed-block event: %v", err)
	}
	if blockID != "ask-block" || version != "3" {
		t.Fatalf("malformed-block event = block=%q version=%q, want ask-block at version 3", blockID, version)
	}
}

// While another build serves (serveTwoBuilds), settlement repairs an ask block's server-owned
// attributes into step with its answered row for that build's pages (rollWindowAskAttributes),
// once per version: the settlement after the repair finds the block in step and repairs nothing.
func TestSettlementRepairsServerOwnedAskAttributesOncePerVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	service.settleRoom(artifactID, 0)
	var askID string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select id::text from asks where block_artifact_id = $1
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("read indexed ask: %v", err)
	}
	answer := model.AskAnswer{User: "alice", Selected: []string{}, At: time.Now().UTC()}
	answerJSON, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode answer: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update asks set state = 'answered', answer = $2 where id = $1
	`, askID, answerJSON); err != nil {
		t.Fatalf("answer indexed ask: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\""+answer.At.Format(time.RFC3339Nano)+"\" selected=\"[]\"}\nShip it?\n:::\n")
	var repaired int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'block.repaired' and payload->>'block_id' = 'ask-block'
	`).Scan(&repaired); err != nil {
		t.Fatalf("count repairs: %v", err)
	}
	if repaired != 1 {
		t.Fatalf("repair events = %d, want one", repaired)
	}
	settleCurrentGeneration(t, service, artifactID)
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'block.repaired' and payload->>'block_id' = 'ask-block'
	`).Scan(&repaired); err != nil {
		t.Fatalf("count idempotent repairs: %v", err)
	}
	if repaired != 1 {
		t.Fatalf("repair events after repeat = %d, want one", repaired)
	}
}

func TestSettlementRecordsMalformedAskAndRepairsIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 10 * time.Millisecond
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	service.settleRoom(artifactID, 0)
	waitForDocumentVersion(t, service.store, artifactID, 2)

	var askID string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select id::text from asks where block_artifact_id = $1 and block_id = 'ask-block'
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("load indexed ask: %v", err)
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[1].Children[0].Children[0].Children = nil
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	if updates := storedUpdateCount(t, service.store, artifactID); updates <= 1 {
		t.Fatalf("the malformed edit left %d stored updates, want more than the seed's one", updates)
	}
	waitForDocumentVersion(t, service.store, artifactID, 3)
	state := service.room(artifactID)
	state.mu.Lock()
	failures := state.settleFailures
	state.mu.Unlock()
	if failures != 0 {
		t.Fatalf("malformed ask scheduled %d settlement retries, want none", failures)
	}
	const reason = `ask block "ask-block" has an option without a label`
	if got := liveTree(t, service, artifactID).Children[0].Attrs.Block["invalid"]; got != reason {
		t.Fatalf("malformed ask invalid = %#v, want %q", got, reason)
	}
	var malformedMarkdown string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 and number = 3
	`, artifactID).Scan(&malformedMarkdown); err != nil {
		t.Fatalf("load malformed version: %v", err)
	}
	if strings.Contains(malformedMarkdown, ` invalid=`) {
		t.Fatalf("malformed version leaks server state: %q", malformedMarkdown)
	}
	var questionDuringInvalid string
	var optionsDuringInvalidJSON []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select question, options from asks where id = $1
	`, askID).Scan(&questionDuringInvalid, &optionsDuringInvalidJSON); err != nil {
		t.Fatalf("load ask during malformed block: %v", err)
	}
	var optionsDuringInvalid []model.AskOption
	if err := json.Unmarshal(optionsDuringInvalidJSON, &optionsDuringInvalid); err != nil {
		t.Fatalf("decode ask during malformed block: %v", err)
	}
	if questionDuringInvalid != "Should we ship?" || len(optionsDuringInvalid) != 2 ||
		optionsDuringInvalid[0] != (model.AskOption{Label: "Ship", Description: "Release it"}) ||
		optionsDuringInvalid[1] != (model.AskOption{Label: "Hold", Description: "Wait for review"}) {
		t.Fatalf("ask changed during malformed block: question=%q options=%#v", questionDuringInvalid, optionsDuringInvalid)
	}
	var eventBlockID, eventVersion, eventReason string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select payload->>'block_id', payload->>'version', payload->>'reason'
		from events where type = 'block.invalid' order by id desc limit 1
	`).Scan(&eventBlockID, &eventVersion, &eventReason); err != nil {
		t.Fatalf("load malformed-block event: %v", err)
	}
	if eventBlockID != "ask-block" || eventVersion != "3" || eventReason != reason {
		t.Fatalf("malformed-block event = block=%q version=%q reason=%q", eventBlockID, eventVersion, eventReason)
	}

	updatesBeforeRepair := storedUpdateCount(t, service.store, artifactID)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Children[0].Text = "Should we release after review?"
		tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{
			Type: "text",
			Text: "Release: Ship after review",
		}}
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	if updates := storedUpdateCount(t, service.store, artifactID); updates <= updatesBeforeRepair {
		t.Fatalf("the repairing edit left %d stored updates, want more than the %d before it", updates, updatesBeforeRepair)
	}
	waitForDocumentVersion(t, service.store, artifactID, 4)
	if _, exists := liveTree(t, service, artifactID).Children[0].Attrs.Block["invalid"]; exists {
		t.Fatal("repaired ask still has an invalid attribute")
	}
	var question string
	var optionsJSON []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select question, options from asks where id = $1
	`, askID).Scan(&question, &optionsJSON); err != nil {
		t.Fatalf("load repaired ask: %v", err)
	}
	var options []model.AskOption
	if err := json.Unmarshal(optionsJSON, &options); err != nil {
		t.Fatalf("decode repaired options: %v", err)
	}
	if question != "Should we release after review?" || len(options) != 2 ||
		options[0] != (model.AskOption{Label: "Release", Description: "Ship after review"}) ||
		options[1] != (model.AskOption{Label: "Hold", Description: "Wait for review"}) {
		t.Fatalf("repaired ask = question=%q options=%#v", question, options)
	}
	var edits int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'ask.edited' and payload->>'id' = $1
	`, askID).Scan(&edits); err != nil {
		t.Fatalf("count repaired ask edits: %v", err)
	}
	if edits != 1 {
		t.Fatalf("repaired ask edit events = %d, want one", edits)
	}
}

// A browser edit can put a block an ask's body does not allow into it; settlement keeps the block
// and flags it instead of indexing it.
func TestSettlementMarksUnsupportedAskBodyInvalid(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-heading urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n:::\n")
	editLiveTree(t, service, artifactID, appendToAsk(&pmdoc.Node{Type: "heading", Attrs: pmdoc.Attrs{Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}}, Children: []*pmdoc.Node{{Type: "text", Text: "Not an option"}}}))
	settleCurrentGeneration(t, service, artifactID)

	waitForDocumentVersion(t, service.store, artifactID, 2)
	const reason = `ask block "ask-heading" has unsupported body node "heading"`
	if got := liveTree(t, service, artifactID).Children[0].Attrs.Block["invalid"]; got != reason {
		t.Fatalf("unsupported ask body invalid = %#v, want %q", got, reason)
	}
	var asks int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from asks where block_artifact_id = $1 and block_id = 'ask-heading'
	`, artifactID).Scan(&asks); err != nil {
		t.Fatalf("count unsupported ask rows: %v", err)
	}
	if asks != 0 {
		t.Fatalf("unsupported ask rows = %d, want none", asks)
	}
}

// Concurrent browser edits can leave an ask holding a second bullet list, which the browser keeps
// and draws its options from the last list alone. Settlement marks it invalid and leaves its row
// open and as it was, until an edit joins the lists.
func TestSettlementMarksAnAskWithASecondBulletListInvalid(t *testing.T) {
	t.Parallel()
	const reason = `ask block "ask-lists", asking "Should we ship?", holds a second bullet list where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last`
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Defer: Wait a week\n")))
	settleCurrentGeneration(t, service, artifactID)
	assertAskMarkedInvalidAndKept(t, service, artifactID, "ask-lists", reason)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		ask.Children[1].Children = append(ask.Children[1].Children, ask.Children[2].Children...)
		ask.Children = ask.Children[:2]
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "Wait for review"},
		{Label: "Defer", Description: "Wait a week"},
	})
}

// The ask-edit route rebuilds no decision that breaks its content rule, whatever shape breaks it:
// a second list, a second list repeating a label, an item holding more than its text, a block
// after the list. Every edit is refused - options, question, urgency - and writes nothing, and
// the refusal quotes every block of the decision, its id with it, so a caller deleting one with a
// document edit sees every word it removes.
func TestSetAskBlockTextRefusesEveryEditOfAnAskBreakingItsContentRule(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	hold := model.AskOption{Label: "Hold", Description: "Wait for review"}
	defer_ := model.AskOption{Label: "Defer", Description: "Wait a week"}
	for name, test := range map[string]struct {
		block, quoted, kind string
	}{
		"second list":              {"- Defer: Wait a week\n", `"- Defer: Wait a week"`, "bullet_list"},
		"repeated label":           {"- Ship: Only on Fridays\n", `"- Ship: Only on Fridays"`, "bullet_list"},
		"nested sub-item":          {"- Defer: Wait a week\n  - only if finance agrees\n", `"- Defer: Wait a week\n  - only if finance agrees"`, "bullet_list"},
		"second item paragraph":    {"- Defer: Wait a week\n\n  Finance must sign off first.\n", `"- Defer: Wait a week\n\n  Finance must sign off first."`, "bullet_list"},
		"paragraph after the list": {"Stray words after the list\n", `"Stray words after the list"`, "paragraph"},
	} {
		t.Run(name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ask-lists")
			editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, test.block)))
			settleCurrentGeneration(t, service, artifactID)
			before := liveTree(t, service, artifactID)
			for edit, sent := range map[string]AskBlockEdit{
				"the row's options":    {Options: &[]model.AskOption{ship, hold}},
				"every option":         {Options: &[]model.AskOption{ship, hold, defer_}},
				"options and question": {Question: new("Should we ship today?"), Options: &[]model.AskOption{ship, hold, defer_}},
				"question only":        {Question: new("Should we ship today?")},
				"urgency only":         {Urgency: new("high")},
			} {
				err := sendAskOptions(service, artifactID, sent)
				assertBrokenAskEditRefused(t, service, artifactID, before, err)
				if !strings.Contains(err.Error(), "("+test.kind+") reads "+test.quoted) {
					t.Fatalf("%s: err = %v, want it to quote the %s %s", edit, err, test.kind, test.quoted)
				}
			}
			if last := firstAsk(liveTree(t, service, artifactID)).Children[2]; last.Type != test.kind {
				t.Fatalf("the ask's last block = %s, want the %s it was given kept", last.Type, test.kind)
			}
		})
	}
}

// The refusal of a two-list decision, word for word: the content rule it breaks, the one path out,
// and every block quoted in full by its id.
func TestSetAskBlockTextRefusalOfATwoListAskQuotesEveryBlock(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Defer: Wait a week\n  - only if finance agrees\n")))
	settleCurrentGeneration(t, service, artifactID)
	ask := firstAsk(liveTree(t, service, artifactID))
	ids := make([]string, 0, len(ask.Children))
	for _, child := range ask.Children {
		ids = append(ids, strconv.Quote(child.ID()))
	}
	want := `block: ask block "ask-lists", asking "Should we ship?", holds a second bullet list where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last; ` +
		`the ask-edit route does not rebuild a decision that breaks its content rule, so delete the blocks to drop, all in one document edit (dispatch doc-edit, deleting a block by its id; one edit holding one delete per block), which keeps the question's paragraphs and the first list after them, and keeps the same of every decision nested in the blocks it keeps, deleting whole a nested decision the rule leaves nothing of; ` +
		`the blocks to delete are ` + ids[2] + `; then edit the ask; its blocks are: ` +
		`block ` + ids[0] + ` (paragraph) reads "Should we ship?"; ` +
		`block ` + ids[1] + ` (bullet_list) reads "- Ship: Release it\n- Hold: Wait for review"; ` +
		`block ` + ids[2] + ` (bullet_list) reads "- Defer: Wait a week\n  - only if finance agrees"`
	err := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")})
	if err == nil || err.Error() != want {
		t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
	}
}

var quotedAskBlock = regexp.MustCompile(`block ("(?:[^"\\]|\\.)*") \((\w+)\) reads ("(?:[^"\\]|\\.)*")`)

func textWords(node *pmdoc.Node) []string {
	words := []string{}
	pmdoc.Walk(node, func(node *pmdoc.Node) bool {
		words = append(words, strings.FieldsFunc(node.Text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })...)
		return true
	})
	return words
}

var blocksToDelete = regexp.MustCompile(`the blocks to delete are ((?:"(?:[^"\\]|\\.)*"(?:, )?)+)` +
	`(?:; a decision among them whose ask is still open cannot be deleted by a document edit, so ` +
	`answer or resolve that ask, or repair the decision in the document editor, before this delete)?` +
	`; then edit the ask`)

func refusalDeletes(t *testing.T, err error) (deletes []string, quoted map[string]string) {
	t.Helper()
	var unrepresentable *ErrAskBlockUnrepresentable
	if !errors.As(err, &unrepresentable) {
		t.Fatalf("err = %v, want ErrAskBlockUnrepresentable", err)
	}
	quoted = map[string]string{}
	for _, match := range quotedAskBlock.FindAllStringSubmatch(unrepresentable.Reason, -1) {
		id, idErr := strconv.Unquote(match[1])
		text, textErr := strconv.Unquote(match[3])
		if idErr != nil || textErr != nil {
			t.Fatalf("the refusal quotes %s and %s, which do not unquote: %v %v", match[1], match[3], idErr, textErr)
		}
		quoted[id] = text
	}
	list := blocksToDelete.FindAllStringSubmatch(unrepresentable.Reason, -1)
	if len(list) != 1 {
		t.Fatalf("the refusal gives %d delete lists, want one: %v", len(list), err)
	}
	for _, id := range regexp.MustCompile(`"(?:[^"\\]|\\.)*"`).FindAllString(list[0][1], -1) {
		unquoted, unquoteErr := strconv.Unquote(id)
		if unquoteErr != nil {
			t.Fatalf("the refusal names %s to delete, which does not unquote: %v", id, unquoteErr)
		}
		deletes = append(deletes, unquoted)
	}
	return deletes, quoted
}

func followRefusal(t *testing.T, service *Service, artifactID string, edit AskBlockEdit, deleted []int, question string, every []model.AskOption) {
	t.Helper()
	ask := firstAsk(liveTree(t, service, artifactID))
	err := sendAskOptions(service, artifactID, edit)
	deletes, quoted := refusalDeletes(t, err)
	if len(quoted) != len(ask.Children) {
		t.Fatalf("the refusal quotes %d blocks, want the ask's %d: %v", len(quoted), len(ask.Children), err)
	}
	want := make([]string, 0, len(deleted))
	for _, index := range deleted {
		want = append(want, ask.Children[index].ID())
	}
	if !slices.Equal(deletes, want) {
		t.Fatalf("the refusal names %q to delete, want %q: %v", deletes, want, err)
	}
	kept, deletedWords := []string{}, []string{}
	ops := make([]model.EditOp, 0, len(deletes))
	for _, child := range ask.Children {
		id := child.ID()
		if !slices.Contains(deletes, id) {
			kept = append(kept, textWords(child)...)
			continue
		}
		ops = append(ops, model.EditOp{Op: "delete", Block: id})
		for _, word := range textWords(child) {
			if !strings.Contains(quoted[id], word) {
				t.Fatalf("the refusal does not quote %q of block %q it has the caller delete: %v", word, id, err)
			}
			deletedWords = append(deletedWords, word)
		}
	}
	if _, err := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("one document edit deleting %q, as the refusal names: %v", deletes, err)
	}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Question: &question, Options: &every}); err != nil {
		t.Fatalf("ask edit after the document edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", question, every)
	after := textWords(firstAsk(liveTree(t, service, artifactID)))
	for _, word := range append(kept, deletedWords...) {
		if !slices.Contains(after, word) {
			t.Fatalf("the decision lost %q: it reads %q", word, after)
		}
	}
}

// The refusal's one path applies when followed: the caller reads the ids to delete from the
// refusal, deletes them with one document edit, and edits the ask, sending back the deleted list's
// option with the words the refusal quoted.
func TestSetAskBlockTextRefusalOfABrokenAskNamesAPathThatApplies(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	hold := model.AskOption{Label: "Hold", Description: "Wait for review"}
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Defer: Wait a week\n  - only if finance agrees\n")))
	settleCurrentGeneration(t, service, artifactID)
	followRefusal(t, service, artifactID, AskBlockEdit{Options: &[]model.AskOption{ship, hold}}, []int{2}, "Should we ship?",
		[]model.AskOption{ship, hold, {Label: "Defer", Description: "Wait a week, only if finance agrees"}})
}

// With two extra lists, a document edit deleting one is refused (it leaves the decision broken),
// so the refusal names both, to delete in one document edit, which applies.
func TestSetAskBlockTextRefusalOfAThreeListAskNamesEveryDeleteInOneEdit(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	hold := model.AskOption{Label: "Hold", Description: "Wait for review"}
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Defer: Wait a week\n")))
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Drop: Abandon it\n")))
	settleCurrentGeneration(t, service, artifactID)
	followRefusal(t, service, artifactID, AskBlockEdit{Options: &[]model.AskOption{ship, hold}}, []int{2, 3}, "Should we ship?",
		[]model.AskOption{ship, hold, {Label: "Defer", Description: "Wait a week"}, {Label: "Drop", Description: "Abandon it"}})
}

// Whatever shape breaks the rule - a list before the question, a paragraph after the list, a
// paragraph holding no text before the one holding the question - the refusal names the blocks
// whose deletion leaves the question's paragraphs and the first list after them, and a document
// edit deleting exactly those applies.
func TestSetAskBlockTextRefusalNamesADeleteThatAppliesWhateverTheShape(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	hold := model.AskOption{Label: "Hold", Description: "Wait for review"}
	emptyParagraph := func(id string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)}}
	}
	for name, test := range map[string]struct {
		children func(t *testing.T, question, list *pmdoc.Node) []*pmdoc.Node
		deleted  []int
		question string
		every    []model.AskOption
	}{
		"list before the question": {
			children: func(t *testing.T, question, list *pmdoc.Node) []*pmdoc.Node {
				return []*pmdoc.Node{parsedBlock(t, "- Early: First words\n"), question, list}
			},
			deleted: []int{0}, question: "Should we ship?",
			every: []model.AskOption{{Label: "Early", Description: "First words"}, ship, hold},
		},
		"paragraph after the list": {
			children: func(t *testing.T, question, list *pmdoc.Node) []*pmdoc.Node {
				return []*pmdoc.Node{question, list, parsedBlock(t, "Decide by Friday.\n")}
			},
			deleted: []int{2}, question: "Should we ship?\n\nDecide by Friday.", every: []model.AskOption{ship, hold},
		},
		"empty first paragraph": {
			children: func(t *testing.T, question, list *pmdoc.Node) []*pmdoc.Node {
				return []*pmdoc.Node{emptyParagraph("empty-para"), list, question}
			},
			deleted: []int{0, 1}, question: "Should we ship?", every: []model.AskOption{ship, hold},
		},
		"empty first paragraph, two lists": {
			children: func(t *testing.T, question, list *pmdoc.Node) []*pmdoc.Node {
				return []*pmdoc.Node{emptyParagraph("empty-para"), list, parsedBlock(t, "- Defer: Wait a week\n"), question}
			},
			deleted: []int{0, 1, 2}, question: "Should we ship?",
			every: []model.AskOption{ship, hold, {Label: "Defer", Description: "Wait a week"}},
		},
		"list, empty paragraph, list": {
			children: func(t *testing.T, question, list *pmdoc.Node) []*pmdoc.Node {
				return []*pmdoc.Node{parsedBlock(t, "- Defer: Wait a week\n"), emptyParagraph("empty-para"), list, question}
			},
			deleted: []int{0, 1, 2}, question: "Should we ship?",
			every: []model.AskOption{ship, hold, {Label: "Defer", Description: "Wait a week"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ask-lists")
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				ask := firstAsk(tree)
				ask.Children = test.children(t, ask.Children[0], ask.Children[1])
				return tree
			})
			settleCurrentGeneration(t, service, artifactID)
			followRefusal(t, service, artifactID, AskBlockEdit{Urgency: new("high")}, test.deleted, test.question, test.every)
		})
	}
}

// A person's document edit can leave an ask holding no question at all, which settlement flags
// `invalid` while it leaves the row as it was. An ask edit carrying a question writes one back
// into the block: the option list is the node the document already held, the row takes the new
// question, and the next settlement clears the flag. A decision holding a second list is written
// the same way, every list of it kept as it is, since the content rule it breaks is weighed
// after its question: no delete repairs a decision while it asks nothing.
func TestEditAskRepairsAnEmptyQuestion(t *testing.T) {
	t.Parallel()
	t.Run("the decision keeps its content rule", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			firstAsk(tree).Children[0].Children = nil
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		options := firstAsk(liveTree(t, service, artifactID)).Children[1]
		var stored AskBlockText
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			stored, err = service.SetAskBlockText(ctx, artifactID, "ask-lists",
				AskBlockEdit{Question: new("Should we ship it today?")}, model.Actor{Kind: "user", ID: "alice"})
			return err
		}); err != nil {
			t.Fatalf("the ask edit sending a question to the emptied decision: %v", err)
		}
		if stored.SeveralOptionLists {
			t.Fatalf("the repair of a decision holding one list reports it as holding several, "+
				"so its row would keep options the block does not hold: %#v", stored)
		}
		ask := firstAsk(liveTree(t, service, artifactID))
		block, err := parseAskBlock(ask)
		if err != nil {
			t.Fatalf("the repaired block does not parse: %v", err)
		}
		if block.question != "Should we ship it today?" {
			t.Fatalf("the repaired block asks %q, want the question the ask edit sent", block.question)
		}
		if last := ask.Children[len(ask.Children)-1]; !last.EqualWithBlockIDs(options) {
			t.Fatalf("the question edit rewrote the option list, want the very nodes the document held")
		}
		settleCurrentGeneration(t, service, artifactID)
		assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship it today?", []model.AskOption{
			{Label: "Ship", Description: "Release it"},
			{Label: "Hold", Description: "Wait for review"},
		})
	})

	t.Run("the decision holds a second bullet list", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			ask.Children[0].Children = nil
			ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		bulletLists := func(ask *pmdoc.Node) []*pmdoc.Node {
			found := []*pmdoc.Node{}
			for _, child := range ask.Children {
				if child.Type == "bullet_list" {
					found = append(found, child)
				}
			}
			return found
		}
		held := bulletLists(firstAsk(liveTree(t, service, artifactID)))
		if len(held) != 2 {
			t.Fatalf("the emptied decision holds %d bullet lists, want the two it was given", len(held))
		}
		var stored AskBlockText
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			stored, err = service.SetAskBlockText(ctx, artifactID, "ask-lists",
				AskBlockEdit{Question: new("Should we ship it today?")}, model.Actor{Kind: "user", ID: "alice"})
			return err
		}); err != nil {
			t.Fatalf("the ask edit sending a question to the emptied decision: %v", err)
		}
		ask := firstAsk(liveTree(t, service, artifactID))
		block, err := parseAskBlock(ask)
		if err != nil {
			t.Fatalf("the repaired block does not parse: %v", err)
		}
		every := []model.AskOption{
			{Label: "Ship", Description: "Release it"},
			{Label: "Hold", Description: "Wait for review"},
			{Label: "Defer", Description: "Wait a week"},
		}
		if block.question != "Should we ship it today?" || !slices.Equal(block.options, every) {
			t.Fatalf("the repaired block asks %q with options %#v, want the question sent and every option of both lists",
				block.question, block.options)
		}
		written := bulletLists(ask)
		if len(written) != len(held) {
			t.Fatalf("the question edit left %d bullet lists, want the %d the document held", len(written), len(held))
		}
		for index, list := range written {
			if !list.EqualWithBlockIDs(held[index]) {
				t.Fatalf("the question edit rewrote bullet list %d, want the very nodes the document held", index)
			}
		}
		if stored.Question != block.question || !slices.Equal(stored.Options, every) {
			t.Fatalf("the ask row takes question %q with options %#v, want what the block holds",
				stored.Question, stored.Options)
		}
		if !stored.SeveralOptionLists {
			t.Fatalf("the repair of a decision holding two lists does not report them: %#v", stored)
		}
	})
}

// An ask edit carrying no question cannot repair an emptied question, so it is refused with the
// step that does: sending the ask edit again with a question. Where that ask breaks its content
// rule too the refusal says the same thing and names no delete: a document edit may not leave a
// decision it changes unreadable, and one asking nothing is unreadable, so the deletes the
// content rule would name are a step no caller can take yet.
func TestEditAskOfAnEmptyQuestionNamesTheStep(t *testing.T) {
	t.Parallel()
	t.Run("the decision keeps its content rule", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			firstAsk(tree).Children[0].Children = nil
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		err := editAskUrgency(service, artifactID, "ask-lists")
		want := `block: ask block "ask-lists" has an empty question; send this ask edit again with a question, ` +
			`which writes it into the block`
		if err == nil || err.Error() != want {
			t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
		}
		assertAskEditWroteNothing(t, service, artifactID, before, err)
	})
	t.Run("the decision breaks its content rule too", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			ask.Children[0].Children = nil
			ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		err := editAskUrgency(service, artifactID, "ask-lists")
		want := `block: ask block "ask-lists" has an empty question; send this ask edit again with a question, ` +
			`which writes it into the block`
		if err == nil || err.Error() != want {
			t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
		}
		if blocksToDelete.MatchString(err.Error()) {
			t.Fatalf("the refusal = %v, want it to name no delete while the decision asks nothing", err)
		}
		assertAskEditWroteNothing(t, service, artifactID, before, err)
	})

	t.Run("a paragraph the question would replace holds an image", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			ask.Children[0] = parsedBlock(t, "![a photo](/photo.png)\n")
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		photo := firstAsk(before).Children[0].ID()
		err := sendAskOptions(service, artifactID, AskBlockEdit{Question: new("Should we ship?")})
		want := `block: ask block "ask-lists" has an empty question, and writing a question into it would delete ` +
			`what one of its paragraphs holds, which is no text: block ` + strconv.Quote(photo) +
			` (paragraph) reads "![a photo](/photo.png)"; write the question beside that paragraph instead - ` +
			`a document edit inserting it after ` + strconv.Quote("block:"+photo) + ` (dispatch doc-edit) ` +
			`writes it into the decision, and so does the document editor; ` +
			`either keeps what the paragraph holds`
		if err == nil || err.Error() != want {
			t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
		}
		assertAskEditWroteNothing(t, service, artifactID, before, err)

		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
			Op: "insert", After: "block:" + photo, Markdown: "Should we ship?",
		}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("the insert the refusal names: %v", err)
		}
		repaired := firstAsk(liveTree(t, service, artifactID))
		markdown, err := renderBlock(repaired)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(markdown, "![a photo](/photo.png)\n\nShould we ship?\n\n- ") {
			t.Fatalf("the decision after the insert = %q, want the image, then the question, then its options", markdown)
		}
	})

	for _, test := range []struct {
		name        string
		layout      func(t *testing.T, ask *pmdoc.Node)
		photo       int
		ask, broken string
	}{
		{
			name: "an image after the options of an empty question",
			layout: func(t *testing.T, ask *pmdoc.Node) {
				ask.Children[0].Children = nil
				ask.Children = append(ask.Children, parsedBlock(t, "![a photo](/photo.png)\n"))
			},
			photo:  2,
			ask:    `"ask-lists"`,
			broken: "a paragraph after its options",
		},
		{
			name: "an image before the options and a second bullet list after them",
			layout: func(t *testing.T, ask *pmdoc.Node) {
				ask.Children[0] = parsedBlock(t, "![a photo](/photo.png)\n")
				ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
			},
			photo:  0,
			ask:    `"ask-lists"`,
			broken: "a second bullet list",
		},
		{
			name: "an image before the options and an option holding a decision with two lists",
			layout: func(t *testing.T, ask *pmdoc.Node) {
				ask.Children[0] = parsedBlock(t, "![a photo](/photo.png)\n")
				nested := parsedBlock(t, ":::ask{#ask-nested urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
				nested.Children = append(nested.Children, parsedBlock(t, "- Tuesday\n"))
				item := ask.Children[1].Children[0]
				item.Children = append(item.Children, nested)
			},
			photo:  0,
			ask:    `"ask-nested", asking "Which day?",`,
			broken: "a second bullet list",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ask-lists")
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				test.layout(t, firstAsk(tree))
				return tree
			})
			settleCurrentGeneration(t, service, artifactID)
			before := liveTree(t, service, artifactID)
			photo := firstAsk(before).Children[test.photo].ID()
			err := sendAskOptions(service, artifactID, AskBlockEdit{Question: new("Should we ship?")})
			want := `block: ask block "ask-lists" has an empty question, and writing a question into it would delete ` +
				`what one of its paragraphs holds, which is no text: block ` + strconv.Quote(photo) +
				` (paragraph) reads "![a photo](/photo.png)"; ask block ` + test.ask + ` holds ` + test.broken +
				` where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most ` +
				`one bullet list, last, and a document edit that leaves it so is refused, so no insert of the ` +
				`question applies - write the question in the document editor, which keeps what the paragraph holds`
			if err == nil || err.Error() != want {
				t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
			}
			assertAskEditWroteNothing(t, service, artifactID, before, err)

			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
				Op: "insert", After: "block:" + photo, Markdown: "Should we ship?",
			}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err == nil || !strings.Contains(err.Error(), test.broken) {
				t.Fatalf("the insert after the image = %v, want it refused for %s", err, test.broken)
			}
		})
	}
}

// The refusals of a decision whose question a person emptied and which holds a second bullet
// list name a path a caller can walk, step by step: the edit carrying no question is refused for
// the question, the ask edit carrying one writes it whatever the content rule says, the refusal
// after that names the blocks to delete, one document edit deletes them, and the ask edit after
// it applies. The decision ends reading as one, and every word no refusal named for deletion -
// the words under an option among them - is still in the document.
func TestEditAskRefusalOfAnEmptyQuestionNamesAPathThatApplies(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		ask.Children[0].Children = nil
		ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	before := liveTree(t, service, artifactID)

	urgency := editAskUrgency(service, artifactID, "ask-lists")
	want := `block: ask block "ask-lists" has an empty question; send this ask edit again with a question, ` +
		`which writes it into the block`
	if urgency == nil || urgency.Error() != want {
		t.Fatalf("refusal of the urgency edit =\n%v\nwant\n%s", urgency, want)
	}
	assertAskEditWroteNothing(t, service, artifactID, before, urgency)

	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		stored, err = service.SetAskBlockText(ctx, artifactID, "ask-lists",
			AskBlockEdit{Question: new("Should we ship?")}, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("the ask edit sent again with a question, as the refusal names: %v\nrefusal: %v", err, urgency)
	}
	every := []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "Wait for review"},
		{Label: "Defer", Description: "Wait a week"},
	}
	written, parseErr := parseAskBlock(firstAsk(liveTree(t, service, artifactID)))
	if parseErr != nil {
		t.Fatalf("the decision does not parse once the question is written: %v", parseErr)
	}
	if written.question != "Should we ship?" || !slices.Equal(written.options, every) {
		t.Fatalf("the decision asks %q with options %#v, want the question sent and every option of both lists",
			written.question, written.options)
	}
	if stored.Question != written.question || !slices.Equal(stored.Options, every) {
		t.Fatalf("the ask row takes question %q with options %#v, want what the block holds",
			stored.Question, stored.Options)
	}

	broken := editAskUrgency(service, artifactID, "ask-lists")
	deletes, _ := refusalDeletes(t, broken)
	ask := firstAsk(liveTree(t, service, artifactID))
	ops := make([]model.EditOp, 0, len(deletes))
	kept := []string{}
	for _, child := range ask.Children {
		if id := child.ID(); slices.Contains(deletes, id) {
			ops = append(ops, model.EditOp{Op: "delete", Block: id})
			continue
		}
		kept = append(kept, textWords(child)...)
	}
	if len(ops) != len(deletes) {
		t.Fatalf("the refusal names %q to delete, which are not all blocks of the decision: %v", deletes, broken)
	}

	if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
		t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", deletes, applyErr, broken)
	}
	if editErr := editAskUrgency(service, artifactID, "ask-lists"); editErr != nil {
		t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", deletes, editErr, broken)
	}
	settleCurrentGeneration(t, service, artifactID)
	after := liveTree(t, service, artifactID)
	repaired := firstAsk(after)
	if got, exists := repaired.Attrs.Block["invalid"]; exists {
		t.Fatalf("after following the refusals the decision is invalid: %#v", got)
	}
	if reason := readAskBlockStrictly(repaired); reason != nil || repaired.Attrs.Block["urgency"] != "high" {
		t.Fatalf("after following the refusals the decision reads %v with urgency %v, want it valid and the ask edit applied",
			reason, repaired.Attrs.Block["urgency"])
	}
	words := textWords(after)
	for _, word := range kept {
		if slices.Contains(words, word) {
			continue
		}
		t.Fatalf("the document lost %q, which no refusal named for deletion: it reads %q", word, words)
	}
}

// An options edit of a decision holding more than one bullet list cannot say which list an
// option is in, so it is refused on the options while the emptied question still has it read
// leniently: a merge across the lists would move a person's words from one into another. The
// question alone applies, and once the decision reads as one the same options edit applies too.
func TestEditAskOptionsOfADecisionHoldingTwoListsWaitForTheQuestion(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		ask.Children[0].Children = nil
		ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	before := liveTree(t, service, artifactID)
	options := []model.AskOption{
		{Label: "Ship", Description: "Release it today"},
		{Label: "Hold", Description: "Wait for review"},
		{Label: "Defer", Description: "Wait a week"},
	}
	edit := AskBlockEdit{Question: new("Should we ship?"), Options: &options}
	err := sendAskOptions(service, artifactID, edit)
	want := `options: this decision holds more than one bullet list, so an options edit cannot say which list ` +
		`an option is in; send the question alone, and edit the options once the decision reads as one`
	if err == nil || err.Error() != want {
		t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
	}
	assertAskEditWroteNothing(t, service, artifactID, before, err)
	if questionErr := sendAskOptions(service, artifactID, AskBlockEdit{Question: new("Should we ship?")}); questionErr != nil {
		t.Fatalf("the question alone, as the refusal names: %v\nrefusal: %v", questionErr, err)
	}
	deletes, _ := refusalDeletes(t, sendAskOptions(service, artifactID, edit))
	ops := make([]model.EditOp, 0, len(deletes))
	for _, id := range deletes {
		ops = append(ops, model.EditOp{Op: "delete", Block: id})
	}
	if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
		t.Fatalf("one document edit deleting %q, as the refusal names: %v", deletes, applyErr)
	}
	if editErr := sendAskOptions(service, artifactID, edit); editErr != nil {
		t.Fatalf("the options edit once the decision reads as one: %v", editErr)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
}

func askRowCount(t *testing.T, service *Service, artifactID, blockID string) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from asks where block_artifact_id = $1 and block_id = $2
	`, artifactID, blockID).Scan(&count); err != nil {
		t.Fatalf("count the ask rows of block %q: %v", blockID, err)
	}
	return count
}

// Every decision body of one to five blocks - each a paragraph holding text (P), a paragraph
// holding none (E), a bullet list (L), or a bullet list whose item holds a nested list (N) - that
// breaks the content rule is refused, and the refusal followed exactly as written - the same ask
// edit again with a question where no paragraph of the body holds text, then ONE document edit
// holding one delete per block it names, then the same ask edit - leaves the decision valid,
// every word it did not name for deletion still in the document, and every word it did quoted in
// it; or the refusal names no delete and says why. No body is skipped for resembling another, and
// each block's words are its own, so a lost word names its block.
func TestSetAskBlockTextRefusalOfEveryBrokenBodyLeadsToAValidDecision(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	bodies := askBodies([]string{"P", "E", "L", "N"}, 5)
	if len(bodies) != 4+16+64+256+1024 {
		t.Fatalf("enumerated %d bodies, want every one of 1364", len(bodies))
	}
	var (
		mu                        sync.Mutex
		broken, followed, unnamed int
		noDelete                  = map[string]int{}
		noDeleteShape             = map[string]string{}
	)
	testcleanup.Add(t, func() {
		t.Logf("%d bodies enumerated, %d breaking the content rule: %d followed to a valid decision, %d naming no delete and saying why, %d failing",
			len(bodies), broken, followed, unnamed, broken-followed-unnamed)
		for reason, count := range noDelete {
			t.Logf("%d naming no delete (%s among them): %s", count, noDeleteShape[reason], reason)
		}
	})
	for index, body := range bodies {
		children := make([]*pmdoc.Node, len(body))
		for position, kind := range body {
			children[position] = askBodyBlock(t, kind, position+1)
		}
		if pmdoc.AskContentError(&pmdoc.Node{Type: "ask", Children: children}) == nil {
			continue
		}
		broken++
		shape := strings.Join(body, "-")
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			artifactID := createIssueDocument(t, service.store, index+2, "# First")
			seedServiceText(t, service, artifactID, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
			settleCurrentGeneration(t, service, artifactID)
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				firstAsk(tree).Children = children
				return tree
			})
			settleCurrentGeneration(t, service, artifactID)
			before := liveTree(t, service, artifactID)
			ask := firstAsk(before)
			edit := AskBlockEdit{Urgency: new("high")}
			err := sendAskOptions(service, artifactID, edit)
			unrepresentable := askEditRefusal(t, before, "ask-lists", err)
			breaksTheRule := true
			if unrepresentable.Reason == emptyQuestionStep("ask-lists") {
				before, ask, err, unrepresentable, breaksTheRule = followEmptyQuestionStep(
					t, service, artifactID, "ask-lists", &edit, err, unrepresentable)
			}
			kept := textWords(before)
			if breaksTheRule {
				if !blocksToDelete.MatchString(unrepresentable.Reason) {
					why := noDeleteExplanation(ask, unrepresentable.Reason)
					if why == "" || strings.Contains(unrepresentable.Reason, "delete the blocks") {
						t.Fatalf("the refusal names no delete list and does not say why: %v", err)
					}
					if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
						t.Fatalf("the refused ask edit wrote to the document: %v", err)
					}
					mu.Lock()
					defer mu.Unlock()
					unnamed++
					if noDelete[why]++; noDelete[why] == 1 {
						noDeleteShape[why] = shape
					}
					return
				}
				deletes, quoted := refusalDeletes(t, err)
				if len(deletes) == 0 || len(quoted) != len(ask.Children) {
					t.Fatalf("the refusal names %q to delete and quotes %d blocks, want a delete and the ask's %d: %v", deletes, len(quoted), len(ask.Children), err)
				}
				ops := make([]model.EditOp, 0, len(deletes))
				for _, id := range deletes {
					if !slices.ContainsFunc(ask.Children, func(child *pmdoc.Node) bool {
						held, present := child.Attrs.BlockID.Get()
						return present && held == id
					}) {
						t.Fatalf("the refusal names %q to delete, which is no block of the ask: %v", id, err)
					}
					ops = append(ops, model.EditOp{Op: "delete", Block: id})
				}
				kept = []string{}
				for _, block := range before.Children {
					if block != ask {
						kept = append(kept, textWords(block)...)
						continue
					}
					for _, child := range ask.Children {
						id := child.ID()
						if !slices.Contains(deletes, id) {
							kept = append(kept, textWords(child)...)
							continue
						}
						for _, word := range textWords(child) {
							if !strings.Contains(quoted[id], word) {
								t.Fatalf("the refusal does not quote %q of block %q it has the caller delete: %v", word, id, err)
							}
						}
					}
				}
				if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
					t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", deletes, applyErr, err)
				}
				if editErr := sendAskOptions(service, artifactID, edit); editErr != nil {
					t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", deletes, editErr, err)
				}
			}
			settleCurrentGeneration(t, service, artifactID)
			after := liveTree(t, service, artifactID)
			repaired := firstAsk(after)
			if got, exists := repaired.Attrs.Block["invalid"]; exists {
				t.Fatalf("after following the refusal the ask is invalid: %v\nrefusal: %v", got, err)
			}
			block, parseErr := parseAskBlock(repaired)
			if strictErr := readAskBlockStrictly(repaired); parseErr != nil || strictErr != nil || repaired.Attrs.Block["urgency"] != "high" {
				t.Fatalf("after following the refusal the ask reads %v / %v with urgency %v, want it valid and the ask edit applied\nrefusal: %v",
					parseErr, strictErr, repaired.Attrs.Block["urgency"], err)
			}
			if edit.Question != nil && block.question != *edit.Question {
				t.Fatalf("after following the refusal the ask asks %q, want the question the follow wrote, %q\nrefusal: %v",
					block.question, *edit.Question, err)
			}
			if state, question, options := blockAskRow(t, service, artifactID, "ask-lists"); state != "open" || question != block.question || !slices.Equal(options, block.options) {
				t.Fatalf("ask row = state=%q question=%q options=%#v, want it open as the block reads: %q %#v", state, question, options, block.question, block.options)
			}
			words := textWords(after)
			for _, word := range kept {
				if !slices.Contains(words, word) {
					t.Fatalf("the document lost %q, which the refusal did not name for deletion: it reads %q\nrefusal: %v", word, words, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			followed++
		})
	}
}

func askBodyBlock(t *testing.T, kind string, position int) *pmdoc.Node {
	t.Helper()
	var block *pmdoc.Node
	switch kind {
	case "P":
		block = parsedBlock(t, fmt.Sprintf("Question%d asks%d?\n", position, position))
	case "E":
		block = &pmdoc.Node{Type: "paragraph"}
	case "L":
		block = parsedBlock(t, fmt.Sprintf("- Option%d: Means%d\n- Other%d\n", position, position, position))
	case "N":
		block = parsedBlock(t, fmt.Sprintf("- Choice%d: Holds%d\n  - Nested%d\n", position, position, position))
	default:
		t.Fatalf("no ask body block of kind %q", kind)
	}
	block.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("body-%d", position))
	return block
}

func askBodies(kinds []string, longest int) [][]string {
	var bodies [][]string
	var extend func(body []string)
	extend = func(body []string) {
		if len(body) > 0 {
			bodies = append(bodies, body)
		}
		if len(body) == longest {
			return
		}
		for _, kind := range kinds {
			extend(append(slices.Clone(body), kind))
		}
	}
	extend(nil)
	return bodies
}

func noDeleteExplanation(ask *pmdoc.Node, reason string) string {
	question := slices.ContainsFunc(ask.Children, func(child *pmdoc.Node) bool {
		return child.Type == "paragraph" && strings.TrimSpace(pmdoc.TextContent(child)) != ""
	})
	if question {
		return ""
	}
	const explanation = "no document edit deleting this decision's blocks, or those of a decision nested in it, leaves it valid"
	if strings.Contains(reason, explanation) && strings.Contains(reason, repairedInTheEditor) {
		return explanation
	}
	return ""
}

// AskContentError reads the decisions nested in an ask too, so an ask whose own blocks keep the
// rule breaks it when an option holds a decision with two lists. Deleting the ask's own blocks
// repairs nothing there, and a document edit may not leave a decision it changes unreadable, so
// the refusal names the nested decision's own extra block, by its id, as the one edit that
// repairs both - which applies, and the ask edit after it.
func TestSetAskBlockTextRefusalOfAnAskHoldingABrokenDecisionNamesTheNestedDelete(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	nested := parsedBlock(t, ":::ask{#ask-nested urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
	nested.Children = append(nested.Children, parsedBlock(t, "- Tuesday\n"))
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := firstAsk(tree).Children[1].Children[0]
		item.Children = append(item.Children, nested)
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	before := liveTree(t, service, artifactID)
	options := firstAsk(before).Children[1].ID()
	tuesday := firstAsk(before).Children[1].Children[0].Children[1].Children[2].ID()
	err := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")})
	assertBrokenAskEditRefused(t, service, artifactID, before, err)
	deletes, quoted := refusalDeletes(t, err)
	if !slices.Equal(deletes, []string{tuesday}) {
		t.Fatalf("the refusal names %q to delete, want the nested decision's second list %q alone: %v", deletes, tuesday, err)
	}
	if !strings.Contains(quoted[options], "Tuesday") {
		t.Fatalf("the refusal quotes the option list as %q, want the nested decision's words in it: %v", quoted[options], err)
	}
	ops := []model.EditOp{{Op: "delete", Block: tuesday}}
	if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
		t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", tuesday, applyErr, err)
	}
	if editErr := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")}); editErr != nil {
		t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", tuesday, editErr, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	repaired := firstAsk(liveTree(t, service, artifactID))
	if reason := readAskBlockStrictly(repaired); reason != nil || repaired.Attrs.Block["urgency"] != "high" {
		t.Fatalf("after following the refusal the ask reads %v with urgency %v, want it valid and the ask edit applied", reason, repaired.Attrs.Block["urgency"])
	}
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "Wait for review"},
	})
	if state, question, options := blockAskRow(t, service, artifactID, "ask-nested"); state != "open" ||
		question != "Which day?" || !slices.Equal(options, []model.AskOption{{Label: "Monday"}}) {
		t.Fatalf("the nested ask row = state=%q question=%q options=%#v, want it open as its repaired block reads", state, question, options)
	}
}

// The exhaustive test above with a fifth kind of block, D: a bullet list whose option holds a
// decision of its own, valid or broken, its body cycled through every body of one to three blocks
// over the same four kinds. Every decision body of one to four blocks over the five kinds is
// enumerated, and each one that breaks the content rule - its own blocks', or a nested decision's,
// which the rule reads too - is refused for every decision an option holds that settlement cannot
// read and for the decision itself. Each refusal is followed exactly as written - the same ask
// edit again with a question where the decision asks nothing, then ONE document edit holding one
// delete per block it names, then the same ask edit - and leaves the decision it was sent to
// valid, every word it did not name for deletion still in the document and every word it did
// quoted in it; or it names no delete and says why, naming no decision that already reads as one,
// so a caller is never sent to one, nor from the decision to the one holding it and back.
func TestSetAskBlockTextRefusalOfEveryBrokenBodyHoldingADecisionLeadsToAValidDecision(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	nested := askBodies([]string{"P", "E", "L", "N"}, 3)
	bodies := askBodies([]string{"P", "E", "L", "N", "D"}, 4)
	if len(nested) != 4+16+64 || len(bodies) != 5+25+125+625 {
		t.Fatalf("enumerated %d nested bodies and %d bodies, want every one of 84 and 780", len(nested), len(bodies))
	}
	var (
		mu                               sync.Mutex
		broken, followed, unnamed, valid int
		noDelete                         = map[string]int{}
		noDeleteShape                    = map[string]string{}
	)
	testcleanup.Add(t, func() {
		t.Logf("%d bodies enumerated, %d breaking the content rule: %d refusals followed to a valid decision, "+
			"%d naming no delete and saying why; %d of the %d bodies end with the decision reading as one",
			len(bodies), broken, followed, unnamed, valid, broken)
		for reason, count := range noDelete {
			t.Logf("%d naming no delete (%s among them): %s", count, noDeleteShape[reason], reason)
		}
	})
	for index, body := range bodies {
		build := func(t *testing.T) []*pmdoc.Node {
			built := make([]*pmdoc.Node, len(body))
			for position, kind := range body {
				if kind != "D" {
					built[position] = askBodyBlock(t, kind, position+1)
					continue
				}
				built[position] = askNestedDecisionBlock(t, position+1, nested[(index+position)%len(nested)])
			}
			return built
		}
		shape := make([]string, len(body))
		for position, kind := range body {
			shape[position] = kind
			if kind == "D" {
				shape[position] += strings.Join(nested[(index+position)%len(nested)], "")
			}
		}
		if pmdoc.AskContentError(&pmdoc.Node{Type: "ask", Children: build(t)}) == nil {
			continue
		}
		broken++
		t.Run(strings.Join(shape, "-"), func(t *testing.T) {
			t.Parallel()
			artifactID := createIssueDocument(t, service.store, index+2, "# First")
			seedServiceText(t, service, artifactID, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
			settleCurrentGeneration(t, service, artifactID)
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				firstAsk(tree).Children = build(t)
				return tree
			})
			settleCurrentGeneration(t, service, artifactID)
			before := liveTree(t, service, artifactID)
			unreadable := unreadableAsks(before)
			whys := []string{}
			for _, decision := range nestedAsks(firstAsk(before).Children) {
				if readAskBlockStrictly(decision) == nil {
					continue
				}
				id := decision.ID()
				whys = append(whys, followAskRefusal(t, service, artifactID, id))
			}
			if readAskBlockStrictly(firstAsk(liveTree(t, service, artifactID))) != nil {
				whys = append(whys, followAskRefusal(t, service, artifactID, "ask-lists"))
			} else if err := editAskUrgency(service, artifactID, "ask-lists"); err != nil {
				t.Fatalf("ask edit of the decision the nested repair left reading as one: %v", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			after := liveTree(t, service, artifactID)
			for id, reason := range unreadableAsks(after) {
				if _, found := unreadable[id]; !found {
					t.Fatalf("after following every refusal, ask block %q no longer reads as a decision: %v", id, reason)
				}
				next := editAskUrgency(service, artifactID, id)
				var unrepresentable *ErrAskBlockUnrepresentable
				if !errors.As(next, &unrepresentable) || blocksToDelete.MatchString(unrepresentable.Reason) {
					t.Fatalf("the edit of ask block %q, which still does not read as a decision (%v), = %v, want a refusal naming no delete",
						id, reason, next)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if readAskBlockStrictly(firstAsk(after)) == nil {
				valid++
			}
			for _, why := range whys {
				if why == "" {
					followed++
					continue
				}
				unnamed++
				if noDelete[why]++; noDelete[why] == 1 {
					noDeleteShape[why] = strings.Join(shape, "-")
				}
			}
		})
	}
}

// The four shapes the review of sjawhar/legion#2433 found, word for word: a decision and the one
// an option holds both breaking the rule, where one edit must repair both; a decision holding one
// that reads as no decision for another reason (an empty question) before the one that breaks the
// rule, which the refusal must not name in its place; and the two where the decision holding the
// edited one would have to change - it has no question of its own, or it is decided and broken
// too - where the refusal names no delete and no decision to edit.
func TestSetAskBlockTextRefusalOfNestedDecisionsNamesOnlyWhatBreaksTheRule(t *testing.T) {
	t.Parallel()
	t.Run("the decision and the one it holds both broken", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			decision := parsedBlock(t, ":::ask{#ask-nested urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
			decision.Children = append(decision.Children, parsedBlock(t, "- Tuesday\n"))
			item := ask.Children[1].Children[0]
			item.Children = append(item.Children, decision)
			ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		outer := firstAsk(before)
		tuesday := outer.Children[1].Children[0].Children[1].Children[2].ID()
		defer_ := outer.Children[2].ID()
		held := editAskUrgency(service, artifactID, "ask-nested")
		if held == nil || blocksToDelete.MatchString(held.Error()) || sendsTheCallerOn(held.Error()) ||
			noDeleteReason(held.Error()) != heldBackByItsHolder {
			t.Fatalf("the refusal of the held decision = %v, want it to name no delete and no decision to edit", held)
		}
		assertHeldBackByItsHolder(t, before, "ask-nested", held)
		if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
			t.Fatalf("the refused ask edit wrote to the document: %v", held)
		}
		err := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")})
		deletes, _ := refusalDeletes(t, err)
		if !slices.Equal(deletes, []string{tuesday, defer_}) {
			t.Fatalf("the refusal names %q to delete, want the held decision's second list and the decision's own %q: %v",
				deletes, []string{tuesday, defer_}, err)
		}
		ops := []model.EditOp{{Op: "delete", Block: tuesday}, {Op: "delete", Block: defer_}}
		if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
			t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", deletes, applyErr, err)
		}
		if editErr := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")}); editErr != nil {
			t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", deletes, editErr, err)
		}
		settleCurrentGeneration(t, service, artifactID)
		repaired := firstAsk(liveTree(t, service, artifactID))
		if reason := readAskBlockStrictly(repaired); reason != nil || repaired.Attrs.Block["urgency"] != "high" {
			t.Fatalf("after following the refusal the decision reads %v with urgency %v, want it valid and the ask edit applied", reason, repaired.Attrs.Block["urgency"])
		}
		if editErr := editAskUrgency(service, artifactID, "ask-nested"); editErr != nil {
			t.Fatalf("ask edit of the held decision after the one edit: %v", editErr)
		}
	})
	t.Run("an unreadable decision before the broken one", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			list := firstAsk(tree).Children[1]
			empty := parsedBlock(t, ":::ask{#ask-y urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich month?\n\n- May\n:::\n")
			broken := parsedBlock(t, ":::ask{#ask-nested urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
			empty.Children[0].Children = nil
			broken.Children = append(broken.Children, parsedBlock(t, "- Tuesday\n"))
			list.Children[0].Children = append(list.Children[0].Children, empty)
			list.Children[1].Children = append(list.Children[1].Children, broken)
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		tuesday := firstAsk(before).Children[1].Children[1].Children[1].Children[2].ID()
		err := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")})
		if err == nil || slices.Contains(namedAsks(t, err), "ask-y") {
			t.Fatalf("the refusal = %v, want it to name only the decision breaking the content rule, never the one with no question", err)
		}
		deletes, _ := refusalDeletes(t, err)
		if !slices.Equal(deletes, []string{tuesday}) {
			t.Fatalf("the refusal names %q to delete, want the broken decision's second list %q alone: %v", deletes, tuesday, err)
		}
		ops := []model.EditOp{{Op: "delete", Block: tuesday}}
		if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
			t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", tuesday, applyErr, err)
		}
		if editErr := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")}); editErr != nil {
			t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", tuesday, editErr, err)
		}
		settleCurrentGeneration(t, service, artifactID)
		after := liveTree(t, service, artifactID)
		repaired := firstAsk(after)
		if reason := readAskBlockStrictly(repaired); reason != nil || repaired.Attrs.Block["urgency"] != "high" {
			t.Fatalf("after following the refusal the decision reads %v with urgency %v, want it valid and the ask edit applied", reason, repaired.Attrs.Block["urgency"])
		}
		if reason := blockByID(after, "ask-y").Attrs.Block["invalid"]; reason != `ask block "ask-y" has an empty question` {
			t.Fatalf("the decision with no question is invalid = %#v, want settlement's own reason", reason)
		}
	})

	t.Run("the decision nested three deep holds no question", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			middle := parsedBlock(t, ":::ask{#ask-middle urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
			inner := parsedBlock(t, ":::ask{#ask-inner urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich month?\n\n- May\n:::\n")
			inner.Children[0].Children = nil
			inner.Children = append(inner.Children, parsedBlock(t, "- June\n"))
			middle.Children[1].Children[0].Children = append(middle.Children[1].Children[0].Children, inner)
			item := firstAsk(tree).Children[1].Children[0]
			item.Children = append(item.Children, middle)
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		if rows := askRowCount(t, service, artifactID, "ask-inner"); rows != 0 {
			t.Fatalf("the decision that never held a question has %d ask rows, want none", rows)
		}
		err := editAskUrgency(service, artifactID, "ask-lists")
		var unrepresentable *ErrAskBlockUnrepresentable
		if !errors.As(err, &unrepresentable) {
			t.Fatalf("the ask edit of the outermost decision = %v, want ErrAskBlockUnrepresentable", err)
		}
		if want := `the blocks to delete are "ask-inner";`; !strings.Contains(unrepresentable.Reason, want) {
			t.Fatalf("the refusal = %v, want its delete list to be the innermost decision's own block alone", err)
		}
		if !strings.Contains(unrepresentable.Reason, "a decision among them whose ask is still open cannot be deleted by a document edit") {
			t.Fatalf("the refusal = %v, want it to say a decision whose ask is open cannot be deleted", err)
		}
		assertAskEditWroteNothing(t, service, artifactID, before, err)
		ops := []model.EditOp{{Op: "delete", Block: "ask-inner"}}
		if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
			t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", "ask-inner", applyErr, err)
		}
		if editErr := editAskUrgency(service, artifactID, "ask-lists"); editErr != nil {
			t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", "ask-inner", editErr, err)
		}
		settleCurrentGeneration(t, service, artifactID)
		after := liveTree(t, service, artifactID)
		for _, id := range []string{"ask-lists", "ask-middle"} {
			decision := blockByID(after, id)
			if reason := readAskBlockStrictly(decision); reason != nil {
				t.Fatalf("after the repair ask block %q does not read as a decision: %v", id, reason)
			}
		}
		if blockByID(after, "ask-inner") != nil {
			t.Fatalf("the decision the refusal named is still in the document")
		}
	})

	t.Run("the decision holding it has no question", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			decision := parsedBlock(t, ":::ask{#ask-nested urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
			decision.Children = append(decision.Children, parsedBlock(t, "- Tuesday\n"))
			ask.Children[0].Children = nil
			item := ask.Children[1].Children[0]
			item.Children = append(item.Children, decision)
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		tuesday := blockByID(before, "ask-nested").Children[2].ID()
		err := editAskUrgency(service, artifactID, "ask-nested")
		if got, want := err.Error(), heldBackRefusal(t, before); got != want {
			t.Fatalf("refusal =\n%s\nwant\n%s", got, want)
		}
		assertHeldBackByItsHolder(t, before, "ask-nested", err)
		assertAskEditWroteNothing(t, service, artifactID, before, err)
		holder := editAskUrgency(service, artifactID, "ask-lists")
		want := "block: " + emptyQuestionStep("ask-lists")
		if holder == nil || holder.Error() != want {
			t.Fatalf("the ask edit of the decision holding it =\n%v\nwant\n%s", holder, want)
		}
		if blocksToDelete.MatchString(holder.Error()) {
			t.Fatalf("the refusal of the decision holding it = %v, want it to name no delete", holder)
		}
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			blockByID(tree, "ask-lists").Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "Should we ship?"}}
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		if why := followAskRefusal(t, service, artifactID, "ask-nested"); why != "" {
			t.Fatalf("the ask edit of the held decision, the one holding it otherwise repaired, names no delete: %s", why)
		}
		assertHeldPairRepaired(t, service, artifactID, before, []string{tuesday})
	})

	t.Run("the decision holding it is decided and broken too", func(t *testing.T) {
		service, artifactID := seedIndexedShipAsk(t, "ask-lists")
		answerIndexedAsk(t, service, artifactID, "ask-lists")
		settleCurrentGeneration(t, service, artifactID)
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			decision := parsedBlock(t, ":::ask{#ask-nested urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Monday\n:::\n")
			decision.Children = append(decision.Children, parsedBlock(t, "- Tuesday\n"))
			item := ask.Children[1].Children[0]
			item.Children = append(item.Children, decision)
			ask.Children = append(ask.Children, parsedBlock(t, "- Defer: Wait a week\n"))
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		before := liveTree(t, service, artifactID)
		if state := blockAskOn(t, service, artifactID, "ask-lists").State; state != "answered" {
			t.Fatalf("the decision holding it is %v, want it answered", state)
		}
		err := editAskUrgency(service, artifactID, "ask-nested")
		if got, want := err.Error(), heldBackRefusal(t, before); got != want {
			t.Fatalf("refusal =\n%s\nwant\n%s", got, want)
		}
		assertHeldBackByItsHolder(t, before, "ask-nested", err)
		assertAskEditWroteNothing(t, service, artifactID, before, err)
		holder := blockByID(before, "ask-lists")
		own := holder.Children[len(holder.Children)-1].ID()
		tuesday := blockByID(before, "ask-nested").Children[2].ID()
		ops := []model.EditOp{{Op: "delete", Block: own}}
		_, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil)
		want := `ask block "ask-nested", asking "Which day?", holds a second bullet list where its content rule, ` +
			`paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last`
		var invalid *ErrInvalidAskBlock
		if !errors.As(applyErr, &invalid) || invalid.Error() != want {
			t.Fatalf("the document edit deleting the holder's own second list %q =\n%v\nwant it refused with\n%s", own, applyErr, want)
		}
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := blockByID(tree, "ask-lists")
			ask.Children = ask.Children[:len(ask.Children)-1]
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
		if why := followAskRefusal(t, service, artifactID, "ask-nested"); why != "" {
			t.Fatalf("the ask edit of the held decision, the one holding it otherwise repaired, names no delete: %s", why)
		}
		assertHeldPairRepaired(t, service, artifactID, before, []string{own, tuesday})
	})
}

func heldBackRefusal(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	held := blockByID(tree, "ask-nested")
	ids := make([]string, 0, len(held.Children))
	for _, child := range held.Children {
		ids = append(ids, strconv.Quote(child.ID()))
	}
	if len(ids) != 3 {
		t.Fatalf("the held decision holds %d blocks, want its question, its options and a second list", len(ids))
	}
	return `block: ask block "ask-nested", asking "Which day?", holds a second bullet list where its content rule, ` +
		`paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last; ` +
		`the ask-edit route does not rebuild a decision that breaks its content rule, and no document edit ` +
		`deleting blocks of this decision leaves every decision it changes readable: ` +
		heldBackByItsHolder + `; its blocks are: ` +
		`block ` + ids[0] + ` (paragraph) reads "Which day?"; ` +
		`block ` + ids[1] + ` (bullet_list) reads "- Monday"; ` +
		`block ` + ids[2] + ` (bullet_list) reads "- Tuesday"`
}

func assertHeldPairRepaired(t *testing.T, service *Service, artifactID string, before *pmdoc.Node, deleted []string) {
	t.Helper()
	after := liveTree(t, service, artifactID)
	for _, id := range []string{"ask-lists", "ask-nested"} {
		decision := blockByID(after, id)
		if decision == nil {
			t.Fatalf("ask block %q is gone from the repaired document", id)
		}
		if reason := readAskBlockStrictly(decision); reason != nil {
			t.Fatalf("after the repair ask block %q does not read as a decision: %v", id, reason)
		}
		if invalid, exists := decision.Attrs.Block["invalid"]; exists {
			t.Fatalf("after the repair settlement left ask block %q invalid: %v", id, invalid)
		}
	}
	dropped := map[string]bool{}
	for _, id := range deleted {
		block := blockByID(before, id)
		if block == nil {
			t.Fatalf("the repair deletes block %q, which the document did not hold", id)
		}
		for _, word := range textWords(block) {
			dropped[word] = true
		}
	}
	words := textWords(after)
	for _, word := range textWords(before) {
		if dropped[word] || slices.Contains(words, word) {
			continue
		}
		t.Fatalf("the repair lost %q, which no delete it named dropped: the document reads %q", word, words)
	}
}

func assertHeldBackByItsHolder(t *testing.T, tree *pmdoc.Node, blockID string, err error) {
	t.Helper()
	drops := blocksTheAskRuleLeavesNoRoomFor(blockByID(tree, blockID))
	if len(drops) == 0 {
		t.Fatalf("the refusal of %q says its repair would change the decision holding it, and the content rule leaves none of its blocks to delete: %v",
			blockID, err)
	}
	pruned := tree
	for _, id := range drops {
		next, deleteErr := pmdoc.DeleteBlock(pruned, id)
		if deleteErr != nil {
			t.Fatalf("deleting block %q to weigh the refusal of %q: %v", id, blockID, deleteErr)
		}
		pruned = next
	}
	holders := decisionsHolding(tree, blockID)
	if len(holders) == 0 {
		t.Fatalf("the refusal of %q says a decision holds it, and none does: %v", blockID, err)
	}
	for _, id := range holders {
		if holder := blockByID(pruned, id); holder != nil && readAskBlockStrictly(holder) != nil {
			return
		}
	}
	t.Fatalf("the refusal of %q says deleting its blocks would leave the decision holding it unreadable, and with %q deleted every one of %q reads as a decision: %v",
		blockID, drops, holders, err)
}

func blocksTheAskRuleLeavesNoRoomFor(ask *pmdoc.Node) []string {
	if ask == nil || pmdoc.AskContentError(ask) == nil {
		return nil
	}
	keptFrom, keptTo := 0, len(ask.Children)
	if askBreaksItsOwnRule(ask) {
		first := slices.IndexFunc(ask.Children, func(child *pmdoc.Node) bool {
			return child != nil && child.Type == "paragraph" && strings.TrimSpace(pmdoc.TextContent(child)) != ""
		})
		keptFrom, keptTo = len(ask.Children), len(ask.Children)
		if first >= 0 {
			keptFrom, keptTo = first, first
			for keptTo < len(ask.Children) && ask.Children[keptTo].Type == "paragraph" {
				keptTo++
			}
			if keptTo < len(ask.Children) && ask.Children[keptTo].Type == "bullet_list" {
				keptTo++
			}
		}
	}
	drops := []string{}
	for index, child := range ask.Children {
		if index < keptFrom || index >= keptTo {
			drops = append(drops, child.ID())
			continue
		}
		for _, nested := range decisionsNestedIn(child) {
			drops = append(drops, blocksTheAskRuleLeavesNoRoomFor(nested)...)
		}
	}
	return drops
}

func decisionsNestedIn(node *pmdoc.Node) []*pmdoc.Node {
	if node == nil {
		return nil
	}
	if node.Type == "ask" {
		return []*pmdoc.Node{node}
	}
	var found []*pmdoc.Node
	for _, child := range node.Children {
		found = append(found, decisionsNestedIn(child)...)
	}
	return found
}

func decisionsHolding(tree *pmdoc.Node, blockID string) []string {
	var holders []string
	var find func(node *pmdoc.Node, holding []string) bool
	find = func(node *pmdoc.Node, holding []string) bool {
		if node == nil {
			return false
		}
		if node.ID() == blockID {
			holders = slices.Clone(holding)
			return true
		}
		if node.Type == "ask" {
			holding = append(slices.Clone(holding), node.ID())
		}
		for _, child := range node.Children {
			if find(child, holding) {
				return true
			}
		}
		return false
	}
	find(tree, nil)
	return holders
}

var namedAskBlock = regexp.MustCompile(`ask block ("(?:[^"\\]|\\.)*")`)

func namedAsks(t *testing.T, err error) []string {
	t.Helper()
	named := []string{}
	for _, match := range namedAskBlock.FindAllStringSubmatch(err.Error(), -1) {
		id, unquoteErr := strconv.Unquote(match[1])
		if unquoteErr != nil {
			t.Fatalf("the refusal names ask block %s, which does not unquote: %v", match[1], unquoteErr)
		}
		named = append(named, id)
	}
	return named
}

func followAskRefusal(t *testing.T, service *Service, artifactID, blockID string) string {
	t.Helper()
	edit := AskBlockEdit{Urgency: new("high")}
	before := liveTree(t, service, artifactID)
	ask := blockByID(before, blockID)
	err := sendAskBlockEdit(service, artifactID, blockID, edit)
	unrepresentable := askEditRefusal(t, before, blockID, err)
	if _, parseErr := parseAskBlockLeniently(ask); parseErr != nil {
		if unrepresentable.Reason != parseErr.Error() {
			t.Fatalf("the refusal of the unreadable decision %q = %v, want settlement's own reason %v", blockID, err, parseErr)
		}
		assertAskEditWroteNothing(t, service, artifactID, before, err)
		return "the decision does not read as one at all"
	}
	breaksTheRule := true
	if unrepresentable.Reason == emptyQuestionStep(blockID) {
		before, ask, err, unrepresentable, breaksTheRule = followEmptyQuestionStep(
			t, service, artifactID, blockID, &edit, err, unrepresentable)
	}
	kept := textWords(before)
	if breaksTheRule {
		if !blocksToDelete.MatchString(unrepresentable.Reason) {
			why := noDeleteReason(unrepresentable.Reason)
			if why == "" {
				t.Fatalf("the refusal of the edit of %q names no delete and does not say why: %v", blockID, err)
			}
			if why == heldBackByItsHolder {
				assertHeldBackByItsHolder(t, before, blockID, err)
			}
			assertAskEditWroteNothing(t, service, artifactID, before, err)
			return why
		}
		deletes, quoted := refusalDeletes(t, err)
		if len(deletes) == 0 || len(quoted) != len(ask.Children) {
			t.Fatalf("the refusal names %q to delete and quotes %d blocks, want a delete and the decision's %d: %v",
				deletes, len(quoted), len(ask.Children), err)
		}
		ops := make([]model.EditOp, 0, len(deletes))
		dropped := map[string]bool{}
		for _, id := range deletes {
			block, holder := blockByID(ask, id), askChildHolding(ask, id)
			if block == nil || holder == nil {
				t.Fatalf("the refusal names %q to delete, which is no block of the decision: %v", id, err)
			}
			holderID := holder.ID()
			for _, word := range textWords(block) {
				if !strings.Contains(quoted[holderID], word) {
					t.Fatalf("the refusal does not quote %q of block %q it has the caller delete: %v", word, id, err)
				}
				dropped[word] = true
			}
			ops = append(ops, model.EditOp{Op: "delete", Block: id})
		}
		remaining := kept[:0]
		for _, word := range kept {
			if !dropped[word] {
				remaining = append(remaining, word)
			}
		}
		kept = remaining
		resolveOpenAsksUnder(t, service, artifactID, ask, deletes)
		if _, applyErr := joinedApplyOps(service, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); applyErr != nil {
			t.Fatalf("one document edit deleting %q, as the refusal names: %v\nrefusal: %v", deletes, applyErr, err)
		}
		if editErr := sendAskBlockEdit(service, artifactID, blockID, edit); editErr != nil {
			t.Fatalf("ask edit after deleting %q, as the refusal names: %v\nrefusal: %v", deletes, editErr, err)
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	after := liveTree(t, service, artifactID)
	repaired := blockByID(after, blockID)
	if got, exists := repaired.Attrs.Block["invalid"]; exists {
		t.Fatalf("after following the refusal of %q the decision is invalid: %v\nrefusal: %v", blockID, got, err)
	}
	if reason := readAskBlockStrictly(repaired); reason != nil || repaired.Attrs.Block["urgency"] != "high" {
		t.Fatalf("after following the refusal of %q the decision reads %v with urgency %v, want it valid and the ask edit applied\nrefusal: %v",
			blockID, reason, repaired.Attrs.Block["urgency"], err)
	}
	if edit.Question != nil {
		block, parseErr := parseAskBlock(repaired)
		if parseErr != nil || block.question != *edit.Question {
			t.Fatalf("after following the refusal of %q the decision asks %q (%v), want the question the follow wrote, %q",
				blockID, block.question, parseErr, *edit.Question)
		}
		if _, question, _ := blockAskRow(t, service, artifactID, blockID); question != block.question {
			t.Fatalf("the ask row of %q holds %q, want the question the decision then holds, %q", blockID, question, block.question)
		}
	}
	words := textWords(after)
	for _, word := range kept {
		if !slices.Contains(words, word) {
			t.Fatalf("the document lost %q, which the refusal did not name for deletion: it reads %q\nrefusal: %v", word, words, err)
		}
	}
	return ""
}

func followEmptyQuestionStep(
	t *testing.T,
	service *Service,
	artifactID, blockID string,
	edit *AskBlockEdit,
	refused error,
	given *ErrAskBlockUnrepresentable,
) (before, ask *pmdoc.Node, err error, refusal *ErrAskBlockUnrepresentable, breaksTheRule bool) {
	t.Helper()
	edit.Question = new(askRepairQuestion)
	if editErr := sendAskBlockEdit(service, artifactID, blockID, *edit); editErr != nil {
		t.Fatalf("the ask edit of %q sent again with a question, as the refusal names: %v\nrefusal: %v",
			blockID, editErr, refused)
	}
	settleCurrentGeneration(t, service, artifactID)
	before = liveTree(t, service, artifactID)
	ask = blockByID(before, blockID)
	next := sendAskBlockEdit(service, artifactID, blockID, *edit)
	if next == nil {
		return before, ask, refused, given, false
	}
	return before, ask, next, askEditRefusal(t, before, blockID, next), true
}

const askRepairQuestion = "Which way now?"

func emptyQuestionStep(blockID string) string {
	return fmt.Sprintf("ask block %q has an empty question; send this ask edit again with a question, "+
		"which writes it into the block", blockID)
}

func askEditRefusal(t *testing.T, before *pmdoc.Node, blockID string, err error) *ErrAskBlockUnrepresentable {
	t.Helper()
	var unrepresentable *ErrAskBlockUnrepresentable
	if !errors.As(err, &unrepresentable) {
		t.Fatalf("ask edit of the broken decision %q = %v, want ErrAskBlockUnrepresentable", blockID, err)
	}
	if sendsTheCallerOn(unrepresentable.Reason) {
		t.Fatalf("the refusal of the edit of %q sends the caller to edit another decision first: %v", blockID, err)
	}
	for _, named := range namedAsks(t, err) {
		found := blockByID(before, named)
		if found == nil || readAskBlockStrictly(found) == nil {
			t.Fatalf("the refusal names ask block %q, which reads as a decision: %v", named, err)
		}
		if named != blockID && pmdoc.AskContentError(found) == nil {
			t.Fatalf("the refusal names ask block %q, which breaks no content rule: %v", named, err)
		}
	}
	return unrepresentable
}

const repairedInTheEditor = "this decision is repaired in the document editor"

const heldBackByItsHolder = "a delete inside this one changes the decision holding it, which such an edit " +
	"may not leave unreadable, and these deletes would; " + repairedInTheEditor

func noDeleteReason(reason string) string {
	for _, why := range []string{
		heldBackByItsHolder,
		repairedInTheEditor,
		"the document has not settled its block ids yet",
	} {
		if strings.Contains(reason, why) {
			return why
		}
	}
	return ""
}

func sendsTheCallerOn(reason string) bool {
	if strings.Contains(reason, "edit ask block") {
		return true
	}
	for _, match := range regexp.MustCompile(`\bfirst\b[a-z ]*`).FindAllString(reason, -1) {
		if !strings.HasPrefix(match, "first list") {
			return true
		}
	}
	return false
}

func assertAskEditWroteNothing(t *testing.T, service *Service, artifactID string, before *pmdoc.Node, err error) {
	t.Helper()
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
		t.Fatalf("the refused ask edit wrote to the document: %v", err)
	}
}

func editAskUrgency(service *Service, artifactID, blockID string) error {
	return sendAskBlockEdit(service, artifactID, blockID, AskBlockEdit{Urgency: new("high")})
}

func sendAskBlockEdit(service *Service, artifactID, blockID string, edit AskBlockEdit) error {
	return joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SetAskBlockText(ctx, artifactID, blockID, edit, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func unreadableAsks(tree *pmdoc.Node) map[string]error {
	found := map[string]error{}
	askReadability(tree, func(id string, reason error) bool {
		if reason != nil {
			found[id] = reason
		}
		return true
	})
	return found
}

func blockByID(tree *pmdoc.Node, blockID string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == blockID {
			found = node
		}
		return found == nil
	})
	return found
}

func askChildHolding(ask *pmdoc.Node, blockID string) *pmdoc.Node {
	for _, child := range ask.Children {
		if blockByID(child, blockID) != nil {
			return child
		}
	}
	return nil
}

func askNestedDecisionBlock(t *testing.T, position int, body []string) *pmdoc.Node {
	t.Helper()
	list := parsedBlock(t, fmt.Sprintf("- Choice%d: Holds%d\n", position, position))
	decision := parsedBlock(t, fmt.Sprintf(
		":::ask{#ask-held-%d urgency=\"med\" multiple=\"false\" state=\"open\"}\nPlaceholder%d?\n:::\n", position, position))
	children := make([]*pmdoc.Node, len(body))
	for index, kind := range body {
		children[index] = askHeldBodyBlock(t, kind, position, index+1)
	}
	decision.Children = children
	list.Children[0].Children = append(list.Children[0].Children, decision)
	list.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("body-%d", position))
	return list
}

func askHeldBodyBlock(t *testing.T, kind string, position, index int) *pmdoc.Node {
	t.Helper()
	var block *pmdoc.Node
	switch kind {
	case "P":
		block = parsedBlock(t, fmt.Sprintf("Inner%dAsks%d?\n", position, index))
	case "E":
		block = &pmdoc.Node{Type: "paragraph"}
	case "L":
		block = parsedBlock(t, fmt.Sprintf("- Pick%dOne%d: Worth%dBy%d\n- Pick%dTwo%d\n", position, index, position, index, position, index))
	case "N":
		block = parsedBlock(t, fmt.Sprintf("- Take%dOne%d: Carries%dBy%d\n  - Under%dOne%d\n", position, index, position, index, position, index))
	default:
		t.Fatalf("no held ask body block of kind %q", kind)
	}
	block.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("held-%d-%d", position, index))
	return block
}

// Before settlement stamps block ids, a block of the ask may have no id, or an id may repeat in the
// tree, which a document edit restamps first (keeping the id on the first block in document
// order). The refusal then names no block to delete and asks for a retry once the document
// settles, still quoting every block. Once it settles, the retried edit names the delete, which
// applies.
func TestSetAskBlockTextRefusalBeforeBlockIDsSettleNamesNoDelete(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node{
		"list with no id": func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
			list := parsedBlock(t, "- Defer: Wait a week\n")
			removeBlockIDs(list)
			return appendToAsk(list)
		},
		"repeated id": func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
			return func(tree *pmdoc.Node) *pmdoc.Node {
				outside := parsedBlock(t, "Unrelated words outside the decision.\n")
				outside.Attrs.BlockID = pmdoc.Some("dup")
				list := parsedBlock(t, "- Defer: Wait a week\n")
				list.Attrs.BlockID = pmdoc.Some("dup")
				tree.Children = append([]*pmdoc.Node{outside}, tree.Children...)
				return appendToAsk(list)(tree)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ask-lists")
			editLiveTree(t, service, artifactID, edit(t))
			before := liveTree(t, service, artifactID)
			err := sendAskOptions(service, artifactID, AskBlockEdit{Urgency: new("high")})
			assertBrokenAskEditRefused(t, service, artifactID, before, err)
			reason := err.Error()
			if !strings.Contains(reason, "the document has not settled its block ids yet") ||
				!strings.Contains(reason, "retry the edit once the document settles") {
				t.Fatalf("err = %v, want it to say the block ids have not settled and to retry", err)
			}
			if strings.Contains(reason, "the blocks to delete are") || strings.Contains(reason, "delete the blocks") {
				t.Fatalf("err = %v, want it to name no block to delete", err)
			}
			if !strings.Contains(reason, `reads "- Defer: Wait a week"`) || !strings.Contains(reason, `reads "Should we ship?"`) {
				t.Fatalf("err = %v, want every block quoted", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			followRefusal(t, service, artifactID, AskBlockEdit{Urgency: new("high")}, []int{2}, "Should we ship?", []model.AskOption{
				{Label: "Ship", Description: "Release it"},
				{Label: "Hold", Description: "Wait for review"},
				{Label: "Defer", Description: "Wait a week"},
			})
		})
	}
}

// A block id is the document's data, which a collaborator can make hold a shell's quotes and
// command substitution. The refusal gives it only as Go-quoted data and names no command; %q does
// not escape $, backtick or ' for a shell, so the reason must hold no command text to paste.
func TestSetAskBlockTextRefusalGivesABlockIDOnlyAsQuotedData(t *testing.T) {
	t.Parallel()
	const id = `x'; $(touch pwned); echo "`
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		list := parsedBlock(t, "- Defer: Wait a week\n  - only if finance agrees\n")
		list.Attrs.BlockID = pmdoc.Some(id)
		return appendToAsk(list)(tree)
	})
	settleCurrentGeneration(t, service, artifactID)
	ask := firstAsk(liveTree(t, service, artifactID))
	if got, held := ask.Children[len(ask.Children)-1].Attrs.BlockID.Get(); !held || got != id {
		t.Fatalf("the list's block id after settlement = %#v, want %q kept", got, id)
	}
	before := liveTree(t, service, artifactID)

	err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &[]model.AskOption{{Label: "Ship", Description: "Release it"}}})
	assertBrokenAskEditRefused(t, service, artifactID, before, err)
	reason := err.Error()
	if !strings.Contains(reason, "block "+strconv.Quote(id)+" (bullet_list) reads ") {
		t.Fatalf("err = %v, want the list's id given as %s", err, strconv.Quote(id))
	}
	for _, banned := range []string{id, "--ops-json", "'[", "--", "$ dispatch", "dispatch doc-edit "} {
		if strings.Contains(reason, banned) {
			t.Fatalf("err = %v, want no %q in it", err, banned)
		}
	}
}

const richHoldAsk = ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Should we ship?\n\n" +
	"- Ship: Release it\n" +
	"- Hold: Wait for review\n\n" +
	"  - only if **finance** agrees\n\n" +
	"  See [the memo](https://memo.test) first.\n" +
	":::\n"

func seedIndexedRichAsk(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, richHoldAsk)
	settleCurrentGeneration(t, service, artifactID)
	assertShipAskRow(t, service, artifactID, "ask-lists")
	return service, artifactID
}

func askOptionList(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	ask := firstAsk(liveTree(t, service, artifactID))
	for _, child := range ask.Children {
		if child.Type == "bullet_list" {
			return child
		}
	}
	t.Fatalf("the ask holds no bullet list")
	return nil
}

func askOptionItemMarkdown(t *testing.T, list, item *pmdoc.Node) string {
	t.Helper()
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "bullet_list", Attrs: list.Attrs, Children: []*pmdoc.Node{item}},
	}})
	if err != nil {
		t.Fatalf("render an option's item: %v", err)
	}
	return strings.TrimSpace(markdown)
}

// An options edit writes the lines it sends and nothing else: an option it sends unchanged keeps
// the very node the document holds, so the sub-list, the second paragraph, the bold run and the
// link's address under it survive with their own block ids and marks.
func TestAskOptionsEditKeepsWhatItDoesNotWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	list := askOptionList(t, service, artifactID)
	before := list.Children[1]

	options := []model.AskOption{
		{Label: "Ship", Description: "Release it today"},
		{Label: "Hold", Description: "Wait for review"},
	}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
		t.Fatalf("options edit: %v", err)
	}

	after := askOptionList(t, service, artifactID)
	if len(after.Children) != 2 {
		t.Fatalf("the list holds %d items after the edit, want 2", len(after.Children))
	}
	if !after.Children[1].EqualWithBlockIDs(before) {
		t.Fatalf("the unchanged option was rewritten:\nbefore %q\nafter  %q",
			askOptionItemMarkdown(t, list, before), askOptionItemMarkdown(t, after, after.Children[1]))
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
}

// An option whose description the edit changes is rewritten where it stands: its first paragraph
// carries the new line, and every other node the item holds is the one that was there.
func TestAskOptionsEditRewritesAnOptionAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	list := askOptionList(t, service, artifactID)
	before := list.Children[1]

	options := []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "Wait for the sign-off"},
	}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
		t.Fatalf("options edit: %v", err)
	}

	after := askOptionList(t, service, artifactID).Children[1]
	if after.Attrs.BlockID != before.Attrs.BlockID {
		t.Fatalf("the rewritten item's block id = %v, want the original's %v",
			after.Attrs.BlockID, before.Attrs.BlockID)
	}
	if got := strings.TrimSpace(pmdoc.TextContent(after.Children[0])); got != "Hold: Wait for the sign-off" {
		t.Fatalf("the rewritten item's first paragraph reads %q, want the line the edit sent", got)
	}
	if len(after.Children) != len(before.Children) {
		t.Fatalf("the rewritten item holds %d nodes, want the original's %d", len(after.Children), len(before.Children))
	}
	for index := 1; index < len(before.Children); index++ {
		if !after.Children[index].EqualWithBlockIDs(before.Children[index]) {
			t.Fatalf("the rewritten item's node %d was rebuilt, want the one the document held", index)
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
}

// An options edit pairs each option it sends with the item already holding its label, not with
// the item standing at its position: an edit that reorders the options carries what a person
// wrote under an option along with that option's own label. Pairing by position would leave the
// sub-list, the second paragraph and the link under another option's words, which is a wrong
// record rather than a deletion anyone can see.
func TestAskOptionsEditPairsAnOptionByItsLabelNotItsPosition(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	list := askOptionList(t, service, artifactID)
	hold := list.Children[1]

	options := []model.AskOption{
		{Label: "Hold", Description: "Wait for review"},
		{Label: "Ship", Description: "Release it today"},
	}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
		t.Fatalf("options edit: %v", err)
	}

	after := askOptionList(t, service, artifactID)
	if len(after.Children) != 2 {
		t.Fatalf("the list holds %d items after the edit, want 2", len(after.Children))
	}
	if !after.Children[0].EqualWithBlockIDs(hold) {
		t.Fatalf("the Hold option reads %q after the edit, want the item the document held, %q",
			askOptionItemMarkdown(t, after, after.Children[0]), askOptionItemMarkdown(t, list, hold))
	}
	ship := after.Children[1]
	if got := strings.TrimSpace(pmdoc.TextContent(ship.Children[0])); got != "Ship: Release it today" {
		t.Fatalf("the second item reads %q, want the Ship line the edit sent", got)
	}
	if len(ship.Children) != 1 {
		t.Fatalf("the Ship item holds %d nodes, want its line alone: nothing of Hold's belongs under it",
			len(ship.Children))
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
}

// An edit that leaves an option out, renames it, or sends no option at all drops that option's
// item. An item holding nothing but its plain line is the edit's to drop; one holding what a
// person wrote is not, and the whole edit is refused, quoting the item so the caller can restore
// every word of it.
func TestAskOptionsEditRefusesDroppingAnItemHoldingContent(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	hold := model.AskOption{Label: "Hold", Description: "Wait for review"}
	for _, test := range []struct {
		name    string
		options []model.AskOption
		refused bool
	}{
		{name: "a removal", options: []model.AskOption{ship}, refused: true},
		{name: "a rename", options: []model.AskOption{ship, {Label: "Wait", Description: "Wait for review"}}, refused: true},
		{name: "an empty options list", options: []model.AskOption{}, refused: true},
		{name: "an item holding nothing but its plain line", options: []model.AskOption{hold}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := seedIndexedRichAsk(t)
			before := liveTree(t, service, artifactID)
			list := askOptionList(t, service, artifactID)
			options := test.options
			err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options})
			if !test.refused {
				if err != nil {
					t.Fatalf("options edit dropping a plain item: %v", err)
				}
				after := askOptionList(t, service, artifactID)
				if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(list.Children[1]) {
					t.Fatalf("the list holds %d items, want the Hold item alone as it was", len(after.Children))
				}
				return
			}
			var unrepresentable *ErrAskBlockUnrepresentable
			if !errors.As(err, &unrepresentable) || unrepresentable.Field != "options" {
				t.Fatalf("err = %v, want ErrAskBlockUnrepresentable on the options", err)
			}
			want := `options: the edit drops the option "Hold", whose list item holds more than its plain line, ` +
				`and the ask-edit route does not delete what a person wrote under an option; its item reads ` +
				strconv.Quote(askOptionItemMarkdown(t, list, list.Children[1])) +
				`; send that option back with this edit, or remove what the item holds with a document edit ` +
				`first (dispatch doc-edit, deleting a block by its id)`
			if err.Error() != want {
				t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
			}
			for _, word := range []string{"finance", "the memo", "https://memo.test", "dispatch doc-edit"} {
				if !strings.Contains(err.Error(), word) {
					t.Fatalf("err = %v, want it to quote %q", err, word)
				}
			}
			if after := liveTree(t, service, artifactID); !after.EqualWithBlockIDs(before) {
				t.Fatalf("the refused edit changed the document")
			}
			assertShipAskRow(t, service, artifactID, "ask-lists")
		})
	}
}

func typedMark(id string) pmdoc.Mark {
	mark, err := readYjsMark("proofAuthored", map[string]any{
		"id": id, "by": "user:alice", "at": int64(1_700_000_000_000),
	})
	if err != nil {
		panic(err)
	}
	return mark
}

func markAsTyped(node *pmdoc.Node, id string) {
	if node.Type == "text" {
		node.Marks = []pmdoc.Mark{typedMark(id)}
	}
	for _, child := range node.Children {
		markAsTyped(child, id)
	}
}

// An option a person typed in the browser carries the editor's own mark on every character of
// it, and no markdown writes that mark: the item holds nothing a rebuilt item would not write
// again, so the edit that drops it is applied rather than refused for a mark no reader can see.
func TestAskOptionsEditDropsAnItemTheEditorMarked(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		markAsTyped(firstAsk(tree).Children[1], "typed")
		return tree
	})
	list := askOptionList(t, service, artifactID)
	if _, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofAuthored", "typed"); !found {
		t.Fatalf("the fixture's options carry no mark of the editor's")
	}
	ship := list.Children[0]

	options := []model.AskOption{{Label: "Ship", Description: "Release it"}}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
		t.Fatalf("options edit dropping an option the editor marked: %v", err)
	}

	after := askOptionList(t, service, artifactID)
	if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(ship) {
		t.Fatalf("the list holds %d items, want the Ship item alone as it was", len(after.Children))
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
}

// A person typing an option in the browser leaves the whitespace they typed in its line - a
// trailing space, or one before the colon the parse cuts the label at - under the editor's own
// mark. That whitespace is text of the item's own, which a rebuilt item writes again, and the
// ask row reads the same words either way, so an edit dropping such an option and one rewording
// it are both applied rather than refused for markup the line does not hold.
func TestAskOptionsEditOfALineHoldingTypedWhitespace(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	for _, line := range []string{"Hold: Wait for review ", "Hold : Wait for review"} {
		t.Run("the drop of "+strconv.Quote(line), func(t *testing.T) {
			service, artifactID := seedTypedOptionLine(t, line)
			held := askOptionList(t, service, artifactID).Children[0]

			options := []model.AskOption{ship}
			if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
				t.Fatalf("options edit dropping an option whose line holds the whitespace a person typed: %v", err)
			}

			after := askOptionList(t, service, artifactID)
			if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(held) {
				t.Fatalf("the list holds %d items, want the Ship item alone as it was", len(after.Children))
			}
			settleCurrentGeneration(t, service, artifactID)
			assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
		})
		t.Run("the rewrite of "+strconv.Quote(line), func(t *testing.T) {
			service, artifactID := seedTypedOptionLine(t, line)

			options := []model.AskOption{ship, {Label: "Hold", Description: "Wait for the sign-off"}}
			if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
				t.Fatalf("options edit rewording an option whose line holds the whitespace a person typed: %v", err)
			}

			after := askOptionList(t, service, artifactID)
			if len(after.Children) != 2 {
				t.Fatalf("the list holds %d items after the edit, want 2", len(after.Children))
			}
			rewritten := after.Children[1]
			if got := pmdoc.TextContent(rewritten.Children[0]); got != "Hold: Wait for the sign-off" {
				t.Fatalf("the rewritten item reads %q, want the line the edit sent", got)
			}
			settleCurrentGeneration(t, service, artifactID)
			assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
		})
	}
}

func seedTypedOptionLine(t *testing.T, line string) (*Service, string) {
	t.Helper()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		hold := firstAsk(tree).Children[1].Children[1]
		hold.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: line}}
		markAsTyped(hold, "typed")
		return tree
	})
	if got := pmdoc.TextContent(askOptionList(t, service, artifactID).Children[1]); got != line {
		t.Fatalf("the seeded option line reads %q, want %q", got, line)
	}
	assertShipAskRow(t, service, artifactID, "ask-lists")
	return service, artifactID
}

// A line break a person typed is text of the option's own line, whichever way the document holds
// it: a soft break, which the editor keeps from a paste and the markdown writes as the space a
// reader sees, and a line feed a text node ends with, which the markdown writes as the trailing
// whitespace it is. Neither is markup the line holds, and the ask row reads the same words
// either way, so an edit dropping such an option and one rewording it are both applied, as they
// are for the whitespace a person typed.
func TestAskOptionsEditOfALineHoldingATypedBreak(t *testing.T) {
	t.Parallel()
	ship := model.AskOption{Label: "Ship", Description: "Release it"}
	for _, test := range []struct {
		name   string
		inline []*pmdoc.Node
		text   string
	}{
		{
			name: "a soft break",
			inline: []*pmdoc.Node{
				{Type: "text", Text: "Hold: Wait"},
				{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(true)}}},
				{Type: "text", Text: "for review"},
			},
			text: "Hold: Wait\nfor review",
		},
		{
			name:   "a line feed its text ends with",
			inline: []*pmdoc.Node{{Type: "text", Text: "Hold: Wait for review\n"}},
			text:   "Hold: Wait for review\n",
		},
	} {
		t.Run("the drop of "+test.name, func(t *testing.T) {
			service, artifactID := seedOptionLineHolding(t, test.inline, test.text)
			held := askOptionList(t, service, artifactID).Children[0]

			options := []model.AskOption{ship}
			if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
				t.Fatalf("options edit dropping an option whose line holds the break a person typed: %v", err)
			}

			after := askOptionList(t, service, artifactID)
			if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(held) {
				t.Fatalf("the list holds %d items, want the Ship item alone as it was", len(after.Children))
			}
			settleCurrentGeneration(t, service, artifactID)
			assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
		})
		t.Run("the rewrite of "+test.name, func(t *testing.T) {
			service, artifactID := seedOptionLineHolding(t, test.inline, test.text)

			options := []model.AskOption{ship, {Label: "Hold", Description: "Wait for the sign-off"}}
			if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
				t.Fatalf("options edit rewording an option whose line holds the break a person typed: %v", err)
			}

			after := askOptionList(t, service, artifactID)
			if len(after.Children) != 2 {
				t.Fatalf("the list holds %d items after the edit, want 2", len(after.Children))
			}
			if got := pmdoc.TextContent(after.Children[1].Children[0]); got != "Hold: Wait for the sign-off" {
				t.Fatalf("the rewritten item reads %q, want the line the edit sent", got)
			}
			settleCurrentGeneration(t, service, artifactID)
			assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
		})
	}
}

func seedOptionLineHolding(t *testing.T, inline []*pmdoc.Node, text string) (*Service, string) {
	t.Helper()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		hold := firstAsk(tree).Children[1].Children[1]
		hold.Children[0].Children = inline
		markAsTyped(hold, "typed")
		return tree
	})
	if got := pmdoc.TextContent(askOptionList(t, service, artifactID).Children[1]); got != text {
		t.Fatalf("the seeded option line reads %q, want %q", got, text)
	}
	assertShipAskRow(t, service, artifactID, "ask-lists")
	return service, artifactID
}

// A person who empties a decision's question in the browser can leave the whitespace they typed
// behind, under the editor's own mark. The markdown writes nothing of that mark, so a question
// written over the paragraph deletes no word, and the ask edit carrying one repairs the decision
// rather than being refused for a mark no reader can see.
func TestEditAskRepairsAnEmptyQuestionOfTypedWhitespace(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		question := firstAsk(tree).Children[0]
		question.Children = []*pmdoc.Node{{Type: "text", Text: " ", Marks: []pmdoc.Mark{typedMark("typed")}}}
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)

	if err := sendAskOptions(service, artifactID, AskBlockEdit{Question: new("Should we ship it today?")}); err != nil {
		t.Fatalf("the ask edit sending a question to the decision a person emptied: %v", err)
	}

	block, err := parseAskBlock(firstAsk(liveTree(t, service, artifactID)))
	if err != nil {
		t.Fatalf("the repaired block does not parse: %v", err)
	}
	if block.question != "Should we ship it today?" {
		t.Fatalf("the repaired block asks %q, want the question the ask edit sent", block.question)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship it today?", []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "Wait for review"},
	})
}

// Rewriting an option replaces its line with the plain text the edit sends, so a link's address,
// bold or code written in that line would be deleted unseen - what the drop refusal exists to
// prevent. The whole edit is refused instead, quoting the line's markdown so every word of it
// can be restored and naming both ways out.
func TestAskOptionsEditRefusesRewritingALineHoldingMarkup(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, line, markdown, description string
	}{
		{
			name:        "a link's address",
			line:        "- Hold: see [the memo](https://memo.test)\n",
			markdown:    "Hold: see [the memo](https://memo.test)",
			description: "see the memo",
		},
		{
			name:        "bold",
			line:        "- Hold: wait for **finance**\n",
			markdown:    "Hold: wait for **finance**",
			description: "wait for finance",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
				"Should we ship?\n\n- Ship: Release it\n"+test.line+":::\n")
			settleCurrentGeneration(t, service, artifactID)
			before := liveTree(t, service, artifactID)

			options := []model.AskOption{
				{Label: "Ship", Description: "Release it"},
				{Label: "Hold", Description: "wait for the sign-off"},
			}
			err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options})

			var unrepresentable *ErrAskBlockUnrepresentable
			if !errors.As(err, &unrepresentable) || unrepresentable.Field != "options" {
				t.Fatalf("err = %v, want ErrAskBlockUnrepresentable on the options", err)
			}
			want := `options: the edit rewrites the line of the option "Hold", which holds more than its plain ` +
				`text, and the ask-edit route does not delete the markup a person wrote in a line; its line reads ` +
				strconv.Quote(test.markdown) +
				`; send that option back unchanged with this edit, or rewrite the line with a document edit ` +
				`(dispatch doc-edit, replacing quoted text with replace)`
			if err.Error() != want {
				t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
			}
			assertAskEditWroteNothing(t, service, artifactID, before, err)
			_, question, held := blockAskRow(t, service, artifactID, "ask-lists")
			if question != "Should we ship?" || !slices.Equal(held, []model.AskOption{
				{Label: "Ship", Description: "Release it"},
				{Label: "Hold", Description: test.description},
			}) {
				t.Fatalf("the ask row = question=%q options=%#v, want it as the refused edit found it", question, held)
			}
		})
	}
}

// An option that holds its markup in its own line and nothing under it is a drop the refusal
// must still catch: the item's words are the link's address and the bold run in that one line,
// which the plain line a rebuilt list writes would delete, and the row shows the sender none of
// it. Weighing the item by its text alone would read the item as plain and drop it.
func TestAskOptionsEditRefusesDroppingALineHoldingMarkup(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
		"Should we ship?\n\n- Ship: Release it\n- Hold: wait for **finance**, see [the memo](https://memo.test)\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	before := liveTree(t, service, artifactID)
	list := askOptionList(t, service, artifactID)

	options := []model.AskOption{{Label: "Ship", Description: "Release it"}}
	err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options})

	var unrepresentable *ErrAskBlockUnrepresentable
	if !errors.As(err, &unrepresentable) || unrepresentable.Field != "options" {
		t.Fatalf("err = %v, want ErrAskBlockUnrepresentable on the options", err)
	}
	want := `options: the edit drops the option "Hold", whose list item holds more than its plain line, ` +
		`and the ask-edit route does not delete what a person wrote under an option; its item reads ` +
		strconv.Quote(askOptionItemMarkdown(t, list, list.Children[1])) +
		`; send that option back with this edit, or remove what the item holds with a document edit ` +
		`first (dispatch doc-edit, deleting a block by its id)`
	if err.Error() != want {
		t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
	}
	for _, word := range []string{"**finance**", "https://memo.test"} {
		if !strings.Contains(err.Error(), word) {
			t.Fatalf("err = %v, want it to quote %q", err, word)
		}
	}
	assertAskEditWroteNothing(t, service, artifactID, before, err)
	_, question, held := blockAskRow(t, service, artifactID, "ask-lists")
	if question != "Should we ship?" || !slices.Equal(held, []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "wait for finance, see the memo"},
	}) {
		t.Fatalf("the ask row = question=%q options=%#v, want it as the refused edit found it", question, held)
	}
}

// A task option carries its checkbox as its item's own `checked` attribute, which the markdown
// writes as content, `- [x] ` or `- [ ] ` before the line: the item holds more than its plain
// line, dropping it would delete the box and change the issue's task count under the person who
// wrote it, and the ask row shows the sender none of that. The drop is refused, quoting the item
// so every word and the box can be restored, while the plain option beside it is still the
// edit's to drop. An unticked box is a task of the count as a ticked one is, so weighing an item
// against one carrying `checked: false` rather than against one carrying no box at all would
// drop it unseen.
func TestAskOptionsEditRefusesDroppingATaskOption(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, box string
		checked   bool
	}{
		{name: "a ticked option", box: "[x]", checked: true},
		{name: "an unticked option", box: "[ ]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
				"Should we ship?\n\n- "+test.box+" Ship: Release it\n- Hold: Wait for review\n:::\n")
			settleCurrentGeneration(t, service, artifactID)
			before := liveTree(t, service, artifactID)
			list := askOptionList(t, service, artifactID)
			attrs, _ := list.Children[0].Attrs.Core.(pmdoc.ListItemAttrs)
			checked, isTask := attrs.Checked.Get()
			if !isTask || checked != test.checked {
				t.Fatalf("the seeded Ship item is no %s task: %#v", test.box, list.Children[0].Attrs)
			}

			hold := []model.AskOption{{Label: "Hold", Description: "Wait for review"}}
			err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &hold})

			var unrepresentable *ErrAskBlockUnrepresentable
			if !errors.As(err, &unrepresentable) || unrepresentable.Field != "options" {
				t.Fatalf("err = %v, want ErrAskBlockUnrepresentable on the options", err)
			}
			want := `options: the edit drops the option "Ship", whose list item holds more than its plain line, ` +
				`and the ask-edit route does not delete what a person wrote under an option; its item reads ` +
				strconv.Quote(askOptionItemMarkdown(t, list, list.Children[0])) +
				`; send that option back with this edit, or remove what the item holds with a document edit ` +
				`first (dispatch doc-edit, deleting a block by its id)`
			if err.Error() != want {
				t.Fatalf("refusal =\n%v\nwant\n%s", err, want)
			}
			if !strings.Contains(err.Error(), test.box) {
				t.Fatalf("err = %v, want it to quote the box %s", err, test.box)
			}
			assertAskEditWroteNothing(t, service, artifactID, before, err)
			assertShipAskRow(t, service, artifactID, "ask-lists")

			ship := []model.AskOption{{Label: "Ship", Description: "Release it"}}
			if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &ship}); err != nil {
				t.Fatalf("options edit dropping the plain option beside a task one: %v", err)
			}
			after := askOptionList(t, service, artifactID)
			if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(list.Children[0]) {
				t.Fatalf("the list holds %d items, want the Ship item alone as it was", len(after.Children))
			}
			settleCurrentGeneration(t, service, artifactID)
			assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", ship)
		})
	}
}

// Two items can carry one label, and what a person wrote belongs to the item they wrote it
// under. An ask's labels are unique, so one option of that label is what an edit can send, and
// it pairs with the item that says exactly what it says, wherever that item stands, keeping it
// whole. Pairing on the label alone would give it the first item of that label instead,
// rewriting that item's line and dropping the item holding the sub-list, which is no edit's to
// delete.
func TestAskOptionsEditPairsOnTheWholeOptionBeforeTheLabel(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
		"Should we ship?\n\n- Hold: Wait for review\n\n- Hold: Wait for the memo\n\n  - only if **finance** agrees\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	list := askOptionList(t, service, artifactID)
	if len(list.Children) != 2 {
		t.Fatalf("the seeded list holds %d items, want the two of one label", len(list.Children))
	}
	held := list.Children[1]

	options := []model.AskOption{{Label: "Hold", Description: "Wait for the memo"}}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
		t.Fatalf("options edit of two items of one label: %v", err)
	}

	after := askOptionList(t, service, artifactID)
	if len(after.Children) != 1 {
		t.Fatalf("the list holds %d items after the edit, want the one option the edit sent", len(after.Children))
	}
	if !after.Children[0].EqualWithBlockIDs(held) {
		t.Fatalf("the option the edit sent reads %q, want the item that already said it, %q",
			askOptionItemMarkdown(t, after, after.Children[0]), askOptionItemMarkdown(t, list, held))
	}
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-lists", "Should we ship?", options)
}

// A comment anchored inside what a person wrote under an option is anchored to the same words
// after an options edit: the nodes it points into are the document's own, not a rebuilt copy.
func TestAskOptionsEditKeepsACommentAnchoredUnderAnOption(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: "c1", By: model.Actor{Kind: "user", ID: "alice"},
	}, "finance", nil); err != nil {
		t.Fatalf("anchor a comment inside the sub-list: %v", err)
	}

	options := []model.AskOption{
		{Label: "Ship", Description: "Release it today"},
		{Label: "Hold", Description: "Wait for review"},
	}
	if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
		t.Fatalf("options edit: %v", err)
	}

	_, quote, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "c1")
	if !found || quote != "finance" {
		t.Fatalf("the comment anchors to %q (found %t), want it still on \"finance\"", quote, found)
	}
}

// Settlement writes a decided ask's recorded wording back into a block a person reworded after
// the decision. That restore goes through the same options write, so the sub-list a person wrote
// under an option it does not reword stays where they wrote it.
func TestAskOptionsEditRestoringADecidedWordingKeepsASubList(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	answerIndexedAsk(t, service, artifactID, "ask-lists")
	settleCurrentGeneration(t, service, artifactID)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := firstAsk(tree).Children[1].Children[0]
		item.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "Ship: Release it tomorrow"}}
		return tree
	})
	before := askOptionList(t, service, artifactID).Children[1]

	settleCurrentGeneration(t, service, artifactID)

	ask := firstAsk(liveTree(t, service, artifactID))
	block, err := parseAskBlock(ask)
	if err != nil {
		t.Fatalf("parse the restored ask: %v", err)
	}
	want := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for review"}}
	if !slices.Equal(block.options, want) {
		t.Fatalf("the restored block asks %#v, want the wording the ask was decided on", block.options)
	}
	if after := askOptionList(t, service, artifactID).Children[1]; !after.EqualWithBlockIDs(before) {
		t.Fatalf("the decided-wording restore flattened what a person wrote under the option it left alone")
	}
}

// Settlement writes a decided ask's recorded wording back into its block, and no caller can
// answer a refusal there: an option a person added under the decision, with words under it, is
// dropped as it was before an options edit kept an option's content, so the block and its row
// agree again rather than disagreeing for good.
func TestRestoringADecidedWordingDropsAnOptionTheDecisionNeverHeld(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedRichAsk(t)
	answerIndexedAsk(t, service, artifactID, "ask-lists")
	settleCurrentGeneration(t, service, artifactID)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		list := firstAsk(tree).Children[1]
		added := parsedBlock(t, "- Defer: Wait a week\n  - only if finance agrees\n")
		list.Children = append(list.Children, added.Children[0])
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)

	block, err := parseAskBlock(firstAsk(liveTree(t, service, artifactID)))
	if err != nil {
		t.Fatalf("parse the restored ask: %v", err)
	}
	want := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for review"}}
	if !slices.Equal(block.options, want) {
		t.Fatalf("the restored block asks %#v, want the wording the ask was decided on", block.options)
	}
}

// An option line a caller sends is the caller's own text, so one write may make no more of it
// than of any other text it sends: an ask edit writes its question and its options on one budget
// (askBlockChildren), and the items the caller sent are charged to it (editedOptionList). What
// the document already holds under an option is no caller's text, and is charged to the merged
// list's own budget, so an edit of one option's line is taken beside a preserved sub-list of
// thousands of items whatever the question sent with it took of the write's.
func TestAskOptionsEditChargesTheItemsItSendsToTheWritesBudget(t *testing.T) {
	t.Parallel()
	const paragraphElements, itemElements = 4, 7
	question := strings.TrimSuffix(strings.Repeat("Should we ship?\n\n", pmdoc.MaxDocumentElements/2/paragraphElements), "\n\n")
	count := pmdoc.MaxDocumentElements/2/itemElements + 50

	t.Run("the new items it sends are charged to the write", func(t *testing.T) {
		block, err := parseAskBlock(parsedBlock(t, ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
			"Should we ship?\n\n- Ship: Release it\n:::\n"))
		if err != nil {
			t.Fatalf("parse the ask: %v", err)
		}
		options := make([]model.AskOption, 0, count)
		for index := range count {
			options = append(options, model.AskOption{Label: fmt.Sprintf("Option %d", index), Description: "Pick it"})
		}
		_, err = askBlockChildren(block, AskBlockEdit{Question: &question, Options: &options}, pmdoc.NewWriteBudget())
		if !errors.Is(err, pmdoc.ErrTooManyElements) || !strings.Contains(err.Error(), "this write's markdown makes more than") {
			t.Fatalf("an edit sending %d new options beside its question = %v, want the refusal of what one write may make", count, err)
		}
	})

	t.Run("the content it preserves is not", func(t *testing.T) {
		var markdown strings.Builder
		markdown.WriteString(":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
			"Should we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n\n")
		for index := range count {
			fmt.Fprintf(&markdown, "  - note %d\n", index)
		}
		markdown.WriteString(":::\n")
		block, err := parseAskBlock(parsedBlock(t, markdown.String()))
		if err != nil {
			t.Fatalf("parse the ask holding a sub-list of %d items: %v", count, err)
		}
		options := []model.AskOption{
			{Label: "Ship", Description: "Release it today"},
			{Label: "Hold", Description: "Wait for review"},
		}
		children, err := askBlockChildren(block, AskBlockEdit{Question: &question, Options: &options}, pmdoc.NewWriteBudget())
		if err != nil {
			t.Fatalf("an edit of one option's line beside a preserved sub-list of %d items: %v", count, err)
		}
		held := children[len(children)-1].Children[1]
		if len(held.Children) != 2 || held.Children[1].Type != "bullet_list" || len(held.Children[1].Children) != count {
			t.Fatalf("the Hold option's item after the edit = %#v, want its line and the sub-list of %d items", held, count)
		}
	})
}

func sendAskOptions(service *Service, artifactID string, edit AskBlockEdit) error {
	return sendAskBlockEdit(service, artifactID, "ask-lists", edit)
}

func assertBrokenAskEditRefused(t *testing.T, service *Service, artifactID string, before *pmdoc.Node, err error) {
	t.Helper()
	var unrepresentable *ErrAskBlockUnrepresentable
	if !errors.As(err, &unrepresentable) || unrepresentable.Field != "block" ||
		!strings.Contains(err.Error(), "paragraph+ bullet_list?") ||
		!strings.Contains(err.Error(), "dispatch doc-edit, deleting a block by its id") {
		t.Fatalf("err = %v, want ErrAskBlockUnrepresentable on the block naming the content rule and the document edit", err)
	}
	for _, child := range firstAsk(before).Children {
		id := child.ID()
		name := "block " + strconv.Quote(id)
		if id == "" {
			name = "a block with no id"
		}
		if !strings.Contains(err.Error(), name+" ("+child.Type+") reads ") {
			t.Fatalf("err = %v, want it to quote the %s %q", err, child.Type, id)
		}
		for _, word := range textWords(child) {
			if !strings.Contains(err.Error(), word) {
				t.Fatalf("err = %v, want it to quote %q", err, word)
			}
		}
	}
	if strings.Contains(err.Error(), "--ops-json") || strings.Contains(err.Error(), "'[") {
		t.Fatalf("err = %v, want no shell-quoted ops", err)
	}
	if after := liveTree(t, service, artifactID); !after.EqualWithBlockIDs(before) {
		t.Fatalf("the refused edit changed the block")
	}
	assertShipAskRow(t, service, artifactID, "ask-lists")
}

func answerIndexedAsk(t *testing.T, service *Service, artifactID, blockID string) {
	t.Helper()
	answerJSON, err := json.Marshal(model.AskAnswer{User: "alice", Selected: []string{"Ship"}, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode answer: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update asks set state = 'answered', answer = $3 where block_artifact_id = $1 and block_id = $2
	`, artifactID, blockID, answerJSON); err != nil {
		t.Fatalf("answer indexed ask: %v", err)
	}
}

// A decided ask given a second list is marked invalid and keeps its decided row; once the second
// list is gone, settlement clears invalid and the block carries its decided wording again. Its
// decided state is its ask's, on its node and its row, and its block's opener keeps of it only
// what a version keeps on a fleet of one build (keptAskState): the state, who answered and when.
func TestSettlementMarksADecidedAskWithASecondBulletListInvalid(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ask-lists")
	answerAskOnItsNode(t, service, blockAskOn(t, service, artifactID, "ask-lists").ID,
		model.AskAnswer{User: "alice", Selected: []string{"Ship"}, At: time.Now().UTC()})
	settleCurrentGeneration(t, service, artifactID)
	assertAnsweredShipAsk := func(stage string) {
		t.Helper()
		var state string
		var storedAnswer []byte
		if err := service.store.Pool.QueryRow(context.Background(), `
			select state, answer from asks where block_artifact_id = $1 and block_id = $2
		`, artifactID, "ask-lists").Scan(&state, &storedAnswer); err != nil {
			t.Fatalf("%s: load ask row: %v", stage, err)
		}
		var got model.AskAnswer
		if err := json.Unmarshal(storedAnswer, &got); err != nil {
			t.Fatalf("%s: decode answer: %v", stage, err)
		}
		if state != "answered" || got.User != "alice" || !slices.Equal(got.Selected, []string{"Ship"}) {
			t.Fatalf("%s: ask row = state=%q answer=%#v, want answered by alice with Ship", stage, state, got)
		}
	}
	assertAnsweredShipAsk("answered")

	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "- Defer: Wait a week\n")))
	settleCurrentGeneration(t, service, artifactID)
	const reason = `ask block "ask-lists", asking "Should we ship?", holds a second bullet list where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last`
	if got := firstAsk(liveTree(t, service, artifactID)).Attrs.Block["invalid"]; got != reason {
		t.Fatalf("decided ask invalid = %#v, want %q", got, reason)
	}
	assertAnsweredShipAsk("second list")

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		ask.Children[1].Children = append(ask.Children[1].Children, ask.Children[2].Children...)
		ask.Children = ask.Children[:2]
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	ask := firstAsk(liveTree(t, service, artifactID))
	if got, exists := ask.Attrs.Block["invalid"]; exists {
		t.Fatalf("repaired decided ask invalid = %#v, want it cleared", got)
	}
	assertAnsweredShipAsk("repaired")
	block, err := parseAskBlock(ask)
	if err != nil {
		t.Fatalf("parse repaired ask: %v", err)
	}
	want := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for review"}}
	if block.question != "Should we ship?" || !slices.Equal(block.options, want) {
		t.Fatalf("repaired decided ask = question=%q options=%#v, want the decided wording", block.question, block.options)
	}
	if attrs := ask.Attrs.Block; attrs["state"] != "answered" || attrs["answered_by"] != "alice" || attrs["answered_at"] == nil || attrs["selected"] != nil || attrs["answer"] != nil {
		t.Fatalf("repaired decided ask holds %v in the document, want the state, the answerer and the time a version keeps, and no answer's words", ask.Attrs)
	}
}

// Concurrent browser edits can leave an ask holding a paragraph after its options, which the
// browser keeps and takes no part of its question from. Settlement marks it invalid and leaves its
// row open and as it was, until an edit moves the paragraph into the question.
func TestSettlementMarksAnAskWithAParagraphAfterItsOptionsInvalid(t *testing.T) {
	t.Parallel()
	const reason = `ask block "ask-paragraph", asking "Should we ship?", holds a paragraph after its options where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last`
	service, artifactID := seedIndexedShipAsk(t, "ask-paragraph")
	editLiveTree(t, service, artifactID, appendToAsk(parsedBlock(t, "Decide by Friday.\n")))
	settleCurrentGeneration(t, service, artifactID)
	assertAskMarkedInvalidAndKept(t, service, artifactID, "ask-paragraph", reason)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		ask.Children = []*pmdoc.Node{ask.Children[0], ask.Children[2], ask.Children[1]}
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	assertAskRepaired(t, service, artifactID, "ask-paragraph", "Should we ship?\n\nDecide by Friday.", []model.AskOption{
		{Label: "Ship", Description: "Release it"},
		{Label: "Hold", Description: "Wait for review"},
	})
}

// A browser edit reaches a document through the Yjs room and settlement, where no ask route's
// check runs, so the bound an ask's question and options share (askWordingTooLong) is
// settlement's too: a decision one unit over is marked invalid, with a block.invalid event
// naming the bound, and its row is left open as it was. Were that wording stored, the ask
// would take no PATCH at all - an urgency-only edit included - because every ask route holds
// the merged ask to the same bound. Shortening the question by one unit repairs it.
func TestSettlementMarksADecisionOverTheWordingBoundInvalid(t *testing.T) {
	t.Parallel()
	const blockID = "ask-wording"
	options := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for review"}}
	question := strings.Repeat("a", contracts.DispatchEventBodyMax+1-AskWordingUnits("", options))
	service, artifactID := seedIndexedShipAsk(t, blockID)
	setQuestion := func(text string) {
		t.Helper()
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			ask := firstAsk(tree)
			ask.Children[0] = parsedBlock(t, text+"\n")
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
	}

	setQuestion(question)
	reason := fmt.Sprintf("ask block %q is 1 characters over the %d-character limit on its question and options (%d/%d)",
		blockID, contracts.DispatchEventBodyMax, contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax)
	assertAskMarkedInvalidAndKept(t, service, artifactID, blockID, reason)

	setQuestion(question[:len(question)-1])
	assertAskRepaired(t, service, artifactID, blockID, question[:len(question)-1], options)
}

func seedIndexedShipAsk(t *testing.T, blockID string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#"+blockID+" urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	assertShipAskRow(t, service, artifactID, blockID)
	return service, artifactID
}

func parsedBlock(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse block: %v", err)
	}
	return parsed.Children[0]
}

func assertAskMarkedInvalidAndKept(t *testing.T, service *Service, artifactID, blockID, reason string) {
	t.Helper()
	if got := firstAsk(liveTree(t, service, artifactID)).Attrs.Block["invalid"]; got != reason {
		t.Fatalf("ask invalid = %#v, want %q", got, reason)
	}
	var eventBlockID, eventReason string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select payload->>'block_id', payload->>'reason'
		from events where type = 'block.invalid' order by id desc limit 1
	`).Scan(&eventBlockID, &eventReason); err != nil {
		t.Fatalf("load block.invalid event: %v", err)
	}
	if eventBlockID != blockID || eventReason != reason {
		t.Fatalf("block.invalid event = block=%q reason=%q, want block=%q reason=%q", eventBlockID, eventReason, blockID, reason)
	}
	assertShipAskRow(t, service, artifactID, blockID)
}

func assertShipAskRow(t *testing.T, service *Service, artifactID, blockID string) {
	t.Helper()
	state, question, options := blockAskRow(t, service, artifactID, blockID)
	want := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for review"}}
	if state != "open" || question != "Should we ship?" || !slices.Equal(options, want) {
		t.Fatalf("ask row = state=%q question=%q options=%#v, want it open as indexed", state, question, options)
	}
}

func assertAskRepaired(t *testing.T, service *Service, artifactID, blockID, question string, options []model.AskOption) {
	t.Helper()
	if got, exists := firstAsk(liveTree(t, service, artifactID)).Attrs.Block["invalid"]; exists {
		t.Fatalf("repaired ask invalid = %#v, want it cleared", got)
	}
	state, gotQuestion, gotOptions := blockAskRow(t, service, artifactID, blockID)
	if state != "open" || gotQuestion != question || !slices.Equal(gotOptions, options) {
		t.Fatalf("repaired ask row = state=%q question=%q options=%#v, want open with question=%q options=%#v", state, gotQuestion, gotOptions, question, options)
	}
}

func blockAskRow(t *testing.T, service *Service, artifactID, blockID string) (string, string, []model.AskOption) {
	t.Helper()
	var state, question string
	var optionsJSON []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select state, question, options from asks where block_artifact_id = $1 and block_id = $2
	`, artifactID, blockID).Scan(&state, &question, &optionsJSON); err != nil {
		t.Fatalf("load ask row of block %q: %v", blockID, err)
	}
	var options []model.AskOption
	if err := json.Unmarshal(optionsJSON, &options); err != nil {
		t.Fatalf("decode ask row options: %v", err)
	}
	return state, question, options
}

func resolveOpenAsksUnder(t *testing.T, service *Service, artifactID string, ask *pmdoc.Node, blocks []string) {
	t.Helper()
	for _, id := range blocks {
		pmdoc.WalkAskBlocks(blockByID(ask, id), func(decision string) {
			if decision == "" {
				return
			}
			if _, err := service.store.Pool.Exec(context.Background(), `
				update asks
				set state = 'resolved', answer = null,
				    resolution = jsonb_build_object(
				      'kind', 'resolved',
				      'reason', 'repaired by the delete the refusal names',
				      'actor', jsonb_build_object('kind', 'user', 'id', 'alice'),
				      'at', now()
				    )
				where block_artifact_id = $1 and block_id = $2 and state = 'open'
			`, artifactID, decision); err != nil {
				t.Fatalf("resolve the open ask of the decision %q the delete drops: %v", decision, err)
			}
		})
	}
}

func firstAsk(tree *pmdoc.Node) *pmdoc.Node {
	for _, child := range tree.Children {
		if child.Type == "ask" {
			return child
		}
	}
	panic("the document holds no ask")
}

func setAskAttrs(attrs pmdoc.BlockValues) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for name, value := range attrs {
			firstAsk(tree).Attrs.Block[name] = value
		}
		return tree
	}
}

func appendToAsk(block *pmdoc.Node) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		ask.Children = append(ask.Children, block)
		return tree
	}
}

func codeBlockNode(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}}, Children: []*pmdoc.Node{{Type: "text", Text: text}}}
}

// A version's markdown carries what a rendering writes, and an upload's server-owned ask
// attributes are discarded for the ask row's, so an unreadable ask it carries through unchanged is
// taken whatever the live ask holds besides: a comment's anchor mark in its text, the id a
// reader's browser derives for a heading in it, or the answer or resolution the ask was given.
func TestReplaceCarriesAnUnreadableAskWithWhatNoRenderingWrites(t *testing.T) {
	t.Parallel()
	const ask = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship this week?\n:::\n"
	actor := model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, service *Service, artifactID string)
	}{
		{"a comment anchored in its question", func(t *testing.T, service *Service, artifactID string) {
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: actor}, "this week", nil); err != nil {
				t.Fatal(err)
			}
			editLiveTree(t, service, artifactID, appendToAsk(codeBlockNode("code")))
		}},
		{"a heading with the id a browser derived", func(t *testing.T, service *Service, artifactID string) {
			editLiveTree(t, service, artifactID, appendToAsk(&pmdoc.Node{Type: "heading", Attrs: pmdoc.Attrs{Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0), ID: pmdoc.Some("decision")}}, Children: []*pmdoc.Node{{Type: "text", Text: "Decision"}}}))
		}},
		{"an answered ask", func(t *testing.T, service *Service, artifactID string) {
			editLiveTree(t, service, artifactID, setAskAttrs(pmdoc.BlockValues{"state": "answered", "answered_by": "alice", "answered_at": "2026-09-12T13:20:00Z", "selected": []string{"Ship"}, "answer": "Ship it."}))
			editLiveTree(t, service, artifactID, appendToAsk(codeBlockNode("code")))
		}},
		{"a resolved ask", func(t *testing.T, service *Service, artifactID string) {
			editLiveTree(t, service, artifactID, setAskAttrs(pmdoc.BlockValues{"state": "resolved"}))
			editLiveTree(t, service, artifactID, appendToAsk(codeBlockNode("code")))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, ask)
			test.setup(t, service, artifactID)
			current, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := joinedReplaceText(service, artifactID, strings.Replace(current, "Intro.", "Introduction.", 1), actor); err != nil {
				t.Fatalf("ReplaceText carrying the unreadable ask = %v, want it taken", err)
			}
		})
	}
}

// A refused seed leaves no room behind. A room leaves the service only when it is evicted, and every
// room counts toward the live-room limit, so a room made for a document that was never written
// would hold a slot for good.
func TestARefusedSeedLeavesNoRoom(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown string }{
		{"an ask breaking its content rule", "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n"},
		{"markdown outside the schema", "<div>\nblock html\n</div>\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			tx, err := service.store.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			seedCtx, ledger := service.Join(context.Background(), tx)
			defer ledger.Discard()
			if _, err := service.SeedText(seedCtx, artifactID, test.markdown, model.Actor{Kind: "user", ID: "alice"}); err == nil {
				t.Fatal("SeedText took the markdown, want it refused")
			}
			if _, ok := service.rooms.Load(artifactID); ok {
				t.Fatal("the refused seed left a room for the document")
			}
		})
	}
}

// An ask body the schema does not allow - `paragraph+ bullet_list?` - is refused where markdown
// enters a document, as the browser editor's parser refuses to build the block; a replace of the
// document refuses it the same way and leaves the document as it was.
func TestSeedAndReplaceRefuseAnAskBodyTheSchemaDoesNotAllow(t *testing.T) {
	t.Parallel()
	const withCode = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n"
	service, artifactID := newTestService(t)
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	seedCtx, ledger := service.Join(context.Background(), tx)
	_, err = service.SeedText(seedCtx, artifactID, withCode, model.Actor{Kind: "user", ID: "seed"})
	ledger.Discard()
	_ = tx.Rollback(context.Background())
	var invalid *ErrInvalidAskBlock
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "a code block") || !strings.Contains(err.Error(), "paragraph+ bullet_list?") {
		t.Fatalf("SeedText(ask holding code) = %v, want ErrInvalidAskBlock naming the code block and the rule", err)
	}

	seedServiceText(t, service, artifactID, "Intro.\n")
	if _, err := joinedReplaceText(service, artifactID, withCode, model.Actor{Kind: "user", ID: "alice"}); !errors.As(err, &invalid) {
		t.Fatalf("ReplaceText(ask holding code) = %v, want ErrInvalidAskBlock", err)
	}
	if markdown, err := service.Text(context.Background(), artifactID); err != nil || markdown != "Intro.\n" {
		t.Fatalf("after a refused replace = %q (%v), want it unchanged", markdown, err)
	}
}

// A new version that carries an ask a browser edit left unreadable through unchanged is taken, as
// an edit beside it is; one that writes into it, or writes another ask breaking the rule, is not.
func TestReplaceCarriesAnAskTheBrowserLeftUnreadable(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n:::\n")
	editLiveTree(t, service, artifactID, appendToAsk(codeBlockNode("code")))
	current, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, current+"\nMore.\n", actor); err != nil {
		t.Fatalf("ReplaceText carrying the unreadable ask = %v, want it taken", err)
	}
	var invalid *ErrInvalidAskBlock
	changed := strings.Replace(current, "Should we ship?", "Ship now?", 1)
	if _, err := joinedReplaceText(service, artifactID, changed, actor); !errors.As(err, &invalid) {
		t.Fatalf("ReplaceText changing the unreadable ask = %v, want ErrInvalidAskBlock", err)
	}
}

// An upload is checked against the asks the document holds by each ask's markdown
// (newAskMarkdown), and an ask a browser edit left holding a table the upload carries unchanged is
// taken. The document's render wrote its tables' spans out under one budget, so the asks of one
// check share one: the upload of the document's own markdown, holding twenty asks each over a table
// whose body rows each span its twenty-column header, is taken. The document stays under the
// elements one write may make (pmdoc.MaxDocumentElements), as an upload must: twenty asks over tables
// whose spans took the render's whole budget would make some 400,000, and their upload is refused
// when it is parsed, before any ask is checked.
//
//nolint:paralleltest // it holds what the whole process allocates across the asks' check (runtime.MemStats TotalAlloc) to 512 MiB, which the allocations of the tests beside it would add to.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAsksOverSpannedTables(t *testing.T) {
	var source strings.Builder
	for index := range 20 {
		fmt.Fprintf(&source, ":::ask{#ask-%d urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich %d?\n\n- A\n- B\n:::\n\n", index, index)
	}
	current, err := pmdoc.Parse(source.String())
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.Walk(current, func(node *pmdoc.Node) bool {
		if node.Type == "ask" {
			node.Children = append(node.Children, spannedTable(20, 20))
		}
		return true
	})
	pmdoc.EnsureBlockIDs(current)
	markdown, err := pmdoc.Render(current)
	if err != nil {
		t.Fatal(err)
	}
	target, err := parseReplacing(current, markdown)
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = refuseChangedAsks(current, target, pmdoc.AskContentError, newAskMarkdown())
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Errorf("the upload of the document's own markdown was refused: %v", err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 512<<20 {
		t.Errorf("checking the asks allocated %d MiB, want at most 512", allocated>>20)
	}
}

// An ask a browser edit left unreadable is the browser's to repair; an edit elsewhere in the
// document is accepted beside it, while an edit that writes into it, or writes another unreadable
// ask, is refused.
func TestEditsBesideAnAskTheBrowserLeftUnreadableAreAccepted(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n:::\n\nAfter.\n")
	editLiveTree(t, service, artifactID, appendToAsk(codeBlockNode("code")))
	actor := model.Actor{Kind: "user", ID: "alice"}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "After.", With: "Later."}}, actor, nil); err != nil {
		t.Fatalf("replace beside the unreadable ask = %v, want it accepted", err)
	}
	var invalid *ErrInvalidAskBlock
	for name, op := range map[string]model.EditOp{
		"into the unreadable ask":                   {Op: "replace", Find: "Should we ship?", With: "Ship now?"},
		"another unreadable ask":                    {Op: "insert", After: "end", Markdown: ":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n> quoted\n:::\n"},
		"an ask with a paragraph after its options": {Op: "insert", After: "end", Markdown: ":::ask{#a3 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A\n- B\n\nAn afterthought.\n:::\n"},
	} {
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{op}, actor, nil); !errors.As(err, &invalid) {
			t.Fatalf("%s = %v, want ErrInvalidAskBlock", name, err)
		}
	}
	markdown, err := service.Text(context.Background(), artifactID)
	if err != nil || !strings.Contains(markdown, "Should we ship?") || !strings.Contains(markdown, "Later.") || strings.Contains(markdown, "a2") {
		t.Fatalf("document = %q (%v), want only the accepted replace applied", markdown, err)
	}
}

func TestSettleRendersTreeAndWritesVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	alignLatestVersionWithUpdates(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 and number = 2`, artifactID).Scan(&markdown); err != nil {
		t.Fatal(err)
	}
	if markdown != "after\n" || version.Named {
		t.Fatalf("version 2 = %q named=%v", markdown, version.Named)
	}
}

// The browser editor derives attributes that no rendering carries: every heading's id, slugged
// from its text as soon as it opens the document (Milkdown's syncHeadingIdPlugin), and every
// ordered list item's label and list type, rewritten on the first keyboard caret move or edit
// (syncListOrderPlugin). The server parses headings with an empty id and every list item as a
// bullet. A version records the rendered markdown alone, so such an update changes nothing a
// version records: it credits no connected reader and settles without a version, which would
// otherwise be a version and, over an approved document, a carried approval no change explains.
func TestAttributesTheEditorDerivesSettleWithoutAVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
		edit     func(*pmdoc.Node) *pmdoc.Node
	}{
		{name: "heading ids", markdown: "## Database\n\nUse SQLite", edit: setHeadingID("database")},
		{name: "ordered list labels", markdown: "## Plan\n\n1. First step.\n2. Second step.", edit: labelOrderedListItems},
		{name: "ordered list starting at 3", markdown: "3. Third step.\n4. Fourth step.", edit: labelOrderedListItems},
		{name: "ordered list inside bullets", markdown: "- Outer\n  1. Inner one.\n  2. Inner two.", edit: labelOrderedListItems},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.markdown)
			alignLatestVersionWithUpdates(t, service, artifactID)
			reader := model.Actor{Kind: "user", ID: "bob"}
			service.addConnection(artifactID, service.nextConnection.Add(1), reader)

			editLiveTree(t, service, artifactID, test.edit)
			settleCurrentGeneration(t, service, artifactID)

			assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
			if pending := pendingAuthors(t, service, artifactID); len(pending) != 0 {
				t.Fatalf("pending authors = %v, want none (reader %v changed nothing)", pending, reader)
			}
		})
	}
}

// A comment or suggestion marked on part of an identifier changes no version's markdown, whether
// the mark reaches the room directly, where the room's update observer classifies it, or through
// a transaction that then snapshots the document, as an anchored comment's handler does. Either
// way the document keeps its one version, and the marker is credited with nothing.
func TestAMarkInsideAWordWritesNoVersion(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	snapshot := func(t *testing.T, service *Service, artifactID string, mark *MarkSpec) VersionResult {
		t.Helper()
		tx, err := service.store.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		ctx, ledger := service.Join(context.Background(), tx)
		defer ledger.Discard()
		if mark != nil {
			if _, err := service.MarkQuote(ctx, artifactID, *mark, "case", nil); err != nil {
				t.Fatalf("mark: %v", err)
			}
		}
		result, err := service.SnapshotVersion(ctx, artifactID, alice)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if err := ledger.Commit(context.Background()); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return result
	}
	for _, kind := range []MarkKind{MarkComment, MarkSuggestion} {
		for _, joined := range []bool{false, true} {
			name := string(kind) + ", direct"
			if joined {
				name = string(kind) + ", in a transaction that snapshots"
			}
			t.Run(name, func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "Use snake_case here.")
				if baseline := snapshot(t, service, artifactID, nil); baseline.Version.Number != 2 {
					t.Fatalf("baseline version = %d, want 2", baseline.Version.Number)
				}
				alignLatestVersionWithUpdates(t, service, artifactID)
				spec := MarkSpec{Kind: kind, ID: "m1", By: alice}

				if joined {
					if result := snapshot(t, service, artifactID, &spec); result.Wrote {
						t.Errorf("snapshot after the mark wrote version %d", result.Version.Number)
					}
				} else if _, err := joinedMarkQuote(service, artifactID, spec, "case", nil); err != nil {
					t.Fatalf("mark: %v", err)
				}
				settleCurrentGeneration(t, service, artifactID)

				assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 2, 0)
				if pending := pendingAuthors(t, service, artifactID); len(pending) != 0 {
					t.Fatalf("pending authors = %v, want none (a mark is not content)", pending)
				}
			})
		}
	}
}

// Renaming a heading changes its text, and the editor re-derives its id with it: that is a real
// edit, versioned and credited to the reader connected when it happened.
func TestRenamingAHeadingIsVersionedAndCredited(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "## Database\n\nUse SQLite")
	alignLatestVersionWithUpdates(t, service, artifactID)
	reader := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, service.nextConnection.Add(1), reader)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		return setHeadingID("storage")(replaceRun("Database", "Storage")(tree))
	})
	settleCurrentGeneration(t, service, artifactID)

	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 and number = 2`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read version 2: %v", err)
	}
	if markdown != "## Storage\n\nUse SQLite\n" || !reflect.DeepEqual(version.Authors, []model.Actor{reader}) {
		t.Fatalf("version 2 = %q by %v, want the renamed heading by %v", markdown, version.Authors, reader)
	}
}

// A browser that has a document open and changes nothing is no author of an agent's edit: the
// version written for it names only the agent, whether the edit reaches the room directly or
// through a committed transaction, and whether the reader left before it or is still connected.
func TestAReaderIsNoAuthorOfAnAgentsVersion(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	edit := []model.EditOp{{Op: "replace", Find: "before", With: "after"}}
	for _, test := range []struct {
		name         string
		readerLeaves bool
		joined       bool
	}{
		{name: "reader left, direct edit", readerLeaves: true},
		{name: "reader connected, direct edit"},
		{name: "reader connected, transactional edit", joined: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			alignLatestVersionWithUpdates(t, service, artifactID)
			reader := model.Actor{Kind: "user", ID: "bob"}
			connectionID := service.nextConnection.Add(1)
			service.addConnection(artifactID, connectionID, reader)
			if test.readerLeaves {
				service.removeConnection(artifactID, connectionID)
			}

			if test.joined {
				tx, err := service.store.Pool.Begin(context.Background())
				if err != nil {
					t.Fatalf("begin agent edit: %v", err)
				}
				defer tx.Rollback(context.Background())
				joinedCtx, ledger := service.Join(context.Background(), tx)
				defer ledger.Discard()
				if _, err := service.ApplyOps(joinedCtx, artifactID, edit, agent, nil); err != nil {
					t.Fatalf("agent edit: %v", err)
				}
				if err := ledger.Commit(context.Background()); err != nil {
					t.Fatalf("commit agent edit: %v", err)
				}
			} else if _, err := joinedApplyOps(service, artifactID, edit, agent, nil); err != nil {
				t.Fatalf("agent edit: %v", err)
			}
			settleCurrentGeneration(t, service, artifactID)

			version := waitForDocumentVersion(t, service.store, artifactID, 2)
			if !reflect.DeepEqual(version.Authors, []model.Actor{agent}) {
				t.Fatalf("version 2 authors = %v, want only the agent %v (reader %v changed nothing)", version.Authors, agent, reader)
			}
		})
	}
}

func pendingAuthors(t *testing.T, service *Service, artifactID string) []model.Actor {
	t.Helper()
	owed := make(map[string]model.Actor)
	state := service.room(artifactID)
	state.mu.Lock()
	for _, record := range state.unconsumedInflightLocked(state.creditSeq.Load()) {
		maps.Copy(owed, record.authors)
	}
	state.mu.Unlock()
	durable, err := readPendingAuthors(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending authors: %v", err)
	}
	maps.Copy(owed, durable)
	return actorSlice(owed)
}

func setHeadingID(id string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			if block.Type == "heading" {
				attrs, _ := block.Attrs.Core.(pmdoc.HeadingAttrs)
				attrs.ID = pmdoc.Some(id)
				block.Attrs.Core = attrs
			}
		}
		return tree
	}
}

func labelOrderedListItems(node *pmdoc.Node) *pmdoc.Node {
	if node.Type == "ordered_list" {
		list, _ := node.Attrs.Core.(pmdoc.OrderedListAttrs)
		start := pmdoc.IntOr(list.Order, 1)
		for index, item := range node.Children {
			attrs, _ := item.Attrs.Core.(pmdoc.ListItemAttrs)
			attrs.Label = pmdoc.Some(fmt.Sprintf("%d.", start+index))
			attrs.ListType = pmdoc.Some("ordered")
			item.Attrs.Core = attrs
		}
	}
	for _, child := range node.Children {
		labelOrderedListItems(child)
	}
	return node
}

func TestSettleStampsPersistedLegacyProofDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

	service.settleRoom(artifactID, 0)

	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load stamped document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode stamped document: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read stamped document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		t.Fatalf("persisted document has %d unstamped blocks", repairs)
	}
}
func TestSettleCapturesOnlyItsOwnIdentityUpdate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load legacy document: %v", err)
	}
	captured := make(chan []byte, 1)
	service := New(Deps{
		Store:       database,
		Persistence: captureAppendUpdateTxStore{VersionedStore: NewPgVersioned(database), captured: captured},
		Events:      events.NewBroker(),
		Settle:      time.Hour,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

	var injected atomic.Bool
	foreignApplied := make(chan struct{})
	var foreignErr error
	var unsubscribe func()
	err = service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		unsubscribe = doc.OnUpdate(func(_ []byte, _ any) {
			if !injected.CompareAndSwap(false, true) {
				return
			}
			tree, err := treeOf(doc)
			if err == nil {
				fragment := doc.GetXmlFragment(fragmentName)
				foreignErr = doc.TransactE(func(transaction *crdt.Transaction) error {
					return pmdoc.Update(transaction, fragment, replaceRun("before", "foreign")(tree))
				}, "foreign update")
			}
			if foreignErr == nil {
				foreignErr = err
			}
			close(foreignApplied)
		})
	})
	if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatalf("warm document for settlement: %v", err)
	}
	testcleanup.Add(t, unsubscribe)

	state := service.room(artifactID)
	state.mu.Lock()
	armed := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, armed)
	<-foreignApplied
	if foreignErr != nil {
		t.Fatalf("apply foreign update during identity settlement: %v", foreignErr)
	}
	identityUpdate := <-captured
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode legacy document: %v", err)
	}
	if err := crdt.ApplyUpdateV1(doc, identityUpdate, nil); err != nil {
		t.Fatalf("apply captured identity update: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read captured identity document: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render captured identity document: %v", err)
	}
	if markdown != "before\n" {
		t.Fatalf("identity update changed document = %q, want only identity repairs", markdown)
	}
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	if generation == armed {
		t.Fatalf("generation after foreign update = %d, the one the settlement was armed with: the update armed none", generation)
	}
	waitForPersistedProofText(t, database, artifactID, "foreign\n")
	service.settleRoom(artifactID, generation)
	waitForDocumentVersion(t, database, artifactID, 2)
}

func TestSettleStampsLegacyChangeInExactlyOneVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForPersistedProofText(t, database, artifactID, "after\n")
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)

	waitForDocumentVersion(t, database, artifactID, 2)
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count settled versions: %v", err)
	}
	if versions != 2 {
		t.Fatalf("versions after identity settlement = %d, want 2", versions)
	}
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs != 0 {
		t.Fatalf("persisted changed document has %d unstamped blocks", repairs)
	}
}

func TestSettleDiscardsIdentityUpdateWhenVersionTransactionFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	if _, err := database.Pool.Exec(context.Background(), `
		create function dispatch_test_reject_identity_settlement() returns trigger language plpgsql as $$
		begin
			if new.number = 2 then
				raise exception 'reject identity settlement version';
			end if;
			return new;
		end;
		$$
	`); err != nil {
		t.Fatalf("create identity settlement failure function: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		create trigger dispatch_test_reject_identity_settlement
		before insert on artifact_versions for each row
		execute function dispatch_test_reject_identity_settlement()
	`); err != nil {
		t.Fatalf("create identity settlement failure trigger: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = database.Pool.Exec(context.Background(), `drop trigger if exists dispatch_test_reject_identity_settlement on artifact_versions`)
		_, _ = database.Pool.Exec(context.Background(), `drop function if exists dispatch_test_reject_identity_settlement()`)
	})

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForPersistedProofText(t, database, artifactID, "after\n")
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)

	waitForRoomFailure(t, service, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs == 0 {
		t.Fatal("failed settlement persisted identity updates")
	}
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count versions after failed settlement: %v", err)
	}
	if versions != 1 {
		t.Fatalf("versions after failed settlement = %d, want 1", versions)
	}
	if _, err := database.Pool.Exec(context.Background(), `drop trigger dispatch_test_reject_identity_settlement on artifact_versions`); err != nil {
		t.Fatalf("drop identity settlement failure trigger: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `drop function dispatch_test_reject_identity_settlement()`); err != nil {
		t.Fatalf("drop identity settlement failure function: %v", err)
	}
	if err := service.awaitRoomRecovery(context.Background(), artifactID); err != nil {
		t.Fatalf("await room recovery: %v", err)
	}
	service.settleRoom(artifactID, 0)

	waitForDocumentVersion(t, database, artifactID, 2)
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs != 0 {
		t.Fatalf("retry persisted document with %d unstamped blocks", repairs)
	}
}

func TestFailedSettlementDoesNotDiscardSuccessorRoomUpdate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	entered := make(chan struct{})
	release := make(chan struct{})
	persistence := &blockingFirstAppendStore{
		VersionedStore: NewPgVersioned(database),
		entered:        entered,
		release:        release,
	}
	service := New(Deps{
		Store:       database,
		Persistence: persistence,
		Events:      events.NewBroker(),
		Settle:      time.Hour,
	})
	testcleanup.Add(t, func() {
		if persistence.released.CompareAndSwap(false, true) {
			close(release)
		}
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	if _, err := database.Pool.Exec(context.Background(), `
		create function dispatch_test_reject_successor_settlement() returns trigger language plpgsql as $$
		begin
			if new.number = 2 then
				raise exception 'reject successor settlement version';
			end if;
			return new;
		end;
		$$
	`); err != nil {
		t.Fatalf("create successor settlement failure function: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		create trigger dispatch_test_reject_successor_settlement
		before insert on artifact_versions for each row
		execute function dispatch_test_reject_successor_settlement()
	`); err != nil {
		t.Fatalf("create successor settlement failure trigger: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = database.Pool.Exec(context.Background(), `drop trigger if exists dispatch_test_reject_successor_settlement on artifact_versions`)
		_, _ = database.Pool.Exec(context.Background(), `drop function if exists dispatch_test_reject_successor_settlement()`)
	})

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	<-entered
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)
	if persistence.released.CompareAndSwap(false, true) {
		close(release)
	}
	waitForRoomFailure(t, service, artifactID)
	if err := service.awaitRoomRecovery(context.Background(), artifactID); err != nil {
		t.Fatalf("evict failed room: %v", err)
	}

	editLiveTree(t, service, artifactID, replaceRun("after", "successor"))
	waitForPersistedProofText(t, database, artifactID, "successor\n")
}

func TestBackfillStampsClosedIssueDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")

	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("backfill closed document: %v", err)
	}
	if len(reports) != 1 {
		t.Fatalf("backfill reports = %#v, want one document", reports)
	}
	if reports[0].Stamped != 1 {
		t.Fatalf("closed document stamped = %d, want 1", reports[0].Stamped)
	}
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs != 0 {
		t.Fatalf("backfill persisted document with %d unstamped blocks", repairs)
	}
}

// A closed issue's document stays readable: GET /blocks reads it as GET /text does
// (readDocument), rather than asking the room, whose inject gate refuses a closed issue, and
// failing the room over that refusal.
func TestAClosedIssuesDocumentReadsItsBlocksWithoutFailingItsRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "before")
	liveTree(t, service, artifactID)
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")

	markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read a closed issue's blocks: %v", err)
	}
	if markdown != "before\n" || len(blocks) != 1 {
		t.Fatalf("closed document = %q with %d blocks, want %q with one", markdown, len(blocks), "before\n")
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("reading a closed issue's blocks failed its room: %v", err)
	}
}

func TestBackfillDoesNotBypassClosedIssueForConcurrentApplyOps(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")

	entered := make(chan struct{})
	release := make(chan struct{})
	var blocked atomic.Bool
	var released atomic.Bool
	testcleanup.Add(t, func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	})
	service.srv.OnInject = func(ctx context.Context, info ygws.InjectInfo) error {
		if blocked.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return service.allowInject(ctx, info)
	}
	type result struct {
		err error
	}
	backfill := make(chan result, 1)
	go func() {
		_, err := service.BackfillBlockIDs(context.Background())
		backfill <- result{err: err}
	}()
	<-entered
	_, applyErr := joinedApplyOps(service, artifactID, []model.EditOp{{
		Op:   "replace",
		Find: "before",
		With: "foreign",
	}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)

	if released.CompareAndSwap(false, true) {
		close(release)
	}
	backfillResult := <-backfill
	if backfillResult.err != nil {
		t.Fatalf("backfill document: %v", backfillResult.err)
	}
	if !errors.Is(applyErr, ErrIssueClosed) {
		t.Fatalf("concurrent edit during closed-document backfill = %v, want ErrIssueClosed", applyErr)
	}
}

func TestBackfillReportsStoppingDocumentAsSkipped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	service.stopping.Store(true)

	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("backfill stopping service: %v", err)
	}
	if len(reports) != 1 {
		t.Fatalf("backfill reports = %#v, want one document", reports)
	}
	if reports[0].ArtifactID != artifactID {
		t.Fatalf("backfill artifact = %q, want %q", reports[0].ArtifactID, artifactID)
	}
	if reports[0].Skipped != "service stopping" {
		t.Fatalf("backfill skip = %q, want service stopping", reports[0].Skipped)
	}
}

// The block-id backfill lists the live documents alone. A deleted document's room does not load
// (issueOpen), and the identity closure runs in a room, so a list that held one would fail the
// document: backfill-block-ids would exit 1, and backfill-anchor-blocks would stop before its
// anchor pass. Here a document is seeded unidentified and deleted, and the backfill runs on a
// fresh service beside a live document that needs the same stamp: it reports no error, reports
// nothing for the deleted document, stamps the live one, and writes nothing to the deleted
// document's history.
func TestBackfillLeavesOutADeletedDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	live := createIssueDocument(t, database, 1, "before")
	seedUnidentifiedProofDocument(t, database, live, "before")
	deleted := createIssueDocument(t, database, 2, "gone")
	seedUnidentifiedProofDocument(t, database, deleted, "gone")
	markDocumentDeleted(t, database, "DOC-2", deleted)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("backfill documents: %v", err)
	}
	if len(reports) != 1 || reports[0].ArtifactID != live || reports[0].Err != nil || reports[0].Skipped != "" || reports[0].Stamped == 0 {
		t.Fatalf("backfill reports = %#v, want the live document %s stamped and no report for the deleted one %s", reports, live, deleted)
	}
	var updates int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, deleted).Scan(&updates); err != nil {
		t.Fatalf("count the deleted document's updates: %v", err)
	}
	if updates != 1 {
		t.Fatalf("the deleted document holds %d updates after the backfill, want the 1 it was seeded with", updates)
	}
}

// A document whose delete lands after the backfill has listed it is reported as skipped, not as a
// failure: the delete asked for the document as it is, and a failure would fail the command that
// runs the backfill (backfill-block-ids exits 1 on a document's error). The delete lands at each
// seam the document's stamp has: before its room loads, which the delete refuses
// (issueOpen), and after the stamp is made in a room that loaded before the delete, which the
// gate refuses to store because the room's instance is behind the document's count of deletes
// (gateAppend, ErrDocumentDeleted). Either way the document's history is as the delete left it.
func TestBackfillReportsADocumentDeletedAfterTheListAsSkipped(t *testing.T) {
	t.Parallel()
	seams := []struct {
		name string
		arm  func(t *testing.T, service *Service, database *store.Store, artifactID string, backfill func() ([]BlockIDBackfill, error)) ([]BlockIDBackfill, error)
	}{
		{name: "before its room loads", arm: func(t *testing.T, service *Service, database *store.Store, artifactID string, backfill func() ([]BlockIDBackfill, error)) ([]BlockIDBackfill, error) {
			entered, release := make(chan struct{}), make(chan struct{})
			var blocked atomic.Bool
			let := sync.OnceFunc(func() { close(release) })
			testcleanup.Add(t, let)
			service.srv.OnInject = func(ctx context.Context, info ygws.InjectInfo) error {
				if blocked.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
				return service.allowInject(ctx, info)
			}
			type result struct {
				reports []BlockIDBackfill
				err     error
			}
			done := make(chan result, 1)
			go func() {
				reports, err := backfill()
				done <- result{reports: reports, err: err}
			}()
			testwait.Receive(t, "the backfill to reach its room", entered)
			markDocumentDeleted(t, database, "DOC-1", artifactID)
			let()
			got := testwait.Receive(t, "the backfill to return", done)
			return got.reports, got.err
		}},
		{name: "after its stamp is made in its room", arm: func(t *testing.T, service *Service, database *store.Store, artifactID string, backfill func() ([]BlockIDBackfill, error)) ([]BlockIDBackfill, error) {
			service.afterBackfillRead = func(room string) {
				if room == artifactID {
					markDocumentDeleted(t, database, "DOC-1", artifactID)
				}
			}
			return backfill()
		}},
	}
	for _, seam := range seams {
		t.Run(seam.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			seedUnidentifiedProofDocument(t, database, artifactID, "before")
			service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				if err := service.Shutdown(context.Background()); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})

			reports, err := seam.arm(t, service, database, artifactID, func() ([]BlockIDBackfill, error) {
				return service.BackfillBlockIDs(context.Background())
			})
			if err != nil {
				t.Fatalf("backfill documents: %v", err)
			}
			if len(reports) != 1 || reports[0].ArtifactID != artifactID || reports[0].Err != nil ||
				reports[0].Skipped != "document deleted" || reports[0].Stamped != 0 {
				t.Fatalf("backfill reports = %#v, want the one document skipped as deleted, with no error and nothing stamped", reports)
			}
			var updates int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
				t.Fatalf("count the document's updates: %v", err)
			}
			if updates != 1 {
				t.Fatalf("the document holds %d updates after the backfill, want the 1 it was seeded with: the stamp of a deleted document was stored", updates)
			}
		})
	}
}

func TestBackfillReportsDocumentPersistenceFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{
		Store: database,
		Persistence: failingBackfillVersionedStore{
			VersionedStore: NewPgVersioned(database),
			err:            errors.New("persist identity update"),
		},
		Events: events.NewBroker(),
		Settle: time.Hour,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("backfill persistence failure: %v", err)
	}
	if len(reports) != 1 {
		t.Fatalf("backfill reports = %#v, want one document", reports)
	}
	if !errors.Is(reports[0].Err, service.persistence.(failingBackfillVersionedStore).err) {
		t.Fatalf("backfill error = %v, want persistence error", reports[0].Err)
	}
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, database, artifactID)); repairs == 0 {
		t.Fatal("failed backfill persisted identity updates")
	}
}

func TestSettleWritesArtifactOwnedEventForUnlinkedDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createProjectDocument(t, database, "before")
	broker := events.NewBroker()
	service := New(Deps{Store: database, Events: broker, Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForDocumentVersion(t, database, artifactID, 2)

	var eventArtifactID string
	var eventIssueKey *string
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(), `
		select e.artifact_id::text, e.issue_key, a.last_seq
		from events e join artifacts a on a.id = e.artifact_id
		where e.artifact_id = $1 and e.type = 'artifact.version'
	`, artifactID).Scan(&eventArtifactID, &eventIssueKey, &lastSeq); err != nil {
		t.Fatalf("read project document event: %v", err)
	}
	if eventArtifactID != artifactID || eventIssueKey != nil || lastSeq != 1 {
		t.Fatalf("project document event artifact=%q issue=%#v last_seq=%d", eventArtifactID, eventIssueKey, lastSeq)
	}
}

func TestUnlinkedDocumentIsAlwaysOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createProjectDocument(t, database, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "before")
	open, err := service.issueOpen(context.Background(), service.queryFrom(context.Background()), artifactID)
	if err != nil {
		t.Fatalf("check unlinked document open: %v", err)
	}
	if !open {
		t.Fatal("unlinked document is closed")
	}
	namedResult, err := namedVersion(t, service, artifactID, "checkpoint", model.Actor{Kind: "user", ID: "alice"})
	version := namedResult.Version
	if err != nil {
		t.Fatalf("name unlinked document version: %v", err)
	}
	if !version.Named || version.Summary == nil || *version.Summary != "checkpoint" {
		t.Fatalf("unlinked document version = %#v", version)
	}
}

func TestSettleSkipsVersionWhenTreeLeavesTheSchema(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 20 * time.Millisecond
	seedServiceText(t, service, artifactID, "before")
	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			fragment.InsertElement(txn, 0, crdt.NewYXmlElement("callout"))
		})
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	var versions int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 1 {
		t.Fatalf("settle wrote %d versions for a document outside the schema", versions)
	}
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocSchema) {
		t.Fatalf("Text err = %v, want ErrDocSchema", err)
	}
}

// A joined write reaches the room only when its transaction commits: the room never holds a
// write that rolls back, and no settlement can version one.
func TestRolledBackWriteNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	const settleInterval = 50 * time.Millisecond
	service.settle = settleInterval
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	if _, err := service.ReplaceText(joined, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	if got, err := service.Text(joined, artifactID); err != nil || got != "after\n" {
		t.Fatalf("document inside the transaction = %q (%v), want its own write", got, err)
	}
	if got, err := service.Text(ctx, artifactID); err != nil || got != "before\n" {
		t.Fatalf("live document before commit = %q (%v), want before", got, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back document mutation: %v", err)
	}
	ledger.Discard()
	time.Sleep(3 * settleInterval)
	if got, err := service.Text(ctx, artifactID); err != nil || got != "before\n" {
		t.Fatalf("live document after rollback = %q (%v), want before", got, err)
	}
	var versions int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count versions after rollback: %v", err)
	}
	if versions != 2 {
		t.Fatalf("versions after rollback = %d, want the fixture's and the seed's 2", versions)
	}
}

func TestSettlePersistsPendingAuthorAfterDisconnect(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	alignLatestVersionWithUpdates(t, service, artifactID)
	actor := model.Actor{Kind: "user", ID: "alice"}
	connectionID := service.nextConnection.Add(1)
	service.addConnection(artifactID, connectionID, actor)

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	service.removeConnection(artifactID, connectionID)

	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if len(version.Authors) != 1 || version.Authors[0] != actor {
		t.Fatalf("settled version authors = %#v, want %v", version.Authors, actor)
	}
}

func TestSettleWritesDirtyVersionWithoutPendingAuthors(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))

	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if len(version.Authors) != 0 {
		t.Fatalf("settled version authors = %#v, want none", version.Authors)
	}
}

func TestConnectedActorIsPendingAfterEachDocumentUpdate(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	alignLatestVersionWithUpdates(t, service, artifactID)
	actor := model.Actor{Kind: "user", ID: "alice"}
	connectionID := service.nextConnection.Add(1)
	service.addConnection(artifactID, connectionID, actor)

	current := "before"
	for number, markdown := range []string{"after first update", "after second update"} {
		editLiveTree(t, service, artifactID, replaceRun(current, markdown))
		current = markdown
		version := waitForDocumentVersion(t, service.store, artifactID, number+2)
		if len(version.Authors) != 1 || version.Authors[0] != actor {
			t.Fatalf("version %d authors = %#v, want %v", number+2, version.Authors, actor)
		}
	}
}

// A browser edit's author is a connected peer, never the API caller who edited earlier. When a
// version consumes the room's pending authors before settlement (an anchored comment snapshots
// the document), the settlement's fallback must be that peer, or a human's block ask is
// attributed to whichever agent last wrote through the API.
func TestSettleAttributesBrowserWrittenAskBlockToTheConnectedPeer(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, agent, nil); err != nil {
		t.Fatalf("agent edit: %v", err)
	}
	snapshotAndCommitVersion(t, service, artifactID, agent)

	human := model.Actor{Kind: "user", ID: "alice"}
	connectionID := service.nextConnection.Add(1)
	service.addConnection(artifactID, connectionID, human)
	editLiveTree(t, service, artifactID, appendBlocks(t, ":::ask{#browser-ask urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"))
	snapshotAndCommitVersion(t, service, artifactID, human)

	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "browser-ask"); author != human {
		t.Fatalf("browser-written ask author = %#v, want %v", author, human)
	}
}

// The converse: a service mutation's block ask belongs to its API actor even while a human has
// the document open in a browser, and even after an anchored comment consumed the room's
// pending authors before settlement.
func TestSettleAttributesServiceWrittenAskBlockToTheAPIActorWhilePeerConnected(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	human := model.Actor{Kind: "user", ID: "alice"}
	connectionID := service.nextConnection.Add(1)
	service.addConnection(artifactID, connectionID, human)
	editLiveTree(t, service, artifactID, replaceRun("before", "human edit"))
	snapshotAndCommitVersion(t, service, artifactID, human)

	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
		Op: "insert", After: "end", Markdown: ":::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n",
	}}, agent, nil); err != nil {
		t.Fatalf("agent edit: %v", err)
	}
	snapshotAndCommitVersion(t, service, artifactID, human)

	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != agent {
		t.Fatalf("service-written ask author = %#v, want %v", author, agent)
	}
}

// A service edit's ask block belongs to that service actor even when a browser edits elsewhere
// before settlement. The service knows which write introduced the block; the browser's later
// content is not its author (LEGION-503).
func TestSettleAttributesAServiceWrittenAskBlockToItsWriterAfterBrowserEdits(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin agent edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{
		Op: "insert", After: "end", Markdown: ":::ask{#agent-after-browser urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n",
	}}, agent, nil); err != nil {
		t.Fatalf("agent writes an ask block: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit agent edit: %v", err)
	}
	editLiveTree(t, service, artifactID, appendBlocks(t, "Bob typed later.\n"))
	settleCurrentGeneration(t, service, artifactID)

	if author := blockAskAuthor(t, service, artifactID, "agent-after-browser"); author != agent {
		t.Fatalf("service-written ask author = %#v, want %v", author, agent)
	}
	if actor := blockAskOpenedActor(t, service, artifactID, "agent-after-browser"); actor != agent {
		t.Fatalf("ask.opened actor = %#v, want %v", actor, agent)
	}
	if !blockAskFollows(t, service, artifactID, "agent-after-browser", agent.ID) {
		t.Fatalf("service-written ask does not follow its author %q", agent.ID)
	}
}

// An upload's ask block belongs to its uploader even when a browser edits elsewhere before
// settlement. The upload is a service write that introduced the block (LEGION-503).
func TestSettleAttributesAnUploadedAskBlockToItsUploaderAfterBrowserEdits(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "before\n\n:::ask{#upload-after-browser urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n", alice); err != nil {
		t.Fatalf("upload the ask block: %v", err)
	}
	editLiveTree(t, service, artifactID, appendBlocks(t, "Bob typed later.\n"))
	settleCurrentGeneration(t, service, artifactID)

	if author := blockAskAuthor(t, service, artifactID, "upload-after-browser"); author != alice {
		t.Fatalf("uploaded ask author = %#v, want %v", author, alice)
	}
	if actor := blockAskOpenedActor(t, service, artifactID, "upload-after-browser"); actor != alice {
		t.Fatalf("ask.opened actor = %#v, want %v", actor, alice)
	}
}

// The ask.opened that settlement writes for a new question block names the document that holds the
// block (block_artifact), as the ask's own reads name it, so an open page refreshes the question map
// of that document alone rather than every map it shows (questionMapTargets in the web app's
// api/event-refresh.ts).
func TestSettlementsAskOpenedOfANewQuestionBlockNamesItsDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "before\n\n:::ask{#named-document urgency=\"med\" multiple=\"false\"}\nWhich transport?\n:::\n", alice); err != nil {
		t.Fatalf("write the question block: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)

	var named, slug, wantSlug string
	var primary, wantPrimary bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(e.payload->'block_artifact'->>'id', ''), coalesce(e.payload->'block_artifact'->>'slug', ''),
		       coalesce((e.payload->'block_artifact'->>'primary')::boolean, false), d.slug, d.is_primary
		from events e
		join asks a on e.payload->>'id' = a.id::text
		join artifacts d on d.id = a.block_artifact_id
		where e.type = 'ask.opened' and a.block_artifact_id = $1 and a.block_id = 'named-document'
	`, artifactID).Scan(&named, &slug, &primary, &wantSlug, &wantPrimary); err != nil {
		t.Fatalf("read the block ask's ask.opened: %v", err)
	}
	if named != artifactID || slug != wantSlug || primary != wantPrimary {
		t.Fatalf("ask.opened block_artifact = {id %q, slug %q, primary %v}, want {id %q, slug %q, primary %v}",
			named, slug, primary, artifactID, wantSlug, wantPrimary)
	}
}

// A settlement attributes the block ask it indexes to the room's latest editor, whose change its
// version credits, not to an author still pending from an earlier change: an author whose edits
// came to nothing - typed and undone - stays pending past the settlement that found nothing to
// version (LEGION-503), and sorts ahead of the ask's writer here.
func TestSettleAttributesAnAskBlockToItsLatestEditorOverAnEarlierPendingAuthor(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	typed := model.Actor{Kind: "user", ID: "bob"}
	connectionID := service.nextConnection.Add(1)
	service.addConnection(artifactID, connectionID, typed)
	editLiveTree(t, service, artifactID, replaceRun("before", "before, typed"))
	editLiveTree(t, service, artifactID, replaceRun("before, typed", "before"))
	settleCurrentGeneration(t, service, artifactID)
	service.removeConnection(artifactID, connectionID)

	writer := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
		Op: "insert", After: "end", Markdown: ":::ask{#carol-ask urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n",
	}}, writer, nil); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "carol-ask"); author != writer {
		t.Fatalf("ask author = %#v, want %v, who wrote it", author, writer)
	}
}

func snapshotAndCommitVersion(t *testing.T, service *Service, artifactID string, actor model.Actor) {
	t.Helper()
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	snapshotCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := service.SnapshotVersion(snapshotCtx, artifactID, actor); err != nil {
		t.Fatalf("snapshot version: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit snapshot transaction: %v", err)
	}
}

func settleCurrentGeneration(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
	settleNow(service, artifactID)
}

const appendStall = 16 * time.Second

func awaitRoomAppends(t *testing.T, service *Service, room, what string, wait func(context.Context, string) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waited := make(chan error, 1)
	go func() { waited <- wait(ctx, room) }()
	type progress struct {
		landed  uint64
		pending int
		durable int64
	}
	read := func() progress {
		pending, durable := roomAppendCounts(service, room)
		return progress{landed: service.appendFigures.batches.Load(), pending: pending, durable: durable}
	}
	last, movedAt := read(), time.Now()
	deadline, bounded := t.Deadline()
	check := time.NewTicker(100 * time.Millisecond)
	defer check.Stop()
	for {
		select {
		case err := <-waited:
			if err != nil {
				t.Fatalf("wait for live updates to %s: %v", what, err)
			}
			return
		case now := <-check.C:
			if current := read(); current != last {
				last, movedAt = current, now
			}
			var why string
			switch {
			case now.Sub(movedAt) >= appendStall:
				why = fmt.Sprintf("no append landed in the service for %s", appendStall)
			case bounded && deadline.Sub(now) < 30*time.Second:
				why = "the run's deadline is 30 s away"
			default:
				continue
			}
			cancel()
			<-waited
			t.Fatalf("wait for live updates to %s: %s, and the room counts %d updates its persistence has not taken and %d appends that have not landed",
				what, why, last.pending, last.durable)
		}
	}
}

func roomAppendCounts(service *Service, room string) (pending int, durable int64) {
	value, ok := service.rooms.Load(room)
	if !ok {
		return 0, 0
	}
	state := value.(*roomState)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.pendingUpdates, state.durableAppends.Load()
}

func settleNow(service *Service, artifactID string) {
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)
}

func appendBlocks(t *testing.T, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended blocks: %v", err)
	}
	pmdoc.EnsureBlockIDs(parsed)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

func blockAskAuthor(t *testing.T, service *Service, artifactID, blockID string) model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select author from asks where block_artifact_id = $1 and block_id = $2
	`, artifactID, blockID).Scan(&raw); err != nil {
		t.Fatalf("read block ask %q author: %v", blockID, err)
	}
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		t.Fatalf("decode block ask author: %v", err)
	}
	return author
}

func blockAskOpenedActor(t *testing.T, service *Service, artifactID, blockID string) model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select e.actor
		from events e
		join asks a on e.payload->>'id' = a.id::text
		where e.type = 'ask.opened' and a.block_artifact_id = $1 and a.block_id = $2
	`, artifactID, blockID).Scan(&raw); err != nil {
		t.Fatalf("read block ask %q opened actor: %v", blockID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode block ask %q opened actor: %v", blockID, err)
	}
	return actor
}

func blockAskFollows(t *testing.T, service *Service, artifactID, blockID, sessionID string) bool {
	t.Helper()
	var follows bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select exists(
			select 1
			from ask_followers f
			join asks a on a.id = f.ask_id
			where a.block_artifact_id = $1 and a.block_id = $2 and f.session_id = $3
		)
	`, artifactID, blockID, sessionID).Scan(&follows); err != nil {
		t.Fatalf("read block ask %q followers: %v", blockID, err)
	}
	return follows
}

func TestSupersededSettleGenerationDoesNotWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	state := service.room(artifactID)
	state.mu.Lock()
	stale := state.roomGeneration
	state.mu.Unlock()
	service.scheduleSettle(artifactID)
	state.mu.Lock()
	current := state.roomGeneration
	state.mu.Unlock()

	service.settleRoom(artifactID, stale)
	var versions int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count versions after stale settle: %v", err)
	}
	if versions != 1 {
		t.Fatalf("versions after stale settle = %d, want 1", versions)
	}
	service.settleRoom(artifactID, current)
	waitForDocumentVersion(t, service.store, artifactID, 2)
}

func TestSettleRetriesTransientVersionWriteFailure(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 10 * time.Millisecond
	seedServiceText(t, service, artifactID, "before")
	if _, err := service.store.Pool.Exec(context.Background(), `create sequence dispatch_test_settle_failure`); err != nil {
		t.Fatalf("create settlement failure sequence: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		create function dispatch_test_fail_first_settlement() returns trigger language plpgsql as $$
		begin
			if new.number = 2 and nextval('dispatch_test_settle_failure') = 1 then
				raise exception 'transient settlement write failure';
			end if;
			return new;
		end;
		$$
	`); err != nil {
		t.Fatalf("create settlement failure function: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		create trigger dispatch_test_fail_first_settlement
		before insert on artifact_versions for each row
		execute function dispatch_test_fail_first_settlement()
	`); err != nil {
		t.Fatalf("create settlement failure trigger: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = service.store.Pool.Exec(context.Background(), `drop trigger if exists dispatch_test_fail_first_settlement on artifact_versions`)
		_, _ = service.store.Pool.Exec(context.Background(), `drop function if exists dispatch_test_fail_first_settlement()`)
		_, _ = service.store.Pool.Exec(context.Background(), `drop sequence if exists dispatch_test_settle_failure`)
	})

	if _, err := joinedReplaceText(service, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("change document before transient settle failure: %v", err)
	}
	waitForDocumentVersion(t, service.store, artifactID, 2)
}

func TestSettleFailsRoomAfterPersistentVersionWriteFailure(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 10 * time.Millisecond
	seedServiceText(t, service, artifactID, "before")
	if _, err := service.store.Pool.Exec(context.Background(), `
		create function dispatch_test_fail_every_settlement() returns trigger language plpgsql as $$
		begin
			if new.number = 2 then
				raise exception 'persistent settlement write failure';
			end if;
			return new;
		end;
		$$
	`); err != nil {
		t.Fatalf("create persistent settlement failure function: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		create trigger dispatch_test_fail_every_settlement
		before insert on artifact_versions for each row
		execute function dispatch_test_fail_every_settlement()
	`); err != nil {
		t.Fatalf("create persistent settlement failure trigger: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = service.store.Pool.Exec(context.Background(), `drop trigger if exists dispatch_test_fail_every_settlement on artifact_versions`)
		_, _ = service.store.Pool.Exec(context.Background(), `drop function if exists dispatch_test_fail_every_settlement()`)
	})
	if _, err := joinedReplaceText(service, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("change document before persistent settlement failure: %v", err)
	}
	waitForRoomFailure(t, service, artifactID)
}

func TestShutdownDrainsPendingUpdateBeforeSettling(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	if _, err := namedVersion(t, service, artifactID, "checkpoint", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write named version before shutdown: %v", err)
	}
	ctx := testwait.Context(t)
	drainToGiveUp(t, service)
	if err := service.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown with pending document update: %v", err)
	}
	reloaded := New(Deps{Store: service.store, Events: events.NewBroker(), Settle: time.Hour})
	drainToGiveUp(t, reloaded)
	defer reloaded.Shutdown(context.Background())
	if got, err := reloaded.Text(context.Background(), artifactID); err != nil || got != "after\n" {
		t.Fatalf("text after shutdown = %q (%v), want after", got, err)
	}
}

func TestShutdownSkipsColdDocumentSettlement(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	ctx := testwait.Context(t)
	drainToGiveUp(t, service)
	if err := service.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown cold document: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.settle != nil {
		t.Fatal("shutdown cold document armed settlement")
	}
}

func TestShutdownStopsTimerForEvictedRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	service.scheduleSettle(artifactID)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict scheduled room: %v", err)
	}
	ctx := testwait.Context(t)
	drainToGiveUp(t, service)
	if err := service.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown after eviction: %v", err)
	}
}

func TestImmediateSettlementTimerUnregistersAfterFiring(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 0
	seedServiceText(t, service, artifactID, "before")

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForDocumentVersion(t, service.store, artifactID, 2)

	state := service.room(artifactID)
	state.mu.Lock()
	timer := state.settle
	state.mu.Unlock()
	if timer == nil {
		t.Fatal("immediate settlement did not schedule a timer")
	}
	testwait.Until(t, "the fired settlement timer to leave the service's register", func() (string, bool) {
		armed := service.isSettleTimerArmed(timer)
		return fmt.Sprintf("the timer is armed: %t", armed), !armed
	})
}

type shutdownCompactStore struct {
	VersionedStore
	closed               atomic.Bool
	compactions          atomic.Int32
	compactionAfterClose chan struct{}
}

func (s *shutdownCompactStore) compactRoom(ctx context.Context, room string, rule compactRule, wait bool) (compactResult, error) {
	if s.closed.Load() {
		select {
		case s.compactionAfterClose <- struct{}{}:
		default:
		}
	}
	s.compactions.Add(1)
	return s.VersionedStore.compactRoom(ctx, room, rule, wait)
}

// Shutdown closes its resident rooms, and each close compacts the document under the tail rule
// before the store closes: a document whose rows are all older than the tail is one row once
// Shutdown returns, and no compaction runs after.
func TestShutdownCompletesCompactionBeforeTestStoreCloses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	persistence := &shutdownCompactStore{
		VersionedStore:       NewPgVersioned(database),
		compactionAfterClose: make(chan struct{}, 1),
	}
	serviceClock := clocktest.New(time.Now())
	service := New(Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Settle: time.Hour, Clock: serviceClock})
	service.settle = 0
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })

	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForDocumentVersion(t, database, artifactID, 2)
	if rows := storedUpdateCount(t, database, artifactID); rows < 2 {
		t.Fatalf("stored updates before shutdown = %d, want the seed and the edit", rows)
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)

	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown document service: %v", err)
	}
	if persistence.compactions.Load() == 0 {
		t.Fatal("shutdown did not run document compaction")
	}
	if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
		t.Fatalf("stored updates after shutdown = %d, want the one row the close compacted them into", rows)
	}

	select {
	case <-service.compactions.done:
	default:
		t.Fatal("Shutdown returned before its compaction worker stopped")
	}
	service.timerMu.Lock()
	timers := len(service.timers)
	service.timerMu.Unlock()
	if timers != 0 {
		t.Fatalf("Shutdown left %d settlement timer(s) registered", timers)
	}
	persistence.closed.Store(true)
	if armed := serviceClock.Armed(); len(armed) > 0 {
		serviceClock.Set(armed[len(armed)-1])
	}
	select {
	case <-persistence.compactionAfterClose:
		t.Fatal("document compaction ran after the test store closed")
	default:
	}
	database.Pool.Close()
}

func TestShutdownBoundsAdvisoryLockedAppendAndPreservesUpdate(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	locker, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin append lock transaction: %v", err)
	}
	defer locker.Rollback(context.Background())
	if _, err := locker.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("lock document append: %v", err)
	}
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	if !service.hasDurableAppend(artifactID) {
		t.Fatal("durable append finished while its advisory lock was held")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	if err := service.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown while append lock held = %v, want deadline exceeded", err)
	}
	if err := locker.Commit(context.Background()); err != nil {
		t.Fatalf("release append lock: %v", err)
	}
	waitForPersistedUpdates(t, service, artifactID, 2)
	reloaded := New(Deps{Store: service.store, Events: events.NewBroker(), Settle: time.Hour})
	drainToGiveUp(t, reloaded)
	defer reloaded.Shutdown(context.Background())
	if got, err := reloaded.Text(context.Background(), artifactID); err != nil || got != "after\n" {
		t.Fatalf("text after delayed shutdown = %q (%v), want after", got, err)
	}
}
func TestAdversarialSettlementDoesNotMissAppendAfterClassConsume(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	entered := make(chan struct{})
	release := make(chan struct{})
	persistence := &blockingFirstAppendStore{
		VersionedStore: NewPgVersioned(database),
		entered:        entered,
		release:        release,
	}
	service := New(Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		if persistence.released.CompareAndSwap(false, true) {
			close(release)
		}
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	<-entered
	state := service.room(artifactID)
	state.mu.Lock()
	if state.settle == nil || !service.stopSettleTimer(state.settle) {
		state.mu.Unlock()
		t.Fatal("stop armed settlement")
	}
	generation := state.roomGeneration
	service.settle = 10 * time.Millisecond
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)
	if persistence.released.CompareAndSwap(false, true) {
		close(release)
	}
	waitForDocumentVersion(t, database, artifactID, 2)
	assertTableCellPipeVersionAndEventCounts(t, database, artifactID, 2, 1)
}

func TestShutdownContextDoesNotWaitForBlockedSettlement(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 5 * time.Millisecond
	seedServiceText(t, service, artifactID, "before")

	blocker, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin blocker transaction: %v", err)
	}
	defer blocker.Rollback(context.Background())
	if _, _, err := lockArtifactOwner(context.Background(), blocker, artifactID); err != nil {
		t.Fatalf("lock document issue: %v", err)
	}
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForDatabaseLock(t, service.store)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- service.Shutdown(ctx) }()
	if err := testwait.Receive(t, "Shutdown to answer at its own 50 ms deadline", result); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v, want deadline exceeded", err)
	}
}

// A deploy stops the server on a fixed budget, and a large document's settlement can take longer
// than it: a 1 MiB `a_b*` document's took 4.5 s at load 90, and a shutdown running it took 8.4 s
// against its 5 s budget. Shutdown abandoned the settlement its budget cut short, and the
// settlement lived only in memory, so the restarted server armed none: the document's ask blocks
// stayed out of the open asks, and an edit's version unwritten, until someone edited it again. The
// settlement a shutdown leaves runs on the document's next load instead, and Shutdown names it.
func TestShutdownThatCutsASettlementShortLeavesItToTheNextLoad(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID,
		":::ask{#ask-block urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport?\n:::\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load live document: %v", err)
	}
	service.shutdownDrain = clock.DeadlineAt(testwait.GiveUpAt(t))
	budget := clocktest.New(time.Now())
	ctx, cancel := budget.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	service.afterSettleLock = func(string) {
		enteredOnce.Do(func() {
			close(entered)
			budget.Advance(300 * time.Millisecond)
		})
		<-release
	}
	err := service.Shutdown(ctx)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown past its budget = %v, want deadline exceeded", err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("shutdown never ran the document's settlement")
	}
	if asks := indexedAsks(t, service, artifactID); asks != 0 {
		t.Fatalf("the settlement shutdown cut short indexed %d asks", asks)
	}

	// The restarted server's drain at its shutdown ends at the test's give-up too, as
	// newTestServiceOnTo's does: this row reads nothing of that drain's budget.
	restarted := New(Deps{
		Store: service.store, Events: events.NewBroker(), Settle: 10 * time.Millisecond,
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	testcleanup.Add(t, func() {
		if err := restarted.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown restarted document service: %v", err)
		}
	})
	if err := restarted.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document on the restarted server: %v", err)
	}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the restarted server to run the settlement the shutdown left and index its ask block", func() (readOrError[int], bool) {
		asks, err := readIndexedAsks(reading, restarted, artifactID)
		return readOrError[int]{Read: asks, Err: err}, err == nil && asks > 0
	})
	if !strings.Contains(err.Error(), artifactID) {
		t.Fatalf("shutdown error %q does not name the document whose settlement it left", err)
	}
}

// A document left owing a settlement settles without anyone opening it. On a rolling deploy the
// old server stops after the new one has started, so the new server's resumption, not a room
// load, is what reaches the settlement the old one's shutdown cut short. A row younger than the
// resumption's age belongs to a settlement its writer is about to run, and is left to it.
func TestResumptionSettlesAnOwedDocumentNobodyOpens(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID,
		":::ask{#ask-block urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport?\n:::\n")
	if err := service.resumeOwedSettlements(context.Background(), time.Hour); err != nil {
		t.Fatalf("resume settlements owed for an hour: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if asks := indexedAsks(t, service, artifactID); asks != 0 {
		t.Fatalf("the resumption settled a document owing one for less than its age: %d asks indexed", asks)
	}
	if err := service.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume every owed settlement: %v", err)
	}
	deadline := time.Now().Add(recoveryBound)
	for indexedAsks(t, service, artifactID) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the resumption never settled the owed document: its ask block is unindexed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestIssueReopenRestoresLiveWrites(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	if got := service.events.SubscriberCount(); got != 0 {
		t.Fatalf("document service registered %d event subscriptions, want none", got)
	}
	seedServiceText(t, service, artifactID, "before")
	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")
	if _, err := joinedReplaceText(service, artifactID, "closed", model.Actor{Kind: "user", ID: "alice"}); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("write to closed issue = %v, want ErrIssueClosed", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = null where key = 'DOC-1'`); err != nil {
		t.Fatalf("reopen document issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")
	service.events.Publish(model.Event{IssueKey: new("DOC-1"), Type: "issue.closed"})
	if got := service.events.SubscriberCount(); got != 0 {
		t.Fatalf("stale issue.closed event gained %d subscriptions, want none", got)
	}
	if _, err := joinedReplaceText(service, artifactID, "reopened", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write to reopened issue: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "reopened\n")
}

func TestCancelledTextLoadDoesNotQuarantineRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store:       database,
		Persistence: failingVersionedStore{VersionedStore: NewPgVersioned(database), respectContext: true},
		Events:      events.NewBroker(),
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Text(ctx, artifactID); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled text load = %v, want context.Canceled", err)
	}
	if _, err := service.Text(context.Background(), artifactID); err != nil {
		t.Fatalf("text after cancelled load = %v, want room to remain available", err)
	}
}

func TestSettleCapturesAuthorsAtSnapshotTime(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	first := model.Actor{Kind: "user", ID: "alice"}
	second := model.Actor{Kind: "user", ID: "bob"}
	if _, err := joinedReplaceText(service, artifactID, "after", first); err != nil {
		t.Fatalf("replace document text: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	blocker, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin blocker transaction: %v", err)
	}
	if _, _, err := lockArtifactOwner(context.Background(), blocker, artifactID); err != nil {
		t.Fatalf("lock document issue: %v", err)
	}
	settled := make(chan struct{})
	go func() {
		service.settleRoom(artifactID, generation)
		close(settled)
	}()
	waitForDatabaseLock(t, service.store)
	service.recordActor(t, artifactID, second)
	if err := blocker.Commit(context.Background()); err != nil {
		t.Fatalf("release document lock: %v", err)
	}
	testwait.Receive(t, "the settlement the released lock let through to end", settled)
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if len(version.Authors) != 2 || version.Authors[0] != first || version.Authors[1] != second {
		t.Fatalf("settled version authors = %#v, want %v and %v", version.Authors, first, second)
	}
}

func waitForDatabaseLock(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "a transaction of the test's database to wait on a lock", func() (string, bool) {
		return databaseLockWaiters(t, database)
	})
}

func databaseLockWaiters(t *testing.T, database *store.Store) (string, bool) {
	t.Helper()
	waiting, err := storetest.CountLockWaits(context.Background(), database, "%")
	if err != nil {
		t.Fatalf("inspect database locks: %v", err)
	}
	return fmt.Sprintf("%d transactions wait on a lock", waiting), waiting > 0
}

type failingOnceVersionedStore struct {
	VersionedStore
	loads atomic.Int32
}

func (s *failingOnceVersionedStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if s.loads.Add(1) == 1 {
		return persistence.LoadResult{}, errors.New("transient load failure")
	}
	return s.VersionedStore.Load(ctx, room)
}

func (s *failingOnceVersionedStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if s.loads.Add(1) == 1 {
		return LoadedDocument{}, errors.New("transient load failure")
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

type failingVersionedStore struct {
	VersionedStore
	loadErr        error
	loadUpdate     []byte
	appendErr      error
	respectContext bool
}

func (s failingVersionedStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if s.respectContext && ctx.Err() != nil {
		return persistence.LoadResult{}, ctx.Err()
	}
	if s.loadErr != nil {
		return persistence.LoadResult{}, s.loadErr
	}
	if s.loadUpdate != nil {
		return persistence.LoadResult{Update: s.loadUpdate, Version: 1}, nil
	}
	return s.VersionedStore.Load(ctx, room)
}

func (s failingVersionedStore) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	if s.respectContext && ctx.Err() != nil {
		return DocumentStamp{}, ctx.Err()
	}
	if s.loadErr != nil {
		return DocumentStamp{}, s.loadErr
	}
	if s.loadUpdate != nil {
		return DocumentStamp{Version: 1}, nil
	}
	return s.VersionedStore.DocumentStamp(ctx, room)
}

// DocumentStamps answers every room as DocumentStamp answers it: the same injected failure or
// stand-in stamp, else the store's own batch.
func (s failingVersionedStore) DocumentStamps(ctx context.Context, rooms []string) ([]DocumentStamp, error) {
	if len(rooms) == 0 {
		return nil, nil
	}
	if s.respectContext && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	if s.loadUpdate != nil {
		stamps := make([]DocumentStamp, len(rooms))
		for index := range stamps {
			stamps[index] = DocumentStamp{Version: 1}
		}
		return stamps, nil
	}
	return s.VersionedStore.DocumentStamps(ctx, rooms)
}

func (s failingVersionedStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if s.respectContext && ctx.Err() != nil {
		return LoadedDocument{}, ctx.Err()
	}
	if s.loadErr != nil {
		return LoadedDocument{}, s.loadErr
	}
	if s.loadUpdate != nil {
		doc := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(doc, s.loadUpdate, nil); err != nil {
			return LoadedDocument{}, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
		}
		return LoadedDocument{Doc: doc, Stamp: DocumentStamp{Version: 1}}, nil
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s failingVersionedStore) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	if s.appendErr != nil {
		return 0, s.appendErr
	}
	return s.VersionedStore.AppendUpdate(ctx, room, update)
}

func (s failingVersionedStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	if s.appendErr != nil {
		return 0, s.appendErr
	}
	return s.VersionedStore.AppendUpdatesWithCredit(ctx, room, updates)
}

func (s failingVersionedStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	if s.appendErr != nil {
		return 0, s.appendErr
	}
	return s.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

type failingBackfillVersionedStore struct {
	VersionedStore
	err error
}

func (s failingBackfillVersionedStore) AppendUpdateTx(_ context.Context, _ pgx.Tx, _ string, _ []byte, _ bool) (persistence.Version, error) {
	return 0, s.err
}

type captureAppendUpdateTxStore struct {
	VersionedStore
	captured chan<- []byte
}

func (s captureAppendUpdateTxStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	s.captured <- append([]byte(nil), update...)
	return s.VersionedStore.AppendUpdateTx(ctx, tx, room, update, contentChanged)
}

type blockingFirstAppendStore struct {
	VersionedStore
	entered  chan<- struct{}
	release  <-chan struct{}
	blocked  atomic.Bool
	released atomic.Bool
}

func (s *blockingFirstAppendStore) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	if s.blocked.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}
	return s.VersionedStore.AppendUpdate(ctx, room, update)
}

func (s *blockingFirstAppendStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	if s.blocked.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}
	return s.VersionedStore.AppendUpdatesWithCredit(ctx, room, updates)
}

func (s *blockingFirstAppendStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	if s.blocked.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}
	return s.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *Service) room(name string) *roomState {
	state := s.lockState(name)
	state.mu.Unlock()
	return state
}

func (s *Service) recordActor(t *testing.T, room string, actor model.Actor) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin recording %s: %v", actor.ID, err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		t.Fatalf("lock the document to record %s: %v", actor.ID, err)
	}
	if err := upsertPendingAuthors(ctx, tx, room, pendingAuthorsAt(map[string]model.Actor{actorKey(actor): actor}, 0)); err != nil {
		t.Fatalf("record %s as a pending author: %v", actor.ID, err)
	}
	var owed owedUpdates
	owed.credit(&actor, actor.Kind == "user")
	statement, err := updateOwedStatement(room, owed)
	if err != nil {
		t.Fatalf("the statement recording %s's edit as owed: %v", actor.ID, err)
	}
	if err := statement.exec(ctx, tx); err != nil {
		t.Fatalf("record the document as owing a settlement from %s's edit: %v", actor.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s's recorded edit: %v", actor.ID, err)
	}
	state := s.lockState(room)
	state.creditSeq.Add(1)
	state.lastActor = new(actor)
	state.unsettled = true
	s.unlockState(room, state)
}

func seedServiceText(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin seed text: %v", err)
	}
	defer tx.Rollback(context.Background())
	seedCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := service.SeedText(seedCtx, artifactID, markdown, model.Actor{Kind: "user", ID: "seed"}); err != nil {
		t.Fatalf("seed service text: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit seed text: %v", err)
	}
}

func joinedWrite(service *Service, write func(ctx context.Context) error) error {
	ctx := context.Background()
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

func replacementPrecondition(ctx context.Context, service *Service, artifactID string) (*model.EditPrecondition, error) {
	token, err := documentTokenForReplacement(ctx, service, artifactID)
	if errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrDocSchema) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &model.EditPrecondition{Document: token}, nil
}

func documentTokenForReplacement(ctx context.Context, service *Service, artifactID string) (string, error) {
	if _, joined := txFromContext(ctx); !joined && service.srv.GetDoc(artifactID) == nil {
		tree, err := service.storedTree(ctx, artifactID)
		if err != nil {
			return "", err
		}
		return nodeToken(tree)
	}
	return service.currentToken(ctx, artifactID)
}

func liveDocumentToken(t *testing.T, service *Service, artifactID string) *model.EditPrecondition {
	t.Helper()
	precondition, err := replacementPrecondition(context.Background(), service, artifactID)
	if err != nil {
		t.Fatalf("read the document's token: %v", err)
	}
	return precondition
}

func joinedDocumentToken(t *testing.T, ctx context.Context, service *Service, artifactID string) *model.EditPrecondition {
	t.Helper()
	precondition, err := replacementPrecondition(ctx, service, artifactID)
	if err != nil {
		t.Fatalf("read the document's token on the write's context: %v", err)
	}
	return precondition
}

func joinedReplaceText(service *Service, artifactID, markdown string, actor model.Actor) (string, error) {
	precondition, err := replacementPrecondition(context.Background(), service, artifactID)
	if err != nil {
		return "", err
	}
	return joinedReplaceTextNaming(service, artifactID, markdown, actor, precondition)
}

func joinedReplaceTextNaming(service *Service, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (string, error) {
	var stored Stored
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		stored, err = service.ReplaceText(ctx, artifactID, markdown, actor, precondition)
		return err
	})
	return stored.Markdown, err
}

func ownTextUpload(opening string) (act func(*testing.T, *Service, string) error, want func(before string) string) {
	act = func(t *testing.T, service *Service, artifactID string) error {
		current, err := service.Text(context.Background(), artifactID)
		if err != nil {
			return err
		}
		installCounterIDs(t, "minted")
		_, err = joinedReplaceText(service, artifactID, current+"\nAn added line.\n", model.Actor{Kind: "user", ID: "alice"})
		return err
	}
	want = func(before string) string {
		copied := strings.LastIndex(before, opening)
		return before[:copied] + "{#minted-1 " + before[copied+len(opening):] + "\nAn added line.\n"
	}
	return act, want
}

func joinedApplyOps(service *Service, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	var outcome EditOutcome
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		outcome, err = service.ApplyOps(ctx, artifactID, ops, actor, precondition)
		return err
	})
	return outcome, err
}

func joinedMarkQuote(service *Service, artifactID string, mark MarkSpec, quote string, occurrence *int) (Anchored, error) {
	var anchored Anchored
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		anchored, err = service.MarkQuote(ctx, artifactID, mark, quote, occurrence)
		return err
	})
	return anchored, err
}

func joinedProjectMark(service *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	return joinedWrite(service, func(ctx context.Context) error {
		return service.ProjectMark(ctx, artifactID, markID, record, actor)
	})
}

func joinedAcceptSuggestion(service *Service, artifactID, id, replaceWith string, actor model.Actor) error {
	return joinedWrite(service, func(ctx context.Context) error {
		return service.AcceptSuggestion(ctx, artifactID, id, replaceWith, actor)
	})
}

func joinedRejectSuggestion(service *Service, artifactID, id string, actor model.Actor) error {
	return joinedWrite(service, func(ctx context.Context) error {
		return service.RejectSuggestion(ctx, artifactID, id, actor)
	})
}

func namedVersion(t *testing.T, service *Service, artifactID, summary string, actor model.Actor) (VersionResult, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin named version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	result, err := service.NamedVersion(joined, artifactID, summary, actor)
	if err != nil {
		return VersionResult{}, err
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit named version: %v", err)
	}
	return result, nil
}

func alignLatestVersionWithUpdates(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions
		set doc_update_version = coalesce((select max(version) from doc_updates where artifact_id = $1), 0)
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID); err != nil {
		t.Fatalf("align seeded document update with version: %v", err)
	}
}

func seedUnidentifiedProofDocument(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse unidentified document: %v", err)
	}
	removeBlockIDs(tree)
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			t.Errorf("write unidentified document: %v", err)
		}
	})
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin unidentified document: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := NewPgVersioned(database).AppendUpdateTx(context.Background(), tx, artifactID, crdt.EncodeStateAsUpdateV1(doc, nil), true); err != nil {
		t.Fatalf("append unidentified document: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit unidentified document: %v", err)
	}
}

func removeBlockIDs(node *pmdoc.Node) {
	node.Attrs.BlockID = pmdoc.Attr[string]{}
	for _, child := range node.Children {
		removeBlockIDs(child)
	}
}

func persistedProofTree(t *testing.T, database *store.Store, artifactID string) *pmdoc.Node {
	t.Helper()
	tree, err := readPersistedProofTree(t, context.Background(), database, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// storedHistoryRefused reports whether err refuses a document's stored history itself, which no
// read can retry past: a history ygo will not merge (ErrDocumentUnloadable) or decode
// (crdt.ErrInvalidUpdate), or one past the item cap (ErrDocumentTooLarge), where no fault of the
// service (ErrServiceUnavailable) is named beside it.
func storedHistoryRefused(err error) bool {
	refused := errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, crdt.ErrInvalidUpdate) || errors.Is(err, ErrDocumentTooLarge)
	return refused && !errors.Is(err, ErrServiceUnavailable)
}

// readPersistedProofTree is persistedProofTree for a reading inside a wait: it reads under ctx and
// returns a load that failed, which the wait prints at its give-up. A stored history the load
// refuses (storedHistoryRefused), a stored document that does not decode and one that does not
// read as a tree are no read that failed but the state the wait judges, and fail t at once.
func readPersistedProofTree(t *testing.T, ctx context.Context, database *store.Store, artifactID string) (*pmdoc.Node, error) {
	t.Helper()
	loaded, err := NewPgVersioned(database).Load(ctx, artifactID)
	if storedHistoryRefused(err) {
		t.Fatalf("load persisted document: %v", err)
	}
	if err != nil {
		return nil, fmt.Errorf("load persisted document: %w", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode persisted document: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read persisted document: %v", err)
	}
	return tree, nil
}

func waitForPersistedProofText(t *testing.T, database *store.Store, artifactID, want string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the stored document to read %q", want), func() (string, bool) {
		tree, err := readPersistedProofTree(t, reading, database, artifactID)
		if err != nil {
			return err.Error(), false
		}
		markdown, err := renderTree(tree)
		return fmt.Sprintf("%q (%v)", markdown, err), err == nil && markdown == want
	})
}

func editLiveTree(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			t.Fatalf("read live tree: %v", err)
		}
		want := edit(tree)
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, fragment, want); err != nil {
				t.Errorf("update live tree: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatalf("apply browser edit: %v", err)
	}
}

func browserReplaceText(t *testing.T, service *Service, artifactID, markdown string, actor model.Actor) {
	t.Helper()
	written, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the browser's document: %v", err)
	}
	connection := service.nextConnection.Add(1)
	service.addConnection(artifactID, connection, actor)
	defer service.removeConnection(artifactID, connection)
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return written })
}

func liveTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	tree, err := readLiveTree(t, context.Background(), service, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func readLiveTree(t *testing.T, ctx context.Context, service *Service, artifactID string) (*pmdoc.Node, error) {
	t.Helper()
	var tree *pmdoc.Node
	var readErr error
	err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		tree, readErr = service.liveTree(doc)
	})
	if storedHistoryRefused(err) {
		t.Fatalf("read live document: %v", err)
	}
	if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		return nil, fmt.Errorf("read live document: %w", err)
	}
	if readErr != nil {
		t.Fatalf("read live tree: %v", readErr)
	}
	return tree, nil
}

func replaceRun(find, with string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		var visit func(*pmdoc.Node) bool
		visit = func(node *pmdoc.Node) bool {
			if node.Type == "text" && strings.Contains(node.Text, find) {
				node.Text = strings.Replace(node.Text, find, with, 1)
				return true
			}
			for _, child := range node.Children {
				if visit(child) {
					return true
				}
			}
			return false
		}
		visit(tree)
		return tree
	}
}

func deleteRun(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		var visit func(*pmdoc.Node) bool
		visit = func(node *pmdoc.Node) bool {
			for index, child := range node.Children {
				if child.Type == "text" && child.Text == text {
					node.Children = append(node.Children[:index], node.Children[index+1:]...)
					return true
				}
				if visit(child) {
					return true
				}
			}
			return false
		}
		visit(tree)
		return tree
	}
}

func waitForRoomFailure(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	testwait.Until(t, "the document's room to fail, or its failed room's eviction to finish", func() (string, bool) {
		if service.roomFailure(artifactID) != nil {
			return "failed", true
		}
		_, resident := service.rooms.Load(artifactID)
		live := service.srv.GetDoc(artifactID) != nil
		return fmt.Sprintf("not failed, resident %t, live document %t", resident, live), !resident && !live
	})
}

func waitForNoLiveDocument(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	testwait.Until(t, "the document's room to close", func() (string, bool) {
		live := service.srv.GetDoc(artifactID) != nil
		return fmt.Sprintf("live document %t", live), !live
	})
}

func waitForDocumentText(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the document to read %q", want), func() (string, bool) {
		got, err := service.Text(context.Background(), artifactID)
		return fmt.Sprintf("%q (%v)", got, err), err == nil && got == want
	})
}

func waitForAgentText(t *testing.T, service *Service, artifactID, markdown, asks string) {
	t.Helper()
	read := func() (string, error) {
		text, err := service.TextWithAsks(context.Background(), artifactID, false)
		return text.Markdown + "\nasks:\n" + askLines(text.Asks), err
	}
	want := markdown + "\nasks:\n" + asks
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got, err := read(); err == nil && got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	got, err := read()
	t.Fatalf("document text with its asks = %q (%v), want %q", got, err, want)
}

func waitForDocumentVersion(t *testing.T, database *store.Store, artifactID string, number int) model.Version {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var settled model.Version
	testwait.Until(t, fmt.Sprintf("version %d of the document to settle", number), func() (string, bool) {
		version, ok, err := loadDocumentVersion(t, reading, database, artifactID, number)
		if err != nil {
			return fmt.Sprintf("load document version: %v", err), false
		}
		if ok {
			settled = version
			return fmt.Sprintf("version %d", version.Number), true
		}
		var newest int
		if err := database.Pool.QueryRow(reading,
			`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, artifactID).Scan(&newest); err != nil {
			return fmt.Sprintf("no version %d; read the document's newest version: %v", number, err), false
		}
		return fmt.Sprintf("no version %d; the newest the document holds is version %d", number, newest), false
	})
	return settled
}

// loadDocumentVersion is the document's version number, and false while the document has none.
// It returns a read that failed; authors that do not decode are the state the caller's wait
// judges, and fail t at once.
func loadDocumentVersion(t *testing.T, ctx context.Context, database *store.Store, artifactID string, number int) (model.Version, bool, error) {
	t.Helper()
	var version model.Version
	var authors []byte
	err := database.Pool.QueryRow(ctx, `
		select number, named, summary, authors, created_at
		from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&version.Number, &version.Named, &version.Summary, &authors, &version.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Version{}, false, nil
	}
	if err != nil {
		return model.Version{}, false, err
	}
	if err := json.Unmarshal(authors, &version.Authors); err != nil {
		t.Fatalf("decode the authors of version %d: %v", number, err)
	}
	return version, true, nil
}

func TestTreeOfRefusesAnUnloadedDocument(t *testing.T) {
	t.Parallel()
	if _, err := treeOf(nil); !errors.Is(err, errDocUnloaded) {
		t.Fatalf("treeOf(nil) error = %v, want errDocUnloaded", err)
	}
}

// The settlement an eviction cut short is owed, and the next write's load of the room arms it
// (onLoadDocument), the settle delay out: it can run before that write commits, which load made
// happen at random (INFRA-3149). Here the write's commit is held until the owed settlement has
// versioned the document. No edit is lost, and the versions come in that order: the owed
// settlement's version holds the evicted room's edit, "after", and the next version, the write's
// own settlement's, holds the write, "later".
func TestAnEvictionsOwedSettlementBeforeTheNextWritesCommitLosesNoEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := evictMidSettle(t)
	var owed int
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		testwait.Until(t, `the owed settlement's version to read "after\n"`, func() (string, bool) {
			markdown := latestVersionMarkdown(t, service, artifactID)
			return markdown, markdown == "after\n"
		})
		owed = latestVersionNumber(t, service, artifactID)
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			t.Fatalf("read live tree: %v", err)
		}
		want := replaceRun("after", "later")(tree)
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, fragment, want); err != nil {
				t.Errorf("update live tree: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatalf("apply the write after the owed settlement: %v", err)
	}
	testwait.Until(t, `the document's latest version to read "later\n"`, func() (string, bool) {
		markdown := latestVersionMarkdown(t, service, artifactID)
		return markdown, markdown == "later\n"
	})
	if latest := latestVersionNumber(t, service, artifactID); latest != owed+1 {
		t.Errorf("the write's version is version %d, want %d, the one after the owed settlement's version %d", latest, owed+1, owed)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "later\n" {
		t.Errorf("the document reads %q (%v), want the write, %q", text, err, "later\n")
	}
}

func evictMidSettle(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	var evicted atomic.Int32
	reached := make(chan struct{})
	service.afterSettleWarm = func(room string) {
		if room != artifactID || !evicted.CompareAndSwap(0, 1) {
			return
		}
		if err := service.Evict(ctx, room); err != nil {
			t.Errorf("evict mid-settle: %v", err)
		}
		close(reached)
	}
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	testwait.Receive(t, "the settlement to reach the hook", reached)
	waitForNoLiveDocument(t, service, artifactID)
	if got, err := service.Text(ctx, artifactID); err != nil || got != "after\n" {
		t.Fatalf("text after mid-settle eviction = %q (%v), want the persisted live text", got, err)
	}
	return service, artifactID
}

// A settlement whose room a close retires between its warm-up and its read of the room, a close
// that moves no room generation - ygo's idle sweep, the close of the room at its issue's reopen, a
// repeated close of a record that already reads closed; the test closes the room through ygo
// (CloseRoom), which moves none - has no room to settle from, and no load of the document follows
// to arm its settlement again: the timer that ran it was its only arming. It stops short
// (errRoomReplaced), and its retry warms the room again and settles the document. An eviction
// moves the generation, so its settlement is not retried and the document is left to the reload
// (TestAnEvictionsOwedSettlementBeforeTheNextWritesCommitLosesNoEdit).
func TestASettlementWhoseRoomACloseRetiredBeforeItsReadIsArmedAgain(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForLandedAppends(t, service, artifactID)
	var closed atomic.Bool
	service.afterSettleWarm = func(room string) {
		if room != artifactID || !closed.CompareAndSwap(false, true) {
			return
		}
		if err := service.srv.CloseRoom(room, true); err != nil {
			t.Errorf("close the room between the settlement's warm-up and its read: %v", err)
		}
	}
	service.settle = 20 * time.Millisecond
	service.scheduleSettle(artifactID)
	waitFor(t, roomWait(t), "the document whose room closed under its settlement to settle", func() bool {
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		return err == nil && !owed
	})
	if !closed.Load() {
		t.Fatal("no settlement reached the window between its warm-up and its read of the room")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != versions+1 {
		t.Fatalf("latest version = %d, want %d: the retried settlement wrote no version", latest, versions+1)
	}
	requireLatestVersionMarkdown(t, service, artifactID, "after\n")
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the document's room failed: %v", err)
	}
}

// A read that loads its room and then reads it takes what it reads from the room it holds: a
// version's capture (POST /versions, captureLiveTextAndAuthors) and a mark's verification
// (VerifyMark) read inside the Apply that holds the room, so an eviction once the room is warm
// - the last peer leaving, a settlement's forced eviction - does not leave them a room that is no
// longer there, which they answered `warm live document did not retain room`, a 500.
func TestAWarmedReadSurvivesItsRoomsEviction(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name string
		read func(t *testing.T, service *Service, artifactID string)
	}{
		{"a version's capture", func(t *testing.T, service *Service, artifactID string) {
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			result, err := service.NamedVersion(joined, artifactID, "named", alice)
			if err != nil {
				t.Fatalf("name a version of a room evicted once warm: %v", err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the named version: %v", err)
			}
			var markdown string
			if err := service.store.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, result.Version.Number).Scan(&markdown); err != nil {
				t.Fatal(err)
			}
			if markdown != "The quick brown fox\n" {
				t.Fatalf("named version markdown = %q, want the document's text", markdown)
			}
		}},
		{"a mark's verification", func(t *testing.T, service *Service, artifactID string) {
			anchored, err := service.VerifyMark(context.Background(), artifactID, MarkComment, "b1")
			if err != nil || anchored.Quote != "brown" {
				t.Fatalf("verify a mark in a room evicted once warm = %q, %v, want brown", anchored.Quote, err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox")
			browserMark(t, service, artifactID, "proofComment", "b1", "brown")
			var evicted atomic.Int32
			service.afterReadWarm = func(room string) {
				if room != artifactID || !evicted.CompareAndSwap(0, 1) {
					return
				}
				if err := service.Evict(context.Background(), room); err != nil {
					t.Errorf("evict the warm room: %v", err)
				}
			}
			test.read(t, service, artifactID)
			if evicted.Load() == 0 {
				t.Fatal("the read never reached the hook")
			}
		})
	}
}

func TestEditedLegacyTableCellPipeDocumentSettlesOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "| header |\n| :--- |\n| `one\\|two` |\n")
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	const edited = "| header |\n| :--- |\n| `one\\|three` |\n"
	if got, err := joinedReplaceText(service, artifactID, edited, model.Actor{Kind: "user", ID: "alice"}); err != nil || got != edited {
		t.Fatalf("edit legacy document = %q (%v), want %q", got, err, edited)
	}
	waitForPersistedProofText(t, service.store, artifactID, edited)

	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 2, 1)
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != edited {
		t.Fatalf("settled edited text = %q (%v), want %q", got, err, edited)
	}

	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 2, 1)
}

func TestDurableContentEditSurvivesEvictionThenSettles(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if got, err := joinedReplaceText(service, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}); err != nil || got != "after\n" {
		t.Fatalf("replace text = %q (%v), want after", got, err)
	}
	waitForPersistedProofText(t, service.store, artifactID, "after\n")
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict edited document: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "after\n" {
		t.Fatalf("reloaded text = %q (%v), want after", got, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 2, 1)
}

func TestOpeningLegacyTableCellPipeDocumentDoesNotSettle(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "| header |\n| :--- |\n| `one\\|two` |\n")
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "| header |\n| :--- |\n| `one\\|two` |\n" {
		t.Fatalf("open legacy document = %q (%v)", got, err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.settle != nil {
		t.Fatal("opening legacy document scheduled settlement")
	}
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
}

func TestProjectMarkSettlesLegacyTableWithoutCanonicalizing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "| header |\n| :--- |\n| `one\\|two` |\n")
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	alignLatestVersionWithUpdates(t, service, artifactID)
	if err := joinedProjectMark(service, artifactID, "mark-1", MarkRecord{
		Kind: "comment", By: "alice", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
	}, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("project mark: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
}

func TestQuoteMarkSettlesLegacyTableWithoutCanonicalizing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.unrecordedMarkTTL = 10 * time.Millisecond
	seedServiceText(t, service, artifactID, "| header |\n| :--- |\n| `one\\|two` |\n")
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	alignLatestVersionWithUpdates(t, service, artifactID)
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: "mark-1", By: model.Actor{Kind: "user", ID: "alice"},
	}, "one|two", nil); err != nil {
		t.Fatalf("mark quote: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	testwait.Until(t, "the settlement after the mark's TTL to sweep the quote mark", func() (string, bool) {
		_, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "mark-1")
		return fmt.Sprintf("the live document holds the mark: %t", found), !found
	})
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
}
func assertTableCellPipeVersionAndEventCounts(t *testing.T, database *store.Store, artifactID string, wantVersions, wantEvents int) {
	t.Helper()
	var versions, events int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count document versions: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1
	`, artifactID).Scan(&events); err != nil {
		t.Fatalf("count document version events: %v", err)
	}
	if versions != wantVersions || events != wantEvents {
		t.Fatalf("document counts = versions:%d events:%d, want versions:%d events:%d", versions, events, wantVersions, wantEvents)
	}
}

// Quiesce is what lets the browser-test harness truncate its database between scenarios: it
// leaves the server with no live document and no settlement of its own to run. It has to flush
// each room before it closes it, or an edit that had only reached the room would be lost, and
// it has to leave the service able to load the document again afterwards. The record of a room it
// closes goes with the settlement it cancels, unless a browser that joined while it ran still
// holds it (evictRoom).
func TestQuiesceFlushesEveryLiveDocumentAndLeavesTheServiceUsable(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))

	if err := service.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce document service: %v", err)
	}
	if _, live := service.rooms.Load(artifactID); live {
		t.Fatal("a document room outlived the quiesce")
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read document after quiesce: %v", err)
	}
	if !strings.Contains(text, "after") {
		t.Fatalf("document text after quiesce = %q, want the edit", text)
	}

	editLiveTree(t, service, artifactID, replaceRun("after", "later"))
	state := service.room(artifactID)
	state.mu.Lock()
	armed := service.isSettleTimerArmed(state.settle)
	state.mu.Unlock()
	if !armed {
		t.Fatal("no settlement was scheduled for the edit after the quiesce")
	}
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentVersion(t, service.store, artifactID, 2)
}
