package workgraph

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// operationIntent is the envelope an operation stores its decision in, as Intent encodes it: the
// operation's kind and the decision D, which Intent writes as a Decision and a reader reads as the
// decision it needs (SelectionRegistrations, SelectionEntryFilter).
type operationIntent[D any] struct {
	Kind     string `json:"kind"`
	Decision D      `json:"decision"`
}

// Intent canonicalizes the complete requested decision before consent is collected.
// The authenticated actor and event are not intent. PreparedState is intent: a
// caller cannot replace its source preparation after another participant agrees.
// The decision's own prepare names its operation's kind, scope and expected revisions.
func Intent(input Decision) (preparedOperation, error) {
	op := preparedOperation{decision: input}
	kind, expected, err := input.prepare(&op)
	if err != nil {
		return preparedOperation{}, err
	}
	if checkActor(op.Actor) != nil {
		return preparedOperation{}, ErrUnauthorized
	}
	if err := checkOperationID(op.ID); err != nil {
		return preparedOperation{}, err
	}
	var preparation map[string]json.RawMessage
	if json.Unmarshal(op.PreparedState, &preparation) != nil || len(preparation) == 0 {
		return preparedOperation{}, invalid("prepared_state requires the immutable source preparation reference")
	}
	op.state.ScopeIssues = append(op.state.ScopeIssues, op.SourceIssues...)
	if op.state.ScopeIssues == nil {
		op.state.ScopeIssues = []string{}
	}
	slices.Sort(op.state.ScopeIssues)
	op.state.ScopeIssues = slices.Compact(op.state.ScopeIssues)
	op.state.WorkIDs = DecisionWorkIDs(input)
	for _, id := range op.state.WorkIDs {
		if err := CheckID(id); err != nil {
			return preparedOperation{}, err
		}
	}
	encoded, err := json.Marshal(operationIntent[Decision]{kind, input})
	if err != nil {
		return preparedOperation{}, invalid("intent is not valid JSON")
	}
	// Decode with UseNumber so object key order and whitespace do not change an
	// intent, without rounding a revision or source coordinate through float64.
	var value any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return preparedOperation{}, err
	}
	op.state.Intent, err = json.Marshal(value)
	if err != nil {
		return preparedOperation{}, err
	}
	digest := sha256.Sum256(op.state.Intent)
	op.state.PayloadSHA256 = hex.EncodeToString(digest[:])
	op.state.ExpectedRevisions, err = json.Marshal(expected)
	return op, err
}

