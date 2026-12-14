package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// requireCasesNameTheChange fails t unless cases, the cases carryVerdict answered beside change,
// are the cases whose changes change names, in the order it names them: none where nothing
// carried, and otherwise each case's change joined as carryVerdict joins them, closed by
// carriedReasonEnd, so the mechanism a capture records is the verdict's own.
func requireCasesNameTheChange(t *testing.T, name string, cases []store.CarryCase, change string, carried bool) {
	t.Helper()
	if !carried {
		if cases != nil {
			t.Errorf("%s: the verdict carried nothing and named the cases %v", name, cases)
		}
		return
	}
	changes := make([]string, 0, len(cases))
	for _, named := range cases {
		index := slices.IndexFunc(carryCases[:], func(c carryCase) bool { return c.name == named })
		if index < 0 {
			t.Errorf("%s: the verdict named %q, which is no carry case", name, named)
			return
		}
		changes = append(changes, carryCases[index].change)
	}
	if named := strings.Join(changes, ", and ") + carriedReasonEnd; named != change {
		t.Errorf("%s: the verdict named the cases %v, whose changes read %q, beside the change %q", name, cases, named, change)
	}
}

// The verdict names the cases that decided it, each once, in carryCases' order, and those alone: a
// case that took out of both versions only what stands the same in each is not among them, and a
// verdict that carries nothing names none. The same holds over a carried approval (carriedTo),
// whose reason closes on the version compared.
func TestCarryVerdictNamesTheCasesThatDecidedItInCarryCasesOrder(t *testing.T) {
	t.Parallel()
	const prose = "# Rollout\n\nThe service ships behind a flag.\n\n"
	const decided = `:::decision{#d1 replaced="false"}` + "\nWe ship on Friday.\n:::\n"
	const read = `::::decision{#d1 replaced="false"}` + "\nWe ship on Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n"
	const waveAnswered = `:::ask{#wave urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-03T10:00:00Z"}` +
		"\nHow many regions take the first wave?\n\n- One: One region.\n- Two: Two regions.\n:::\n"
	parse := func(markdown string) *pmdoc.Node {
		t.Helper()
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	for _, test := range []struct {
		name              string
		approved, version string
		approverAnswered  map[string]bool
		want              []store.CarryCase
	}{
		{"the attributes dropped", prose + ownDecided + ownBody, prose + ownBare + ownBody, nil,
			[]store.CarryCase{store.CarryCaseAttributeRemoval}},
		{"a reading added under a decision", prose + decided, prose + read, nil, []store.CarryCase{store.CarryCaseReading}},
		{"a reading added and the attributes dropped", prose + decided + "\n" + ownDecided + ownBody, prose + read + "\n" + ownBare + ownBody, nil,
			[]store.CarryCase{store.CarryCaseReading, store.CarryCaseAttributeRemoval}},
		{"readings standing unchanged beside the attributes dropped", prose + read + "\n" + ownDecided + ownBody, prose + read + "\n" + ownBare + ownBody, nil,
			[]store.CarryCase{store.CarryCaseAttributeRemoval}},
		{"the approver's answer to a block added since, the attributes dropped from another", prose + ownDecided + ownBody,
			prose + ownBare + ownBody + "\n" + waveAnswered, map[string]bool{"wave": true},
			[]store.CarryCase{store.CarryCaseAnswer, store.CarryCaseAttributeRemoval}},
		{"a check's marks gained", checksDocument(firstCheck, firstWords, secondCheck), checksDocument(firstCheck+gainedMarks, firstWords, secondCheck), nil,
			[]store.CarryCase{store.CarryCaseCheckMarks}},
		{"prose changed beside the attributes dropped", prose + ownDecided + ownBody, strings.Replace(prose, "a flag", "a switch", 1) + ownBare + ownBody, nil, nil},
	} {
		for _, carriedTo := range []int{0, 7} {
			input := carryInput{approved: parse(test.approved), approvedText: test.approved, version: parse(test.version), approverAnswered: test.approverAnswered, carriedTo: carriedTo}
			_, cases, carried, err := carryVerdict(input)
			if err != nil {
				t.Fatalf("%s: %v", test.name, err)
			}
			if carried != (test.want != nil) || !slices.Equal(cases, test.want) || (cases == nil) != (test.want == nil) {
				t.Errorf("%s, carried to %d: carry %v naming %v, want %v", test.name, carriedTo, carried, cases, test.want)
			}
		}
	}
}

// witnessFixture is what carryNewestApproval read of a version before a structural verdict, in
// each shape a witness records: an ask the approver answered after the approval at a browser
// (wave), one she answered then under an act holding the person scope alone (narrow), an open ask
// (region) and a copy of another document's answered ask (copied); a decisions step's write that
// restored and converted, with every field of decisionStepCases set; and the review it carried, a
// carry of the approval of version 1 to version 3.
func witnessFixture(t *testing.T) (model.ArtifactReview, versionAsks, carryInput) {
	t.Helper()
	approvedAt := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	since := approvedAt.Add(time.Minute)
	origin := 1
	newest := model.ArtifactReview{
		ID: "a7f0c7e2-6b7e-4d1e-9c55-1c1f5b2f7d10", ArtifactID: "doc", Version: 3, State: "approved", CarriesVersion: &origin,
		Actor: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: approvedAt,
	}
	narrow := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "planner", Scopes: []string{model.ScopePerson}}
	answered := func(id string, act *model.ActorAct) model.Ask {
		return model.Ask{ID: id, State: asks.StateAnswered, Answer: &model.AskAnswer{User: "alice", Selected: []string{}, At: since, Act: act}}
	}
	onNode := askNodeAnswer{NodeAnswer: asks.NodeAnswer{Named: true, State: asks.StateAnswered, AnsweredBy: model.CanonicalLogin("alice"), AnsweredAt: &since}}
	block := askNodeOf(t, `:::ask{#wave urgency="med" multiple="false"}`+"\nHow many regions take the first wave?\n:::\n")
	shown := versionAsks{
		nodes: map[string]*pmdoc.Node{"wave": block, "narrow": block, "region": block, "copied": block},
		rows: map[string]model.Ask{
			"wave": answered("wave-ask", nil), "narrow": answered("narrow-ask", narrow), "region": {ID: "region-ask", State: asks.StateOpen},
		},
		answers: map[string]askNodeAnswer{"wave-ask": onNode, "narrow-ask": onNode},
		sources: map[string]copiedSource{"copied": {ask: answered("source-ask", nil), document: "other-doc"}},
	}
	steps := decisionStepCases{
		restore: true, conversion: true,
		restored: map[string]bool{"q1": true}, decisions: map[string]bool{"d1": true},
		restoredShaped: map[string]restoredShape{"q1": {
			added: []string{"dispatch://DOC-1/spec#b-r1"},
			moved: map[string]string{"dispatch://DOC-1/artifact/decisions-md#b-h1": "dispatch://DOC-1/spec#b-h1"},
		}},
		shaped:       map[string][]string{"wave": {"dispatch://DOC-1/spec#b-r2", "dispatch://DOC-1/spec#b-r1"}},
		headingAdded: true,
		pointerLines: []string{"The decisions this spec rests on are in dispatch://DOC-1/artifact/decisions-md."},
	}
	input := carryInput{
		approvedText: "Approved.\n", approverAnswered: approverAnswers(shown, newest), answered: map[string]bool{"wave": true},
		decided: decidedAskBlocks(shown), restored: map[string]bool{"q1": true}, steps: steps,
	}
	return newest, shown, input
}

