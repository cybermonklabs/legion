package docs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A carried review's capture records how the carry decided, so that a later release tells a
// same-text restore from each named structural carry and reproduces a structural carry's
// permission scope from recorded data alone: the reason names the version the person approved
// and, for a chain, the version compared, in words no code reads, and the restore's and the
// conversion's step marks (decisionStepCases) and the answers the answer case weighed live nowhere
// once the carry's transaction ends. The capture holds no verdict of its own: a structural
// witness attests nothing, and the carry decides as it did without one.

// CarryWitnessRevision is the layout of the structural witness this build writes (carryWitness),
// which artifact_review_carry_witness.witness_revision records beside it.
const CarryWitnessRevision = 1

// ErrCarryWitness is wrapped by every refusal to read a structural witness (CarryWitnessScope).
var ErrCarryWitness = errors.New("dispatch: unreadable carry witness")

// carryCapture is how a carry carried its approval, prepared where the carry decides, in its read
// phase, and queued under the id of the review it writes on that review's batch (queueReview):
// the mechanism, the version the carry compared the new version with - the newest review's own
// version, A, which differs from the version carries_version records where that review is itself
// a carry - and, for a structural carry, the cases that decided it and its encoded witness.
type carryCapture struct {
	mechanism store.CarryMechanism
	cases     []store.CarryCase
	compared  int
	witness   json.RawMessage
}

// sameTextCapture is the capture of a carry to a version holding the text of version compared
// (restoresApprovedText), which records no witness.
func sameTextCapture(compared int) carryCapture {
	return carryCapture{mechanism: store.CarrySameTextRestore, compared: compared}
}

// queue queues the capture's rows on b under reviewID, the id of the review b inserts.
func (c carryCapture) queue(b *store.WriteBatch, reviewID string) {
	store.QueueReviewCapture(b, store.ReviewCapture{
		ReviewID: reviewID, Mechanism: c.mechanism, StructuralCases: c.cases, ComparedVersion: c.compared,
	})
	if c.witness != nil {
		store.QueueCarryWitness(b, store.CarryWitness{ReviewID: reviewID, WitnessRevision: CarryWitnessRevision, Witness: c.witness})
	}
}

// structuralCapture prepares the capture of the carry of newest, the approval of version A, to
// version number of artifactID, written as markdown, that the carry cases decided (carryVerdict):
// what carryNewestApproval read and gave the verdict (shown, input) beside the cases the verdict
// named. The witness refers to both versions by their version-source key and the SHA-256 of the
// markdown each is stored with, rather than copying their trees.
func structuralCapture(artifactID string, number int, markdown string, newest model.ArtifactReview, shown versionAsks, input carryInput, cases []store.CarryCase) (carryCapture, error) {
	witness := carryWitness{
		Candidate: versionReference(artifactID, number, markdown),
		Compared:  versionReference(artifactID, newest.Version, input.approvedText),
		Newest: witnessReview{
			ID: newest.ID, Version: newest.Version, OriginVersion: approvalOrigin(newest),
			ActorKind: newest.Actor.Kind, ActorID: newest.Actor.ID, GivenAt: newest.CreatedAt,
		},
		Cases:        cases,
		Step:         carryStepOf(input.steps),
		Asks:         witnessAsksOf(shown, input.answered),
		RestoreTaken: heldIDs(input.restored),
	}
	encoded, err := json.Marshal(witness)
	if err != nil {
		return carryCapture{}, fmt.Errorf("encode the witness of the carry to version %d of %s: %w", number, artifactID, err)
	}
	return carryCapture{mechanism: store.CarryStructural, cases: cases, compared: newest.Version, witness: encoded}, nil
}