// DecisionWorkIDs is every canonical work a decision names, sorted and without repeats: the
// works Intent checks and its writer locks, and the works a caller resolves authority for.
func DecisionWorkIDs(input Decision) []string {
	ids := input.workIDs()
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (in SelectionInput) workIDs() []string {
	ids := []string{in.CompositionWorkID}
	ids = append(ids, in.SourceWorkIDs...)
	for _, registration := range in.Registrations {
		ids = append(ids, registration.WorkID)
	}
	for id := range in.ExpectedManagementRevisions {
		ids = append(ids, id)
	}
	for _, binding := range in.Bindings {
		ids = append(ids, binding.WorkID)
		if binding.ContainingWorkflowID != nil {
			ids = append(ids, *binding.ContainingWorkflowID)
		}
	}
	for _, reservation := range in.Reservations {
		ids = append(ids, reservation.WorkID)
	}
	for _, disposition := range in.Dispositions {
		ids = append(ids, disposition.WorkID)
		if disposition.DestinationWorkID != nil {
			ids = append(ids, *disposition.DestinationWorkID)
		}
	}
	return ids
}

func (in ReservationInput) workIDs() []string { return []string{in.WorkID} }

// workIDs of a transition hold both workflows a parent change names, the one it names as the
// work's current containing workflow and the one it moves the work into, and every work its
// expected management revisions name, among them the containing workflow a disposition takes the
// work out of: each is locked, its expected management revision checked, and its manager asked
// when the work leaves or joins it.
func (in TransitionInput) workIDs() []string {
	ids := []string{in.WorkID}
	for id := range in.ExpectedManagementRevisions {
		ids = append(ids, id)
	}
	if change := in.ParentChange; change != nil {
		for _, parent := range []*string{change.ExpectedContainingWorkflowID, change.ContainingWorkflowID} {
			if parent != nil {
				ids = append(ids, *parent)
			}
		}
	}
	if in.Disposition != nil && in.Disposition.DestinationWorkID != nil {
		ids = append(ids, *in.Disposition.DestinationWorkID)
	}
	return ids
}

// prepare names a selection's operation, its scope (the composition, each selected version's and
// registration's issue, each binding's view and manager claim, each reservation's holder claim)
// and its expected revisions. It refuses an agreed check that does not name its issue, its check
// and a version of 1 or more, so no stored intent holds one.
func (in SelectionInput) prepare(op *preparedOperation) (string, any, error) {
	for _, check := range in.AgreedVerification {
		if strings.TrimSpace(check.Issue) == "" || strings.TrimSpace(check.Check) == "" || check.Version < 1 {
			return "", nil, invalid("an agreed check names its issue, its check's block id and a version of 1 or more")
		}
	}
	op.OperationInput = in.Operation
	op.workID, op.compositionIssue = in.CompositionWorkID, in.CompositionIssue
	op.state.ScopeIssues = []string{in.CompositionIssue}
	for _, version := range in.SelectedVersions {
		if version.Issue != "" {
			op.state.ScopeIssues = append(op.state.ScopeIssues, version.Issue)
		}
	}
	for _, registration := range in.Registrations {
		op.state.ScopeIssues = append(op.state.ScopeIssues, registration.OriginIssue)
	}
	for _, binding := range in.Bindings {
		op.state.ScopeIssues = append(op.state.ScopeIssues, binding.ViewIssue)
		if binding.ManagerClaimIssue != "" {
			op.state.ScopeIssues = append(op.state.ScopeIssues, binding.ManagerClaimIssue)
		}
	}
	for _, reservation := range in.Reservations {
		if reservation.HolderClaimIssue != "" {
			op.state.ScopeIssues = append(op.state.ScopeIssues, reservation.HolderClaimIssue)
		}
	}
	return OperationSelection, map[string]any{"composition_revision": in.ExpectedCompositionRevision,
		"management_revisions": in.ExpectedManagementRevisions}, nil
}

// prepare names a reservation change's operation, its scope (the holder's claim issue) and its
// expected reservation revision.
func (in ReservationInput) prepare(op *preparedOperation) (string, any, error) {
	op.OperationInput = in.Operation
	op.workID = in.WorkID
	op.reservationKind, op.reservationAction = in.Kind, in.Action
	if in.HolderClaimIssue != "" {
		op.state.ScopeIssues = append(op.state.ScopeIssues, in.HolderClaimIssue)
	}
	return OperationReservation, map[string]int64{"reservation_revision": in.ExpectedRevision}, nil
}

// prepare names a transition's operation, its scope (the composition issue and the new manager's
// claim issue) and its expected revisions.
func (in TransitionInput) prepare(op *preparedOperation) (string, any, error) {
	op.OperationInput = in.Operation
	op.workID, op.compositionIssue = in.WorkID, in.CompositionIssue
	if in.CompositionIssue != "" {
		op.state.ScopeIssues = []string{in.CompositionIssue}
	}
	if in.ManagerClaimIssue != "" {
		op.state.ScopeIssues = append(op.state.ScopeIssues, in.ManagerClaimIssue)
	}
	return OperationTransition, map[string]any{"management_revision": in.ExpectedManagementRevision,
		"management_revisions": in.ExpectedManagementRevisions, "composition_revision": in.ExpectedCompositionRevision}, nil
}

func (in SelectionInput) WithAuthority(actor Actor, sources []string, writers map[string]string, registrations []WorkRegistration) Decision {
	in.Operation.Actor, in.Operation.SourceIssues = actor, sources
	in.Operation.SourceWriters, in.Registrations = writers, registrations
	return in
}

func (in ReservationInput) WithAuthority(actor Actor, sources []string, writers map[string]string, _ []WorkRegistration) Decision {
	in.Operation.Actor, in.Operation.SourceIssues = actor, sources
	in.Operation.SourceWriters = writers
	return in
}

func (in TransitionInput) WithAuthority(actor Actor, sources []string, writers map[string]string, _ []WorkRegistration) Decision {
	in.Operation.Actor, in.Operation.SourceIssues = actor, sources
	in.Operation.SourceWriters = writers
	return in
}

func beginOperation(ctx context.Context, tx pgx.Tx, in *preparedOperation, kind string) (*WorkOperationReceipt, error) {
	if err := checkOperationID(in.ID); err != nil {
		return nil, err
	}
	if err := lockKeys(ctx, tx, "operation", []string{in.ID}); err != nil {
		return nil, err
	}
	held, err := lookupOperation(ctx, tx, in.ID, in.Actor.Login, in.state.PayloadSHA256)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if held.OperationKind != kind {
		return nil, ErrOperationConflict
	}
	if held.ActorSession != in.Actor.Session {
		return nil, ErrUnauthorized
	}
	if held.Status != StatusPending {
		return &held, nil
	}
	in.state.Required, in.state.Acknowledgements = held.Required, held.Acknowledgements
	in.existing = true
	return nil, nil
}

func compareConsent(a, b WorkConsent) int {
	return cmp.Or(strings.Compare(a.WorkID, b.WorkID), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Session, b.Session),
		strings.Compare(a.ClaimIssue, b.ClaimIssue), strings.Compare(a.Claim, b.Claim))
}

