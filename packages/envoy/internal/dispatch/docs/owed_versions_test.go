package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// owedVersionsControlEnv names the negative control (owedControl) that
// TestAnOwedVersionKeepsItsIndexWhenTheNextVersionIsWritten runs on the build under test: unset or
// empty runs none.
const owedVersionsControlEnv = "DISPATCH_TEST_OWED_VERSIONS_CONTROL"

// owedControl is a negative control of TestAnOwedVersionKeepsItsIndexWhenTheNextVersionIsWritten:
// a mutant of the version write that the test builds from its own try of the write's transaction
// (owedVersionsRig.write), never a mode of the write path it tests.
type owedControl string

const (
	// owedControlNone runs each write as the routes run it, through the payment loop
	// (WriteAfterPayingOwedBlockIndex).
	owedControlNone owedControl = ""
	// owedControlUnpaid runs the try once with no read under its owner lock (owesUnderTheLock) and
	// no payment, so n+1 is indexed against the rows the index holds and its revision fence clears
	// n's debt, or n+1 is left owed and the reconciliation indexes it alone.
	owedControlUnpaid owedControl = "unpaid"
	// owedControlPaidAfter runs the try once with no read under its owner lock and no payment
	// first, then, where the document owed an index before the write, pays it once the write has
	// committed (payOwedBlockIndex), when n+1 is the document's latest version: the pass pays n+1
	// or nothing, and nothing of n.
	owedControlPaidAfter owedControl = "paid-after"
	// owedControlGoneOn arms FaultGoneOn on the document whose payment fails, so its write goes on
	// over the failed payment.
	owedControlGoneOn owedControl = "gone-on"
	// owedControlUnchecked runs each try after its payment with no read under its owner lock, so a
	// version another write lands between the payment and that lock is written over, after a
	// payment that kept a debt too.
	owedControlUnchecked owedControl = "unchecked"
)

// owedControlFailures is, for each negative control, the words each of which a failure of the
// test must open with where that control runs.
var owedControlFailures = map[owedControl][]string{
	owedControlUnpaid:    {"n's rows:", "n's indexed version:", "n's blocks at the cut:", "n's history:", "n+1's rows:"},
	owedControlPaidAfter: {"n's rows:", "n's history:", "n+1's rows:"},
	owedControlGoneOn:    {"a failed payment: the write answered"},
	owedControlUnchecked: {"a write between the payment and the lock:", "live text ahead and a write between the payment and the lock:"},
}

// The documents of TestAnOwedVersionKeepsItsIndexWhenTheNextVersionIsWritten. The target holds
// the requirement the owed version's check serves, indexed by its own write before any document
// points at it, since a write states a pointer only at a block the store holds. Version 1 of each
// document is one paragraph. Version n adds a paragraph holding a block-level mention of CORE-2,
// a check whose serves pointer names the target's requirement, and a list of
// deferBlockIndexBlocks items, one block for the list and one for each item's paragraph, so it
// holds more blocks than the bound (owedVersionMarkdown).
const (
	owedTargetSlug    = "ov1-target"
	owedTarget        = ":::requirement{#r1}\nThe requirement the owed version's check serves.\n:::\n"
	owedPointerTarget = "CORE-1/ov1-target#r1"
	owedFirst         = "The first version's paragraph."
	owedFirstEdited   = "The first version's paragraph, edited."
	owedMentionRef    = "dispatch://CORE-2"
	owedMention       = "The owed version's mention of " + owedMentionRef + "."
	owedCheckID       = "k1"
	owedCheck         = ":::check{#" + owedCheckID + " serves=\"dispatch://CORE-1/artifact/" + owedTargetSlug + "#b-r1\" surface=\"cli\" run=\"go test ./...\"}\n" +
		"The owed version's check.\n:::\n"
)

// owedWriter is who writes every version of these documents.
var owedWriter = model.Actor{Kind: "user", ID: "alice"}

// owedVersionMarkdown is version n as the test uploads it.
func owedVersionMarkdown() string {
	return owedFirst + "\n\n" + owedMention + "\n\n" + owedCheck + "\n" + largeListSuffix(deferBlockIndexBlocks)
}

// A version that still owes its block index keeps that index when the next version is written:
// the write of version n+1 pays n's debt first, in a transaction of its own under the document
// owner's lock, through the block-index reconciliation's own pass (WriteAfterPayingOwedBlockIndex,
// indexOwedDocument), and only then indexes or defers n+1.
//
// Each variant writes a fresh document through the calls the routes make (owedVersionsRig's
// editVersion and uploadVersion), on a service with the deployed bound of 2,000 blocks and no
// reconciliation loop running: version 1, indexed by its own write; version n, an upload of more
// than 2,000 blocks that adds a block holding a mention and a check holding a serves pointer, and
// so owes its index; and, before any reconciliation tick, version n+1 - an edit (ApplyOps with
// SnapshotVersion), an upload still above the bound, or an upload under the bound that drops the
// list n added - in which the mention's block and the check stay. The reconciliation then runs
// until a tick indexes nothing. A second document of each variant is written alike, but with n's
// debt paid by the reconciliation before n+1 is written, and n+1's rows are compared with it.
//
// Each observation is its own read: n's block-level block_refs rows carry created_version n;
// document_indexed_versions holds n; the document block routes' read at a cut taken right after n
// committed (refs.BlockIndexAtTheCutStatement) answers each of n's blocks with its text;
// refs.BlockTextAt at n answers each block n added with n's text, and dates the removal of each
// block n+1 drops to n+1; each block n added that n+1 keeps names n as the version that changed
// it; the document owes nothing; and its rows equal the paid-first document's. Each variant logs
// the blocks of each version and how long the payment's pass held the document owner's lock.
//
// The negative controls run from owedVersionsControlEnv on the same build, each a mutant the test
// builds of its own write (owedControl), and each must fail on a data assertion, never on a refusal
// alone, at each of the words owedControlFailures names for it.
//
// Each case of owedVersionRules, on a fresh document, holds one of the payment's rules, which its
// function's comment states.
//
// It runs beside the other tests: each case has a database and a document service of its own.
// The cases run one after another, since each holds documents of more than 2,000 blocks.
func TestAnOwedVersionKeepsItsIndexWhenTheNextVersionIsWritten(t *testing.T) {
	t.Parallel()
	control := owedVersionsControl(t)
	for _, variant := range owedVersionVariants {
		t.Run(variant.name, func(t *testing.T) {
			rig := newOwedVersionsRig(t, control)
			run := rig.writeOwedVersions(t, variant, variant.slug, false)
			paidFirst := rig.writeOwedVersions(t, variant, variant.slug+"-paid-first", true)
			requireTheOwedVersionKeptItsIndex(t, rig, variant, run, paidFirst)
		})
	}
	for _, rule := range owedVersionRules {
		t.Run(rule.name, func(t *testing.T) { rule.require(t, newOwedVersionsRig(t, control)) })
	}
}

