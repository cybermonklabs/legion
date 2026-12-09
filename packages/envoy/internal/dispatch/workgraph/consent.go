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

// Intent canonicalizes the complete requested decision before consent is collected.
// The authenticated actor and event are not intent. PreparedState is intent: a
// caller cannot replace its source preparation after another participant agrees.
func Intent(input any) (OperationInput, error) {
	var op OperationInput
	var expected any
	var kind string
	switch in := input.(type) {
	case SelectionInput:
		op, kind = in.Operation, OperationSelection
		op.workID, op.compositionIssue = in.CompositionWorkID, in.CompositionIssue
		op.scopeIssues = []string{in.CompositionIssue}
		var versions []struct {
			Issue string `json:"issue"`
		}
		if err := json.Unmarshal(in.SelectedVersions, &versions); err != nil {
			return OperationInput{}, invalid("selected_versions requires public source coordinates")
		}
		for _, version := range versions {
			if version.Issue != "" {
				op.scopeIssues = append(op.scopeIssues, version.Issue)
			}
		}
		for _, registration := range in.Registrations {
			op.scopeIssues = append(op.scopeIssues, registration.OriginIssue)
		}
		expected = map[string]any{"composition_revision": in.ExpectedCompositionRevision, "management_revisions": in.ExpectedManagementRevisions}
		for _, binding := range in.Bindings {
			op.scopeIssues = append(op.scopeIssues, binding.ViewIssue)
			if binding.ManagerClaimIssue != "" {
				op.scopeIssues = append(op.scopeIssues, binding.ManagerClaimIssue)
			}
		}
		for _, reservation := range in.Reservations {
			if reservation.HolderClaimIssue != "" {
				op.scopeIssues = append(op.scopeIssues, reservation.HolderClaimIssue)
			}
		}
	case ReservationInput:
		op, kind = in.Operation, OperationReservation
		op.workID = in.WorkID
		op.reservationKind, op.reservationAction = in.Kind, in.Action
		if in.HolderClaimIssue != "" {
			op.scopeIssues = append(op.scopeIssues, in.HolderClaimIssue)
		}
		expected = map[string]int64{"reservation_revision": in.ExpectedRevision}
	case TransitionInput:
		op, kind = in.Operation, OperationTransition
		op.workID, op.compositionIssue = in.WorkID, in.CompositionIssue
		if in.CompositionIssue != "" {
			op.scopeIssues = []string{in.CompositionIssue}
		}
		if in.ManagerClaimIssue != "" {
			op.scopeIssues = append(op.scopeIssues, in.ManagerClaimIssue)
		}
		expected = map[string]any{"management_revision": in.ExpectedManagementRevision,
			"management_revisions": in.ExpectedManagementRevisions, "composition_revision": in.ExpectedCompositionRevision}
	default:
		return OperationInput{}, invalid("unknown canonical decision")
	}
	if checkActor(op.Actor) != nil {
		return OperationInput{}, ErrUnauthorized
	}
	if err := checkOperationID(op.ID); err != nil {
		return OperationInput{}, err
	}
	var preparation map[string]json.RawMessage
	if json.Unmarshal(op.PreparedState, &preparation) != nil || len(preparation) == 0 {
		return OperationInput{}, invalid("prepared_state requires the immutable source preparation reference")
	}
	op.scopeIssues = append(op.scopeIssues, op.SourceIssues...)
	if op.scopeIssues == nil {
		op.scopeIssues = []string{}
	}
	slices.Sort(op.scopeIssues)
	op.scopeIssues = slices.Compact(op.scopeIssues)
	op.workIDs = DecisionWorkIDs(input)
	for _, id := range op.workIDs {
		if err := CheckID(id); err != nil {
			return OperationInput{}, err
		}
	}
	encoded, err := json.Marshal(struct {
		Kind     string `json:"kind"`
		Decision any    `json:"decision"`
	}{kind, input})
	if err != nil {
		return OperationInput{}, invalid("intent is not valid JSON")
	}
	// Decode with UseNumber so object key order and whitespace do not change an
	// intent, without rounding a revision or source coordinate through float64.
	var value any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return OperationInput{}, err
	}
	op.intent, err = json.Marshal(value)
	if err != nil {
		return OperationInput{}, err
	}
	digest := sha256.Sum256(op.intent)
	op.payloadSHA256 = hex.EncodeToString(digest[:])
	op.expected, err = json.Marshal(expected)
	return op, err
}