func managerConsent(binding *WorkBindingRecord) []WorkConsent {
	if binding == nil || binding.ManagerSession == "" {
		return nil
	}
	return []WorkConsent{{WorkID: binding.WorkID, Kind: ConsentManager, Session: binding.ManagerSession,
		Claim: binding.ManagerClaim, ClaimIssue: binding.ManagerClaimIssue, Revision: binding.ManagementRevision}}
}

// distinctManagers is participants with each manager's consent once: a manager, its session
// with the claim it manages by, consents to an operation once however many of the workflows the
// operation changes it manages, under its first consent in participants.
func distinctManagers(participants []WorkConsent) []WorkConsent {
	distinct := make([]WorkConsent, 0, len(participants))
	for _, participant := range participants {
		if participant.Kind == ConsentManager && slices.ContainsFunc(distinct, func(held WorkConsent) bool {
			return held.Kind == ConsentManager && held.Session == participant.Session &&
				held.Claim == participant.Claim && held.ClaimIssue == participant.ClaimIssue
		}) {
			continue
		}
		distinct = append(distinct, participant)
	}
	return distinct
}

// holderConsent is the consent of held's live holder at its revision, and none for a released or
// absent reservation.
func holderConsent(held *WorkReservationRecord) []WorkConsent {
	if held == nil || held.State == StateReleased {
		return nil
	}
	return []WorkConsent{{WorkID: held.WorkID, Kind: held.Kind, Session: held.HolderSession,
		Claim: held.HolderClaim, ClaimIssue: held.HolderClaimIssue, Revision: held.Revision}}
}

// collectConsent runs only after all control rows have been locked and revisions
// checked, before any structural write. Liveness is deliberately not a vote.
func collectConsent(ctx context.Context, tx pgx.Tx, op *preparedOperation, works map[string]WorkRecord, additional []WorkConsent, kind string) (*WorkOperationReceipt, error) {
	required := append([]WorkConsent{}, additional...)
	for _, id := range op.state.WorkIDs {
		work := works[id]
		binding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		writer, revision := op.SourceWriters[id], int64(0)
		if binding != nil {
			writer, revision = binding.SourceWriter, binding.ManagementRevision
		} else if writer == "" && !work.CreatedAt.IsZero() && slices.Contains(op.Actor.Sources, work.OriginIssue) {
			writer = op.Actor.Session
		}
		if writer == "" {
			return nil, ErrUnauthorized
		}
		required = append(required, WorkConsent{WorkID: id, Kind: ConsentSource, Session: writer, Revision: revision})
	}
	slices.SortFunc(required, compareConsent)
	required = slices.Compact(required)
	if op.state.Required != nil && !slices.Equal(op.state.Required, required) {
		return nil, ErrRevisionConflict
	}
	op.state.Required = required
	if op.state.Acknowledgements == nil {
		op.state.Acknowledgements = []WorkConsent{}
	}
	for _, participant := range required {
		if provesConsent(op.Actor, participant, works[participant.WorkID]) && !slices.Contains(op.state.Acknowledgements, participant) {
			op.state.Acknowledgements = append(op.state.Acknowledgements, participant)
		}
	}
	slices.SortFunc(op.state.Acknowledgements, compareConsent)
	for _, participant := range required {
		if !slices.Contains(op.state.Acknowledgements, participant) {
			pending, err := finishOperation(ctx, tx, *op, kind, StatusPending, 202, "", nil)
			return &pending, err
		}
	}
	return nil, nil
}

