//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func approvedCarryRoomFixture(t *testing.T, spec string) (*Service, string, int, *roomRendering) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, spec)
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	peer := newRoomPeer(t, service, artifactID, 711, model.Actor{Kind: "user", ID: "reader"}, nil)
	room := service.renderingOf(peer.room())
	if room == nil {
		t.Fatal("the warm room holds no rendering")
	}
	service.startBlockWork()
	return service, artifactID, approved, room
}

func agentReplace(t *testing.T, service *Service, artifactID, find, with string) {
	t.Helper()
	agentEdit(t, service, artifactID, model.EditOp{Op: "replace", Find: find, With: with})
}

func agentEdit(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
		if _, err := service.ApplyOps(ctx, artifactID, ops, actor, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, artifactID, actor)
		return err
	}); err != nil {
		t.Fatalf("apply %+v: %v", ops, err)
	}
}

func wholeCausesAt(t *testing.T, service *Service, site string) []string {
	t.Helper()
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	var causes []string
	for _, whole := range work.Whole {
		if whole.Site == site {
			causes = append(causes, whole.Cause)
		}
	}
	return causes
}

func approvedRenderCauses(t *testing.T, service *Service) []string {
	t.Helper()
	return wholeCausesAt(t, service, "approvedCarry")
}

// TestAResidentCarryRendersTheApprovedVersionOnceAcrossEdits makes two agent edits under an
// approved version another renderer stored. Both refuse to carry the approval across a prose
// change, as the whole-tree carry does, and the block-work count records one whole render of the
// approved version across the two, with the cause other renderer.
func TestAResidentCarryRendersTheApprovedVersionOnceAcrossEdits(t *testing.T) {
	// Not parallel: countRenders records the document renders of the whole process.
	const spec = "Context, original.\n\n:::decision{#d1}\nShip on Friday.\n:::\n"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, spec)
	settleCurrentGeneration(t, service, artifactID)
	approvedNumber := latestVersionNumber(t, service, artifactID)
	approvedText := latestVersionMarkdown(t, service, artifactID)
	if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2`, artifactID, approvedNumber, pmdoc.RendererVersion-1); err != nil {
		t.Fatal(err)
	}
	approveStoredVersion(t, service.store, artifactID, approvedNumber, "alice")
	peer := newRoomPeer(t, service, artifactID, 711, model.Actor{Kind: "user", ID: "reader"}, nil)
	service.startBlockWork()
	agentReplace(t, service, artifactID, "Context, original.", "Context, first edit.")
	room := service.renderingOf(peer.room())
	entry := room.approvedCarry.get(approvedNumber, pmdoc.ServedSchema())
	if entry == nil || entry.text != approvedText {
		t.Fatalf("the first edit kept approved rendering %+v, want version %d's %q", entry, approvedNumber, approvedText)
	}
	renders := countRenders(t)
	agentReplace(t, service, artifactID, "Context, first edit.", "Context, second edit.")
	if got := room.approvedCarry.get(approvedNumber, pmdoc.ServedSchema()); got != entry {
		t.Fatal("the second edit replaced the approved rendering the first edit kept")
	}
	if count := rendersOf(renders(), approvedText); count != 0 {
		t.Fatalf("the second edit rendered the approved version %d times, want none:\n%s", count, renderedList(renders()))
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 1 || causes[0] != wholeCauseOtherRenderer {
		t.Fatalf("the two edits recorded approved-version renders %v, want one with the cause %q", causes, wholeCauseOtherRenderer)
	}
	if reviews, approvals := carriedReviews(t, service.store, artifactID); reviews != 1 || approvals != 0 {
		t.Fatalf("the prose edits left %d reviews and %d carried approvals, want the original review alone", reviews, approvals)
	}
	if got := latestVersionNumber(t, service, artifactID); got != approvedNumber+2 {
		t.Fatalf("two content edits wrote latest version %d, want %d", got, approvedNumber+2)
	}
	if got := latestVersionMarkdown(t, service, artifactID); !strings.Contains(got, "Context, second edit.") || !strings.Contains(got, "Ship on Friday.") {
		t.Fatalf("the stored version is %q, want the second edit and the unchanged decision", got)
	}
}

// TestARespelledApprovedVersionOfThisRendererRestoresNothingAndRendersNothing stores the approved
// version in another spelling than this renderer writes, under this renderer's stamp. An edit back
// to the approved content in this build's spelling carries no approval, as the base carries none,
// and no render of the approved version is recorded.
func TestARespelledApprovedVersionOfThisRendererRestoresNothingAndRendersNothing(t *testing.T) {
	t.Parallel()
	service, artifactID, approved, room := approvedCarryRoomFixture(t, "# Rollout\n\nBody.\n")
	if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2`, artifactID, approved, "Rollout\n=======\n\nBody.\n"); err != nil {
		t.Fatal(err)
	}
	agentReplace(t, service, artifactID, "Body.", "Body, edited.")
	agentReplace(t, service, artifactID, "Body, edited.", "Body.")
	if got := latestVersionMarkdown(t, service, artifactID); got != "# Rollout\n\nBody.\n" {
		t.Fatalf("the edit back stored %q, want this build's spelling of the approved content", got)
	}
	if reviews, _ := carriedReviews(t, service.store, artifactID); reviews != 1 {
		t.Fatalf("the edits left %d reviews, want the original review alone", reviews)
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 0 {
		t.Fatalf("the edits recorded approved-version renders %v, want none", causes)
	}
	if entry := room.approvedCarry.get(approved, pmdoc.ServedSchema()); entry != nil {
		t.Fatalf("the room kept an approved rendering %+v the edits needed no render for", entry)
	}
}

