package workgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Commit applies a decision prepared by Intent in the caller's transaction.
func Commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (WorkOperationReceipt, error) {
	return op.decision.commit(ctx, tx, op)
}

// commit changes the composition and all named control records together.
// A stale expected revision returns before any projection or graph fact is written, and so does
// a binding into a view the actor may not take (authorizeView), before any consent is recorded.
// It asks each distinct manager's consent once (distinctManagers), as a transition does.
// The caller rolls back on any error, including a later binding/reservation refusal.
func (in SelectionInput) commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (WorkOperationReceipt, error) {
	if in.SelectedVersions == nil {
		return WorkOperationReceipt{}, invalid("selection vectors and archival references must be JSON arrays")
	}
	if err := checkArray(in.AgreedVerification); err != nil {
		return WorkOperationReceipt{}, err
	}
	if in.CompositionIssue == "" {
		return WorkOperationReceipt{}, invalid("selection requires a composition issue")
	}
	// A selection writes one disposition row per work: a second one would meet the first at the
	// table's primary key.
	disposed := make(map[string]bool, len(in.Dispositions))
	for _, disposition := range in.Dispositions {
		if disposed[disposition.WorkID] {
			return WorkOperationReceipt{}, invalid("a selection disposes of each work at most once")
		}
		disposed[disposition.WorkID] = true
	}
	if replay, err := beginOperation(ctx, tx, &op, OperationSelection); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return WorkOperationReceipt{}, err
	}
	if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
		return WorkOperationReceipt{}, err
	}
	views := make([]string, 0, len(in.Bindings))
	for _, binding := range in.Bindings {
		if err := validateBinding(binding); err != nil {
			return WorkOperationReceipt{}, err
		}
		views = append(views, binding.ViewIssue)
	}
	works, err := lockWorks(ctx, tx, op.state.WorkIDs, in.Registrations)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	composition := works[in.CompositionWorkID]
	compositionBinding, err := activeBinding(ctx, tx, composition.WorkID)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if composition.Kind != KindWorkflow || (composition.OriginIssue != in.CompositionIssue &&
		(compositionBinding == nil || compositionBinding.ViewIssue != in.CompositionIssue)) {
		return WorkOperationReceipt{}, invalid("composition work must be the original workflow of the composition issue or its active view")
	}
	if err := authorizeSource(op.Actor, composition, compositionBinding); err != nil {
		return WorkOperationReceipt{}, err
	}
	revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if err := checkRevision(in.ExpectedCompositionRevision, revision); err != nil {
		return WorkOperationReceipt{}, err
	}
	for id := range works {
		binding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		expected, supplied := in.ExpectedManagementRevisions[id]
		if binding != nil {
			if !supplied {
				return WorkOperationReceipt{}, ErrRevisionConflict
			}
			if err := checkRevision(expected, binding.ManagementRevision); err != nil {
				return WorkOperationReceipt{}, err
			}
		} else if supplied && expected != 0 {
			return WorkOperationReceipt{}, ErrRevisionConflict
		}
	}
	if err := lockKeys(ctx, tx, "view", views); err != nil {
		return WorkOperationReceipt{}, err
	}
	// A view the caller may not take is refused here, before any consent is recorded or any
	// pending operation stored.
	for _, view := range views {
		if err := authorizeView(op.Actor, view); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	// Check handover authority before a requested release could hide a live holder.
	for _, disposition := range in.Dispositions {
		if err := checkDisposition(ctx, tx, disposition, in.ExpectedManagementRevisions[disposition.WorkID], works); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	var participants []WorkConsent
	for _, disposition := range in.Dispositions {
		required, err := dispositionConsent(ctx, tx, disposition, in.ExpectedManagementRevisions)
		if err != nil {
			return WorkOperationReceipt{}, err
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
			return WorkOperationReceipt{}, err
		}
		participants = append(participants, holderConsent(held)...)
	}
	if pending, err := collectConsent(ctx, tx, &op, works, distinctManagers(participants), OperationSelection); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return WorkOperationReceipt{}, err
	}
	op.Actor = consentedActor(op, works)
	for _, registration := range in.Registrations {
		// A zero creation time denotes coordinates for an original absent at the
		// locked read, not a Work identity committed by the preparation.
		if !works[registration.WorkID].CreatedAt.IsZero() {
			continue
		}
		work, err := ensureWork(ctx, tx, EnsureWorkInput{WorkID: registration.WorkID, Kind: registration.Kind,
			OriginProject: registration.OriginProject, OriginIssue: registration.OriginIssue,
			OriginBlock: registration.OriginBlock, OriginGeneration: registration.OriginGeneration,
			DefinitionDocument: registration.DefinitionDocument, DefinitionVersion: registration.DefinitionVersion,
			Actor: op.Actor, SourceEvent: op.SourceEvent})
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		if work.WorkID != registration.WorkID {
			return WorkOperationReceipt{}, ErrRevisionConflict
		}
		works[work.WorkID] = work
	}
	var facts factBatch
	for _, binding := range in.Bindings {
		binding.Actor, binding.SourceEvent = op.Actor, op.SourceEvent
		if err := commitBinding(ctx, tx, binding, in.ExpectedManagementRevisions[binding.WorkID], works, &facts); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	seen := make(map[string]bool, len(in.Reservations))
	for _, reservation := range in.Reservations {
		key := reservation.WorkID + "/" + reservation.Kind
		if seen[key] {
			return WorkOperationReceipt{}, invalid("a selection changes each reservation kind at most once")
		}
		seen[key] = true
		reservation.Operation = op.OperationInput
		if err := validateReservation(reservation); err != nil {
			return WorkOperationReceipt{}, err
		}
		if err := checkReservationWork(reservation, works[reservation.WorkID]); err != nil {
			return WorkOperationReceipt{}, err
		}
		binding, held, err := checkReservation(ctx, tx, reservation, works[reservation.WorkID])
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		if _, err := applyReservation(ctx, tx, reservation, binding, held, &facts); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	dispositions := make([]WorkDispositionRecord, 0, len(in.Dispositions))
	for _, disposition := range in.Dispositions {
		written, err := commitDisposition(ctx, tx, disposition, in.CompositionIssue, revision+1, op, &facts)
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		dispositions = append(dispositions, written)
	}
	dispositionsJSON, err := json.Marshal(dispositions)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	selection, err := readRecord[WorkSelectionRecord](ctx, tx, `insert into canonical_work_selections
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
		return WorkOperationReceipt{}, err
	}
	if err := writeFact(ctx, tx, composition.WorkID, "composition_selection", selection, op.Actor, op.SourceEvent, &facts); err != nil {
		return WorkOperationReceipt{}, err
	}
	if err := flushFacts(ctx, tx, facts); err != nil {
		return WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, OperationSelection, StatusCommitted, 200, "", selection)
}

// commit applies one exact-revision reservation change and its durable receipt.
// The work row serializes all reservations for this original work.
func (in ReservationInput) commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (WorkOperationReceipt, error) {
	if err := validateReservation(in); err != nil {
		return WorkOperationReceipt{}, err
	}
	if replay, err := beginOperation(ctx, tx, &op, OperationReservation); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return WorkOperationReceipt{}, err
	}
	works, err := lockWorks(ctx, tx, []string{in.WorkID}, nil)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	// Refuse stale requests before storing a pending preparation.
	binding, held, err := checkReservation(ctx, tx, in, works[in.WorkID])
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	var participants []WorkConsent
	if in.Action == ActionRelease {
		participants = holderConsent(held)
	}
	if pending, err := collectConsent(ctx, tx, &op, works, participants, OperationReservation); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return WorkOperationReceipt{}, err
	}
	if err := checkReservationWork(in, works[in.WorkID]); err != nil {
		return WorkOperationReceipt{}, err
	}
	reservation, err := applyReservation(ctx, tx, in, binding, held, nil)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, OperationReservation, StatusCommitted, 200, "", reservation)
}

func validateReservation(in ReservationInput) error {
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

func latestReservation(ctx context.Context, q store.Queryer, workID, kind string) (*WorkReservationRecord, error) {
	held, err := readRecord[WorkReservationRecord](ctx, q, `select to_jsonb(r) from canonical_work_reservations r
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
func checkReservationAvailable(held *WorkReservationRecord) error {
	if held != nil && (held.State == StateActive || held.State == StateConsumed) {
		return ErrReservationConflict
	}
	return nil
}

// checkReservation checks locked control state once, with the exact revision
// before binding authority. Both a standalone change and a selection use it.
func checkReservation(ctx context.Context, q store.Queryer, in ReservationInput, work WorkRecord) (*WorkBindingRecord, *WorkReservationRecord, error) {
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

func checkReservationWork(in ReservationInput, work WorkRecord) error {
	if in.Kind == ReservationExecution && work.Kind != KindTask {
		return invalid("only original tasks own execution reservations")
	}
	return nil
}

func applyReservation(ctx context.Context, tx pgx.Tx, in ReservationInput, binding *WorkBindingRecord, held *WorkReservationRecord, facts *factBatch) (WorkReservationRecord, error) {
	if in.Kind == ReservationManagement {
		if in.Action == ActionAcquire && binding.ManagerSession != "" &&
			(binding.ManagerSession != in.HolderSession || binding.ManagerClaim != in.HolderClaim || binding.ManagerClaimIssue != in.HolderClaimIssue) {
			return WorkReservationRecord{}, ErrConsentRequired
		}
	}
	var written WorkReservationRecord
	var err error
	if in.Action == ActionAcquire {
		if err := checkReservationAvailable(held); err != nil {
			return WorkReservationRecord{}, err
		}
		written, err = insertReservation(ctx, tx, in, in.ExpectedRevision+1)
	} else {
		if held == nil || held.State == StateReleased {
			return WorkReservationRecord{}, ErrReservationConflict
		}
		written = *held
		switch in.Action {
		case ActionConsume:
			if held.State != StateActive || held.HolderSession != in.HolderSession || held.HolderClaim != in.HolderClaim || held.HolderClaimIssue != in.HolderClaimIssue {
				return WorkReservationRecord{}, ErrReservationConflict
			}
			written.State, written.StepRef = StateConsumed, in.StepRef
		case ActionRelease:
			written.State = StateReleased
		}
		written, err = readRecord[WorkReservationRecord](ctx, tx, `update canonical_work_reservations set
			state = $2, step_ref = $3, revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`,
			held.ReservationID, written.State, written.StepRef)
	}
	if err != nil {
		return WorkReservationRecord{}, err
	}
	if in.Kind == ReservationManagement && (in.Action == ActionAcquire || in.Action == ActionRelease) {
		next := *binding
		next.ManagerSession, next.ManagerClaim, next.ManagerClaimIssue = written.HolderSession, written.HolderClaim, written.HolderClaimIssue
		if in.Action == ActionRelease {
			next.ManagerSession, next.ManagerClaim, next.ManagerClaimIssue = "", "", ""
		}
		updated, err := writeBindingControl(ctx, tx, next)
		if err != nil {
			return WorkReservationRecord{}, err
		}
		if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, in.Operation.Actor, in.Operation.SourceEvent, facts); err != nil {
			return WorkReservationRecord{}, err
		}
	}
	if err := writeFact(ctx, tx, in.WorkID, in.Kind+"_reservation", written, in.Operation.Actor, in.Operation.SourceEvent, facts); err != nil {
		return WorkReservationRecord{}, err
	}
	return written, nil
}

// insertReservation writes a new live holder at the checked next revision.
func insertReservation(ctx context.Context, tx pgx.Tx, in ReservationInput, revision int64) (WorkReservationRecord, error) {
	written, err := readRecord[WorkReservationRecord](ctx, tx, `insert into canonical_work_reservations
		(reservation_id, work_id, kind, holder_session, holder_claim, holder_claim_issue, allocation, revision, state)
		values ($1, $2, $3, $4, $5, $6, $7, $8, 'active') on conflict do nothing
		returning to_jsonb(canonical_work_reservations)`, uuid.NewString(), in.WorkID, in.Kind,
		in.HolderSession, in.HolderClaim, in.HolderClaimIssue, in.Allocation, revision)
	if errors.Is(err, ErrNotFound) {
		return WorkReservationRecord{}, ErrReservationConflict
	}
	return written, err
}

// writeBindingControl writes next's binding control, its manager, containing workflow and assigned
// allocation, over its work's active binding, one management revision on. A caller passes on each
// value it does not change from the binding it read.
func writeBindingControl(ctx context.Context, tx pgx.Tx, next WorkBindingRecord) (WorkBindingRecord, error) {
	return readRecord[WorkBindingRecord](ctx, tx, `update canonical_work_bindings set manager_session = $2,
		manager_claim = $3, manager_claim_issue = $4, containing_workflow_id = $5, assigned_allocation = $6,
		management_revision = management_revision + 1, updated_at = now()
		where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, next.WorkID,
		next.ManagerSession, next.ManagerClaim, next.ManagerClaimIssue, next.ContainingWorkflowID, next.AssignedAllocation)
}

// checkTransition refuses a transition that names no change, or a change it does not name
// whole: a handover names the manager's session, claim issue and claim, a reparent the workflow
// it moves the work into, and a detach the workflow the work leaves and no new one. A
// disposition is a transition of its own, prepared here and committed by a selection, so one
// that also names another change is refused rather than left half applied.
func checkTransition(in TransitionInput) error {
	if (in.ManagerSession == "") != (in.ManagerClaim == "") || (in.ManagerSession == "") != (in.ManagerClaimIssue == "") {
		return invalid("a handover requires the complete manager session and qualified opaque claim reference; a transition that hands over nothing names none of them")
	}
	if change := in.ParentChange; change != nil {
		switch {
		case change.Kind == ParentReparent && change.ContainingWorkflowID == nil:
			return invalid("a reparent requires the containing workflow it moves the work into")
		case change.Kind == ParentDetach && (change.ExpectedContainingWorkflowID == nil || change.ContainingWorkflowID != nil):
			return invalid("a detach names the containing workflow the work leaves, and no new one")
		case change.Kind != ParentReparent && change.Kind != ParentDetach:
			return invalid("a parent change is a reparent or a detach")
		}
	}
	if in.ManagerSession == "" && in.ParentChange == nil && in.AllocationChange == nil && in.Disposition == nil {
		return invalid("a transition names a change: a manager, a parent_change, an allocation_change or a disposition")
	}
	if in.Disposition != nil && (in.ManagerSession != "" || in.ParentChange != nil || in.AllocationChange != nil) {
		return invalid("a disposition is a transition of its own: it names no manager, parent_change or allocation_change")
	}
	if in.ExpectedCompositionRevision != nil && in.CompositionIssue == "" {
		return invalid("a composition revision requires its composition issue")
	}
	return nil
}

// next is binding as the transition leaves it: the manager it hands over to, and the containing
// workflow and allocation of each change it names, which names the stored value as current or is
// refused as stale. A value the transition names no change of stays as stored.
func (in TransitionInput) next(binding WorkBindingRecord, works map[string]WorkRecord) (WorkBindingRecord, error) {
	next := binding
	if in.ManagerSession != "" {
		next.ManagerSession, next.ManagerClaim, next.ManagerClaimIssue = in.ManagerSession, in.ManagerClaim, in.ManagerClaimIssue
	}
	if change := in.ParentChange; change != nil {
		if !sameOptionalID(binding.ContainingWorkflowID, change.ExpectedContainingWorkflowID) {
			return WorkBindingRecord{}, fmt.Errorf("%w: the work's containing workflow is not the one its parent change names", ErrRevisionConflict)
		}
		if err := checkParent(in.WorkID, change.ContainingWorkflowID, works); err != nil {
			return WorkBindingRecord{}, err
		}
		next.ContainingWorkflowID = change.ContainingWorkflowID
	}
	if change := in.AllocationChange; change != nil {
		if binding.AssignedAllocation != change.ExpectedAssignedAllocation {
			return WorkBindingRecord{}, fmt.Errorf("%w: the work's assigned allocation is not the one its allocation change names", ErrRevisionConflict)
		}
		next.AssignedAllocation = change.AssignedAllocation
	}
	return next, nil
}

// transitionConsent is the managers' consent a transition from binding to next needs: the work's
// current manager's, the consent of the manager it hands over to, and where the work leaves or
// joins a containing workflow, that workflow's manager's, read from bindings, the active binding
// of each work the transition locked. A workflow without one there gives no consent.
func transitionConsent(in TransitionInput, binding, next WorkBindingRecord, bindings map[string]*WorkBindingRecord) []WorkConsent {
	participants := managerConsent(&binding)
	if in.ManagerSession != "" {
		participants = append(participants, WorkConsent{WorkID: in.WorkID, Kind: ConsentManager,
			Session: in.ManagerSession, Claim: in.ManagerClaim, ClaimIssue: in.ManagerClaimIssue, Revision: binding.ManagementRevision})
	}
	if sameOptionalID(binding.ContainingWorkflowID, next.ContainingWorkflowID) {
		return participants
	}
	for _, parent := range []*string{binding.ContainingWorkflowID, next.ContainingWorkflowID} {
		if parent == nil {
			continue
		}
		participants = append(participants, managerConsent(bindings[*parent])...)
	}
	return participants
}

// commit changes the manager, containing workflow and allocation a transition names, keeping
// execution reservations untouched. A disposition is prepared as a pending receipt here; a
// selection is the sole writer of committed dispositions.
func (in TransitionInput) commit(ctx context.Context, tx pgx.Tx, op preparedOperation) (WorkOperationReceipt, error) {
	if err := checkTransition(in); err != nil {
		return WorkOperationReceipt{}, err
	}
	if replay, err := beginOperation(ctx, tx, &op, OperationTransition); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return WorkOperationReceipt{}, err
	}
	if in.ExpectedCompositionRevision != nil {
		if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
			return WorkOperationReceipt{}, err
		}
		revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		if err := checkRevision(*in.ExpectedCompositionRevision, revision); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	works, err := lockWorks(ctx, tx, op.state.WorkIDs, nil)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	binding, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if binding == nil {
		return WorkOperationReceipt{}, ErrNotFound
	}
	if err := authorizeSource(op.Actor, works[in.WorkID], binding); err != nil {
		return WorkOperationReceipt{}, err
	}
	if err := checkRevision(in.ExpectedManagementRevision, binding.ManagementRevision); err != nil {
		return WorkOperationReceipt{}, err
	}
	next, err := in.next(*binding, works)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	// bindings is the active binding of each locked work, the work's own among them, read once:
	// transitionConsent asks each manager's consent at the revision checked here.
	bindings := make(map[string]*WorkBindingRecord, len(works))
	bindings[in.WorkID] = binding
	for id := range works {
		if id == in.WorkID {
			continue
		}
		parentBinding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		bindings[id] = parentBinding
		revision := int64(0)
		if parentBinding != nil {
			revision = parentBinding.ManagementRevision
		}
		expectedRevision, ok := in.ExpectedManagementRevisions[id]
		if !ok || checkRevision(expectedRevision, revision) != nil {
			return WorkOperationReceipt{}, ErrRevisionConflict
		}
	}
	participants := transitionConsent(in, *binding, next, bindings)
	if in.Disposition != nil {
		if in.Disposition.WorkID != in.WorkID {
			return WorkOperationReceipt{}, invalid("prepared disposition must name the transition's work")
		}
		if err := checkDisposition(ctx, tx, *in.Disposition, in.ExpectedManagementRevision, works); err != nil {
			return WorkOperationReceipt{}, err
		}
		required, err := dispositionConsent(ctx, tx, *in.Disposition, in.ExpectedManagementRevisions)
		if err != nil {
			return WorkOperationReceipt{}, err
		}
		participants = append(participants, required...)
	}
	if pending, err := collectConsent(ctx, tx, &op, works, distinctManagers(participants), OperationTransition); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return WorkOperationReceipt{}, err
	}
	if in.Disposition != nil {
		return finishOperation(ctx, tx, op, OperationTransition, StatusPending, 202, "", in.Disposition)
	}
	updated, err := writeBindingControl(ctx, tx, next)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if in.ManagerSession != "" || in.AllocationChange != nil {
		if err := transitionManagementReservation(ctx, tx, updated, op.Actor, op.SourceEvent, nil); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, op.Actor, op.SourceEvent, nil); err != nil {
		return WorkOperationReceipt{}, err
	}
	return finishOperation(ctx, tx, op, OperationTransition, StatusCommitted, 200, "", updated)
}

// transitionManagementReservation moves the work's management reservation to binding's manager
// and allocation: a live reservation follows them, or is released where binding has no manager,
// and a manager whose work holds none takes a new one.
func transitionManagementReservation(ctx context.Context, tx pgx.Tx, binding WorkBindingRecord, actor Actor, sourceEvent int64, facts *factBatch) error {
	held, err := latestReservation(ctx, tx, binding.WorkID, ReservationManagement)
	if err != nil {
		return err
	}
	var revision int64
	if held != nil {
		revision = held.Revision
	}
	session, claim, claimIssue := binding.ManagerSession, binding.ManagerClaim, binding.ManagerClaimIssue
	state := StateActive
	if binding.ManagerSession == "" {
		state = StateReleased
		if held != nil {
			session, claim, claimIssue = held.HolderSession, held.HolderClaim, held.HolderClaimIssue
		}
	}
	var written WorkReservationRecord
	if held != nil && held.State != StateReleased {
		written, err = readRecord[WorkReservationRecord](ctx, tx, `update canonical_work_reservations set
			holder_session = $2, holder_claim = $3, holder_claim_issue = $4, allocation = $5, state = $6,
			revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`, held.ReservationID,
			session, claim, claimIssue, binding.AssignedAllocation, state)
	} else if binding.ManagerSession != "" {
		written, err = insertReservation(ctx, tx, ReservationInput{WorkID: binding.WorkID, Kind: ReservationManagement,
			HolderSession: binding.ManagerSession, HolderClaim: binding.ManagerClaim, HolderClaimIssue: binding.ManagerClaimIssue,
			Allocation: binding.AssignedAllocation}, revision+1)
	} else {
		return nil
	}
	if err != nil {
		return err
	}
	return writeFact(ctx, tx, binding.WorkID, "management_reservation", written, actor, sourceEvent, facts)
}

func checkDisposition(ctx context.Context, tx pgx.Tx, disposition WorkDispositionRecord, expected int64, works map[string]WorkRecord) error {
	if !slices.Contains(DispositionKinds, disposition.Kind) {
		return invalid("disposition kind must be cancel or transfer")
	}
	if strings.TrimSpace(disposition.Reason) == "" {
		return invalid("disposition requires its owner's reason")
	}
	if err := checkArray(disposition.ArchivalRefs); err != nil {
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

func commitDisposition(ctx context.Context, tx pgx.Tx, disposition WorkDispositionRecord, issue string, revision int64, op preparedOperation, facts *factBatch) (WorkDispositionRecord, error) {
	if disposition.Kind == DispositionCancel {
		var live bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from canonical_work_reservations
			where work_id = $1 and state in ('active', 'consumed'))`, disposition.WorkID).Scan(&live); err != nil {
			return WorkDispositionRecord{}, err
		}
		if live {
			return WorkDispositionRecord{}, ErrReservationConflict
		}
	}
	written, err := readRecord[WorkDispositionRecord](ctx, tx, `insert into canonical_work_dispositions
		(work_id, selection_issue, selection_revision, kind, reason, archival_refs, destination_work_id)
		values ($1, $2, $3, $4, $5, $6, $7) returning to_jsonb(canonical_work_dispositions)`,
		disposition.WorkID, issue, revision, disposition.Kind, disposition.Reason,
		jsonDefault(disposition.ArchivalRefs, "[]"), disposition.DestinationWorkID)
	if err != nil {
		return WorkDispositionRecord{}, err
	}
	var binding WorkBindingRecord
	if disposition.Kind == DispositionCancel {
		binding, err = readRecord[WorkBindingRecord](ctx, tx, `update canonical_work_bindings set active = false,
			management_revision = management_revision + 1, updated_at = now()
			where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, disposition.WorkID)
	} else {
		destination, readErr := activeBinding(ctx, tx, *disposition.DestinationWorkID)
		if readErr != nil {
			return WorkDispositionRecord{}, readErr
		}
		if destination == nil {
			return WorkDispositionRecord{}, ErrNotFound
		}
		// A transfer hands the work to the destination's manager and allocation under it.
		binding, err = writeBindingControl(ctx, tx, WorkBindingRecord{WorkID: disposition.WorkID,
			ManagerSession: destination.ManagerSession, ManagerClaim: destination.ManagerClaim, ManagerClaimIssue: destination.ManagerClaimIssue,
			ContainingWorkflowID: disposition.DestinationWorkID, AssignedAllocation: destination.AssignedAllocation})
		if err == nil {
			err = transitionManagementReservation(ctx, tx, binding, op.Actor, op.SourceEvent, facts)
		}
	}
	if err != nil {
		return WorkDispositionRecord{}, err
	}
	if err := writeFact(ctx, tx, disposition.WorkID, "canonical_binding", binding, op.Actor, op.SourceEvent, facts); err != nil {
		return WorkDispositionRecord{}, err
	}
	if err := writeFact(ctx, tx, disposition.WorkID, "canonical_disposition", written, op.Actor, op.SourceEvent, facts); err != nil {
		return WorkDispositionRecord{}, err
	}
	return written, nil
}

func authorizeReservation(actor Actor, work WorkRecord, binding *WorkBindingRecord, held *WorkReservationRecord, action string) error {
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

// dispositionConsent is the consent a disposition needs, before its caller's distinctManagers:
// the work's current manager's; that of the manager of the containing workflow the work leaves,
// where it has one, since a transfer and a cancel each change that workflow's composition; a
// transfer's destination's manager's; and a cancel's execution holder's. The work's containing
// workflow is known only once the work's binding is read under its lock, so the request must name
// that workflow in named, its expected management revisions: the writer has then locked it and
// checked its revision, and reads its manager at that revision. A request that does not name it
// is refused ErrRevisionConflict before any write.
func dispositionConsent(ctx context.Context, q store.Queryer, disposition WorkDispositionRecord, named map[string]int64) ([]WorkConsent, error) {
	binding, err := activeBinding(ctx, q, disposition.WorkID)
	if err != nil {
		return nil, err
	}
	participants := managerConsent(binding)
	if binding != nil && binding.ContainingWorkflowID != nil {
		if _, ok := named[*binding.ContainingWorkflowID]; !ok {
			return nil, fmt.Errorf("%w: a disposition names the containing workflow the work leaves in expected_management_revisions", ErrRevisionConflict)
		}
		containing, err := activeBinding(ctx, q, *binding.ContainingWorkflowID)
		if err != nil {
			return nil, err
		}
		participants = append(participants, managerConsent(containing)...)
	}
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

func checkArray(data json.RawMessage) error {
	if len(data) == 0 {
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