func provesConsent(actor Actor, participant WorkConsent, work WorkRecord) bool {
	if actor.Session != participant.Session {
		return false
	}
	if participant.Kind == ConsentSource {
		return slices.Contains(actor.Sources, work.OriginIssue)
	}
	return participant.Claim != "" && participant.ClaimIssue != "" &&
		slices.Contains(actor.Claims, ClaimReference{Issue: participant.ClaimIssue, Reference: participant.Claim})
}

// AcknowledgementInput is the reservations surface's acknowledge variant. Actor
// is authenticated authority; no supplied session or array is accepted as proof.
type AcknowledgementInput struct {
	OperationID string
	Digest      string
	WorkID      string
	Kind        string
	Claim       string
	ClaimIssue  string
	Actor       Actor
	SourceEvent int64
}

func AcknowledgeOperation(ctx context.Context, tx pgx.Tx, in AcknowledgementInput) (WorkOperationReceipt, error) {
	if err := checkOperationID(in.OperationID); err != nil {
		return WorkOperationReceipt{}, err
	}
	if checkActor(in.Actor) != nil {
		return WorkOperationReceipt{}, ErrUnauthorized
	}
	if err := lockKeys(ctx, tx, "operation", []string{in.OperationID}); err != nil {
		return WorkOperationReceipt{}, err
	}
	held, err := GetOperation(ctx, tx, in.OperationID)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if held.PayloadSHA256 != in.Digest {
		return WorkOperationReceipt{}, ErrOperationConflict
	}
	if !slices.Contains(held.WorkIDs, in.WorkID) {
		return WorkOperationReceipt{}, ErrUnauthorized
	}
	registrations, err := SelectionRegistrations(held)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	works, err := lockWorks(ctx, tx, slices.Clone(held.WorkIDs), registrations)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	var matching []WorkConsent
	for _, participant := range held.Required {
		binding, err := activeBinding(ctx, tx, participant.WorkID)
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		revision := int64(0)
		if binding != nil {
			revision = binding.ManagementRevision
		}
		// Every work has a source participant, so this also fences new managers
		// and execution holders against a changed binding or prepared definition.
		if held.Status == StatusPending && participant.Kind == ConsentSource && (revision != participant.Revision ||
			(binding != nil && binding.SourceWriter != participant.Session)) {
			return WorkOperationReceipt{}, ErrRevisionConflict
		}
		if held.Status == StatusPending && slices.Contains(ReservationKinds, participant.Kind) {
			reservation, err := latestReservation(ctx, tx, participant.WorkID, participant.Kind)
			if err != nil {
				return WorkOperationReceipt{}, err
			}
			if holder := holderConsent(reservation); len(holder) == 0 || holder[0] != participant {
				return WorkOperationReceipt{}, ErrRevisionConflict
			}
		}
		if participant.WorkID == in.WorkID && participant.Kind == in.Kind &&
			participant.Claim == in.Claim && participant.ClaimIssue == in.ClaimIssue &&
			provesConsent(in.Actor, participant, works[in.WorkID]) {
			matching = append(matching, participant)
		}
	}
	if len(matching) == 0 {
		return WorkOperationReceipt{}, ErrUnauthorized
	}
	if held.Status != StatusPending {
		return held, nil
	}
	changed := false
	for _, participant := range matching {
		if !slices.Contains(held.Acknowledgements, participant) {
			held.Acknowledgements = append(held.Acknowledgements, participant)
			changed = true
		}
	}
	if !changed {
		return held, nil
	}
	slices.SortFunc(held.Acknowledgements, compareConsent)
	op := preparedOperation{OperationInput: OperationInput{ID: held.OperationID, Actor: in.Actor,
		PreparedState: held.PreparedState, SourceEvent: in.SourceEvent}, state: held, existing: true}
	if err := tx.QueryRow(ctx, `select project_key from graph_nodes where kind = $1 and id = $2`,
		KindOperationNode, held.OperationID).Scan(&op.project); err != nil {
		return WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, held.OperationKind, held.Status, held.HTTPStatus, held.ErrorCode, held.Receipt)
}