// sameScope reports whether two scopes hold the same cases and blocks in the same order, an empty
// list and none alike.
func sameScope(a, b CarryScope) bool {
	return slices.Equal(a.Cases, b.Cases) && slices.Equal(a.ApproverAnswered, b.ApproverAnswered) && slices.Equal(a.Answered, b.Answered) &&
		slices.Equal(a.Decided, b.Decided) && slices.Equal(a.RestoreTaken, b.RestoreTaken) && sameStep(a.Step, b.Step)
}

// sameStep reports whether two records of a decisions step's write hold the same, an empty list or
// object and none alike.
func sameStep(a, b CarryStep) bool {
	return a.Restore == b.Restore && a.Conversion == b.Conversion && a.HeadingAdded == b.HeadingAdded &&
		slices.Equal(a.Restored, b.Restored) && slices.Equal(a.Decisions, b.Decisions) && slices.Equal(a.PointerLines, b.PointerLines) &&
		maps.EqualFunc(a.Shaped, b.Shaped, slices.Equal[[]string]) &&
		maps.EqualFunc(a.RestoredShaped, b.RestoredShaped, func(x, y CarryRestoredShape) bool {
			return slices.Equal(x.Added, y.Added) && maps.Equal(x.Moved, y.Moved)
		})
}

// witnessMember is raw with the member path names changed by change, which answers the new value
// and whether the member stays: path is object keys and list indexes from the witness's top.
func witnessMember(t *testing.T, raw json.RawMessage, change func(any) (any, bool), path ...any) json.RawMessage {
	t.Helper()
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	parent := root
	for _, step := range path[:len(path)-1] {
		switch key := step.(type) {
		case string:
			parent = parent.(map[string]any)[key]
		case int:
			parent = parent.([]any)[key]
		}
	}
	key := path[len(path)-1].(string)
	object := parent.(map[string]any)
	if value, stays := change(object[key]); stays {
		object[key] = value
	} else {
		delete(object, key)
	}
	changed, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

// A structural carry's witness records what the carry read in explicit members, and reproduces
// from them alone the scope the carry decided on: the approver's answers given after the approval
// under an act that could approve (answeredByApprover's rule, as approverAnswers applied it), the
// decided asks, the asks whose readings the reading case weighed, the restored blocks restoreCase
// took out and every field of the decisions step's write, bound to both versions by key and
// Markdown digest and to the review carried and its time. A witness lacking any member, or holding
// null where a carry writes a value, is refused: the narrow agent's answer with its act gone would
// otherwise read as the person's own at a browser, and grant what the act could not.
func TestAStructuralWitnessReproducesTheScopeTheCarryDecidedOn(t *testing.T) {
	t.Parallel()
	newest, shown, input := witnessFixture(t)
	cases := []store.CarryCase{store.CarryCaseAnswer, store.CarryCaseRestore, store.CarryCaseConversion}
	capture, err := structuralCapture("doc", 4, "Candidate.\n", newest, shown, input, cases)
	if err != nil {
		t.Fatal(err)
	}
	if capture.mechanism != store.CarryStructural || capture.compared != newest.Version || !slices.Equal(capture.cases, cases) {
		t.Fatalf("the capture records %s %v comparing version %d, want structural %v comparing version %d", capture.mechanism, capture.cases, capture.compared, cases, newest.Version)
	}
	scope, err := CarryWitnessScope(store.CarryWitness{ReviewID: "carried", WitnessRevision: CarryWitnessRevision, Witness: capture.witness})
	if err != nil {
		t.Fatalf("read the witness: %v\n%s", err, capture.witness)
	}
	want := CarryScope{
		Cases: cases, ApproverAnswered: heldIDs(input.approverAnswered), Answered: heldIDs(input.answered),
		Decided: heldIDs(input.decided), RestoreTaken: heldIDs(input.restored),
		Step: CarryStep{
			Restore: true, Conversion: true, Restored: []string{"q1"}, Decisions: []string{"d1"},
			RestoredShaped: map[string]CarryRestoredShape{"q1": {
				Added: []string{"dispatch://DOC-1/spec#b-r1"},
				Moved: map[string]string{"dispatch://DOC-1/artifact/decisions-md#b-h1": "dispatch://DOC-1/spec#b-h1"},
			}},
			Shaped:       map[string][]string{"wave": {"dispatch://DOC-1/spec#b-r2", "dispatch://DOC-1/spec#b-r1"}},
			HeadingAdded: true,
			PointerLines: []string{"The decisions this spec rests on are in dispatch://DOC-1/artifact/decisions-md."},
		},
	}
	if !slices.Equal(want.ApproverAnswered, []string{"wave"}) || !slices.Equal(want.Decided, []string{"copied", "narrow", "wave"}) {
		t.Fatalf("the fixture's carry decided on the approver's answers %v and the decided asks %v, want [wave] and [copied narrow wave]", want.ApproverAnswered, want.Decided)
	}
	if !sameScope(scope, want) {
		t.Fatalf("the witness reproduces the scope\n%+v\nwant the carry's\n%+v", scope, want)
	}
	recorded, err := decodeCarryWitness(capture.witness)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(markdown string) string {
		sum := sha256.Sum256([]byte(markdown))
		return hex.EncodeToString(sum[:])
	}
	if recorded.Candidate != (witnessVersion{ArtifactID: "doc", Version: 4, MarkdownSHA256: digest("Candidate.\n")}) ||
		recorded.Compared != (witnessVersion{ArtifactID: "doc", Version: 3, MarkdownSHA256: digest("Approved.\n")}) {
		t.Fatalf("the witness refers to the candidate %+v and the compared version %+v, want versions 4 and 3 of doc with their Markdown's digests", recorded.Candidate, recorded.Compared)
	}
	if got := recorded.Newest; got.ID != newest.ID || got.Version != 3 || got.OriginVersion != 1 || got.ActorKind != "user" || got.ActorID != "alice" || !got.GivenAt.Equal(newest.CreatedAt) {
		t.Fatalf("the witness names the review it carried as %+v, want %s of version 3, carrying version 1, given by alice at %s", got, newest.ID, newest.CreatedAt)
	}

	// The asks are recorded by block id in order: copied, narrow, region, wave.
	gone := func(any) (any, bool) { return nil, false }
	null := func(any) (any, bool) { return nil, true }
	for _, test := range []struct {
		name   string
		change func(any) (any, bool)
		path   []any
	}{
		{"no asks", gone, []any{"asks"}},
		{"null asks", null, []any{"asks"}},
		{"no cases", gone, []any{"cases"}},
		{"no candidate", gone, []any{"candidate"}},
		{"no digest of the compared version", gone, []any{"compared", "markdown_sha256"}},
		{"no time of the review carried", gone, []any{"newest_review", "given_at"}},
		{"no approver", gone, []any{"newest_review", "actor_id"}},
		{"no decisions step", gone, []any{"decision_step"}},
		{"no restore phase", gone, []any{"decision_step", "restore"}},
		{"no conversion phase", gone, []any{"decision_step", "conversion"}},
		{"no restored blocks", gone, []any{"decision_step", "restored"}},
		{"no decisions", gone, []any{"decision_step", "decisions"}},
		{"no restored shapes", gone, []any{"decision_step", "restored_shaped"}},
		{"no moved pointers of a restored shape", gone, []any{"decision_step", "restored_shaped", "q1", "moved"}},
		{"no shaped pointers", gone, []any{"decision_step", "shaped"}},
		{"null shaped pointers", null, []any{"decision_step", "shaped"}},
		{"no heading mark", gone, []any{"decision_step", "heading_added"}},
		{"no pointer lines", gone, []any{"decision_step", "pointer_lines"}},
		{"no answer of an answered ask", gone, []any{"asks", 3, "answer"}},
		{"no act of the narrow agent's answer", gone, []any{"asks", 1, "answer", "act"}},
		{"no scopes of that act", gone, []any{"asks", 1, "answer", "act", "scopes"}},
		{"null scopes of that act", null, []any{"asks", 1, "answer", "act", "scopes"}},
		{"no row state", gone, []any{"asks", 3, "row_state"}},
		{"no reading mark", gone, []any{"asks", 3, "reading_answered"}},
		{"no restored blocks taken out", gone, []any{"restore_taken"}},
	} {
		lacking := witnessMember(t, capture.witness, test.change, test.path...)
		if scope, err := CarryWitnessScope(store.CarryWitness{ReviewID: "carried", WitnessRevision: CarryWitnessRevision, Witness: lacking}); !errors.Is(err, ErrCarryWitness) {
			t.Errorf("a witness with %s reads as %+v (%v), want it refused with ErrCarryWitness", test.name, scope, err)
		}
	}
	if _, err := CarryWitnessScope(store.CarryWitness{ReviewID: "carried", WitnessRevision: CarryWitnessRevision + 1, Witness: capture.witness}); !errors.Is(err, ErrCarryWitness) {
		t.Errorf("a witness of another revision reads (%v), want it refused with ErrCarryWitness", err)
	}
}

// carriedReviewAt is the id of the review Dispatch carried to version number of artifactID.
func carriedReviewAt(t *testing.T, database *store.Store, artifactID string, number int) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		select id::text from artifact_reviews
		where artifact_id = $1 and version = $2 and state = 'approved' and carries_version is not null
	`, artifactID, number).Scan(&id); err != nil {
		t.Fatalf("read the review carried to version %d: %v", number, err)
	}
	return id
}

// requireCarryCapture fails t unless reviewID's capture records mechanism, cases and compared, and
// holds a witness exactly where the mechanism is structural, which it answers read
// (CarryWitnessScope); a same-text restore answers the zero scope.
func requireCarryCapture(t *testing.T, database *store.Store, reviewID string, mechanism store.CarryMechanism, cases []store.CarryCase, compared int) CarryScope {
	t.Helper()
	ctx := context.Background()
	capture, captured, err := store.ReadReviewCapture(ctx, database.Pool, reviewID)
	if err != nil || !captured {
		t.Fatalf("read the capture of review %s: found %v, %v", reviewID, captured, err)
	}
	if capture.Mechanism != mechanism || !slices.Equal(capture.StructuralCases, cases) || capture.ComparedVersion != compared {
		t.Fatalf("review %s's capture records %s %v comparing version %d, want %s %v comparing version %d",
			reviewID, capture.Mechanism, capture.StructuralCases, capture.ComparedVersion, mechanism, cases, compared)
	}
	witness, witnessed, err := store.ReadCarryWitness(ctx, database.Pool, reviewID)
	if err != nil {
		t.Fatalf("read the witness of review %s: %v", reviewID, err)
	}
	if witnessed != (mechanism == store.CarryStructural) {
		t.Fatalf("review %s, carried by %s, holds a witness %v", reviewID, mechanism, witnessed)
	}
	if !witnessed {
		return CarryScope{}
	}
	scope, err := CarryWitnessScope(witness)
	if err != nil {
		t.Fatalf("read the witness of review %s: %v", reviewID, err)
	}
	if !slices.Equal(scope.Cases, cases) {
		t.Fatalf("review %s's witness names the cases %v, want its capture's %v", reviewID, scope.Cases, cases)
	}
	return scope
}

// Each carry records, beside the review it writes, how it carried and the version it compared, as
// carryNewestApproval decided both, and a structural carry its witness; the carry itself, its
// reason and the version it names are those it held before. R10's case carries alice's approval
// across the answer state a named version drops, then a version restoring that version's text
// carries it as a same-text restore compared with the version it restores, which is not the
// version alice approved that carries_version and the reason name. The answer case, the check
// marks' case, the restore's case and the conversion's each record their case and the version the
// person or a carry approved, and the answer case's witness keeps the scope it carried under
// once the approver answers another ask, while a scope read from the asks as they stand then
// grows. A restore's witness keeps its step's write once a later conversion writes another.
func TestEachCarryRecordsItsMechanismTheVersionItComparedAndItsWitness(t *testing.T) {
	t.Parallel()
	t.Run("R10's case, then a restore of the text it carried to", func(t *testing.T) {
		t.Parallel()
		service, artifactID, approved := approvedBeforeOneBuild(t, "")
		dropped := namedVersionByTheAgent(t, service, artifactID, "The state dropped")
		if reason := approvedReasonAt(t, service, artifactID, dropped); reason != attributeRemovalReason(approved) {
			t.Fatalf("the review carried to version %d reads %q, want %q", dropped, reason, attributeRemovalReason(approved))
		}
		scope := requireCarryCapture(t, service.store, carriedReviewAt(t, service.store, artifactID, dropped),
			store.CarryStructural, []store.CarryCase{store.CarryCaseAttributeRemoval}, approved)
		if want := (CarryScope{Cases: []store.CarryCase{store.CarryCaseAttributeRemoval}, Decided: []string{"ask-1"}}); !sameScope(scope, want) {
			t.Fatalf("the witness of the carry to version %d reproduces %+v, want bob's answer decided and no answer of alice's: %+v", dropped, scope, want)
		}

		agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
		edit := func(find, with string) int {
			t.Helper()
			if err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, agent, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, artifactID, agent)
				return err
			}); err != nil {
				t.Fatalf("replace %q with %q: %v", find, with, err)
			}
			return latestVersionNumber(t, service, artifactID)
		}
		edit("Context", "Context, edited")
		restored := edit("Context, edited", "Context")
		want := fmt.Sprintf("Carried forward from the approval of version %d: this version's text is version %d's, unchanged, which that approval was carried to.", approved, dropped)
		if reason := approvedReasonAt(t, service, artifactID, restored); reason != want {
			t.Fatalf("the review carried to version %d reads %q, want %q", restored, reason, want)
		}
		requireCarriesVersion(t, service.store, artifactID, restored, approved)
		requireCarryCapture(t, service.store, carriedReviewAt(t, service.store, artifactID, restored), store.CarrySameTextRestore, nil, dropped)
	})

	t.Run("the answer case, whose witness keeps its scope once the approver answers again", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		service, artifactID := seedIndexedShipAsk(t, "ship")
		database := service.store
		approved := latestVersionNumber(t, service, artifactID)
		approveStoredVersion(t, database, artifactID, approved, "alice")
		var approvedAt time.Time
		if err := database.Pool.QueryRow(ctx, `select created_at from artifact_reviews where artifact_id = $1`, artifactID).Scan(&approvedAt); err != nil {
			t.Fatalf("read when alice approved: %v", err)
		}
		text, err := service.Text(ctx, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := joinedReplaceText(service, artifactID, text+"\n"+waveBlock, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}); err != nil {
			t.Fatalf("the agent's addition of the block: %v", err)
		}
		settleCurrentGeneration(t, service, artifactID)
		answerActAsk(t, service, artifactID, "wave", model.AskAnswer{User: "alice", Selected: []string{"One"}, At: approvedAt.Add(time.Second)})
		settleCurrentGeneration(t, service, artifactID)
		answered := latestVersionNumber(t, service, artifactID)
		if reason, want := approvedReasonAt(t, service, artifactID, answered), fmt.Sprintf(carriedReasonPrefix, approved)+answerCase.change+carriedReasonEnd; reason != want {
			t.Fatalf("the review carried to version %d reads %q, want %q", answered, reason, want)
		}
		reviewID := carriedReviewAt(t, database, artifactID, answered)
		original := CarryScope{Cases: []store.CarryCase{store.CarryCaseAnswer}, ApproverAnswered: []string{"wave"}, Decided: []string{"wave"}}
		if scope := requireCarryCapture(t, database, reviewID, store.CarryStructural, original.Cases, approved); !sameScope(scope, original) {
			t.Fatalf("the witness of the carry to version %d reproduces %+v, want %+v", answered, scope, original)
		}

		// Alice answers the other ask after her approval: the asks as they stand now would hold
		// both blocks hers.
		answerActAsk(t, service, artifactID, "ship", model.AskAnswer{User: "alice", Selected: []string{"Ship"}, At: approvedAt.Add(2 * time.Second)})
		settleCurrentGeneration(t, service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest <= answered {
			t.Fatalf("alice's second answer left the document at version %d, want a version past %d", latest, answered)
		}
		if scope := requireCarryCapture(t, database, reviewID, store.CarryStructural, original.Cases, approved); !sameScope(scope, original) {
			t.Fatalf("once alice answered again, the witness of the carry to version %d reproduces %+v, want the scope it carried under, %+v", answered, scope, original)
		}
		stored, _, err := store.ReadCarryWitness(ctx, database.Pool, reviewID)
		if err != nil {
			t.Fatal(err)
		}
		live, err := decodeCarryWitness(stored.Witness)
		if err != nil {
			t.Fatal(err)
		}
		for index, recorded := range live.Asks {
			ask := blockAskOn(t, service, artifactID, recorded.BlockID)
			live.Asks[index].State, live.Asks[index].Answer = ask.State, nil
			if ask.Answer != nil {
				live.Asks[index].Answer = &witnessAnswer{User: ask.Answer.User, At: ask.Answer.At}
			}
		}
		if got := live.scope().ApproverAnswered; !slices.Equal(got, []string{"ship", "wave"}) {
			t.Fatalf("the approver's answers read from the asks as they stand now are %v, want [ship wave]: the control shows a later answer would change a scope read live", got)
		}
	})

	t.Run("the check marks' case", func(t *testing.T) {
		t.Parallel()
		database, service, artifactID := seededChecksDocument(t, checksDocument(firstCheck, firstWords, secondCheck))
		approveStoredVersion(t, database, artifactID, 1, "alice")
		edited, err := pmdoc.Parse(checksDocument(firstCheck+gainedMarks, firstWords, secondCheck))
		if err != nil {
			t.Fatal(err)
		}
		editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return edited })
		if named := namedVersionByTheAgent(t, service, artifactID, "Named by the agent"); named != 2 {
			t.Fatalf("the latest version is %d after the named version, want 2", named)
		}
		requireCarriesVersion(t, database, artifactID, 2, 1)
		cases := []store.CarryCase{store.CarryCaseCheckMarks}
		if scope := requireCarryCapture(t, database, carriedReviewAt(t, database, artifactID, 2), store.CarryStructural, cases, 1); !sameScope(scope, CarryScope{Cases: cases}) {
			t.Fatalf("the witness of the carry to version 2 reproduces %+v, want its case alone", scope)
		}
	})

	t.Run("the restore's case, then the conversion's", func(t *testing.T) {
		t.Parallel()
		const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n\n"
		const block = ":::ask{#q-h urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
		issue := newRestoreIssue(t, head+block)
		ask := issue.answer(issue.spec, "q-h", "The base release.")
		approved := issue.approveLatest(issue.spec)
		issue.replace(issue.spec, head)
		if result := issue.run(false); len(result.Restored) != 1 || result.SpecApproval != "carried" {
			t.Fatalf("the restore did %+v, want the ask restored and the approval of version %d carried", result, approved)
		}
		restored := latestVersionNumber(t, issue.service, issue.spec)
		restoreReview := carriedReviewAt(t, issue.database, issue.spec, restored)
		restoreScope := requireCarryCapture(t, issue.database, restoreReview, store.CarryStructural, []store.CarryCase{store.CarryCaseRestore}, approved)
		if step := restoreScope.Step; !step.Restore || step.Conversion || !step.HeadingAdded || !slices.Equal(step.Restored, []string{"q-h"}) ||
			len(step.Decisions) != 0 || len(step.Shaped) != 0 || !slices.Equal(restoreScope.RestoreTaken, []string{"q-h"}) {
			t.Fatalf("the restore's witness reproduces %+v, want its write's restore of q-h under the heading it added, and no conversion", restoreScope)
		}

		issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+
			"## The base release writes the corpus\n\nIts corpus is the one we measured. This shapes dispatch://DOC-1/spec#b-r1. "+
			"Decided in dispatch://DOC-1/ask/"+ask+".\n")
		if result := issue.run(true); result.SpecApproval != "carried" || result.Readings != 1 {
			t.Fatalf("the conversion did %+v, want one reading written and the approval carried", result)
		}
		converted := latestVersionNumber(t, issue.service, issue.spec)
		requireCarriesVersion(t, issue.database, issue.spec, converted, approved)
		convertedScope := requireCarryCapture(t, issue.database, carriedReviewAt(t, issue.database, issue.spec, converted),
			store.CarryStructural, []store.CarryCase{store.CarryCaseReading, store.CarryCaseConversion}, restored)
		if step := convertedScope.Step; !step.Conversion || !slices.Equal(step.Shaped["q-h"], []string{"dispatch://DOC-1/spec#b-r1"}) ||
			!slices.Equal(convertedScope.Answered, []string{"q-h"}) {
			t.Fatalf("the conversion's witness reproduces %+v, want its write's pointer on q-h and q-h's reading weighed", convertedScope)
		}
		if again := requireCarryCapture(t, issue.database, restoreReview, store.CarryStructural, []store.CarryCase{store.CarryCaseRestore}, approved); !sameScope(again, restoreScope) {
			t.Fatalf("once the conversion wrote, the restore's witness reproduces %+v, want the scope it carried under, %+v", again, restoreScope)
		}
	})
}