// owedVersionsControl is the control owedVersionsControlEnv names, owedControlNone where it names
// none.
func owedVersionsControl(t *testing.T) owedControl {
	t.Helper()
	control := owedControl(os.Getenv(owedVersionsControlEnv))
	if control == owedControlNone {
		t.Logf("no negative control runs (%s is empty): the write pays n's debt before its transaction opens and reads it again under its lock", owedVersionsControlEnv)
		return control
	}
	failures, known := owedControlFailures[control]
	if !known {
		t.Fatalf("%s=%q names no control: want empty, %q, %q, %q or %q", owedVersionsControlEnv, control,
			owedControlUnpaid, owedControlPaidAfter, owedControlGoneOn, owedControlUnchecked)
	}
	t.Logf("negative control %s=%s runs: this run must fail at each of %q", owedVersionsControlEnv, control, failures)
	return control
}

// owedVersionVariant is one write of version n+1: the subtest's name, the slug of its document,
// the write, which answers the version it wrote and the passes the payment before it committed,
// whether n+1 holds more blocks than the bound, and whether it drops the list n added.
type owedVersionVariant struct {
	name  string
	slug  string
	write func(t *testing.T, rig *owedVersionsRig, run *owedVersionRun) (int, []OwedIndexPass)
	above bool
	drops bool
}

// owedVersionVariants are the three writes of version n+1 the check names.
var owedVersionVariants = []owedVersionVariant{
	{
		name: "an edit (ApplyOps with SnapshotVersion)", slug: "ov1-edit", above: true,
		write: func(t *testing.T, rig *owedVersionsRig, run *owedVersionRun) (int, []OwedIndexPass) {
			return rig.editVersion(t, run.document, run.name, []model.EditOp{{Op: "replace", Find: owedFirst, With: owedFirstEdited}})
		},
	},
	{
		name: "an upload above the bound", slug: "ov1-upload-above", above: true,
		write: func(t *testing.T, rig *owedVersionsRig, run *owedVersionRun) (int, []OwedIndexPass) {
			if !strings.Contains(run.nMarkdown, owedFirst) {
				t.Fatalf("version n of %s holds no %q: %q", run.document, owedFirst, run.nMarkdown[:min(len(run.nMarkdown), 400)])
			}
			return rig.uploadVersion(t, run.document, run.name, strings.Replace(run.nMarkdown, owedFirst, owedFirstEdited, 1))
		},
	},
	{
		name: "an upload under the bound that drops the list version n added", slug: "ov1-upload-under", drops: true,
		write: func(t *testing.T, rig *owedVersionsRig, run *owedVersionRun) (int, []OwedIndexPass) {
			return rig.uploadVersion(t, run.document, run.name, withoutTheOwedList(t, run.nMarkdown))
		},
	},
}

// withoutTheOwedList is version n's stored markdown cut before the line of its list's first item,
// so the upload keeps every other block of n as n stored it and drops the list.
func withoutTheOwedList(t *testing.T, markdown string) string {
	t.Helper()
	item := strings.Index(markdown, "item 1\n")
	if item < 0 {
		t.Fatalf("version n's markdown holds no first list item: %q", markdown[:min(len(markdown), 400)])
	}
	line := strings.LastIndex(markdown[:item], "\n") + 1
	return strings.TrimRight(markdown[:line], "\n") + "\n"
}

// owedVersionsRig is one variant's database, holding project CORE and its issues CORE-1, where
// the documents live, and CORE-2, which version n mentions, and the target document; and its
// document service, with the test hooks on, the deployed block bound, a settle delay of an hour,
// so no timer settles a document, and no reconciliation loop. control is the negative control its
// writes run (owedControl). passes is every pass over an owed document's index the service
// committed (AfterOwedIndexPassForTest).
type owedVersionsRig struct {
	database *store.Store
	service  *Service
	control  owedControl
	mu       sync.Mutex
	passes   []OwedIndexPass
	logs     *storetest.LockedLog
}

func newOwedVersionsRig(t *testing.T, control owedControl) *owedVersionsRig {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	logs, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, TestHooks: true, Logger: logger})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	if service.blockIndexBound != 2000 {
		t.Fatalf("the service's block bound is %d, want the deployed bound of 2,000 (deferBlockIndexBlocks %d): this test proves nothing", service.blockIndexBound, deferBlockIndexBlocks)
	}
	rig := &owedVersionsRig{database: database, service: service, control: control, logs: logs}
	if err := service.AfterOwedIndexPassForTest(rig.recordPass); err != nil {
		t.Fatalf("set the hook of the owed index's passes: %v", err)
	}
	target := writeDocumentThroughTheRequestPath(t, service, database, owedTargetSlug, owedTarget)
	if stands := blockIndexAt(t, database, target); stands == nil || *stands != 1 {
		t.Fatalf("the target's blocks stand at %s after its write, want version 1: this test proves nothing", standsText(stands))
	}
	return rig
}

func (rig *owedVersionsRig) recordPass(pass OwedIndexPass) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.passes = append(rig.passes, pass)
}

// passCount is how many passes over an owed index the service has committed.
func (rig *owedVersionsRig) passCount() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.passes)
}

// passesSince is the passes over an owed index the service committed after the first before of
// them: a write's payments, since no reconciliation tick runs during one.
func (rig *owedVersionsRig) passesSince(before int) []OwedIndexPass {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.passes[before:])
}

// owesUnderTheLock is the read a route's try makes under its owner lock for the document it
// writes, handed kept, the debt its payment left on purpose (OwesBlockIndex). The controls whose
// mutant reads nothing there (owedControlUnpaid, owedControlPaidAfter, owedControlUnchecked)
// answer false.
func (rig *owedVersionsRig) owesUnderTheLock(t *testing.T, ctx context.Context, tx pgx.Tx, document string, kept KeptDebt) bool {
	t.Helper()
	switch rig.control {
	case owedControlUnpaid, owedControlPaidAfter, owedControlUnchecked:
		return false
	}
	owes, err := rig.service.OwesBlockIndex(ctx, tx, document, kept)
	if err != nil {
		t.Fatalf("read under the owner lock whether %s owes its block index: %v", document, err)
	}
	return owes
}

// write runs try, one try of a version write of document from its begin to its commit, which is
// handed the debt its payment kept and answers the document it found owing under its owner lock
// where it rolled back, as the routes run it: through the payment loop
// (WriteAfterPayingOwedBlockIndex), which pays document before the first try. Under a negative
// control it runs the control's mutant of that instead (owedControl). It answers the loop's
// refusal.
func (rig *owedVersionsRig) write(t *testing.T, ctx context.Context, document string, try func(kept KeptDebt) (owed string)) error {
	t.Helper()
	switch rig.control {
	case owedControlUnpaid:
		try(KeptDebt{})
		return nil
	case owedControlPaidAfter:
		_, owed, err := rig.service.owedVersion(ctx, document)
		if err != nil {
			t.Fatalf("read whether %s owes its block index before the write: %v", document, err)
		}
		try(KeptDebt{})
		if owed {
			if _, err := rig.service.payOwedBlockIndex(ctx, document); err != nil {
				t.Logf("the payment of the block index %s owed, made once the write committed, failed: %v", document, err)
			}
		}
		return nil
	}
	return rig.service.WriteAfterPayingOwedBlockIndex(ctx, document, try)
}

