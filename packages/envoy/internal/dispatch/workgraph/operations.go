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
)

// CommitSelection changes the composition and all named control records together.
// A stale expected revision returns before any projection or graph fact is written.
// The caller rolls back on any error, including a later binding/reservation refusal.
func CommitSelection(ctx context.Context, tx pgx.Tx, in SelectionInput) (Operation, error) {
	if err := checkArray(in.SelectedVersions, false); err != nil {
		return Operation{}, err
	}
	if err := checkArray(in.AgreedVerification, true); err != nil {
		return Operation{}, err
	}
	if in.CompositionIssue == "" {
		return Operation{}, invalid("selection requires a composition issue")
	}
	if err := checkID(in.CompositionWorkID); err != nil {
		return Operation{}, err
	}
	op, err := Intent(in)
	if err != nil {
		return Operation{}, err
	}
	in.Operation = op
	if replay, err := beginOperation(ctx, tx, &in.Operation, "selection"); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
		return Operation{}, err
	}
	views := make([]string, 0, len(in.Bindings))
	for _, binding := range in.Bindings {
		if err := validateBinding(binding); err != nil {
			return Operation{}, err
		}
		views = append(views, binding.ViewIssue)
	}
	works, err := lockWorks(ctx, tx, in.Operation.workIDs, in.Registrations)
	if err != nil {
		return Operation{}, err
	}
	composition := works[in.CompositionWorkID]
	compositionBinding, err := activeBinding(ctx, tx, composition.WorkID)
	if err != nil {
		return Operation{}, err
	}
	if composition.Kind != KindWorkflow || (composition.OriginIssue != in.CompositionIssue &&
		(compositionBinding == nil || compositionBinding.ViewIssue != in.CompositionIssue)) {
		return Operation{}, invalid("composition work must be the original workflow of the composition issue or its active view")
	}
	if err := authorizeSource(in.Operation.Actor, composition, compositionBinding); err != nil {
		return Operation{}, err
	}
	revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
	if err != nil {
		return Operation{}, err
	}
	if err := checkRevision(in.ExpectedCompositionRevision, revision); err != nil {
		return Operation{}, err
	}
	for id := range works {
		binding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return Operation{}, err
		}
		expected, supplied := in.ExpectedManagementRevisions[id]
		if binding != nil {
			if !supplied {
				return Operation{}, ErrRevisionConflict
			}
			if err := checkRevision(expected, binding.ManagementRevision); err != nil {
				return Operation{}, err
			}
		} else if supplied && expected != 0 {
			return Operation{}, ErrRevisionConflict
		}
	}
	if err := lockKeys(ctx, tx, "view", views); err != nil {
		return Operation{}, err
	}
	// Check handover authority before a requested release could hide a live holder.
	for _, disposition := range in.Dispositions {
		if err := checkDisposition(ctx, tx, disposition, in.ExpectedManagementRevisions[disposition.WorkID], works); err != nil {
			return Operation{}, err
		}
	}
	var participants []Consent
	for _, disposition := range in.Dispositions {
		required, err := dispositionConsent(ctx, tx, disposition)
		if err != nil {
			return Operation{}, err
		}
		participants = append(participants, required...)
	}
	if len(in.Registrations) != 0 && in.Operation.SourceWriters == nil {
		in.Operation.SourceWriters = make(map[string]string, len(in.Registrations))
	}
	for _, registration := range in.Registrations {
		in.Operation.SourceWriters[registration.WorkID] = registration.SourceWriter
	}
	for _, reservation := range in.Reservations {
		if reservation.Action != "release" {
			continue
		}
		held, err := latestReservation(ctx, tx, reservation.WorkID, reservation.Kind)
		if err != nil {
			return Operation{}, err
		}
		if held != nil && held.State != StateReleased {
			participants = append(participants, Consent{WorkID: reservation.WorkID, Kind: reservation.Kind,
				Session: held.HolderSession, Claim: held.HolderClaim, ClaimIssue: held.HolderClaimIssue, Revision: held.Revision})
		}
	}
	if pending, err := collectConsent(ctx, tx, &in.Operation, works, participants, "selection"); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return Operation{}, err
	}
	in.Operation.Actor = consentedActor(in.Operation, works)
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
			Actor: in.Operation.Actor, SourceEvent: in.Operation.SourceEvent})
		if err != nil {
			return Operation{}, err
		}
		if work.WorkID != registration.WorkID {
			return Operation{}, ErrRevisionConflict
		}
		works[work.WorkID] = work
	}
	var facts factBatch
	for _, binding := range in.Bindings {
		binding.Actor, binding.SourceEvent = in.Operation.Actor, in.Operation.SourceEvent
		if err := commitBinding(ctx, tx, binding, in.ExpectedManagementRevisions[binding.WorkID], works, &facts); err != nil {
			return Operation{}, err
		}
	}
	seen := make(map[string]bool, len(in.Reservations))
	for _, reservation := range in.Reservations {
		key := reservation.WorkID + "/" + reservation.Kind
		if seen[key] {
			return Operation{}, invalid("a selection changes each reservation kind at most once")
		}
		seen[key] = true
		reservation.Operation = in.Operation
		if _, err := applyReservation(ctx, tx, reservation, works, &facts); err != nil {
			return Operation{}, err
		}
	}
	dispositions := make([]Disposition, 0, len(in.Dispositions))
	for _, disposition := range in.Dispositions {
		written, err := commitDisposition(ctx, tx, disposition, in.CompositionIssue, revision+1, in.Operation, &facts)
		if err != nil {
			return Operation{}, err
		}
		dispositions = append(dispositions, written)
	}
	dispositionsJSON, err := json.Marshal(dispositions)
	if err != nil {
		return Operation{}, err
	}
	selection, err := readRecord[Selection](ctx, tx, `insert into canonical_work_selections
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
		in.SelectedVersions, jsonDefault(in.AgreedVerification, "[]"), dispositionsJSON, in.Operation.ID)
	if err != nil {
		return Operation{}, err
	}
	if err := writeFact(ctx, tx, composition.WorkID, "composition_selection", selection, in.Operation.Actor, in.Operation.SourceEvent, &facts); err != nil {
		return Operation{}, err
	}
	if err := flushFacts(ctx, tx, facts); err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in.Operation, "selection", "committed", 200, "", selection)
}

// ApplyReservation applies one exact-revision reservation change and its durable
// receipt. The work row serializes all reservations for this original work.
func ApplyReservation(ctx context.Context, tx pgx.Tx, in ReservationInput) (Operation, error) {
	if err := validateReservation(in); err != nil {
		return Operation{}, err
	}
	op, err := Intent(in)
	if err != nil {
		return Operation{}, err
	}
	in.Operation = op
	if replay, err := beginOperation(ctx, tx, &in.Operation, "reservation"); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	works, err := lockWorks(ctx, tx, []string{in.WorkID}, nil)
	if err != nil {
		return Operation{}, err
	}
	var participants []Consent
	if in.Action == "release" {
		held, err := latestReservation(ctx, tx, in.WorkID, in.Kind)
		if err != nil {
			return Operation{}, err
		}
		if held != nil && held.State != StateReleased {
			participants = append(participants, Consent{WorkID: in.WorkID, Kind: in.Kind,
				Session: held.HolderSession, Claim: held.HolderClaim, ClaimIssue: held.HolderClaimIssue, Revision: held.Revision})
		}
	}
	// Refuse stale requests before storing a pending preparation.
	held, err := latestReservation(ctx, tx, in.WorkID, in.Kind)
	if err != nil {
		return Operation{}, err
	}
	revision := int64(0)
	if held != nil {
		revision = held.Revision
	}
	if err := checkRevision(in.ExpectedRevision, revision); err != nil {
		return Operation{}, err
	}
	binding, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return Operation{}, err
	}
	if err := authorizeReservation(in.Operation.Actor, works[in.WorkID], binding, held, in.Action); err != nil {
		return Operation{}, err
	}
	if pending, err := collectConsent(ctx, tx, &in.Operation, works, participants, "reservation"); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return Operation{}, err
	}
	reservation, err := applyReservation(ctx, tx, in, works, nil)
	if err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in.Operation, "reservation", "committed", 200, "", reservation)
}

func validateReservation(in ReservationInput) error {
	if err := checkID(in.WorkID); err != nil {
		return err
	}
	if in.Kind != ReservationManagement && in.Kind != ReservationExecution {
		return invalid("reservation kind must be management or execution")
	}
	switch in.Action {
	case "acquire":
		if in.HolderSession == "" || in.HolderClaim == "" || in.HolderClaimIssue == "" {
			return invalid("acquire requires the holder's session, claim-owner issue and opaque claim reference")
		}
	case "consume":
		if in.Kind != ReservationExecution || in.StepRef == "" || in.HolderSession == "" || in.HolderClaim == "" || in.HolderClaimIssue == "" {
			return invalid("consume requires an execution reservation and its actual holder session, qualified claim reference and step_ref")
		}
	case "release":
	default:
		return invalid("reservation operation must be acquire, consume or release; acknowledgements name a pending operation")
	}
	return nil
}

func latestReservation(ctx context.Context, q Queryer, workID, kind string) (*Reservation, error) {
	held, err := readRecord[Reservation](ctx, q, `select to_jsonb(r) from canonical_work_reservations r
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
func checkReservationAvailable(held *Reservation) error {
	if held != nil && (held.State == StateActive || held.State == StateConsumed) {
		return ErrReservationConflict
	}
	return nil
}

func applyReservation(ctx context.Context, tx pgx.Tx, in ReservationInput, works map[string]Work, facts *factBatch) (Reservation, error) {
	if err := validateReservation(in); err != nil {
		return Reservation{}, err
	}
	work := works[in.WorkID]
	if in.Kind == ReservationExecution && work.Kind != KindTask {
		return Reservation{}, invalid("only original tasks own execution reservations")
	}
	binding, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return Reservation{}, err
	}
	if binding == nil {
		return Reservation{}, ErrNotFound
	}
	held, err := latestReservation(ctx, tx, in.WorkID, in.Kind)
	if err != nil {
		return Reservation{}, err
	}
	if err := authorizeReservation(in.Operation.Actor, work, binding, held, in.Action); err != nil {
		return Reservation{}, err
	}
	var revision int64
	if held != nil {
		revision = held.Revision
	}
	if err := checkRevision(in.ExpectedRevision, revision); err != nil {
		return Reservation{}, err
	}
	if in.Kind == ReservationManagement {
		if in.Action == "acquire" && binding.ManagerSession != "" &&
			(binding.ManagerSession != in.HolderSession || binding.ManagerClaim != in.HolderClaim || binding.ManagerClaimIssue != in.HolderClaimIssue) {
			return Reservation{}, ErrManagerLive
		}
	}
	var written Reservation
	if in.Action == "acquire" {
		if err := checkReservationAvailable(held); err != nil {
			return Reservation{}, err
		}
		written, err = readRecord[Reservation](ctx, tx, `insert into canonical_work_reservations
			(reservation_id, work_id, kind, holder_session, holder_claim, holder_claim_issue, allocation, revision, state)
			values ($1, $2, $3, $4, $5, $6, $7, $8, 'active') on conflict do nothing
			returning to_jsonb(canonical_work_reservations)`, uuid.NewString(), in.WorkID, in.Kind,
			in.HolderSession, in.HolderClaim, in.HolderClaimIssue, in.Allocation, revision+1)
		if errors.Is(err, ErrNotFound) {
			return Reservation{}, ErrReservationConflict
		}
	} else {
		if held == nil || held.State == StateReleased {
			return Reservation{}, ErrReservationConflict
		}
		written = *held
		switch in.Action {
		case "consume":
			if held.State != StateActive || held.HolderSession != in.HolderSession || held.HolderClaim != in.HolderClaim || held.HolderClaimIssue != in.HolderClaimIssue {
				return Reservation{}, ErrReservationConflict
			}
			written.State, written.StepRef = StateConsumed, in.StepRef
		case "release":
			written.State = StateReleased
		}
		written, err = readRecord[Reservation](ctx, tx, `update canonical_work_reservations set
			state = $2, step_ref = $3, revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`,
			held.ReservationID, written.State, written.StepRef)
	}
	if err != nil {
		return Reservation{}, err
	}
	if in.Kind == ReservationManagement && (in.Action == "acquire" || in.Action == "release") {
		session, claim, claimIssue := written.HolderSession, written.HolderClaim, written.HolderClaimIssue
		if in.Action == "release" {
			session, claim, claimIssue = "", "", ""
		}
		updated, err := readRecord[Binding](ctx, tx, `update canonical_work_bindings set
			manager_session = $2, manager_claim = $3, manager_claim_issue = $4, management_revision = management_revision + 1, updated_at = now()
			where binding_id = $1 returning to_jsonb(canonical_work_bindings)`, binding.BindingID, session, claim, claimIssue)
		if err != nil {
			return Reservation{}, err
		}
		if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, in.Operation.Actor, in.Operation.SourceEvent, facts); err != nil {
			return Reservation{}, err
		}
	}
	if err := writeFact(ctx, tx, in.WorkID, in.Kind+"_reservation", written, in.Operation.Actor, in.Operation.SourceEvent, facts); err != nil {
		return Reservation{}, err
	}
	return written, nil
}