// carryWitness is revision 1 of a structural carry's witness. Every member is written, an empty
// list or object included, and a reading refuses a witness lacking one (requireMembers), so a
// witness that lost a fact never reads as that fact's zero value: an act read as absent would
// read as the person's own answer at a browser, which holds every scope.
type carryWitness struct {
	// Candidate is the version the carry approved, Compared the version it compared it with.
	Candidate witnessVersion `json:"candidate"`
	Compared  witnessVersion `json:"compared"`
	// Newest is the review the carry carried; its time is the permission-time boundary the answer
	// case weighs each answer against.
	Newest witnessReview     `json:"newest_review"`
	Cases  []store.CarryCase `json:"cases"`
	Step   CarryStep         `json:"decision_step"`
	// Asks is each ask block of the candidate as the carry read it, by block id.
	Asks []witnessAsk `json:"asks"`
	// RestoreTaken is each block the restore wrote that restoreCase took out of both versions
	// (restoredAskBlocks), which the carry decided on the two trees.
	RestoreTaken []string `json:"restore_taken"`
}

// witnessVersion refers to one stored version: its version source's key, and the SHA-256 of the
// markdown the version is stored with, which a version source binds too.
type witnessVersion struct {
	ArtifactID     string `json:"artifact_id"`
	Version        int    `json:"version"`
	MarkdownSHA256 string `json:"markdown_sha256"`
}

// witnessReview is the review a carry carried: its id and version, the version the person approved
// (approvalOrigin), who gave it and when.
type witnessReview struct {
	ID            string    `json:"id"`
	Version       int       `json:"version"`
	OriginVersion int       `json:"origin_version"`
	ActorKind     string    `json:"actor_kind"`
	ActorID       string    `json:"actor_id"`
	GivenAt       time.Time `json:"given_at"`
}

// The two ways an ask block of a version is backed (witnessAsk.HeldBy): a row of its own document
// indexes it, or it is a copy of another document's ask.
const (
	heldByRow  = "row"
	heldByCopy = "copy"
)

// witnessAsk is one ask block of the candidate as the carry read it: the ask that backs it, its
// state as its row holds it (decidedAskBlocks reads it) and as its node holds it with its answer
// (approverAnswers reads them), and whether the reading case weighed its readings as a decided
// ask's (answeredAskBlocks).
type witnessAsk struct {
	BlockID         string         `json:"block_id"`
	AskID           string         `json:"ask_id"`
	HeldBy          string         `json:"held_by"`
	SourceDocument  string         `json:"source_document"`
	RowState        string         `json:"row_state"`
	State           string         `json:"state"`
	Answer          *witnessAnswer `json:"answer"`
	ReadingAnswered bool           `json:"reading_answered"`
}

// witnessAnswer is who answered an ask, when, and under which act: null for the person themselves,
// who holds every scope (model.ActorAct.Holds).
type witnessAnswer struct {
	User string      `json:"user"`
	At   time.Time   `json:"at"`
	Act  *witnessAct `json:"act"`
}

// witnessAct is the act an agent made an answer under, as the answer recorded it when it was made.
type witnessAct struct {
	Session       string   `json:"session"`
	SessionProven bool     `json:"session_proven"`
	TokenID       string   `json:"token_id"`
	TokenName     string   `json:"token_name"`
	Scopes        []string `json:"scopes"`
}

// CarryStep is what a decisions step's own write added, as a structural carry's witness records
// it: every field of decisionStepCases, its sets as block ids in order.
type CarryStep struct {
	Restore        bool                          `json:"restore"`
	Conversion     bool                          `json:"conversion"`
	Restored       []string                      `json:"restored"`
	Decisions      []string                      `json:"decisions"`
	RestoredShaped map[string]CarryRestoredShape `json:"restored_shaped"`
	Shaped         map[string][]string           `json:"shaped"`
	HeadingAdded   bool                          `json:"heading_added"`
	PointerLines   []string                      `json:"pointer_lines"`
}

// CarryRestoredShape is restoredShape as a witness records it.
type CarryRestoredShape struct {
	Added []string          `json:"added"`
	Moved map[string]string `json:"moved"`
}