// editVersion writes the document's next version as api's edit route does (applyEdits): its
// transaction through the payment loop (write), from a payment of the document, and in each try
// the owner's lock (requireOpenOwnerStatus, which takes the lock lockArtifactOwner takes for an
// issue's document), the read under it (owesUnderTheLock), which ends the try with the document
// as owed where it owes, the join, ops (ApplyOps), the version (SnapshotVersion), the version's
// event, appended at once where the route queues it, and what the version's index stated under
// that event, then the commit. It answers the version's number and the passes the payments
// committed.
func (rig *owedVersionsRig) editVersion(t *testing.T, document, name string, ops []model.EditOp) (int, []OwedIndexPass) {
	t.Helper()
	before := rig.passCount()
	ctx := context.Background()
	number := 0
	if err := rig.write(t, ctx, document, func(kept KeptDebt) string {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the edit of %s: %v", document, err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := lockArtifactOwner(ctx, tx, document); err != nil {
			t.Fatalf("take the owner of %s: %v", document, err)
		}
		if rig.owesUnderTheLock(t, ctx, tx, document, kept) {
			return document
		}
		joined, ledger := rig.service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := rig.service.ApplyOps(joined, document, ops, owedWriter, nil); err != nil {
			t.Fatalf("apply the edit of %s: %v", document, err)
		}
		result, err := rig.service.SnapshotVersion(joined, document, owedWriter)
		if err != nil {
			t.Fatalf("write the edit's version of %s: %v", document, err)
		}
		if !result.Wrote {
			t.Fatalf("the edit of %s wrote no version", document)
		}
		event := appendDocumentEvent(t, ctx, tx, "artifact.version", versionEventPayload(t, document, name, result.Version.Number))
		if err := causeInWritePhase(joined, tx, result.Blocks, event); err != nil {
			t.Fatalf("append what the edit's index stated: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the edit of %s: %v", document, err)
		}
		number = result.Version.Number
		return ""
	}); err != nil {
		t.Fatalf("the edit of %s: %v", document, err)
	}
	return number, rig.passesSince(before)
}

// uploadVersion is uploadVersionErr for a write that must succeed, with nothing landing before it.
func (rig *owedVersionsRig) uploadVersion(t *testing.T, document, name, markdown string) (int, []OwedIndexPass) {
	t.Helper()
	number, paid, err := rig.uploadVersionErr(t, document, name, markdown, nil)
	if err != nil {
		t.Fatalf("upload a version of %s: %v", document, err)
	}
	return number, paid
}

// uploadVersionErr writes markdown as the document's next version as api's upload route does
// (storeArtifact) for a document that exists: its transaction through the payment loop (write),
// from a payment of the document the route's lookup before its transaction finds, and in each try
// the join, the owner's lock, the read under it (owesUnderTheLock), which ends the try with the
// document as owed where it owes, the text under the token of the version it replaces, queued as
// the next version and indexed (WriteDocumentText), the version's event, appended at once where
// the route queues it, and what the index stated under that event, then the commit. It leaves out
// the route's writes that touch no block index: the approval request's move and carry and the
// diff. landing, where it is not nil, runs at the start of the first try, before its transaction
// opens: a write that lands between the payment and the try's owner lock. It answers the version's
// number, 0 where it wrote none, the passes the payments committed, and the payment's refusal or
// the write's own.
func (rig *owedVersionsRig) uploadVersionErr(t *testing.T, document, name, markdown string, landing func()) (int, []OwedIndexPass, error) {
	t.Helper()
	before := rig.passCount()
	ctx := context.Background()
	number := 0
	var refused error
	err := rig.write(t, ctx, document, func(kept KeptDebt) string {
		if landing != nil {
			land := landing
			landing = nil
			land()
		}
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the upload to %s: %v", document, err)
		}
		defer tx.Rollback(ctx)
		joined, ledger := rig.service.Join(ctx, tx)
		defer ledger.Discard()
		if _, _, err := lockArtifactOwner(joined, tx, document); err != nil {
			t.Fatalf("take the owner of %s: %v", document, err)
		}
		if rig.owesUnderTheLock(t, ctx, tx, document, kept) {
			return document
		}
		precondition, err := replacementPrecondition(joined, rig.service, document)
		if err != nil {
			refused = fmt.Errorf("read the token of %s: %w", document, err)
			return ""
		}
		written, err := WriteDocumentText(joined, rig.service, document, markdown, owedWriter, nil, false, precondition)
		if err != nil {
			refused = err
			return ""
		}
		event := appendDocumentEvent(t, ctx, tx, "artifact.version", versionEventPayload(t, document, name, written.Version.Number))
		if err := causeInWritePhase(joined, tx, written.Blocks, event); err != nil {
			t.Fatalf("append what the upload's index stated: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the upload to %s: %v", document, err)
		}
		number = written.Version.Number
		return ""
	})
	if err == nil {
		err = refused
	}
	return number, rig.passesSince(before), err
}

// text is the document as the server serves it: its markdown and its blocks.
func (rig *owedVersionsRig) text(t *testing.T, document string) (string, []model.ArtifactBlock) {
	t.Helper()
	markdown, blocks, err := rig.service.TextWithBlocks(context.Background(), document)
	if err != nil {
		t.Fatalf("read %s: %v", document, err)
	}
	return markdown, blocks
}

// owedVersionRun is one document of a variant as the test wrote it: its id and name, the numbers
// of version n and n+1, the blocks the server served after each write and n's markdown, the cut
// taken right after n committed, the block holding n's mention, the passes the payment before
// n+1 committed, and each block's name (blockNames).
type owedVersionRun struct {
	document, name                string
	n, next                       int
	v1Blocks, nBlocks, nextBlocks []model.ArtifactBlock
	nMarkdown                     string
	cut                           asof.Cut
	mention                       string
	paid                          []OwedIndexPass
	names                         map[string]string
}