// ApplyTransition commits a prepared management/parent change, keeping execution
// reservations untouched. A disposition is prepared as a pending receipt here;
// CommitSelection is the sole writer of committed dispositions.
func ApplyTransition(ctx context.Context, tx pgx.Tx, in TransitionInput) (Operation, error) {
	if err := checkID(in.WorkID); err != nil {
		return Operation{}, err
	}
	if (in.ManagerSession == "") != (in.ManagerClaim == "") || (in.ManagerSession == "") != (in.ManagerClaimIssue == "") {
		return Operation{}, invalid("transition requires the complete manager session and qualified opaque claim reference, or no manager")
	}
	if in.ExpectedCompositionRevision != nil && in.CompositionIssue == "" {
		return Operation{}, invalid("a composition revision requires its composition issue")
	}
	op, err := Intent(in)
	if err != nil {
		return Operation{}, err
	}
	in.Operation = op
	if replay, err := beginOperation(ctx, tx, &in.Operation, "transition"); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	if in.ExpectedCompositionRevision != nil {
		if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
			return Operation{}, err
		}
		revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
		if err != nil {
			return Operation{}, err
		}
		if err := checkRevision(*in.ExpectedCompositionRevision, revision); err != nil {
			return Operation{}, err
		}
	}
	ids := []string{in.WorkID}
	for id := range in.ExpectedManagementRevisions {
		ids = append(ids, id)
	}
	if in.ContainingWorkflowID != nil {
		ids = append(ids, *in.ContainingWorkflowID)
	}
	if in.Disposition != nil && in.Disposition.DestinationWorkID != nil {
		ids = append(ids, *in.Disposition.DestinationWorkID)
	}
	works, err := lockWorks(ctx, tx, ids, nil)
	if err != nil {
		return Operation{}, err
	}
	if err := checkParent(in.WorkID, in.ContainingWorkflowID, works); err != nil {
		return Operation{}, err
	}
	binding, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return Operation{}, err
	}
	if binding == nil {
		return Operation{}, ErrNotFound
	}
	if err := authorizeSource(in.Operation.Actor, works[in.WorkID], binding); err != nil {
		return Operation{}, err
	}
	if err := checkRevision(in.ExpectedManagementRevision, binding.ManagementRevision); err != nil {
		return Operation{}, err
	}
	for id := range works {
		if id == in.WorkID {
			continue
		}
		parentBinding, err := activeBinding(ctx, tx, id)
		if err != nil {
			return Operation{}, err
		}
		revision := int64(0)
		if parentBinding != nil {
			revision = parentBinding.ManagementRevision
		}
		expectedRevision, ok := in.ExpectedManagementRevisions[id]
		if !ok || checkRevision(expectedRevision, revision) != nil {
			return Operation{}, ErrRevisionConflict
		}
	}
	participants := managerConsent(binding)
	if in.ManagerSession != "" {
		participants = append(participants, Consent{WorkID: in.WorkID, Kind: "manager",
			Session: in.ManagerSession, Claim: in.ManagerClaim, ClaimIssue: in.ManagerClaimIssue, Revision: binding.ManagementRevision})
	}
	if in.ContainingWorkflowID != nil {
		parentBinding, err := activeBinding(ctx, tx, *in.ContainingWorkflowID)
		if err != nil {
			return Operation{}, err
		}
		participants = append(participants, managerConsent(parentBinding)...)
	}
	if in.Disposition != nil {
		if in.Disposition.WorkID != in.WorkID {
			return Operation{}, invalid("prepared disposition must name the transition's work")
		}
		if err := checkDisposition(ctx, tx, *in.Disposition, in.ExpectedManagementRevision, works); err != nil {
			return Operation{}, err
		}
		required, err := dispositionConsent(ctx, tx, *in.Disposition)
		if err != nil {
			return Operation{}, err
		}
		participants = append(participants, required...)
	}
	if pending, err := collectConsent(ctx, tx, &in.Operation, works, participants, "transition"); pending != nil || err != nil {
		if pending != nil {
			return *pending, err
		}
		return Operation{}, err
	}
	if in.Disposition != nil {
		return finishOperation(ctx, tx, in.Operation, "transition", "pending", 202, "", in.Disposition)
	}
	updated, err := readRecord[Binding](ctx, tx, `update canonical_work_bindings set manager_session = $2,
		manager_claim = $3, manager_claim_issue = $4, containing_workflow_id = $5, assigned_allocation = $6,
		management_revision = management_revision + 1, updated_at = now()
		where binding_id = $1 returning to_jsonb(canonical_work_bindings)`, binding.BindingID,
		in.ManagerSession, in.ManagerClaim, in.ManagerClaimIssue, in.ContainingWorkflowID, in.AssignedAllocation)
	if err != nil {
		return Operation{}, err
	}
	if err := transitionManagementReservation(ctx, tx, in, nil); err != nil {
		return Operation{}, err
	}
	if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, in.Operation.Actor, in.Operation.SourceEvent, nil); err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in.Operation, "transition", "committed", 200, "", updated)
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
	var written Reservation
	if held != nil && held.State != StateReleased {
		written, err = readRecord[Reservation](ctx, tx, `update canonical_work_reservations set
			holder_session = $2, holder_claim = $3, holder_claim_issue = $4, allocation = $5, state = $6,
			revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`, held.ReservationID,
			session, claim, claimIssue, in.AssignedAllocation, state)
	} else if in.ManagerSession != "" {
		written, err = readRecord[Reservation](ctx, tx, `insert into canonical_work_reservations
			(reservation_id, work_id, kind, holder_session, holder_claim, holder_claim_issue, allocation, revision, state)
			values ($1, $2, 'management', $3, $4, $5, $6, $7, 'active') on conflict do nothing
			returning to_jsonb(canonical_work_reservations)`, uuid.NewString(), in.WorkID,
			in.ManagerSession, in.ManagerClaim, in.ManagerClaimIssue, in.AssignedAllocation, revision+1)
		if errors.Is(err, ErrNotFound) {
			return ErrReservationConflict
		}
	} else {
		return nil
	}
	if err != nil {
		return err
	}
	return writeFact(ctx, tx, in.WorkID, "management_reservation", written, in.Operation.Actor, in.Operation.SourceEvent, facts)
}