// CarryScope is a structural carry's permission scope as its witness reproduces it
// (CarryWitnessScope): the cases that decided, in their order, and what each was allowed to take
// out of the two versions beside what their trees hold - the blocks whose asks the approver answered
// after the approval (answerCase), the blocks whose readings read a decided ask (readingCase), the
// blocks whose asks hold an answer (conversionCase's pointers), the restored blocks restoreCase took
// out, and the decisions step's own write - each list of block ids in order.
type CarryScope struct {
	Cases            []store.CarryCase
	ApproverAnswered []string
	Answered         []string
	Decided          []string
	RestoreTaken     []string
	Step             CarryStep
}

// CarryWitnessScope reproduces the permission scope of the carry whose witness is witness, from the
// witness alone: it reads no row, so an answer, an ask's state or a decisions step's write that
// came after the carry changes nothing it answers. It refuses, wrapping ErrCarryWitness, a witness
// of another revision and one lacking a member or holding a value no carry writes, rather than
// read a missing fact as its zero value.
func CarryWitnessScope(witness store.CarryWitness) (CarryScope, error) {
	if witness.WitnessRevision != CarryWitnessRevision {
		return CarryScope{}, fmt.Errorf("%w: review %s's witness is of revision %d, and this build reads revision %d",
			ErrCarryWitness, witness.ReviewID, witness.WitnessRevision, CarryWitnessRevision)
	}
	decoded, err := decodeCarryWitness(witness.Witness)
	if err != nil {
		return CarryScope{}, fmt.Errorf("%w: review %s's witness %w", ErrCarryWitness, witness.ReviewID, err)
	}
	return decoded.scope(), nil
}

// scope is the witness's permission scope: the blocks each case takes out, by the rules the carry
// applied to what it read (answeredByApprover, decidedAskBlocks, answeredAskBlocks), applied here
// to what the witness recorded of it.
func (w carryWitness) scope() CarryScope {
	newest := model.ArtifactReview{Actor: model.Actor{Kind: w.Newest.ActorKind, ID: w.Newest.ActorID}, CreatedAt: w.Newest.GivenAt}
	scope := CarryScope{Cases: slices.Clone(w.Cases), RestoreTaken: slices.Clone(w.RestoreTaken), Step: w.Step}
	for _, ask := range w.Asks {
		if ask.HeldBy == heldByRow && answeredByApprover(ask.shown(), newest) {
			scope.ApproverAnswered = append(scope.ApproverAnswered, ask.BlockID)
		}
		if ask.ReadingAnswered {
			scope.Answered = append(scope.Answered, ask.BlockID)
		}
		if ask.RowState == asks.StateAnswered {
			scope.Decided = append(scope.Decided, ask.BlockID)
		}
	}
	return scope
}

// shown is the ask as its node held it when the carry read it, with its answer's user, time and act.
func (a witnessAsk) shown() model.Ask {
	ask := model.Ask{ID: a.AskID, State: a.State}
	if a.Answer == nil {
		return ask
	}
	ask.Answer = &model.AskAnswer{User: a.Answer.User, At: a.Answer.At}
	if act := a.Answer.Act; act != nil {
		ask.Answer.Act = &model.ActorAct{
			Session: act.Session, SessionProven: act.SessionProven, TokenID: act.TokenID, TokenName: act.TokenName, Scopes: act.Scopes,
		}
	}
	return ask
}

// decodeCarryWitness reads raw as a revision 1 witness, refusing one that lacks a member or holds
// a value no carry writes.
func decodeCarryWitness(raw json.RawMessage) (carryWitness, error) {
	var members any
	if err := json.Unmarshal(raw, &members); err != nil {
		return carryWitness{}, fmt.Errorf("is no JSON: %w", err)
	}
	if err := requireMembers(members, reflect.TypeFor[carryWitness](), "witness"); err != nil {
		return carryWitness{}, err
	}
	var witness carryWitness
	if err := json.Unmarshal(raw, &witness); err != nil {
		return carryWitness{}, fmt.Errorf("does not decode: %w", err)
	}
	if err := witness.check(); err != nil {
		return carryWitness{}, err
	}
	return witness, nil
}