// finishOperation stores an operation's answer and appends its graph facts. An answer that
// changes none of the stored acknowledgements, status or receipt, such as a fresh-key re-check
// of a pending operation that no new consent reached, writes neither and answers the row as
// stored, as AcknowledgeOperation does for an acknowledgement that changes nothing: each such
// re-check would otherwise append the operation's facts again.
func finishOperation(ctx context.Context, tx pgx.Tx, in preparedOperation, kind string, status string, httpStatus int, code string, receipt any) (WorkOperationReceipt, error) {
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		return WorkOperationReceipt{}, fmt.Errorf("encode canonical operation receipt: %w", err)
	}
	if in.state.Required == nil {
		in.state.Required = []WorkConsent{}
	}
	if in.state.Acknowledgements == nil {
		in.state.Acknowledgements = []WorkConsent{}
	}
	written, err := readRecord[WorkOperationReceipt](ctx, tx, `insert into canonical_work_operations
		(operation_id, actor_login, actor_session, operation_kind, payload_sha256, expected_revisions,
		 prepared_state, intent, work_ids, scope_issues, required, acknowledgements, status, http_status, error_code, receipt)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		on conflict (operation_id) do update set acknowledgements = excluded.acknowledgements,
		status = excluded.status, http_status = excluded.http_status, error_code = excluded.error_code,
		receipt = excluded.receipt, updated_at = now()
		where (canonical_work_operations.acknowledgements, canonical_work_operations.status,
			canonical_work_operations.http_status, canonical_work_operations.error_code, canonical_work_operations.receipt)
			is distinct from (excluded.acknowledgements, excluded.status, excluded.http_status, excluded.error_code, excluded.receipt)
		returning to_jsonb(canonical_work_operations)`, in.ID, in.Actor.Login, in.Actor.Session, kind,
		in.state.PayloadSHA256, in.state.ExpectedRevisions, in.PreparedState, in.state.Intent, in.state.WorkIDs, in.state.ScopeIssues, in.state.Required, in.state.Acknowledgements,
		status, httpStatus, code, receiptJSON)
	if errors.Is(err, ErrNotFound) {
		// The where clause found nothing to change, so the statement returned no row.
		return GetOperation(ctx, tx, in.ID)
	}
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if err := writeOperationGraph(ctx, tx, in, kind, written); err != nil {
		return WorkOperationReceipt{}, err
	}
	return written, nil
}

// RecordRefusal is used only after the structural attempt rolled back. The input
// is the same Intent, not a new payload assembled after consent or partial writes.
func RecordRefusal(ctx context.Context, tx pgx.Tx, in preparedOperation, kind string, httpStatus int, code string, receipt any) (WorkOperationReceipt, error) {
	if httpStatus < 400 || httpStatus > 499 || code == "" {
		return WorkOperationReceipt{}, invalid("refusal requires a client error and code")
	}
	if replay, err := beginOperation(ctx, tx, &in, kind); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return WorkOperationReceipt{}, err
	}
	if err := authorizeOperationRefusal(ctx, tx, in, kind); err != nil {
		return WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, in, kind, StatusRefused, httpStatus, code, receipt)
}

// consentedActor is op's actor with the origin issue of each work whose source consent op holds
// added to its Sources, so the commit writes as each consenting source. It adds no view: a source's
// consent is no authority to take one of that source's issues as a binding's view (Actor.Views).
func consentedActor(op preparedOperation, works map[string]WorkRecord) Actor {
	actor := op.Actor
	actor.Sources = slices.Clone(actor.Sources)
	for _, consent := range op.state.Acknowledgements {
		if consent.Kind == ConsentSource && !slices.Contains(actor.Sources, works[consent.WorkID].OriginIssue) {
			actor.Sources = append(actor.Sources, works[consent.WorkID].OriginIssue)
		}
	}
	return actor
}

