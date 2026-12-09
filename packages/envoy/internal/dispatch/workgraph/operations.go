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
	if replay, err := beginOperation(ctx, tx, in.Operation, "selection"); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	if err := lockKeys(ctx, tx, "composition", []string{in.CompositionIssue}); err != nil {
		return Operation{}, err
	}
	if err := authorizeComposition(ctx, tx, in.CompositionIssue, in.Operation.Actor); err != nil {
		return Operation{}, err
	}
	revision, err := compositionRevision(ctx, tx, in.CompositionIssue)
	if err != nil {
		return Operation{}, err
	}
	if err := checkRevision(in.ExpectedCompositionRevision, revision); err != nil {
		return Operation{}, err
	}
	ids := make([]string, 0, 1+len(in.Bindings)*2+len(in.Reservations)+len(in.Dispositions)*2)
	ids = append(ids, in.CompositionWorkID)
	views := make([]string, 0, len(in.Bindings))
	for _, binding := range in.Bindings {
		if err := validateBinding(binding); err != nil {
			return Operation{}, err
		}
		ids = append(ids, binding.WorkID)
		views = append(views, binding.ViewIssue)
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
	works, err := lockWorks(ctx, tx, ids)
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
	if err := lockKeys(ctx, tx, "view", views); err != nil {
		return Operation{}, err
	}
	// Check handover authority before a requested release could hide a live holder.
	for _, disposition := range in.Dispositions {
		if err := checkDisposition(ctx, tx, disposition, in.ExpectedManagementRevisions[disposition.WorkID], works, in.Operation); err != nil {
			return Operation{}, err
		}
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
	expected := map[string]any{"composition_revision": in.ExpectedCompositionRevision,
		"management_revisions": in.ExpectedManagementRevisions}
	return finishOperation(ctx, tx, in.Operation, "selection", expected, "committed", 200, "", selection)
}

// ApplyReservation applies one exact-revision reservation change and its durable
// receipt. The work row serializes all reservations for this original work.
func ApplyReservation(ctx context.Context, tx pgx.Tx, in ReservationInput) (Operation, error) {
	if err := validateReservation(in); err != nil {
		return Operation{}, err
	}
	if replay, err := beginOperation(ctx, tx, in.Operation, "reservation"); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	works, err := lockWorks(ctx, tx, []string{in.WorkID})
	if err != nil {
		return Operation{}, err
	}
	reservation, err := applyReservation(ctx, tx, in, works, nil)
	if err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in.Operation, "reservation",
		map[string]int64{"reservation_revision": in.ExpectedRevision}, "committed", 200, "", reservation)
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
		if in.HolderSession == "" || in.HolderClaim == "" {
			return invalid("acquire requires the holder's session and claim")
		}
	case "consume":
		if in.Kind != ReservationExecution || in.StepRef == "" || in.HolderSession == "" || in.HolderClaim == "" {
			return invalid("consume requires an execution reservation and its actual holder session, claim and step_ref")
		}
	case "acknowledge", "release":
	default:
		return invalid("reservation operation must be acquire, acknowledge, consume or release")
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
	if err := authorizeSource(in.Operation.Actor, work, binding); err != nil {
		actor := in.Operation.Actor
		if in.Action == "acquire" || held == nil || actor.Claim == "" ||
			actor.Session != held.HolderSession || actor.Claim != held.HolderClaim || checkActor(actor, work.OriginProject) != nil {
			return Reservation{}, ErrUnauthorized
		}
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
			(binding.ManagerSession != in.HolderSession || binding.ManagerClaim != in.HolderClaim) {
			return Reservation{}, ErrManagerLive
		}
		if in.Action == "release" {
			if err := requireWorkAcknowledgements(ctx, tx, in.Operation, in.WorkID, binding.ManagerSession); err != nil {
				return Reservation{}, err
			}
		}
	}
	var written Reservation
	if in.Action == "acquire" {
		if err := checkReservationAvailable(held); err != nil {
			return Reservation{}, err
		}
		written, err = readRecord[Reservation](ctx, tx, `insert into canonical_work_reservations
			(reservation_id, work_id, kind, holder_session, holder_claim, allocation, revision, state)
			values ($1, $2, $3, $4, $5, $6, $7, 'active') on conflict do nothing
			returning to_jsonb(canonical_work_reservations)`, uuid.NewString(), in.WorkID, in.Kind,
			in.HolderSession, in.HolderClaim, in.Allocation, revision+1)
		if errors.Is(err, ErrNotFound) {
			return Reservation{}, ErrReservationConflict
		}
	} else {
		if held == nil || held.State == StateReleased {
			return Reservation{}, ErrReservationConflict
		}
		written = *held
		switch in.Action {
		case "acknowledge":
			written.AcknowledgedBy = in.Operation.Actor.Session
		case "consume":
			if held.State != StateActive || held.HolderSession != in.HolderSession || held.HolderClaim != in.HolderClaim {
				return Reservation{}, ErrReservationConflict
			}
			written.State, written.StepRef = StateConsumed, in.StepRef
		case "release":
			written.State = StateReleased
		}
		written, err = readRecord[Reservation](ctx, tx, `update canonical_work_reservations set
			state = $2, step_ref = $3, acknowledged_by = $4, revision = revision + 1, updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`,
			held.ReservationID, written.State, written.StepRef, written.AcknowledgedBy)
	}
	if err != nil {
		return Reservation{}, err
	}
	if in.Kind == ReservationManagement && (in.Action == "acquire" || in.Action == "release") {
		session, claim := written.HolderSession, written.HolderClaim
		if in.Action == "release" {
			session, claim = "", ""
		}
		updated, err := readRecord[Binding](ctx, tx, `update canonical_work_bindings set
			manager_session = $2, manager_claim = $3, management_revision = management_revision + 1, updated_at = now()
			where binding_id = $1 returning to_jsonb(canonical_work_bindings)`, binding.BindingID, session, claim)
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
	if (in.ManagerSession == "") != (in.ManagerClaim == "") {
		return Operation{}, invalid("transition requires both manager session and claim or neither")
	}
	if in.ExpectedCompositionRevision != nil && in.CompositionIssue == "" {
		return Operation{}, invalid("a composition revision requires its composition issue")
	}
	if replay, err := beginOperation(ctx, tx, in.Operation, "transition"); replay != nil || err != nil {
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
	if in.ContainingWorkflowID != nil {
		ids = append(ids, *in.ContainingWorkflowID)
	}
	if in.Disposition != nil && in.Disposition.DestinationWorkID != nil {
		ids = append(ids, *in.Disposition.DestinationWorkID)
	}
	works, err := lockWorks(ctx, tx, ids)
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
	expected := map[string]any{"management_revision": in.ExpectedManagementRevision}
	if in.ExpectedCompositionRevision != nil {
		expected["composition_revision"] = *in.ExpectedCompositionRevision
	}
	if in.Disposition != nil {
		if in.Disposition.WorkID != in.WorkID {
			return Operation{}, invalid("prepared disposition must name the transition's work")
		}
		if err := checkDisposition(ctx, tx, *in.Disposition, in.ExpectedManagementRevision, works, in.Operation); err != nil {
			return Operation{}, err
		}
		return finishOperation(ctx, tx, in.Operation, "transition", expected, "pending", 202, "", in.Disposition)
	}
	if err := requireWorkAcknowledgements(ctx, tx, in.Operation, in.WorkID, binding.ManagerSession, in.ManagerSession); err != nil {
		return Operation{}, err
	}
	if err := acknowledgeParent(ctx, tx, in.Operation, in.ContainingWorkflowID); err != nil {
		return Operation{}, err
	}
	updated, err := readRecord[Binding](ctx, tx, `update canonical_work_bindings set manager_session = $2,
		manager_claim = $3, containing_workflow_id = $4, assigned_allocation = $5,
		management_revision = management_revision + 1, updated_at = now()
		where binding_id = $1 returning to_jsonb(canonical_work_bindings)`, binding.BindingID,
		in.ManagerSession, in.ManagerClaim, in.ContainingWorkflowID, in.AssignedAllocation)
	if err != nil {
		return Operation{}, err
	}
	if err := transitionManagementReservation(ctx, tx, in, nil); err != nil {
		return Operation{}, err
	}
	if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, in.Operation.Actor, in.Operation.SourceEvent, nil); err != nil {
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in.Operation, "transition", expected, "committed", 200, "", updated)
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
	session, claim := in.ManagerSession, in.ManagerClaim
	state := StateActive
	if in.ManagerSession == "" {
		state = StateReleased
		if held != nil {
			session, claim = held.HolderSession, held.HolderClaim
		}
	}
	var written Reservation
	if held != nil && held.State != StateReleased {
		written, err = readRecord[Reservation](ctx, tx, `update canonical_work_reservations set
			holder_session = $2, holder_claim = $3, allocation = $4, state = $5,
			revision = revision + 1, acknowledged_by = '', updated_at = now()
			where reservation_id = $1 returning to_jsonb(canonical_work_reservations)`, held.ReservationID,
			session, claim, in.AssignedAllocation, state)
	} else if in.ManagerSession != "" {
		written, err = readRecord[Reservation](ctx, tx, `insert into canonical_work_reservations
			(reservation_id, work_id, kind, holder_session, holder_claim, allocation, revision, state)
			values ($1, $2, 'management', $3, $4, $5, $6, 'active') on conflict do nothing
			returning to_jsonb(canonical_work_reservations)`, uuid.NewString(), in.WorkID,
			in.ManagerSession, in.ManagerClaim, in.AssignedAllocation, revision+1)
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

func checkDisposition(ctx context.Context, tx pgx.Tx, disposition Disposition, expected int64, works map[string]Work, op OperationInput) error {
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
	if err := authorizeSource(op.Actor, works[disposition.WorkID], binding); err != nil {
		return err
	}
	if err := checkRevision(expected, binding.ManagementRevision); err != nil {
		return err
	}
	if err := requireWorkAcknowledgements(ctx, tx, op, disposition.WorkID, binding.ManagerSession); err != nil {
		return err
	}
	if err := acknowledgeParent(ctx, tx, op, disposition.DestinationWorkID); err != nil {
		return err
	}
	if disposition.Kind == "cancel" {
		reservation, err := latestReservation(ctx, tx, disposition.WorkID, ReservationExecution)
		if err != nil {
			return err
		}
		if reservation != nil && reservation.State != StateReleased {
			return requireWorkAcknowledgements(ctx, tx, op, disposition.WorkID, reservation.HolderSession)
		}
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
			manager_session = $3, manager_claim = $4, assigned_allocation = $5,
			management_revision = management_revision + 1, updated_at = now()
			where work_id = $1 and active returning to_jsonb(canonical_work_bindings)`, disposition.WorkID,
			disposition.DestinationWorkID, destination.ManagerSession, destination.ManagerClaim, destination.AssignedAllocation)
		if err == nil {
			err = transitionManagementReservation(ctx, tx, TransitionInput{Operation: op, WorkID: disposition.WorkID,
				ManagerSession: destination.ManagerSession, ManagerClaim: destination.ManagerClaim,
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

func requireAcknowledgements(op OperationInput, sessions ...string) error {
	for _, session := range sessions {
		if session != "" && session != op.Actor.Session && !slices.Contains(op.Acknowledgements, session) {
			return ErrManagerLive
		}
	}
	return nil
}

// A holder's acknowledgement is usable only on its current reservation, not on a
// released attempt. The caller verifies any additional prepared acknowledgements.
func requireWorkAcknowledgements(ctx context.Context, q Queryer, op OperationInput, workID string, sessions ...string) error {
	for _, session := range sessions {
		if requireAcknowledgements(op, session) == nil {
			continue
		}
		var acknowledged bool
		if err := q.QueryRow(ctx, `select exists (select 1 from canonical_work_reservations
			where work_id = $1 and state in ('active', 'consumed')
			and holder_session = $2 and acknowledged_by = $2)`, workID, session).Scan(&acknowledged); err != nil {
			return err
		}
		if !acknowledged {
			return ErrManagerLive
		}
	}
	return nil
}

func acknowledgeParent(ctx context.Context, q Queryer, op OperationInput, parent *string) error {
	if parent == nil {
		return nil
	}
	binding, err := activeBinding(ctx, q, *parent)
	if err != nil {
		return err
	}
	if binding != nil {
		return requireWorkAcknowledgements(ctx, q, op, *parent, binding.ManagerSession)
	}
	return nil
}

func compositionRevision(ctx context.Context, q Queryer, issue string) (int64, error) {
	var revision int64
	err := q.QueryRow(ctx, `select composition_revision from canonical_work_selections where composition_issue = $1`, issue).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

func authorizeComposition(ctx context.Context, q Queryer, issue string, actor Actor) error {
	var project string
	if err := q.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := checkActor(actor, project); err != nil {
		return err
	}
	if actor.Daemon {
		return nil
	}
	var manager bool
	if err := q.QueryRow(ctx, `select exists (select 1 from canonical_work_bindings b
		join canonical_works w using (work_id) where b.active and w.kind = 'workflow'
		and b.view_issue = $1 and b.manager_session = $2 and b.manager_claim = $3)`, issue, actor.Session, actor.Claim).Scan(&manager); err != nil {
		return err
	}
	if !manager || actor.Claim == "" {
		return ErrUnauthorized
	}
	return nil
}

func beginOperation(ctx context.Context, tx pgx.Tx, in OperationInput, kind string) (*Operation, error) {
	if in.ID == "" || len(in.PayloadSHA256) != 64 || checkActor(in.Actor, in.Actor.Project) != nil {
		return nil, invalid("keyed operation requires its id, authenticated actor and lowercase SHA-256 payload digest")
	}
	for _, digit := range in.PayloadSHA256 {
		if !((digit >= '0' && digit <= '9') || (digit >= 'a' && digit <= 'f')) {
			return nil, invalid("payload_sha256 must be 64 lowercase hexadecimal digits")
		}
	}
	if len(in.PreparedState) > 0 && (!json.Valid(in.PreparedState) || !bytes.HasPrefix(bytes.TrimSpace(in.PreparedState), []byte("{"))) {
		return nil, invalid("prepared_state must be a JSON object")
	}
	if err := lockKeys(ctx, tx, "operation", []string{in.ID}); err != nil {
		return nil, err
	}
	held, err := LookupOperation(ctx, tx, in.ID, in.Actor.Login, in.PayloadSHA256)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if held.OperationKind != kind {
		return nil, ErrOperationConflict
	}
	return &held, nil
}

func finishOperation(ctx context.Context, tx pgx.Tx, in OperationInput, kind string, expected any, status string, httpStatus int, code string, receipt any) (Operation, error) {
	expectedJSON, err := json.Marshal(expected)
	if err != nil {
		return Operation{}, fmt.Errorf("encode canonical expected revisions: %w", err)
	}
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		return Operation{}, fmt.Errorf("encode canonical operation receipt: %w", err)
	}
	acks := in.Acknowledgements
	if acks == nil {
		acks = []string{}
	}
	return readRecord[Operation](ctx, tx, `insert into canonical_work_operations
		(operation_id, actor_login, actor_session, operation_kind, payload_sha256, expected_revisions,
		 prepared_state, acknowledgements, status, http_status, error_code, receipt)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		returning to_jsonb(canonical_work_operations)`, in.ID, in.Actor.Login, in.Actor.Session, kind,
		in.PayloadSHA256, expectedJSON, jsonDefault(in.PreparedState, "{}"), acks,
		status, httpStatus, code, receiptJSON)
}

// RecordRefusal is called in a clean transaction after the caller rolls back a
// refused write. It keeps the negative receipt without committing partial work.
// Reusing a committed operation returns its committed receipt, never a refusal.
func RecordRefusal(ctx context.Context, tx pgx.Tx, in OperationInput, kind string, expected any, httpStatus int, code string, receipt any) (Operation, error) {
	if kind != "selection" && kind != "reservation" && kind != "transition" {
		return Operation{}, invalid("unknown canonical operation kind")
	}
	if httpStatus < 400 || httpStatus > 599 || code == "" {
		return Operation{}, invalid("refusal requires an HTTP error status and code")
	}
	if replay, err := beginOperation(ctx, tx, in, kind); replay != nil || err != nil {
		if replay != nil {
			return *replay, nil
		}
		return Operation{}, err
	}
	return finishOperation(ctx, tx, in, kind, expected, "refused", httpStatus, code, receipt)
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