// requireMembers refuses value, a decoded member at of a witness, unless it holds every member of
// typ's JSON fields, at every depth: an object each of its fields' members, a list and an object of
// values each value as typ's element. Only a pointer field may hold null.
func requireMembers(value any, typ reflect.Type, at string) error {
	if typ.Kind() == reflect.Pointer {
		if value == nil {
			return nil
		}
		typ = typ.Elem()
	}
	if value == nil {
		return fmt.Errorf("holds %s null", at)
	}
	switch {
	case typ == reflect.TypeFor[time.Time]():
		if _, text := value.(string); !text {
			return fmt.Errorf("holds %s as no time", at)
		}
	case typ.Kind() == reflect.Struct:
		object, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("holds %s as no object", at)
		}
		for index := range typ.NumField() {
			field := typ.Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			member, held := object[name]
			if !held {
				return fmt.Errorf("holds no %s.%s", at, name)
			}
			if err := requireMembers(member, field.Type, at+"."+name); err != nil {
				return err
			}
		}
	case typ.Kind() == reflect.Slice:
		list, isList := value.([]any)
		if !isList {
			return fmt.Errorf("holds %s as no list", at)
		}
		for index, item := range list {
			if err := requireMembers(item, typ.Elem(), fmt.Sprintf("%s[%d]", at, index)); err != nil {
				return err
			}
		}
	case typ.Kind() == reflect.Map:
		object, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("holds %s as no object", at)
		}
		for key, item := range object {
			if err := requireMembers(item, typ.Elem(), at+"."+key); err != nil {
				return err
			}
		}
	}
	return nil
}

// check refuses a witness holding a value no carry writes.
func (w carryWitness) check() error {
	for _, version := range []struct {
		name      string
		reference witnessVersion
	}{{"candidate", w.Candidate}, {"compared", w.Compared}} {
		digest, err := hex.DecodeString(version.reference.MarkdownSHA256)
		if version.reference.ArtifactID == "" || version.reference.Version < 1 || err != nil || len(digest) != sha256.Size {
			return fmt.Errorf("refers to its %s version as %+v", version.name, version.reference)
		}
	}
	newest := w.Newest
	if newest.ID == "" || newest.Version < 1 || newest.OriginVersion < 1 || newest.ActorKind == "" || newest.ActorID == "" || newest.GivenAt.IsZero() {
		return fmt.Errorf("names the review it carried as %+v", newest)
	}
	if len(w.Cases) == 0 {
		return errors.New("names no case")
	}
	for index, name := range w.Cases {
		if !slices.Contains(store.CarryCases, name) || slices.Contains(w.Cases[:index], name) {
			return fmt.Errorf("names the cases %v, %q among them no case or named twice", w.Cases, name)
		}
	}
	blocks := make(map[string]bool, len(w.Asks))
	for _, ask := range w.Asks {
		if err := ask.check(); err != nil {
			return fmt.Errorf("records the block %q %w", ask.BlockID, err)
		}
		if blocks[ask.BlockID] {
			return fmt.Errorf("records the block %q twice", ask.BlockID)
		}
		blocks[ask.BlockID] = true
	}
	for _, id := range w.RestoreTaken {
		if !slices.Contains(w.Step.Restored, id) {
			return fmt.Errorf("takes out the block %q, which the step's write did not restore", id)
		}
	}
	return nil
}

