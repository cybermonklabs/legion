package workgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Commit applies a decision prepared by Intent in the caller's transaction.
func Commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (model.WorkOperationReceipt, error) {
	return op.decision.commit(ctx, tx, op)
}

// commit changes the composition and all named control records together.
// A stale expected revision returns before any projection or graph fact is written.
// The caller rolls back on any error, including a later binding/reservation refusal.
func (in SelectionInput) commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (model.WorkOperationReceipt, error) {
	if in.SelectedVersions == nil {
		return model.WorkOperationReceipt{}, invalid("selection vectors and archival references must be JSON arrays")
	}
	if err := checkArray(in.AgreedVerification, true); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if in.CompositionIssue == "" {
		return model.WorkOperationReceipt{}, invalid("selection requires a composition issue")
	}
	if err := CheckID(in.CompositionWorkID); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	// A selection writes one disposition row per work: a second one would meet the first at the
	// table's primary key.
	disposed := make(map[string]bool, len(in.Dispositions))
	for _, disposition := range in.Dispositions {
		if disposed[disposition.WorkID] {
			return model.WorkOperationReceipt{}, invalid("a selection disposes of each work at most once")
		}
		disposed[disposition.WorkID] = true
	}
	if replay, err := beginOperation(ctx, tx, &op, OperationSelection); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return model.WorkOperationReceipt{}, err
	}
	if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	views := make([]string, 0, len(in.Bindings))
	for _, binding := range in.Bindings {
		if err := validateBinding(binding); err != nil {
			return model.WorkOperationReceipt{}, err
		}
		views = append(views, binding.ViewIssue)
	}
	works, err := lockWorks(ctx, tx, op.state.WorkIDs, in.Registrations)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	composition := works[in.CompositionWorkID]
	compositionBinding, err := activeBinding(ctx, tx, composition.WorkID)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if composition.Kind != KindWorkflow || (composition.OriginIssue != in.CompositionIssue &&
		(compositionBinding == nil || compositionBinding.ViewIssue != in.CompositionIssue)) {
		return model.WorkOperationReceipt{}, invalid("composition work must be the original workflow of the composition issue or its active view")
	}
	if err := authorizeSource(op.Actor, composition, compositionBinding); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := checkRevision(in.ExpectedCompositionRevision, revision); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	for id := range works {
		binding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		expected, supplied := in.ExpectedManagementRevisions[id]
		if binding != nil {
			if !supplied {
				return model.WorkOperationReceipt{}, ErrRevisionConflict
			}
			if err := checkRevision(expected, binding.ManagementRevision); err != nil {
				return model.WorkOperationReceipt{}, err
			}
		} else if supplied && expected != 0 {
			return model.WorkOperationReceipt{}, ErrRevisionConflict
		}
	}
	if err := lockKeys(ctx, tx, "view", views); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	// Check handover authority before a requested release could hide a live holder.
	for _, disposition := range in.Dispositions {
		if err := checkDisposition(ctx, tx, disposition, in.ExpectedManagementRevisions[disposition.WorkID], works); err != nil {
			return model.WorkOperationReceipt{}, err
		}
	}
	var participants []model.WorkConsent
	for _, disposition := range in.Dispositions {
		required, err := dispositionConsent(ctx, tx, disposition)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		participants = append(participants, required...)
	}
	if len(in.Registrations) != 0 && op.SourceWriters == nil {
		op.SourceWriters = make(map[string]string, len(in.Registrations))
	}
	for _, registration := range in.Registrations {
		op.SourceWriters[registration.WorkID] = registration.SourceWriter
	}
	for _, reservation := range in.Reservations {
		if reservation.Action != ActionRelease {
			continue
		}
		held, err := latestReservation(ctx, tx, reservation.WorkID, reservation.Kind)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		participants = append(participants, holderConsent(held)...)
	}
	if pending, err := collectConsent(ctx, tx, &op, works, participants, OperationSelection); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return model.WorkOperationReceipt{}, err
	}
	op.Actor = consentedActor(op, works)
	for _, registration := range in.Registrations {
		// A zero creation time denotes coordinates for an original absent at the
		// locked read, not a Work identity committed by the preparation.
		if !works[registration.WorkID].CreatedAt.IsZero() {
			continue
		}
		work, err := EnsureWork(ctx, tx, EnsureWorkInput{WorkID: registration.WorkID, Kind: registration.Kind,
			OriginProject: registration.OriginProject, OriginIssue: registration.OriginIssue,
			OriginBlock: registration.OriginBlock, OriginGeneration: registration.OriginGeneration,
			DefinitionDocument: registration.DefinitionDocument, DefinitionVersion: registration.DefinitionVersion,
			Actor: op.Actor, SourceEvent: op.SourceEvent})
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		if work.WorkID != registration.WorkID {
			return model.WorkOperationReceipt{}, ErrRevisionConflict
		}
		works[work.WorkID] = work
	}
	var facts factBatch
	for _, binding := range in.Bindings {
		binding.Actor, binding.SourceEvent = op.Actor, op.SourceEvent
		if err := commitBinding(ctx, tx, binding, in.ExpectedManagementRevisions[binding.WorkID], works, &facts); err != nil {
			return model.WorkOperationReceipt{}, err
		}
	}
	seen := make(map[string]bool, len(in.Reservations))
	for _, reservation := range in.Reservations {
		key := reservation.WorkID + "/" + reservation.Kind
		if seen[key] {
			return model.WorkOperationReceipt{}, invalid("a selection changes each reservation kind at most once")
		}
		seen[key] = true
		reservation.Operation = op.OperationInput
		if err := validateReservation(reservation); err != nil {
			return model.WorkOperationReceipt{}, err
		}
		if err := checkReservationWork(reservation, works[reservation.WorkID]); err != nil {
			return model.WorkOperationReceipt{}, err
		}
		binding, held, err := checkReservation(ctx, tx, reservation, works[reservation.WorkID])
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		if _, err := applyReservation(ctx, tx, reservation, binding, held, &facts); err != nil {
			return model.WorkOperationReceipt{}, err
		}
	}
	dispositions := make([]model.WorkDispositionRecord, 0, len(in.Dispositions))
	for _, disposition := range in.Dispositions {
		written, err := commitDisposition(ctx, tx, disposition, in.CompositionIssue, revision+1, op, &facts)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		dispositions = append(dispositions, written)
	}
	dispositionsJSON, err := json.Marshal(dispositions)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	selection, err := readRecord[model.WorkSelectionRecord](ctx, tx, `insert into canonical_work_selections
		(composition_issue, composition_work_id, composition_revision, selected_versions, agreed_verification, dispositions, operation_id)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (composition_issue) do update set
		composition_work_id = excluded.composition_work_id, composition_revision = excluded.composition_revision,
		selected_versions = excluded.selected_versions,
		agreed_verification = (select coalesce(jsonb_agg(v order by v), '[]'::jsonb)
			from (select distinct v from jsonb_array_elements(
				canonical_work_selections.agreed_verification || excluded.agreed_verification) item(v)) obligations),
		dispositions = excluded.dispositions, operation_id = excluded.operation_id, updated_at = now()
		returning to_jsonb(canonical_work_selections)`, in.CompositionIssue, composition.WorkID, revision+1,
		in.SelectedVersions, jsonDefault(in.AgreedVerification, "[]"), dispositionsJSON, op.ID)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := writeFact(ctx, tx, composition.WorkID, "composition_selection", selection, op.Actor, op.SourceEvent, &facts); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := flushFacts(ctx, tx, facts); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, OperationSelection, StatusCommitted, 200, "", selection)
}