// writeOwedVersionN writes slug's first two versions (owedVersionRun): version 1, indexed by its
// own write, and version n, an upload of more than the bound's blocks that adds the mention's
// block and the check and so owes its index, each held to what the check needs of it.
func (rig *owedVersionsRig) writeOwedVersionN(t *testing.T, slug string) *owedVersionRun {
	t.Helper()
	run := &owedVersionRun{name: slug + ".md"}
	run.document = writeDocumentThroughTheRequestPath(t, rig.service, rig.database, slug, owedFirst+"\n")
	if stands := blockIndexAt(t, rig.database, run.document); stands == nil || *stands != 1 {
		t.Fatalf("%s: version 1's blocks stand at %s after its write, want indexed by it at 1: this test proves nothing", slug, standsText(stands))
	}
	_, run.v1Blocks = rig.text(t, run.document)

	run.n, _ = rig.uploadVersion(t, run.document, run.name, owedVersionMarkdown())
	// The cut is the database's clock right after version n committed, before anything else is
	// written: the artifact_versions shadow gives n as the newest version there.
	var committed time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&committed); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	run.cut = asof.CutAt(committed)
	run.nMarkdown, run.nBlocks = rig.text(t, run.document)
	if len(run.nBlocks) <= deferBlockIndexBlocks {
		t.Fatalf("%s: version %d holds %d blocks, want more than the bound of %d: this test proves nothing", slug, run.n, len(run.nBlocks), deferBlockIndexBlocks)
	}
	if stands := blockIndexAt(t, rig.database, run.document); stands != nil {
		t.Fatalf("%s: version %d's write left the blocks standing at %s, want them owed: this test proves nothing", slug, run.n, standsText(stands))
	}
	run.mention = holderOf(t, rig.service, run.document, owedMentionRef)
	for _, block := range []string{run.mention, owedCheckID} {
		if heldBlock(run.v1Blocks, block) || !heldBlock(run.nBlocks, block) {
			t.Fatalf("%s: block %s is not one version %d added: this test proves nothing", slug, block, run.n)
		}
	}
	return run
}

// writeOwedVersions writes slug's three versions (owedVersionRun), version n+1 by variant's
// write. paidFirst runs the reconciliation until a tick indexes nothing between n and n+1, so n's
// debt is paid before n+1 is written; otherwise no tick runs before n+1. The reconciliation runs
// until a tick indexes nothing after n+1 either way.
func (rig *owedVersionsRig) writeOwedVersions(t *testing.T, variant owedVersionVariant, slug string, paidFirst bool) *owedVersionRun {
	t.Helper()
	run := rig.writeOwedVersionN(t, slug)
	if paidFirst {
		drainBlockIndex(t, rig.service, slug+": version n's debt, paid before n+1 is written")
		if stands := blockIndexAt(t, rig.database, run.document); stands == nil || *stands != run.n {
			t.Fatalf("%s: the reconciliation left the blocks standing at %s, want version %d: the document to compare with proves nothing", slug, standsText(stands), run.n)
		}
	}

	run.next, run.paid = variant.write(t, rig, run)
	if run.next != run.n+1 {
		t.Fatalf("%s: the write of n+1 wrote version %d, want %d", slug, run.next, run.n+1)
	}
	_, run.nextBlocks = rig.text(t, run.document)
	if above := len(run.nextBlocks) > deferBlockIndexBlocks; above != variant.above {
		t.Fatalf("%s: version %d holds %d blocks against the bound of %d, want above it %t: this test proves nothing",
			slug, run.next, len(run.nextBlocks), deferBlockIndexBlocks, variant.above)
	}
	for _, block := range []string{run.mention, owedCheckID} {
		if !heldBlock(run.nextBlocks, block) {
			t.Fatalf("%s: version %d no longer holds block %s, which holds n's mention or pointer: this test proves nothing", slug, run.next, block)
		}
	}
	if variant.drops && len(run.dropped()) == 0 {
		t.Fatalf("%s: version %d drops no block version %d added: this test proves nothing", slug, run.next, run.n)
	}
	t.Logf("%s: version 1 holds %d blocks, version %d %d, version %d %d; after the write of %d the blocks stand at %s",
		slug, len(run.v1Blocks), run.n, len(run.nBlocks), run.next, len(run.nextBlocks), run.next,
		standsText(blockIndexAt(t, rig.database, run.document)))
	drainBlockIndex(t, rig.service, slug+": the reconciliation after n+1")
	run.names = run.blockNames()
	return run
}

// heldBlock reports whether blocks holds a block of id block.
func heldBlock(blocks []model.ArtifactBlock, block string) bool {
	return slices.ContainsFunc(blocks, func(held model.ArtifactBlock) bool { return held.ID == block })
}

// added is each block version n holds that version 1 did not, in n's document order.
func (run *owedVersionRun) added() []string {
	var added []string
	for _, block := range run.nBlocks {
		if !heldBlock(run.v1Blocks, block.ID) {
			added = append(added, block.ID)
		}
	}
	return added
}

// dropped is each block version n added that version n+1 does not hold.
func (run *owedVersionRun) dropped() []string {
	var dropped []string
	for _, block := range run.added() {
		if !heldBlock(run.nextBlocks, block) {
			dropped = append(dropped, block)
		}
	}
	return dropped
}

// nTexts is the text of each of version n's blocks, by id, as the block index records a block's
// text: the stretch of the version's markdown its offsets cover.
func (run *owedVersionRun) nTexts() map[string]string {
	texts := make(map[string]string, len(run.nBlocks))
	for _, block := range run.nBlocks {
		texts[block.ID] = run.nMarkdown[block.From:block.To]
	}
	return texts
}

// blockNames names each block id of the document by where it first stood: "v1/<i>" for the i-th
// block of version 1, "n/<i>" for the i-th block of version n that version 1 did not hold, and
// "n+1/<i>" likewise for version n+1. Two documents written alike, whose untyped blocks take ids
// of their own, name their blocks alike.
func (run *owedVersionRun) blockNames() map[string]string {
	names := map[string]string{}
	for _, stage := range []struct {
		label  string
		blocks []model.ArtifactBlock
	}{{"v1", run.v1Blocks}, {"n", run.nBlocks}, {"n+1", run.nextBlocks}} {
		for index, block := range stage.blocks {
			if _, named := names[block.ID]; !named {
				names[block.ID] = stage.label + "/" + strconv.Itoa(index)
			}
		}
	}
	return names
}

// blockName is block's name in the run (blockNames), and the id itself, marked, where it names
// none.
func (run *owedVersionRun) blockName(block string) string {
	if name, named := run.names[block]; named {
		return name
	}
	return "unnamed " + block
}