func checkDisposition(ctx context.Context, tx pgx.Tx, disposition Disposition, expected int64, works map[string]Work) error {
	if disposition.Kind != "cancel" && disposition.Kind != "transfer" {
		return invalid("disposition kind must be cancel or transfer")
	}
	if strings.TrimSpace(disposition.Reason) == "" {
		return invalid("disposition requires its owner's reason")
	}
	if err := checkArray(disposition.ArchivalRefs, true); err != nil {
		return err
	}
	if disposition.Kind == "transfer" {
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
	if err := checkRevision(expected, binding.ManagementRevision); err != nil {
		return err
	}
	return nil
}

func commitDisposition(ctx context.Context, tx pgx.Tx, disposition Disposition, issue string, revision int64, op OperationInput, facts *factBatch) (Disposition, error) {
	if disposition.Kind == "cancel" {
		var live bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from canonical_work_reservations
			where work_id = $1 and state in ('active', 'consumed'))`, disposition.WorkID).Scan(&live); err != nil {
			return Disposition{}, err
		}
		if live {
			return Disposition{}, ErrReservationConflict
		}
	}
	written, err := readRecord[Disposition](ctx, tx, `insert into canonical_work_dispositions
		(work_id, selection_issue, selection_revision, kind, reason, archival_refs, destination_work_id)
		values ($1, $2, $3, $4, $5, $6, $7) returning to_jsonb(canonical_work_dispositions)`,
		disposition.WorkID, issue, revision, disposition.Kind, disposition.Reason,
		jsonDefault(disposition.ArchivalRefs, "[]"), disposition.DestinationWorkID)
	if err != nil {
		return Disposition{}, err
	}
	var binding Binding
	if disposition.Kind == "cancel" {
		binding, err = readRecord[Binding](ctx, tx, `update canonical_work_bindings set active = false,
			management_revision = management_revision + 1, updated_at = now()
			where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, disposition.WorkID)
	} else {
		destination, readErr := activeBinding(ctx, tx, *disposition.DestinationWorkID)
		if readErr != nil {
			return Disposition{}, readErr
		}
		if destination == nil {
			return Disposition{}, ErrNotFound
		}
		binding, err = readRecord[Binding](ctx, tx, `update canonical_work_bindings set containing_workflow_id = $2,
			manager_session = $3, manager_claim = $4, manager_claim_issue = $5, assigned_allocation = $6,
			management_revision = management_revision + 1, updated_at = now()
			where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, disposition.WorkID,
			disposition.DestinationWorkID, destination.ManagerSession, destination.ManagerClaim, destination.ManagerClaimIssue, destination.AssignedAllocation)
		if err == nil {
			err = transitionManagementReservation(ctx, tx, TransitionInput{Operation: op, WorkID: disposition.WorkID,
				ManagerSession: destination.ManagerSession, ManagerClaim: destination.ManagerClaim, ManagerClaimIssue: destination.ManagerClaimIssue,
				AssignedAllocation: destination.AssignedAllocation}, facts)
		}
	}
	if err != nil {
		return Disposition{}, err
	}
	if err := writeFact(ctx, tx, disposition.WorkID, "canonical_binding", binding, op.Actor, op.SourceEvent, facts); err != nil {
		return Disposition{}, err
	}
	if err := writeFact(ctx, tx, disposition.WorkID, "canonical_disposition", written, op.Actor, op.SourceEvent, facts); err != nil {
		return Disposition{}, err
	}
	return written, nil
}

func authorizeReservation(actor Actor, work Work, binding *Binding, held *Reservation, action string) error {
	if binding == nil {
		return ErrNotFound
	}
	if authorizeSource(actor, work, binding) == nil {
		return nil
	}
	if action != "acquire" && held != nil && actor.Session == held.HolderSession &&
		slices.Contains(actor.Claims, ClaimReference{Issue: held.HolderClaimIssue, Reference: held.HolderClaim}) && checkActor(actor) == nil {
		return nil
	}
	return ErrUnauthorized
}

func dispositionConsent(ctx context.Context, q Queryer, disposition Disposition) ([]Consent, error) {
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
	if disposition.Kind == "cancel" {
		held, err := latestReservation(ctx, q, disposition.WorkID, ReservationExecution)
		if err != nil {
			return nil, err
		}
		if held != nil && held.State != StateReleased {
			participants = append(participants, Consent{WorkID: disposition.WorkID, Kind: ReservationExecution,
				Session: held.HolderSession, Claim: held.HolderClaim, ClaimIssue: held.HolderClaimIssue, Revision: held.Revision})
		}
	}
	return participants, nil
}

func compositionRevision(ctx context.Context, q Queryer, issue string) (int64, error) {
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