// commit applies one exact-revision reservation change and its durable receipt.
// The work row serializes all reservations for this original work.
func (in ReservationInput) commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (model.WorkOperationReceipt, error) {
	if err := validateReservation(in); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if replay, err := beginOperation(ctx, tx, &op, OperationReservation); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return model.WorkOperationReceipt{}, err
	}
	works, err := lockWorks(ctx, tx, []string{in.WorkID}, nil)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	// Refuse stale requests before storing a pending preparation.
	binding, held, err := checkReservation(ctx, tx, in, works[in.WorkID])
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	var participants []model.WorkConsent
	if in.Action == ActionRelease {
		participants = holderConsent(held)
	}
	if pending, err := collectConsent(ctx, tx, &op, works, participants, OperationReservation); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return model.WorkOperationReceipt{}, err
	}
	if err := checkReservationWork(in, works[in.WorkID]); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	reservation, err := applyReservation(ctx, tx, in, binding, held, nil)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, OperationReservation, StatusCommitted, 200, "", reservation)
}

func validateReservation(in ReservationInput) error {
	if err := CheckID(in.WorkID); err != nil {
		return err
	}
	if !slices.Contains(ReservationKinds, in.Kind) {
		return invalid("reservation kind must be management or execution")
	}
	switch in.Action {
	case ActionAcquire:
		if in.HolderSession == "" || in.HolderClaim == "" || in.HolderClaimIssue == "" {
			return invalid("acquire requires the holder's session, claim-owner issue and opaque claim reference")
		}
	case ActionConsume:
		if in.Kind != ReservationExecution || in.StepRef == "" || in.HolderSession == "" || in.HolderClaim == "" || in.HolderClaimIssue == "" {
			return invalid("consume requires an execution reservation and its actual holder session, qualified claim reference and step_ref")
		}
	case ActionRelease:
	default:
		return invalid("reservation operation must be acquire, consume or release; acknowledgements name a pending operation")
	}
	return nil
}