// requireTheOwedVersionKeptItsIndex holds run, a document whose version n owed its index when
// n+1 was written, to each observation of the check, each by its own read, and paidFirst, the same
// writes with n's debt paid before n+1, to n+1's rows. It logs each observation, and in one line
// how long the payment's pass held the document owner's lock (`<variant>: the payment held the
// owner lock <seconds>s`).
func requireTheOwedVersionKeptItsIndex(t *testing.T, rig *owedVersionsRig, variant owedVersionVariant, run, paidFirst *owedVersionRun) {
	t.Helper()
	ctx := context.Background()
	database := rig.database
	payment := slices.IndexFunc(run.paid, func(pass OwedIndexPass) bool { return pass.Version == run.n })
	if payment < 0 {
		t.Logf("%s: no payment: no pass over version %d's owed index committed before version %d was written (passes %v)", variant.name, run.n, run.next, run.paid)
	} else {
		t.Logf("%s: the payment held the owner lock %.6fs, paying version %d's owed index of %d blocks before version %d was written",
			variant.name, run.paid[payment].HeldOwnerLock.Seconds(), run.n, len(run.nBlocks), run.next)
	}

	// n's rows: the block-level block_refs rows of the block holding n's mention and of n's check.
	for _, link := range []struct {
		what, block, kind, toID string
	}{
		{"the mention of CORE-2", run.mention, "mentions", "CORE-2"},
		{"the check's serves pointer", owedCheckID, "serves", owedPointerTarget},
	} {
		created, found := owedLinkCreatedVersion(t, database, run.document, link.block, link.kind, link.toID)
		switch {
		case !found:
			t.Errorf("n's rows: block %s holds no %s row to %s in block_refs, want %s at created_version %d", link.block, link.kind, link.toID, link.what, run.n)
		case created != run.n:
			t.Errorf("n's rows: block %s's %s row to %s carries created_version %d, want %d, the version that added %s", link.block, link.kind, link.toID, created, run.n, link.what)
		default:
			t.Logf("n's rows: block %s's %s row to %s carries created_version %d", link.block, link.kind, link.toID, created)
		}
	}

	// n's indexed version.
	var indexed bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)
	`, run.document, run.n).Scan(&indexed); err != nil {
		t.Fatalf("read whether version %d is indexed: %v", run.n, err)
	}
	if !indexed {
		t.Errorf("n's indexed version: document_indexed_versions holds no version %d", run.n)
	} else {
		t.Logf("n's indexed version: document_indexed_versions holds version %d", run.n)
	}

	// n's blocks at the cut taken right after n committed, read by the document block routes' own
	// statement.
	texts := run.nTexts()
	read := owedBlocksAtTheCut(t, database, run.document, run.cut)
	missing, wrong := 0, 0
	example := ""
	for block, text := range texts {
		got, held := read[block]
		switch {
		case !held:
			missing++
		case got != text:
			wrong++
		default:
			continue
		}
		if example == "" {
			example = run.blockName(block)
		}
	}
	if extra := len(read) - (len(texts) - missing); missing > 0 || wrong > 0 || extra != 0 {
		t.Errorf("n's blocks at the cut: the read at %s answers %d blocks, want version %d's %d: %d missing, %d with another text, %d it does not hold (first wrong: %s)",
			run.cut, len(read), run.n, len(texts), missing, wrong, extra, example)
	} else {
		t.Logf("n's blocks at the cut: the read at %s answers each of version %d's %d blocks with its text", run.cut, run.n, len(texts))
	}

	// n's history: each block n added, at n, and the removal of each block n+1 drops.
	added := run.added()
	untexted, undated := 0, 0
	example = ""
	for _, block := range added {
		at, err := refs.BlockTextAt(ctx, database.Pool, run.document, block, run.n)
		if err != nil {
			t.Fatalf("read block %s at version %d: %v", block, run.n, err)
		}
		if !at.Indexed || at.Text == nil || *at.Text != texts[block] {
			untexted++
			if example == "" {
				example = run.blockName(block)
			}
		}
	}
	dropped := run.dropped()
	for _, block := range dropped {
		at, err := refs.BlockTextAt(ctx, database.Pool, run.document, block, run.next)
		if err != nil {
			t.Fatalf("read block %s at version %d: %v", block, run.next, err)
		}
		if at.RemovedVersion != run.next {
			undated++
		}
	}
	if untexted > 0 {
		t.Errorf("n's history: %d of the %d blocks version %d added read no text, or another, at version %d (%d of them blocks version %d drops; first: %s)",
			untexted, len(added), run.n, run.n, len(dropped), run.next, example)
	} else {
		t.Logf("n's history: each of the %d blocks version %d added reads its text at version %d, the %d version %d drops among them", len(added), run.n, run.n, len(dropped), run.next)
	}
	if undated > 0 {
		t.Errorf("n's history: %d of the %d blocks version %d drops date their removal to no version %d", undated, len(dropped), run.next, run.next)
	} else if variant.drops {
		t.Logf("n's history: each of the %d blocks version %d drops dates its removal to version %d", len(dropped), run.next, run.next)
	}

	// n's changed version: each block n added that n+1 keeps.
	changed := owedChangedVersions(t, database, run.document)
	kept, unchanged := 0, 0
	for _, block := range added {
		if !heldBlock(run.nextBlocks, block) {
			continue
		}
		kept++
		if changed[block] != run.n {
			unchanged++
		}
	}
	if unchanged > 0 {
		t.Errorf("n's changed version: %d of the %d blocks version %d added and version %d keeps name another version than %d as the one that changed them",
			unchanged, kept, run.n, run.next, run.n)
	} else {
		t.Logf("n's changed version: each of the %d blocks version %d added and version %d keeps names version %d", kept, run.n, run.next, run.n)
	}

	// No debt.
	var stands, stated *int
	var marked bool
	if err := database.Pool.QueryRow(ctx, `
		select version, store_version, store_owed_at is not null from document_block_versions where artifact_id = $1
	`, run.document).Scan(&stands, &stated, &marked); err != nil {
		t.Fatalf("read the block index of %s: %v", run.document, err)
	}
	if stands == nil || *stands != run.next || stated == nil || *stated != run.next || marked {
		t.Errorf("no debt: the blocks stand at %s, the store states %s and the mark is set %t, want version %d on both and no mark",
			standsText(stands), standsText(stated), marked, run.next)
	} else {
		t.Logf("no debt: the blocks stand at version %d, the store states it, and no mark is set", run.next)
	}

	// n+1's rows against the same writes with n's debt paid first.
	got, paid := owedIndexRows(t, database, run), owedIndexRows(t, database, paidFirst)
	if lost, extra := owedRowsApart(got, paid); len(lost) > 0 || len(extra) > 0 {
		t.Errorf("n+1's rows: %d rows of the document whose debt was paid first are not held, and %d rows are held that it does not hold; first not held: %v; first held: %v",
			len(lost), len(extra), lost[:min(len(lost), 5)], extra[:min(len(extra), 5)])
	} else {
		t.Logf("n+1's rows: the %d rows of the index equal those of the same writes with version %d's debt paid first", len(got), run.n)
	}
}

// owedLinkCreatedVersion is the created_version of block's block_refs row of kind to toID in
// document, and false where it holds none.
func owedLinkCreatedVersion(t *testing.T, database *store.Store, document, block, kind, toID string) (int, bool) {
	t.Helper()
	var created int
	err := database.Pool.QueryRow(context.Background(), `
		select created_version from block_refs
		where artifact_id = $1 and block_id = $2 and kind = $3 and to_id = $4
	`, document, block, kind, toID).Scan(&created)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false
	case err != nil:
		t.Fatalf("read block %s's %s row of %s: %v", block, kind, document, err)
	}
	return created, true
}

// owedChangedVersions is each block's changed_version in document_blocks, by block id.
func owedChangedVersions(t *testing.T, database *store.Store, document string) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, changed_version from document_blocks where artifact_id = $1
	`, document)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", document, err)
	}
	changed := map[string]int{}
	var block string
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&block, &version}, func() error {
		changed[block] = version
		return nil
	}); err != nil {
		t.Fatalf("read the blocks of %s: %v", document, err)
	}
	return changed
}