// check refuses an ask a carry did not read so.
func (a witnessAsk) check() error {
	switch {
	case a.BlockID == "" || a.AskID == "":
		return fmt.Errorf("backed by the ask %q", a.AskID)
	case a.HeldBy == heldByRow && a.SourceDocument != "", a.HeldBy == heldByCopy && a.SourceDocument == "",
		a.HeldBy != heldByRow && a.HeldBy != heldByCopy:
		return fmt.Errorf("held by %q from %q", a.HeldBy, a.SourceDocument)
	case !slices.Contains(asks.States, a.RowState) || !slices.Contains(asks.States, a.State):
		return fmt.Errorf("in the states %q and %q", a.RowState, a.State)
	case (a.State == asks.StateAnswered) != (a.Answer != nil):
		return fmt.Errorf("in the state %q with the answer %+v", a.State, a.Answer)
	case a.Answer != nil && (a.Answer.User == "" || a.Answer.At.IsZero()):
		return fmt.Errorf("answered by %q at %s", a.Answer.User, a.Answer.At)
	}
	return nil
}

// versionReference refers to version number of artifactID, stored as markdown.
func versionReference(artifactID string, number int, markdown string) witnessVersion {
	digest := sha256.Sum256([]byte(markdown))
	return witnessVersion{ArtifactID: artifactID, Version: number, MarkdownSHA256: hex.EncodeToString(digest[:])}
}

// witnessAsksOf is each ask block of shown, as asksAgreeWithTheirNodes read it, by block id in
// order, its ask laid over by what its node holds as approverAnswers lays it, and whether
// answered, answeredAskBlocks' answer, weighed its readings.
func witnessAsksOf(shown versionAsks, answered map[string]bool) []witnessAsk {
	recorded := make([]witnessAsk, 0, len(shown.nodes))
	for _, id := range slices.Sorted(maps.Keys(shown.nodes)) {
		fact := witnessAsk{BlockID: id, HeldBy: heldByRow, ReadingAnswered: answered[id]}
		ask, own := shown.rows[id]
		if !own {
			source := shown.sources[id]
			ask, fact.HeldBy, fact.SourceDocument = source.ask, heldByCopy, source.document
		}
		fact.AskID, fact.RowState = ask.ID, ask.State
		shown.answers[ask.ID].ApplyTo(&ask)
		fact.State = ask.State
		if answer := ask.Answer; answer != nil {
			fact.Answer = &witnessAnswer{User: answer.User, At: answer.At}
			if act := answer.Act; act != nil {
				fact.Answer.Act = &witnessAct{
					Session: act.Session, SessionProven: act.SessionProven, TokenID: act.TokenID, TokenName: act.TokenName,
					Scopes: listOf(act.Scopes),
				}
			}
		}
		recorded = append(recorded, fact)
	}
	return recorded
}

// carryStepOf is steps as a witness records it.
func carryStepOf(steps decisionStepCases) CarryStep {
	step := CarryStep{
		Restore: steps.restore, Conversion: steps.conversion, HeadingAdded: steps.headingAdded,
		Restored: heldIDs(steps.restored), Decisions: heldIDs(steps.decisions), PointerLines: listOf(steps.pointerLines),
		RestoredShaped: make(map[string]CarryRestoredShape, len(steps.restoredShaped)),
		Shaped:         make(map[string][]string, len(steps.shaped)),
	}
	for id, shape := range steps.restoredShaped {
		moved := maps.Clone(shape.moved)
		if moved == nil {
			moved = map[string]string{}
		}
		step.RestoredShaped[id] = CarryRestoredShape{Added: listOf(shape.added), Moved: moved}
	}
	for id, pointers := range steps.shaped {
		step.Shaped[id] = listOf(pointers)
	}
	return step
}

// heldIDs is each id set holds true, in order, an empty list for none.
func heldIDs(set map[string]bool) []string {
	ids := []string{}
	for id, held := range set {
		if held {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// listOf is a copy of list, an empty list for none, which a witness writes as [] and not null.
func listOf(list []string) []string {
	return append([]string{}, list...)
}