func latestReservation(ctx context.Context, q store.Queryer, workID, kind string) (*model.WorkReservationRecord, error) {
	held, err := readRecord[model.WorkReservationRecord](ctx, q, `select to_jsonb(r) from canonical_work_reservations r
		where work_id = $1 and kind = $2 order by revision desc, reservation_id desc limit 1`, workID, kind)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &held, nil
}

// checkReservationAvailable is the live-holder guard; the partial unique index
// independently rejects a concurrent insert even if a caller omitted this check.
func checkReservationAvailable(held *model.WorkReservationRecord) error {
	if held != nil && (held.State == StateActive || held.State == StateConsumed) {
		return ErrReservationConflict
	}
	return nil
}

// checkReservation checks locked control state once, with the exact revision
// before binding authority. Both a standalone change and a selection use it.
func checkReservation(ctx context.Context, q store.Queryer, in ReservationInput, work model.WorkRecord) (*model.WorkBindingRecord, *model.WorkReservationRecord, error) {
	held, err := latestReservation(ctx, q, in.WorkID, in.Kind)
	if err != nil {
		return nil, nil, err
	}
	var revision int64
	if held != nil {
		revision = held.Revision
	}
	if err := checkRevision(in.ExpectedRevision, revision); err != nil {
		return nil, nil, err
	}
	binding, err := activeBinding(ctx, q, in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	if err := authorizeReservation(in.Operation.Actor, work, binding, held, in.Action); err != nil {
		return nil, nil, err
	}
	return binding, held, nil
}

func checkReservationWork(in ReservationInput, work model.WorkRecord) error {
	if in.Kind == ReservationExecution && work.Kind != KindTask {
		return invalid("only original tasks own execution reservations")
	}
	return nil
}

func applyReservation(ctx context.Context, tx pgx.Tx, in ReservationInput, binding *model.WorkBindingRecord, held *model.WorkReservationRecord, facts *factBatch) (model.WorkReservationRecord, error) {
	if in.Kind == ReservationManagement {
		if in.Action == ActionAcquire && binding.ManagerSession != "" &&
			(binding.ManagerSession != in.HolderSession || binding.ManagerClaim != in.HolderClaim || binding.ManagerClaimIssue != in.HolderClaimIssue) {
			return model.WorkReservationRecord{}, ErrConsentRequired
		}
	}
	var written model.WorkReservationRecord
	var err error
	if in.Action == ActionAcquire {
		if err := checkReservationAvailable(held); err != nil {
			return model.WorkReservationRecord{}, err
		}
		written, err = insertReservation(ctx, tx, in, in.ExpectedRevision+1)
	} else {
		if held == nil || held.State == StateReleased {
			return model.WorkReservationRecord{}, ErrReservationConflict
		}
		written = *held
		switch in.Action {
		case ActionConsume:
			if held.State != StateActive || held.HolderSession != in.HolderSession || held.HolderClaim != in.HolderClaim || held.HolderClaimIssue != in.HolderClaimIssue {
				return model.WorkReservationRecord{}, ErrReservationConflict
			}
			written.State, written.StepRef = StateConsumed, in.StepRef
		case ActionRelease:
			written.State = StateReleased
		}
		written, err = readRecord[model.WorkReservationRecord](ctx, tx, `update canonical_work_reservations set
			state = $2, step_ref = $3, revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`,
			held.ReservationID, written.State, written.StepRef)
	}
	if err != nil {
		return model.WorkReservationRecord{}, err
	}
	if in.Kind == ReservationManagement && (in.Action == ActionAcquire || in.Action == ActionRelease) {
		session, claim, claimIssue := written.HolderSession, written.HolderClaim, written.HolderClaimIssue
		if in.Action == ActionRelease {
			session, claim, claimIssue = "", "", ""
		}
		updated, err := writeBindingManager(ctx, tx, TransitionInput{WorkID: in.WorkID,
			ManagerSession: session, ManagerClaim: claim, ManagerClaimIssue: claimIssue,
			ContainingWorkflowID: binding.ContainingWorkflowID, AssignedAllocation: binding.AssignedAllocation})
		if err != nil {
			return model.WorkReservationRecord{}, err
		}
		if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, in.Operation.Actor, in.Operation.SourceEvent, facts); err != nil {
			return model.WorkReservationRecord{}, err
		}
	}
	if err := writeFact(ctx, tx, in.WorkID, in.Kind+"_reservation", written, in.Operation.Actor, in.Operation.SourceEvent, facts); err != nil {
		return model.WorkReservationRecord{}, err
	}
	return written, nil
}