// DecisionWorkIDs is every canonical work a decision names, sorted and without repeats: the
// works Intent checks and its writer locks, and the works a caller resolves authority for.
func DecisionWorkIDs(input any) []string {
	var ids []string
	switch in := input.(type) {
	case SelectionInput:
		ids = append(ids, in.CompositionWorkID)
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
	case ReservationInput:
		ids = append(ids, in.WorkID)
	case TransitionInput:
		ids = append(ids, in.WorkID)
		for id := range in.ExpectedManagementRevisions {
			ids = append(ids, id)
		}
		if in.ContainingWorkflowID != nil {
			ids = append(ids, *in.ContainingWorkflowID)
		}
		if in.Disposition != nil && in.Disposition.DestinationWorkID != nil {
			ids = append(ids, *in.Disposition.DestinationWorkID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func beginOperation(ctx context.Context, tx pgx.Tx, in *OperationInput, kind string) (*Operation, error) {
	if err := checkOperationID(in.ID); err != nil {
		return nil, err
	}
	if len(in.workIDs) == 0 || len(in.payloadSHA256) != 64 || checkActor(in.Actor) != nil {
		return nil, invalid("operation requires its canonical intent and authenticated actor")
	}
	if err := lockKeys(ctx, tx, "operation", []string{in.ID}); err != nil {
		return nil, err
	}
	held, err := LookupOperation(ctx, tx, in.ID, in.Actor.Login, in.payloadSHA256)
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
	in.required, in.acknowledgements = held.Required, held.Acknowledgements
	in.existing = true
	return nil, nil
}

func compareConsent(a, b Consent) int {
	return cmp.Or(strings.Compare(a.WorkID, b.WorkID), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Session, b.Session),
		strings.Compare(a.ClaimIssue, b.ClaimIssue), strings.Compare(a.Claim, b.Claim))
}

func managerConsent(binding *Binding) []Consent {
	if binding == nil || binding.ManagerSession == "" {
		return nil
	}
	return []Consent{{WorkID: binding.WorkID, Kind: ConsentManager, Session: binding.ManagerSession,
		Claim: binding.ManagerClaim, ClaimIssue: binding.ManagerClaimIssue, Revision: binding.ManagementRevision}}
}

// holderConsent is the consent of held's live holder at its revision, and none for a released or
// absent reservation.
func holderConsent(held *Reservation) []Consent {
	if held == nil || held.State == StateReleased {
		return nil
	}
	return []Consent{{WorkID: held.WorkID, Kind: held.Kind, Session: held.HolderSession,
		Claim: held.HolderClaim, ClaimIssue: held.HolderClaimIssue, Revision: held.Revision}}
}

// collectConsent runs only after all control rows have been locked and revisions
// checked, before any structural write. Liveness is deliberately not a vote.
func collectConsent(ctx context.Context, tx pgx.Tx, op *OperationInput, works map[string]Work, additional []Consent, kind string) (*Operation, error) {
	required := append([]Consent{}, additional...)
	for _, id := range op.workIDs {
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
		required = append(required, Consent{WorkID: id, Kind: ConsentSource, Session: writer, Revision: revision})
	}
	slices.SortFunc(required, compareConsent)
	required = slices.Compact(required)
	if op.required != nil && !slices.Equal(op.required, required) {
		return nil, ErrRevisionConflict
	}
	op.required = required
	if op.acknowledgements == nil {
		op.acknowledgements = []Consent{}
	}
	for _, participant := range required {
		if provesConsent(op.Actor, participant, works[participant.WorkID]) && !slices.Contains(op.acknowledgements, participant) {
			op.acknowledgements = append(op.acknowledgements, participant)
		}
	}
	slices.SortFunc(op.acknowledgements, compareConsent)
	for _, participant := range required {
		if !slices.Contains(op.acknowledgements, participant) {
			pending, err := finishOperation(ctx, tx, *op, kind, StatusPending, 202, "", nil)
			return &pending, err
		}
	}
	return nil, nil
}

func provesConsent(actor Actor, participant Consent, work Work) bool {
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

func AcknowledgeOperation(ctx context.Context, tx pgx.Tx, in AcknowledgementInput) (Operation, error) {
	if err := checkOperationID(in.OperationID); err != nil {
		return Operation{}, err
	}
	if checkActor(in.Actor) != nil {
		return Operation{}, ErrUnauthorized
	}
	if err := lockKeys(ctx, tx, "operation", []string{in.OperationID}); err != nil {
		return Operation{}, err
	}
	held, err := GetOperation(ctx, tx, in.OperationID)
	if err != nil {
		return Operation{}, err
	}
	if held.PayloadSHA256 != in.Digest {
		return Operation{}, ErrOperationConflict
	}
	if !slices.Contains(held.WorkIDs, in.WorkID) {
		return Operation{}, ErrUnauthorized
	}
	registrations, err := SelectionRegistrations(held)
	if err != nil {
		return Operation{}, err
	}
	works, err := lockWorks(ctx, tx, slices.Clone(held.WorkIDs), registrations)
	if err != nil {
		return Operation{}, err
	}
	var matching []Consent
	for _, participant := range held.Required {
		binding, err := activeBinding(ctx, tx, participant.WorkID)
		if err != nil {
			return Operation{}, err
		}
		revision := int64(0)
		if binding != nil {
			revision = binding.ManagementRevision
		}
		// Every work has a source participant, so this also fences new managers
		// and execution holders against a changed binding or prepared definition.
		if held.Status == StatusPending && participant.Kind == ConsentSource && (revision != participant.Revision ||
			(binding != nil && binding.SourceWriter != participant.Session)) {
			return Operation{}, ErrRevisionConflict
		}
		if held.Status == StatusPending && slices.Contains(ReservationKinds, participant.Kind) {
			reservation, err := latestReservation(ctx, tx, participant.WorkID, participant.Kind)
			if err != nil {
				return Operation{}, err
			}
			if holder := holderConsent(reservation); len(holder) == 0 || holder[0] != participant {
				return Operation{}, ErrRevisionConflict
			}
		}
		if participant.WorkID == in.WorkID && participant.Kind == in.Kind &&
			participant.Claim == in.Claim && participant.ClaimIssue == in.ClaimIssue &&
			provesConsent(in.Actor, participant, works[in.WorkID]) {
			matching = append(matching, participant)
		}
	}
	if len(matching) == 0 {
		return Operation{}, ErrUnauthorized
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
	op := OperationInput{ID: held.OperationID, Actor: in.Actor, PreparedState: held.PreparedState, SourceEvent: in.SourceEvent,
		payloadSHA256: held.PayloadSHA256, intent: held.Intent, workIDs: held.WorkIDs, scopeIssues: held.ScopeIssues,
		expected: held.ExpectedRevisions, required: held.Required, acknowledgements: held.Acknowledgements, existing: true}
	if err := tx.QueryRow(ctx, `select project_key from graph_nodes where kind = $1 and id = $2`,
		KindOperationNode, held.OperationID).Scan(&op.project); err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, op, held.OperationKind, held.Status, held.HTTPStatus, held.ErrorCode, held.Receipt)
}

// finishOperation stores an operation's answer and appends its graph facts. An answer that
// changes none of the stored acknowledgements, status or receipt, such as a fresh-key re-check
// of a pending operation that no new consent reached, writes neither and answers the row as
// stored, as AcknowledgeOperation does for an acknowledgement that changes nothing: each such
// re-check would otherwise append the operation's facts again.
func finishOperation(ctx context.Context, tx pgx.Tx, in OperationInput, kind string, status string, httpStatus int, code string, receipt any) (Operation, error) {
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		return Operation{}, fmt.Errorf("encode canonical operation receipt: %w", err)
	}
	if in.required == nil {
		in.required = []Consent{}
	}
	if in.acknowledgements == nil {
		in.acknowledgements = []Consent{}
	}
	written, err := readRecord[Operation](ctx, tx, `insert into canonical_work_operations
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
		in.payloadSHA256, in.expected, in.PreparedState, in.intent, in.workIDs, in.scopeIssues, in.required, in.acknowledgements,
		status, httpStatus, code, receiptJSON)
	if errors.Is(err, ErrNotFound) {
		// The where clause found nothing to change, so the statement returned no row.
		return GetOperation(ctx, tx, in.ID)
	}
	if err != nil {
		return Operation{}, err
	}
	if err := writeOperationGraph(ctx, tx, in, kind, written); err != nil {
		return Operation{}, err
	}
	return written, nil
}

// RecordRefusal is used only after the structural attempt rolled back. The input
// is the same Intent, not a new payload assembled after consent or partial writes.
func RecordRefusal(ctx context.Context, tx pgx.Tx, in OperationInput, kind string, httpStatus int, code string, receipt any) (Operation, error) {
	if httpStatus < 400 || httpStatus > 499 || code == "" {
		return Operation{}, invalid("refusal requires a client error and code")
	}
	if replay, err := beginOperation(ctx, tx, &in, kind); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	if err := authorizeOperationRefusal(ctx, tx, in, kind); err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in, kind, StatusRefused, httpStatus, code, receipt)
}

func consentedActor(op OperationInput, works map[string]Work) Actor {
	actor := op.Actor
	actor.Sources = slices.Clone(actor.Sources)
	for _, consent := range op.acknowledgements {
		if consent.Kind == ConsentSource && !slices.Contains(actor.Sources, works[consent.WorkID].OriginIssue) {
			actor.Sources = append(actor.Sources, works[consent.WorkID].OriginIssue)
		}
	}
	return actor
}

// LookupDecision checks an immutable request before a caller revalidates mutable
// source facts. Terminal retries need current access, not a second live claim.
func LookupDecision(ctx context.Context, q store.Queryer, input any) (Operation, error) {
	intent, err := Intent(input)
	if err != nil {
		return Operation{}, err
	}
	held, err := LookupOperation(ctx, q, intent.ID, intent.Actor.Login, intent.payloadSHA256)
	if err != nil {
		return Operation{}, err
	}
	if held.ActorSession != intent.Actor.Session {
		return Operation{}, ErrUnauthorized
	}
	return held, nil
}

func operationProject(ctx context.Context, q store.Queryer, in OperationInput, kind string) (string, error) {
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

func authorizeOperationRefusal(ctx context.Context, q store.Queryer, in OperationInput, kind string) error {
	work, err := readRecord[Work](ctx, q, `select to_jsonb(w) from canonical_works w where work_id = $1`, in.workID)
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
func writeOperationGraph(ctx context.Context, tx pgx.Tx, in OperationInput, kind string, operation Operation) error {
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