// LookupDecision checks a prepared immutable request before a caller revalidates
// mutable source facts. Terminal retries need current access, not a second live claim.
func LookupDecision(ctx context.Context, q store.Queryer, intent preparedOperation) (WorkOperationReceipt, error) {
	held, err := lookupOperation(ctx, q, intent.ID, intent.Actor.Login, intent.state.PayloadSHA256)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if held.ActorSession != intent.Actor.Session {
		return WorkOperationReceipt{}, ErrUnauthorized
	}
	return held, nil
}

func operationProject(ctx context.Context, q store.Queryer, in preparedOperation, kind string) (string, error) {
	if in.project != "" {
		return in.project, nil
	}
	var project string
	var err error
	if kind == OperationSelection {
		err = q.QueryRow(ctx, `select project_key from issues where key = $1`, in.compositionIssue).Scan(&project)
	} else {
		err = q.QueryRow(ctx, `select origin_project from canonical_works where work_id = $1`, in.workID).Scan(&project)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return project, err
}

func authorizeOperationRefusal(ctx context.Context, q store.Queryer, in preparedOperation, kind string) error {
	work, err := readRecord[WorkRecord](ctx, q, `select to_jsonb(w) from canonical_works w where work_id = $1`, in.workID)
	if errors.Is(err, ErrNotFound) && kind == OperationSelection {
		if !slices.Contains(in.Actor.Sources, in.compositionIssue) {
			return ErrUnauthorized
		}
		return nil
	}
	if err != nil {
		return err
	}
	binding, err := activeBinding(ctx, q, work.WorkID)
	if err != nil {
		return err
	}
	if kind == OperationReservation {
		held, err := latestReservation(ctx, q, in.workID, in.reservationKind)
		if err != nil {
			return err
		}
		return authorizeReservation(in.Actor, work, binding, held, in.reservationAction)
	}
	return authorizeSource(in.Actor, work, binding)
}

// Operation decisions have their own nodes. A refused first selection records
// its decision without creating a Work node or attaching control facts to an issue.
func writeOperationGraph(ctx context.Context, tx pgx.Tx, in preparedOperation, kind string, operation WorkOperationReceipt) error {
	project, err := operationProject(ctx, tx, in, kind)
	if err != nil {
		return err
	}
	var nodes []graphstore.Node
	tuples := make([]graphstore.Tuple, 0, 9)
	if !in.existing {
		node := graphstore.Node{Kind: KindOperationNode, ID: operation.OperationID, Supertag: KindOperationNode,
			Project: project, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			Attributes: graphstore.CanonicalWorkOperationAttributes{OperationKind: kind}, MadeAt: operation.CreatedAt, SourceEvent: in.SourceEvent}
		node.MadeBy.Kind, node.MadeBy.ID = "session", operation.ActorSession
		nodes = []graphstore.Node{node}
		attributeTuples, err := graphstore.AttributeTuples(node)
		if err != nil {
			return err
		}
		tuples = append(tuples, attributeTuples...)
	}
	for _, fact := range []struct {
		kind  string
		value any
	}{
		{"canonical_operation", operation},
		{"operation_status", operation.Status},
		{"operation_receipt", operation.Receipt},
		{"expected_revisions", operation.ExpectedRevisions},
		{"prepared_state", operation.PreparedState},
		{"intent_digest", operation.PayloadSHA256},
		{"acknowledgements", operation.Acknowledgements},
		{"required_consent", operation.Required},
	} {
		value, err := json.Marshal(fact.value)
		if err != nil {
			return err
		}
		tuple := graphstore.Tuple{FromKind: KindOperationNode, FromID: operation.OperationID,
			Kind: fact.kind, ToKind: graphstore.KindValue, ToID: string(value), At: operation.UpdatedAt,
			SourceEvent: in.SourceEvent, Asserted: true}
		tuple.Who.Kind, tuple.Who.ID = "session", in.Actor.Session
		tuples = append(tuples, tuple)
	}
	return writeCanonicalGraph(ctx, tx, nodes, tuples)
}