// insertReservation writes a new live holder at the checked next revision.
func insertReservation(ctx context.Context, tx pgx.Tx, in ReservationInput, revision int64) (model.WorkReservationRecord, error) {
	written, err := readRecord[model.WorkReservationRecord](ctx, tx, `insert into canonical_work_reservations
		(reservation_id, work_id, kind, holder_session, holder_claim, holder_claim_issue, allocation, revision, state)
		values ($1, $2, $3, $4, $5, $6, $7, $8, 'active') on conflict do nothing
		returning to_jsonb(canonical_work_reservations)`, uuid.NewString(), in.WorkID, in.Kind,
		in.HolderSession, in.HolderClaim, in.HolderClaimIssue, in.Allocation, revision)
	if errors.Is(err, ErrNotFound) {
		return model.WorkReservationRecord{}, ErrReservationConflict
	}
	return written, err
}

// writeBindingManager changes one active binding's management and parentage.
// Reservation changes pass its current parent and allocation through unchanged.
func writeBindingManager(ctx context.Context, tx pgx.Tx, in TransitionInput) (model.WorkBindingRecord, error) {
	return readRecord[model.WorkBindingRecord](ctx, tx, `update canonical_work_bindings set manager_session = $2,
		manager_claim = $3, manager_claim_issue = $4, containing_workflow_id = $5, assigned_allocation = $6,
		management_revision = management_revision + 1, updated_at = now()
		where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, in.WorkID,
		in.ManagerSession, in.ManagerClaim, in.ManagerClaimIssue, in.ContainingWorkflowID, in.AssignedAllocation)
}

// commit changes management/parentage, keeping execution reservations untouched.
// A disposition is prepared as a pending receipt here; a selection is the sole
// writer of committed dispositions.
func (in TransitionInput) commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (model.WorkOperationReceipt, error) {
	if err := CheckID(in.WorkID); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if (in.ManagerSession == "") != (in.ManagerClaim == "") || (in.ManagerSession == "") != (in.ManagerClaimIssue == "") {
		return model.WorkOperationReceipt{}, invalid("transition requires the complete manager session and qualified opaque claim reference, or no manager")
	}
	if in.ExpectedCompositionRevision != nil && in.CompositionIssue == "" {
		return model.WorkOperationReceipt{}, invalid("a composition revision requires its composition issue")
	}
	if replay, err := beginOperation(ctx, tx, &op, OperationTransition); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return model.WorkOperationReceipt{}, err
	}
	if in.ExpectedCompositionRevision != nil {
		if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
			return model.WorkOperationReceipt{}, err
		}
		revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		if err := checkRevision(*in.ExpectedCompositionRevision, revision); err != nil {
			return model.WorkOperationReceipt{}, err
		}
	}
	works, err := lockWorks(ctx, tx, op.state.WorkIDs, nil)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := checkParent(in.WorkID, in.ContainingWorkflowID, works); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	binding, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if binding == nil {
		return model.WorkOperationReceipt{}, ErrNotFound
	}
	if err := authorizeSource(op.Actor, works[in.WorkID], binding); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := checkRevision(in.ExpectedManagementRevision, binding.ManagementRevision); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	for id := range works {
		if id == in.WorkID {
			continue
		}
		parentBinding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		revision := int64(0)
		if parentBinding != nil {
			revision = parentBinding.ManagementRevision
		}
		expectedRevision, ok := in.ExpectedManagementRevisions[id]
		if !ok || checkRevision(expectedRevision, revision) != nil {
			return model.WorkOperationReceipt{}, ErrRevisionConflict
		}
	}
	participants := managerConsent(binding)
	if in.ManagerSession != "" {
		participants = append(participants, model.WorkConsent{WorkID: in.WorkID, Kind: ConsentManager,
			Session: in.ManagerSession, Claim: in.ManagerClaim, ClaimIssue: in.ManagerClaimIssue, Revision: binding.ManagementRevision})
	}
	if in.ContainingWorkflowID != nil {
		parentBinding, err := activeBinding(ctx, tx, *in.ContainingWorkflowID)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		participants = append(participants, managerConsent(parentBinding)...)
	}
	if in.Disposition != nil {
		if in.Disposition.WorkID != in.WorkID {
			return model.WorkOperationReceipt{}, invalid("prepared disposition must name the transition's work")
		}
		if err := checkDisposition(ctx, tx, *in.Disposition, in.ExpectedManagementRevision, works); err != nil {
			return model.WorkOperationReceipt{}, err
		}
		required, err := dispositionConsent(ctx, tx, *in.Disposition)
		if err != nil {
			return model.WorkOperationReceipt{}, err
		}
		participants = append(participants, required...)
	}
	if pending, err := collectConsent(ctx, tx, &op, works, participants, OperationTransition); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return model.WorkOperationReceipt{}, err
	}
	if in.Disposition != nil {
		return finishOperation(ctx, tx, op, OperationTransition, StatusPending, 202, "", in.Disposition)
	}
	updated, err := writeBindingManager(ctx, tx, in)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := transitionManagementReservation(ctx, tx, in, nil); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, op.Actor, op.SourceEvent, nil); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, OperationTransition, StatusCommitted, 200, "", updated)
}

func transitionManagementReservation(ctx context.Context, tx pgx.Tx, in TransitionInput, facts *factBatch) error {
	held, err := latestReservation(ctx, tx, in.WorkID, ReservationManagement)
	if err != nil {
		return err
	}
	var revision int64
	if held != nil {
		revision = held.Revision
	}
	session, claim, claimIssue := in.ManagerSession, in.ManagerClaim, in.ManagerClaimIssue
	state := StateActive
	if in.ManagerSession == "" {
		state = StateReleased
		if held != nil {
			session, claim, claimIssue = held.HolderSession, held.HolderClaim, held.HolderClaimIssue
		}
	}
	var written model.WorkReservationRecord
	if held != nil && held.State != StateReleased {
		written, err = readRecord[model.WorkReservationRecord](ctx, tx, `update canonical_work_reservations set
			holder_session = $2, holder_claim = $3, holder_claim_issue = $4, allocation = $5, state = $6,
			revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`, held.ReservationID,
			session, claim, claimIssue, in.AssignedAllocation, state)
	} else if in.ManagerSession != "" {
		written, err = insertReservation(ctx, tx, ReservationInput{WorkID: in.WorkID, Kind: ReservationManagement,
			HolderSession: in.ManagerSession, HolderClaim: in.ManagerClaim, HolderClaimIssue: in.ManagerClaimIssue,
			Allocation: in.AssignedAllocation}, revision+1)
	} else {
		return nil
	}
	if err != nil {
		return err
	}
	return writeFact(ctx, tx, in.WorkID, "management_reservation", written, in.Operation.Actor, in.Operation.SourceEvent, facts)
}

func checkDisposition(ctx context.Context, tx pgx.Tx, disposition model.WorkDispositionRecord, expected int64, works map[string]model.WorkRecord) error {
	if !slices.Contains(DispositionKinds, disposition.Kind) {
		return invalid("disposition kind must be cancel or transfer")
	}
	if strings.TrimSpace(disposition.Reason) == "" {
		return invalid("disposition requires its owner's reason")
	}
	if err := checkArray(disposition.ArchivalRefs, true); err != nil {
		return err
	}
	if disposition.Kind == DispositionTransfer {
		if disposition.DestinationWorkID == nil {
			return invalid("transfer requires its destination workflow")
		}
		if err := checkParent(disposition.WorkID, disposition.DestinationWorkID, works); err != nil {
			return err
		}
	} else if disposition.DestinationWorkID != nil {
		return invalid("cancel has no destination workflow")
	}
	binding, err := activeBinding(ctx, tx, disposition.WorkID)
	if err != nil {
		return err
	}
	if binding == nil {
		return ErrNotFound
	}
	return checkRevision(expected, binding.ManagementRevision)
}

func commitDisposition(ctx context.Context, tx pgx.Tx, disposition model.WorkDispositionRecord, issue string, revision int64, op preparedOperation, facts *factBatch) (model.WorkDispositionRecord, error) {
	if disposition.Kind == DispositionCancel {
		var live bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from canonical_work_reservations
			where work_id = $1 and state in ('active', 'consumed'))`, disposition.WorkID).Scan(&live); err != nil {
			return model.WorkDispositionRecord{}, err
		}
		if live {
			return model.WorkDispositionRecord{}, ErrReservationConflict
		}
	}
	written, err := readRecord[model.WorkDispositionRecord](ctx, tx, `insert into canonical_work_dispositions
		(work_id, selection_issue, selection_revision, kind, reason, archival_refs, destination_work_id)
		values ($1, $2, $3, $4, $5, $6, $7) returning to_jsonb(canonical_work_dispositions)`,
		disposition.WorkID, issue, revision, disposition.Kind, disposition.Reason,
		jsonDefault(disposition.ArchivalRefs, "[]"), disposition.DestinationWorkID)
	if err != nil {
		return model.WorkDispositionRecord{}, err
	}
	var binding model.WorkBindingRecord
	if disposition.Kind == DispositionCancel {
		binding, err = readRecord[model.WorkBindingRecord](ctx, tx, `update canonical_work_bindings set active = false,
			management_revision = management_revision + 1, updated_at = now()
			where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, disposition.WorkID)
	} else {
		destination, readErr := activeBinding(ctx, tx, *disposition.DestinationWorkID)
		if readErr != nil {
			return model.WorkDispositionRecord{}, readErr
		}
		if destination == nil {
			return model.WorkDispositionRecord{}, ErrNotFound
		}
		transition := TransitionInput{Operation: op.OperationInput, WorkID: disposition.WorkID,
			ManagerSession: destination.ManagerSession, ManagerClaim: destination.ManagerClaim, ManagerClaimIssue: destination.ManagerClaimIssue,
			ContainingWorkflowID: disposition.DestinationWorkID, AssignedAllocation: destination.AssignedAllocation}
		binding, err = writeBindingManager(ctx, tx, transition)
		if err == nil {
			err = transitionManagementReservation(ctx, tx, transition, facts)
		}
	}
	if err != nil {
		return model.WorkDispositionRecord{}, err
	}
	if err := writeFact(ctx, tx, disposition.WorkID, "canonical_binding", binding, op.Actor, op.SourceEvent, facts); err != nil {
		return model.WorkDispositionRecord{}, err
	}
	if err := writeFact(ctx, tx, disposition.WorkID, "canonical_disposition", written, op.Actor, op.SourceEvent, facts); err != nil {
		return model.WorkDispositionRecord{}, err
	}
	return written, nil
}

func authorizeReservation(actor Actor, work model.WorkRecord, binding *model.WorkBindingRecord, held *model.WorkReservationRecord, action string) error {
	if binding == nil {
		return ErrNotFound
	}
	if authorizeSource(actor, work, binding) == nil {
		return nil
	}
	if action != ActionAcquire && held != nil && actor.Session == held.HolderSession &&
		slices.Contains(actor.Claims, ClaimReference{Issue: held.HolderClaimIssue, Reference: held.HolderClaim}) && checkActor(actor) == nil {
		return nil
	}
	return ErrUnauthorized
}

func dispositionConsent(ctx context.Context, q store.Queryer, disposition model.WorkDispositionRecord) ([]model.WorkConsent, error) {
	binding, err := activeBinding(ctx, q, disposition.WorkID)
	if err != nil {
		return nil, err
	}
	participants := managerConsent(binding)
	if disposition.DestinationWorkID != nil {
		destination, err := activeBinding(ctx, q, *disposition.DestinationWorkID)
		if err != nil {
			return nil, err
		}
		participants = append(participants, managerConsent(destination)...)
	}
	if disposition.Kind == DispositionCancel {
		held, err := latestReservation(ctx, q, disposition.WorkID, ReservationExecution)
		if err != nil {
			return nil, err
		}
		participants = append(participants, holderConsent(held)...)
	}
	return participants, nil
}

func compositionRevision(ctx context.Context, q store.Queryer, issue string) (int64, error) {
	var revision int64
	err := q.QueryRow(ctx, `select composition_revision from canonical_work_selections where composition_issue = $1`, issue).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

func checkArray(data json.RawMessage, optional bool) error {
	if optional && len(data) == 0 {
		return nil
	}
	if !json.Valid(data) || !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		return invalid("selection vectors and archival references must be JSON arrays")
	}
	return nil
}

func jsonDefault(data json.RawMessage, fallback string) json.RawMessage {
	if len(data) == 0 {
		return json.RawMessage(fallback)
	}
	return data
}