// owedBlocksAtTheCut runs the document block routes' read at a cut
// (refs.BlockIndexAtTheCutStatement) for document under a context bound to cut (asof.WithCut), as
// the routes run it, and answers each block it reads with its text.
func owedBlocksAtTheCut(t *testing.T, database *store.Store, document string, cut asof.Cut) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(asof.WithCut(context.Background(), cut), refs.BlockIndexAtTheCutStatement, document)
	if err != nil {
		t.Fatalf("read the blocks of %s at %s: %v", document, cut, err)
	}
	read := map[string]string{}
	var block, text string
	if _, err := pgx.ForEachRow(rows, []any{&block, &text}, func() error {
		read[block] = text
		return nil
	}); err != nil {
		t.Fatalf("read the blocks of %s at %s: %v", document, cut, err)
	}
	return read
}

// owedIndexRows is everything the block index holds of run's document, one line a row, sorted,
// each block named by run.blockName and each text by its sha256: its blocks (document_blocks),
// their links (block_refs, with whether each carries a source_seq), their texts at each version
// (document_block_texts), the versions indexed (document_indexed_versions) and the state of each
// block's node in the store. What depends on the document's own id, address or times is left out.
func owedIndexRows(t *testing.T, database *store.Store, run *owedVersionRun) []string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	read := func(what, sql string, targets []any, line func() string, args ...any) {
		rows, err := database.Pool.Query(ctx, sql, args...)
		if err != nil {
			t.Fatalf("read %s of %s: %v", what, run.document, err)
		}
		if _, err := pgx.ForEachRow(rows, targets, func() error {
			lines = append(lines, line())
			return nil
		}); err != nil {
			t.Fatalf("read %s of %s: %v", what, run.document, err)
		}
	}
	var block, kind, sum, excerpt, parent, toKind, toID, state string
	var version int
	var stamped bool
	var text *string
	read("the blocks", `
		select block_id, type, text_sha256, excerpt, changed_version, coalesce(parent_block_id, '')
		from document_blocks where artifact_id = $1
	`, []any{&block, &kind, &sum, &excerpt, &version, &parent}, func() string {
		under := ""
		if parent != "" {
			under = run.blockName(parent)
		}
		return fmt.Sprintf("block %s: %s, changed at %d, under %q, text %s, excerpt %q", run.blockName(block), kind, version, under, sum, excerpt)
	}, run.document)
	read("the block links", `
		select block_id, kind, to_kind, to_id, created_version, source_seq is not null
		from block_refs where artifact_id = $1
	`, []any{&block, &kind, &toKind, &toID, &version, &stamped}, func() string {
		return fmt.Sprintf("link %s: %s %s %s, created at %d, stamped %t", run.blockName(block), kind, toKind, toID, version, stamped)
	}, run.document)
	read("the block texts", `
		select block_id, version, text from document_block_texts where artifact_id = $1
	`, []any{&block, &version, &text}, func() string {
		if text == nil {
			return fmt.Sprintf("text %s at %d: removed", run.blockName(block), version)
		}
		digest := sha256.Sum256([]byte(*text))
		return fmt.Sprintf("text %s at %d: %s", run.blockName(block), version, hex.EncodeToString(digest[:]))
	}, run.document)
	read("the indexed versions", `
		select version from document_indexed_versions where artifact_id = $1
	`, []any{&version}, func() string {
		return fmt.Sprintf("indexed version %d", version)
	}, run.document)
	read("the block nodes", `
		select substr(n.id, length(a.ref_key) + 2), n.state
		from graph_nodes n join artifacts a on a.id = $1::uuid
		where n.kind = $2 and left(n.id, length(a.ref_key) + 1) = a.ref_key || '#'
	`, []any{&block, &state}, func() string {
		return fmt.Sprintf("node %s: %s", run.blockName(block), state)
	}, run.document, refs.BlockNodeKind)
	slices.Sort(lines)
	return lines
}

// owedRowsApart is the lines of want that got does not hold, and the lines of got that want does
// not, each line counted as often as it stands.
func owedRowsApart(got, want []string) (lost, extra []string) {
	counts := make(map[string]int, len(want))
	for _, line := range want {
		counts[line]++
	}
	for _, line := range got {
		if counts[line] > 0 {
			counts[line]--
			continue
		}
		extra = append(extra, line)
	}
	for _, line := range want {
		if counts[line] > 0 {
			counts[line]--
			lost = append(lost, line)
		}
	}
	return lost, extra
}

// owedVersionRule is one case of the payment's rules: its subtest's name and what it requires of a
// fresh rig.
type owedVersionRule struct {
	name    string
	require func(t *testing.T, rig *owedVersionsRig)
}

// owedVersionRules are the cases of the payment's rules, each a subtest of
// TestAnOwedVersionKeepsItsIndexWhenTheNextVersionIsWritten on a rig of its own.
var owedVersionRules = []owedVersionRule{
	{"a failed payment", requireAFailedPaymentRefusesTheWrite},
	{"a write between the payment and the lock", requireAWriteBetweenThePaymentAndTheLockIsPaid},
	{"live text ahead of version n", requireLiveTextAheadLetsTheWriteGoOn},
	{"an element this build cannot read", requireNewerContentLetsTheWriteGoOn},
	{"live text ahead and a write between the payment and the lock", requireAWriteAfterAKeptPaymentIsPaid},
}

// The next version these cases write: version n with version 1's paragraph edited.
func owedNextMarkdown(run *owedVersionRun) string {
	return strings.Replace(run.nMarkdown, owedFirst, owedFirstEdited, 1)
}

// moveLiveTextAhead moves run's live text past version n with an edit that writes no version
// (ApplyOps in a joined write): the reconciliation, and so a payment, leaves n owed until a version
// holds that text.
func (rig *owedVersionsRig) moveLiveTextAhead(t *testing.T, run *owedVersionRun) {
	t.Helper()
	if err := joinedWrite(rig.service, func(ctx context.Context) error {
		_, err := rig.service.ApplyOps(ctx, run.document, []model.EditOp{{Op: "insert", After: "end", Markdown: "Typing no version holds yet.\n"}}, owedWriter, nil)
		return err
	}); err != nil {
		t.Fatalf("move the live text of %s past version %d: %v", run.document, run.n, err)
	}
}

// landing is the write a case lands between its write's payment and that write's first owner
// lock (uploadVersionErr's landing): an upload of version n's markdown with a paragraph added, of
// more blocks than the bound, so it owes its index. It sets *landed to the version it wrote.
func (rig *owedVersionsRig) landing(t *testing.T, run *owedVersionRun, landed *int) func() {
	return func() {
		*landed, _ = rig.uploadVersion(t, run.document, run.name, run.nMarkdown+"\nA paragraph the write between the payment and the lock adds.\n")
	}
}