// TestACheckMarkCarriesAndAChangedCheckDoesNotWithOneApprovedRenderEach makes two agent edits in
// a room that opened after the approval: one adds only a check's mark, which carries the
// approval, and the next changes the check's words, which does not, as the whole carry decides.
// Each edit renders the version its approval names once, through the block carry.
func TestACheckMarkCarriesAndAChangedCheckDoesNotWithOneApprovedRenderEach(t *testing.T) {
	t.Parallel()
	service, id, approved, room := approvedCarryRoomFixture(t, "Context.\n\n:::check{#k1 when=\"before_merge\"}\nThe check passes.\n:::\n")
	agentEdit(t, service, id, model.EditOp{Op: "retype", Block: "k1", Type: "check", Attributes: model.EditAttributes{"subject": json.RawMessage(`"code"`)}})
	marked := latestVersionNumber(t, service, id)
	if stored := latestVersionMarkdown(t, service, id); stored != "Context.\n\n:::check{#k1 when=\"before_merge\" subject=\"code\"}\nThe check passes.\n:::\n" {
		t.Fatalf("the mark edit stored %q, want the check with its subject mark alone added", stored)
	}
	if reason, want := approvedReasonAt(t, service, id, marked), fmt.Sprintf(carriedReasonPrefix, approved)+checkMarksCase.change+carriedReasonEnd; reason != want {
		t.Fatalf("the mark edit carried %q, want %q", reason, want)
	}
	if entry := room.approvedCarry.get(approved, pmdoc.ServedSchema()); entry == nil {
		t.Fatalf("the mark edit kept no rendering of approved version %d", approved)
	}
	agentReplace(t, service, id, "The check passes.", "The check fails.")
	if reviews, approvals := carriedReviews(t, service.store, id); reviews != 2 || approvals != 1 {
		t.Fatalf("after the word edit there are %d reviews and %d carried approvals, want the mark edit's carry alone", reviews, approvals)
	}
	if entry := room.approvedCarry.get(marked, pmdoc.ServedSchema()); entry == nil {
		t.Fatalf("the word edit kept no rendering of version %d, which the carried approval names", marked)
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 2 || causes[0] != wholeCauseApprovedVersion || causes[1] != wholeCauseApprovedVersion {
		t.Fatalf("the two edits recorded approved-version renders %v, want one each with the cause %q", causes, wholeCauseApprovedVersion)
	}
	if causes := wholeCausesAt(t, service, "carryVerdict"); len(causes) != 0 {
		t.Fatalf("the edits took the whole carry with causes %v, want the block carry", causes)
	}
}

// TestAnAskDocumentRendersItsApprovedVersionOnceAcrossTwoEdits makes two prose edits of a
// document whose ask block agrees with its node and which holds no check mark. Neither carries the
// approval, as the whole carry decides, and the room renders the approved version once in all.
func TestAnAskDocumentRendersItsApprovedVersionOnceAcrossTwoEdits(t *testing.T) {
	t.Parallel()
	const spec = "Context, original.\n\n:::ask{#q1 urgency=\"low\" multiple=\"false\"}\nWhich day ships?\n\n- Friday: The first.\n- Monday: The second.\n:::\n"
	service, id, approved, room := approvedCarryRoomFixture(t, spec)
	agentReplace(t, service, id, "Context, original.", "Context, first edit.")
	entry := room.approvedCarry.get(approved, pmdoc.ServedSchema())
	if entry == nil {
		t.Fatalf("the first edit kept no rendering of approved version %d", approved)
	}
	agentReplace(t, service, id, "Context, first edit.", "Context, second edit.")
	if got := room.approvedCarry.get(approved, pmdoc.ServedSchema()); got != entry {
		t.Fatal("the second edit replaced the approved rendering the first edit kept")
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 1 || causes[0] != wholeCauseApprovedVersion {
		t.Fatalf("the two edits recorded approved-version renders %v, want one with the cause %q", causes, wholeCauseApprovedVersion)
	}
	if causes := wholeCausesAt(t, service, "carryVerdict"); len(causes) != 0 {
		t.Fatalf("the edits took the whole carry with causes %v, want the block carry", causes)
	}
	if reviews, approvals := carriedReviews(t, service.store, id); reviews != 1 || approvals != 0 {
		t.Fatalf("the prose edits left %d reviews and %d carried approvals, want the original review alone", reviews, approvals)
	}
}

// TestAnOrdinaryRefusalAfterTheCarryKeepsItsApprovedRendering makes a prose edit and its version in
// a checked write step that the service then refuses, as it refuses any insert of a check naming
// ci-ok. The step's schema check passed, so the room keeps the approved version the step's carry
// rendered. The refusal stores no version and carries no approval, and the next prose edit renders
// the approved version no more.
func TestAnOrdinaryRefusalAfterTheCarryKeepsItsApprovedRendering(t *testing.T) {
	t.Parallel()
	const spec = "Context, original.\n\n:::ask{#q1 urgency=\"low\" multiple=\"false\"}\nWhich day ships?\n\n- Friday: The first.\n- Monday: The second.\n:::\n"
	service, id, approved, room := approvedCarryRoomFixture(t, spec)
	approvedText := latestVersionMarkdown(t, service, id)
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	err := joinedWrite(service, func(ctx context.Context) error {
		_, err := UnderWriteSchema(ctx, func() (struct{}, error) {
			if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: "Context, original.", With: "Context, refused edit."}}, actor, nil); err != nil {
				return struct{}{}, err
			}
			if _, err := service.SnapshotVersion(ctx, id, actor); err != nil {
				return struct{}{}, err
			}
			_, err := service.ApplyOps(ctx, id, []model.EditOp{insertRefusedAfterItsText}, actor, nil)
			return struct{}{}, err
		})
		return err
	})
	var invalid *ErrInvalidCICheck
	if !errors.As(err, &invalid) || invalid.BlockID != "refused-check" || invalid.Attribute != "ci_check" {
		t.Fatalf("the step answered %v, want the written tree's ci_check refusal", err)
	}
	entry := room.approvedCarry.get(approved, pmdoc.ServedSchema())
	if entry == nil || entry.text != approvedText {
		t.Fatalf("the refused step kept approved rendering %+v, want version %d's %q", entry, approved, approvedText)
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 1 || causes[0] != wholeCauseApprovedVersion {
		t.Fatalf("the refused step recorded approved-version renders %v, want one with the cause %q", causes, wholeCauseApprovedVersion)
	}
	if got := latestVersionNumber(t, service, id); got != approved {
		t.Fatalf("the refused step left latest version %d, want the approved version %d", got, approved)
	}
	if reviews, approvals := carriedReviews(t, service.store, id); reviews != 1 || approvals != 0 {
		t.Fatalf("the refused step left %d reviews and %d carried approvals, want the original review alone", reviews, approvals)
	}
	agentReplace(t, service, id, "Context, original.", "Context, second edit.")
	if got := room.approvedCarry.get(approved, pmdoc.ServedSchema()); got != entry {
		t.Fatal("the next edit replaced the approved rendering the refused step kept")
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 1 {
		t.Fatalf("the refused step and the next edit recorded approved-version renders %v, want the refused step's one alone", causes)
	}
	if causes := wholeCausesAt(t, service, "carryVerdict"); len(causes) != 0 {
		t.Fatalf("the edits took the whole carry with causes %v, want the block carry", causes)
	}
	if reviews, approvals := carriedReviews(t, service.store, id); reviews != 1 || approvals != 0 {
		t.Fatalf("the next edit left %d reviews and %d carried approvals, want the original review alone", reviews, approvals)
	}
	if got := latestVersionNumber(t, service, id); got != approved+1 {
		t.Fatalf("the next edit wrote latest version %d, want %d", got, approved+1)
	}
	if got := latestVersionMarkdown(t, service, id); !strings.Contains(got, "Context, second edit.") || !strings.Contains(got, "Which day ships?") || strings.Contains(got, "refused") {
		t.Fatalf("the stored version is %q, want the next edit and the unchanged ask, and nothing of the refused step", got)
	}
}

// TestACarryAnInstallOvertakesKeepsNoApprovedRenderingFromItsFirstAttempt installs a different
// schema after the carry has rendered its approved version but before the step's schema check.
// Neither attempt publishes before its check; the original render and each retry render are
// counted with their actual causes, including the approved version rendered again after the install.
func TestACarryAnInstallOvertakesKeepsNoApprovedRenderingFromItsFirstAttempt(t *testing.T) {
	// Not parallel: useCalloutKindUncreatable swaps the block schema of the whole process.
	useCalloutKindUncreatable(t)
	service, id, approved, room := approvedCarryRoomFixture(t, "Context, original.\n\n:::decision{#d1}\nShip on Friday.\n:::\n")
	if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2`, id, approved, pmdoc.RendererVersion-1); err != nil {
		t.Fatal(err)
	}
	before := pmdoc.ServedSchema()
	installed := false
	service.OnWriteSchemaCheckForTest(func() {
		if installed || len(approvedRenderCauses(t, service)) == 0 {
			return
		}
		if entry := room.approvedCarry.get(approved, before); entry != nil {
			t.Fatalf("the unchecked carry published approved version %d", entry.number)
		}
		installed = true
		installRespellingSchema(t)
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	agentReplace(t, service, id, "Context, original.", "Context, edited.")
	if !installed {
		t.Fatal("no install overtook the carry's checked step")
	}
	if entry := room.approvedCarry.get(approved, before); entry != nil {
		t.Fatalf("the discarded carry kept version %d under the earlier schema", entry.number)
	}
	if causes := approvedRenderCauses(t, service); len(causes) != 2 || causes[0] != wholeCauseOtherRenderer || causes[1] != wholeCauseSchemaInstall {
		t.Fatalf("the attempts recorded approved renders %v, want other renderer then schema install", causes)
	}
	if causes := wholeCausesAt(t, service, "carryVerdict"); len(causes) == 0 {
		t.Fatal("the retried carry recorded no whole renders")
	} else {
		for _, cause := range causes {
			if cause != wholeCauseSchemaInstall {
				t.Fatalf("the retried carry recorded cause %q, want schema install", cause)
			}
		}
	}
	if entry := room.approvedCarry.get(approved, pmdoc.ServedSchema()); entry == nil {
		t.Fatal("the accepted retry kept no approved rendering under the installed schema")
	}
	if reviews, approvals := carriedReviews(t, service.store, id); reviews != 1 || approvals != 0 {
		t.Fatalf("the prose edit left %d reviews and %d carried approvals, want the original review alone", reviews, approvals)
	}
}

// TestEachWholeCarryRenderIsCountedOnItsOwnWrite compares the actual render count with the
// per-write recorder while another write's scope is open, including a render that returns an error.
func TestEachWholeCarryRenderIsCountedOnItsOwnWrite(t *testing.T) {
	t.Parallel()
	service := &Service{}
	service.startBlockWork()
	first, second := &liveWrite{}, &liveWrite{}
	first.scope = &blockWorkScope{service: service, write: first}
	second.scope = &blockWorkScope{service: service, write: second}
	firstScope := first.wholeRenderAt("carryVerdict", "a blank empty code block")
	defer firstScope()
	secondScope := second.wholeRenderAt("unrelated", "schema install")
	defer secondScope()
	approved, err := pmdoc.ParseRendering("Context.\n\n:::check{#k1}\nThe check passes.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pmdoc.Render(approved)
	if err != nil {
		t.Fatal(err)
	}
	version, err := pmdoc.ParseRendering("Context.\n\n:::check{#k1 subject=\"code\"}\nThe check passes.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	input := carryInput{approved: approved, approvedText: stored, version: version, renders: first.wholeRenders()}
	var carried bool
	actual, _, _ := pmdoc.RenderActivityForTest(func() {
		_, carried, err = carryVerdict(input)
	})
	if err != nil || !carried || actual < 2 || first.wholeWork != actual || second.wholeWork != 0 {
		t.Fatalf("carry=%t error=%v actual=%d first=%d second=%d; want each actual render on the first write alone", carried, err, actual, first.wholeWork, second.wholeWork)
	}
	input.approved = nil
	failed, _, _ := pmdoc.RenderActivityForTest(func() {
		_, _, err = carryVerdict(input)
	})
	if err == nil || failed != 1 || first.wholeWork != actual+failed || second.wholeWork != 0 {
		t.Fatalf("failed render: error=%v actual=%d first=%d second=%d", err, failed, first.wholeWork, second.wholeWork)
	}
	if causes := wholeCausesAt(t, service, "carryVerdict"); len(causes) != actual+failed {
		t.Fatalf("recorded %d carry renders, want %d", len(causes), actual+failed)
	} else {
		for _, cause := range causes {
			if cause != "a blank empty code block" {
				t.Fatalf("carry render cause=%q, want the first write's cause", cause)
			}
		}
	}
	if causes := wholeCausesAt(t, service, "unrelated"); len(causes) != 0 {
		t.Fatalf("the other write recorded the carry's renders: %v", causes)
	}
}