// loggedLine is the first line the service logged that holds message and names document and
// version, each as a field of its own, and false where it logged none.
func (rig *owedVersionsRig) loggedLine(message, document string, version int) (string, bool) {
	for line := range strings.Lines(rig.logs.Lines(message)) {
		fields := strings.Fields(line)
		if slices.Contains(fields, "artifact="+document) && slices.Contains(fields, "version="+strconv.Itoa(version)) {
			return strings.TrimSpace(line), true
		}
	}
	return "", false
}

// A payment that fails refuses the write, writing no new version: the pass that pays fails in its
// own transaction (FaultFailedPayment), and the upload of n+1 answers ErrBlockIndexOwed, which
// api answers 409 EARLIER_VERSION_INDEX_OWED with Retry-After, with version n still the latest and
// still owed. Under the negative control gone-on the document's writes go on over the failed
// payment (FaultGoneOn).
func requireAFailedPaymentRefusesTheWrite(t *testing.T, rig *owedVersionsRig) {
	run := rig.writeOwedVersionN(t, "ov1-failed-payment")
	faults := []OwedVersionFault{FaultFailedPayment}
	if rig.control == owedControlGoneOn {
		faults = append(faults, FaultGoneOn)
	}
	for _, fault := range faults {
		if err := rig.service.ArmOwedVersionFaultForTest(run.document, fault); err != nil {
			t.Fatalf("arm %s on %s: %v", fault, run.document, err)
		}
	}
	next, _, err := rig.uploadVersionErr(t, run.document, run.name, owedNextMarkdown(run), nil)
	latest := latestVersionNumber(t, rig.service, run.document)
	stands := blockIndexAt(t, rig.database, run.document)
	if !errors.Is(err, ErrBlockIndexOwed) || !errors.Is(err, errOwedIndexPassFault) || next != 0 || latest != run.n || stands != nil {
		t.Errorf("a failed payment: the write answered %v, wrote version %d, left version %d the latest and the blocks standing at %s; "+
			"want ErrBlockIndexOwed over the pass's fault, no new version written, version %d the latest and still owed",
			err, next, latest, standsText(stands), run.n)
		return
	}
	t.Logf("a failed payment: the write answered %v, wrote no new version, and version %d is still the latest and owed", err, run.n)
}

// A version another write lands between the payment and the write's transaction is paid at its
// own number: at the start of the write's first try, after its payment and before its owner lock,
// another upload writes a version of more than the bound's blocks, which owes its index, and the
// write's try reads that debt under its owner lock, rolls back, pays it and tries again. Refused
// after OwedIndexAttempts tries is the other outcome the rule allows.
func requireAWriteBetweenThePaymentAndTheLockIsPaid(t *testing.T, rig *owedVersionsRig) {
	run := rig.writeOwedVersionN(t, "ov1-landed-write")
	landed := 0
	next, _, err := rig.uploadVersionErr(t, run.document, run.name, owedNextMarkdown(run), rig.landing(t, run, &landed))
	if errors.Is(err, ErrBlockIndexOwed) {
		t.Logf("a write between the payment and the lock: the write was refused after %d tries (%v), which the rule allows", OwedIndexAttempts, err)
		return
	}
	if err != nil {
		t.Fatalf("the write after the one that landed: %v", err)
	}
	if landed <= 0 {
		t.Fatalf("no version landed between the payment and the write's transaction: this test proves nothing")
	}
	drainBlockIndex(t, rig.service, "the reconciliation after the write")
	indexed := indexedVersionsOf(t, rig, run.document)
	if next != landed+1 || !slices.Contains(indexed, run.n) || !slices.Contains(indexed, landed) {
		t.Errorf("a write between the payment and the lock: the write wrote version %d over version %d, which landed after the payment of version %d, "+
			"and document_indexed_versions holds %v: want version %d written and versions %d and %d each indexed at its own number",
			next, landed, run.n, indexed, landed+1, run.n, landed)
		return
	}
	t.Logf("a write between the payment and the lock: version %d, which landed after the payment, was paid at its own number, and the write wrote version %d (indexed %v)",
		landed, next, indexed)
}

// Live text ahead of version n lets the write go on: an edit that writes no version moves the
// live text past n, which the reconciliation leaves owed until a version holds that text, so the
// payment leaves it owed too, the write of n+1 goes on and writes it, and a log line names the
// document, version n and the reason.
func requireLiveTextAheadLetsTheWriteGoOn(t *testing.T, rig *owedVersionsRig) {
	run := rig.writeOwedVersionN(t, "ov1-live-ahead")
	rig.moveLiveTextAhead(t, run)
	next, _ := rig.editVersion(t, run.document, run.name, []model.EditOp{{Op: "replace", Find: owedFirst, With: owedFirstEdited}})
	requireTheWriteWentOn(t, rig, "live text ahead of version n", run, next, "the document's live text is ahead of that version")
}

// An element this build cannot read skips the payment, and the write meets the refusal every
// write of such a document meets (ErrDocNewerContent): the pass that pays cannot read the
// document, which no pass of this build can pay, so the payment is skipped with a log line naming
// the document, version n and the reason, and the write is refused by its own rules
// (applyLiveOperation), not for the debt, so the document and its versions stay as they were:
// version n the latest, and still owed.
func requireNewerContentLetsTheWriteGoOn(t *testing.T, rig *owedVersionsRig) {
	const what = "an element this build cannot read"
	run := rig.writeOwedVersionN(t, "ov1-newer-content")
	if err := rig.service.InjectUnknownElementForTest(context.Background(), run.document); err != nil {
		t.Fatalf("write an element this build cannot read into %s: %v", run.document, err)
	}
	next, _, err := rig.uploadVersionErr(t, run.document, run.name, owedNextMarkdown(run), nil)
	latest := latestVersionNumber(t, rig.service, run.document)
	stands := blockIndexAt(t, rig.database, run.document)
	if errors.Is(err, ErrBlockIndexOwed) || !errors.Is(err, ErrDocNewerContent) || next != 0 || latest != run.n || stands != nil {
		t.Errorf("%s: the write answered %v, wrote version %d, left version %d the latest and the blocks standing at %s; "+
			"want the refusal of the element (ErrDocNewerContent) and not the debt's, nothing written, version %d the latest and still owed",
			what, err, next, latest, standsText(stands), run.n)
	} else {
		t.Logf("%s: the write met the element's own refusal (%v), wrote nothing, and version %d is still the latest and owed", what, err, run.n)
	}
	const reason = "the document holds an element this build cannot read"
	if line, logged := rig.loggedLine(reason, run.document, run.n); !logged {
		t.Errorf("%s: no log line says %q naming document %s and version %d; the lines holding it: %q", what, reason, run.document, run.n, rig.logs.Lines(reason))
	} else {
		t.Logf("%s: the payment was skipped, and the log says: %s", what, line)
	}
}

// requireTheWriteWentOn fails unless the write of n+1 was written, as next says, and the service
// logged reason naming the document and version n.
func requireTheWriteWentOn(t *testing.T, rig *owedVersionsRig, what string, run *owedVersionRun, next int, reason string) {
	t.Helper()
	if next != run.n+1 {
		t.Errorf("%s: the write wrote version %d, want %d: it goes on over the debt", what, next, run.n+1)
	}
	line, logged := rig.loggedLine(reason, run.document, run.n)
	if !logged {
		t.Errorf("%s: no log line says %q naming document %s and version %d; the lines holding it: %q", what, reason, run.document, run.n, rig.logs.Lines(reason))
		return
	}
	t.Logf("%s: the write went on, and the log says: %s", what, line)
}

// A version another write lands between a payment that left n's debt on purpose and the write's
// owner lock is paid at its own number: an edit that writes no version moves the live text past
// n, so the payment leaves n owed, as the reconciliation does, and hands the try n's debt as the
// one it kept; then, at the start of the write's first try, another upload writes a version of
// more than the bound's blocks over n's kept debt, which owes its own index. The try's read under
// its owner lock finds that version's debt, which is not the one its payment kept, so the try rolls
// back, and the next try pays the landed version at its own number and writes the next one. A try
// that skipped its read because its payment kept a debt would write over the landed version's.
func requireAWriteAfterAKeptPaymentIsPaid(t *testing.T, rig *owedVersionsRig) {
	const what = "live text ahead and a write between the payment and the lock"
	run := rig.writeOwedVersionN(t, "ov1-kept-landed")
	rig.moveLiveTextAhead(t, run)
	landed := 0
	next, paid, err := rig.uploadVersionErr(t, run.document, run.name, owedNextMarkdown(run), rig.landing(t, run, &landed))
	if err != nil {
		t.Fatalf("%s: the write after the one that landed: %v", what, err)
	}
	const reason = "the document's live text is ahead of that version"
	if _, logged := rig.loggedLine(reason, run.document, run.n); !logged {
		t.Fatalf("%s: no log line says %q naming document %s and version %d, so no payment kept version %d's debt, and the case proves nothing; the lines holding it: %q",
			what, reason, run.document, run.n, run.n, rig.logs.Lines(reason))
	}
	if landed != run.n+1 {
		t.Fatalf("%s: the write between the payment and the lock wrote version %d, want %d: the case proves nothing", what, landed, run.n+1)
	}
	indexed := indexedVersionsOf(t, rig, run.document)
	paidLanded := slices.ContainsFunc(paid, func(pass OwedIndexPass) bool { return pass.Version == landed })
	if next != landed+1 || !paidLanded || !slices.Contains(indexed, landed) {
		t.Errorf("%s: the write wrote version %d over version %d, which landed after a payment that kept version %d's debt; its payments committed %v and document_indexed_versions holds %v: "+
			"want version %d written and version %d paid at its own number", what, next, landed, run.n, paid, indexed, landed+1, landed)
		return
	}
	t.Logf("%s: version %d, which landed after the payment that kept version %d's debt, was paid at its own number, and the write wrote version %d (indexed %v)",
		what, landed, run.n, next, indexed)
}

// indexedVersionsOf is every version document_indexed_versions holds of document, in order.
func indexedVersionsOf(t *testing.T, rig *owedVersionsRig, document string) []int {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		select version from document_indexed_versions where artifact_id = $1 order by version
	`, document)
	if err != nil {
		t.Fatalf("read the indexed versions of %s: %v", document, err)
	}
	indexed, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the indexed versions of %s: %v", document, err)
	}
	return indexed
}

// The debt a write's payment kept is one document's: the read under the owner's lock of another
// document that owes its index at the same version number answers owed (OwesBlockIndex), as it
// must for an upload whose try finds, under its name, another document than the one its payment
// kept. The case writes document b's version n of more than the bound's blocks, which owes its
// index, and reads b under its owner's lock twice: with the debt of another document, a, at version
// n kept, which must answer owed, and with b's own debt at n kept, which must answer not owed.
func TestADebtKeptOfOneDocumentKeepsNoneOfAnother(t *testing.T) {
	t.Parallel()
	rig := newOwedVersionsRig(t, owedControlNone)
	elsewhere := writeDocumentThroughTheRequestPath(t, rig.service, rig.database, "ov1-kept-elsewhere", owedFirst+"\n")
	run := rig.writeOwedVersionN(t, "ov1-owed-here")
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s: %v", run.document, err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, run.document); err != nil {
		t.Fatalf("take the owner of %s: %v", run.document, err)
	}
	for _, read := range []struct {
		what string
		kept KeptDebt
		want bool
	}{
		{"another document's debt at the same version kept", KeptDebt{artifactID: elsewhere, version: run.n}, true},
		{"the document's own debt at that version kept", KeptDebt{artifactID: run.document, version: run.n}, false},
	} {
		owes, err := rig.service.OwesBlockIndex(ctx, tx, run.document, read.kept)
		if err != nil {
			t.Fatalf("%s: read under the owner lock whether %s owes its block index: %v", read.what, run.document, err)
		}
		if owes != read.want {
			t.Errorf("%s: the read of %s, which owes version %d's index, answered owed %t, want %t", read.what, run.document, run.n, owes, read.want)
		} else {
			t.Logf("%s: the read of %s, which owes version %d's index, answered owed %t", read.what, run.document, run.n, owes)
		}
	}
}

// A failed first read of whether the document owes an index is a failed payment. It refuses the
// write with ErrBlockIndexOwed, retains its cause, and names no version it could not read.
// A context that ended instead answers its own error and never calls the write.
func TestAFailedOwedVersionReadRefusesTheWrite(t *testing.T) {
	t.Parallel()
	rig := newOwedVersionsRig(t, owedControlNone)
	const invalidID = "not-a-document-uuid"
	wrote := false
	err := rig.service.WriteAfterPayingOwedBlockIndex(context.Background(), invalidID, func(KeptDebt) string {
		wrote = true
		return ""
	})
	var refused *BlockIndexOwedError
	if !errors.Is(err, ErrBlockIndexOwed) || !errors.As(err, &refused) {
		t.Fatalf("a failed first read answered %v, want BlockIndexOwedError", err)
	}
	if wrote || refused.ArtifactID != invalidID || refused.Version != 0 || refused.Cause == nil {
		t.Errorf("a failed first read called the write %t and answered %+v, want no write and the document's cause with no known version", wrote, refused)
	}
	if strings.Contains(refused.Error(), "version 0") {
		t.Errorf("a failed first read named an unknown version: %s", refused)
	}
	if !errors.Is(err, refused.Cause) {
		t.Errorf("a failed first read lost its cause: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = rig.service.WriteAfterPayingOwedBlockIndex(ctx, invalidID, func(KeptDebt) string {
		wrote = true
		return ""
	})
	if wrote || err != context.Canceled {
		t.Errorf("an ended context called the write %t and answered %v, want no write and context.Canceled", wrote, err)
	}
}
