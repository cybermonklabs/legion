package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

func (s *server) getWorkCapabilities(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, model.WorkCapabilities{ProtocolVersion: workgraph.ProtocolVersion, Enabled: s.deps.CanonicalWorkflowsEnabled})
}

func canonicalError(err error) error {
	for _, mapping := range []struct {
		target error
		code   apicode.Code
	}{
		{workgraph.ErrInvalidInput, apicode.WorkInput},
		{workgraph.ErrNotFound, apicode.WorkNotFound},
		{workgraph.ErrUnauthorized, apicode.WorkUnauthorized},
		{workgraph.ErrRevisionConflict, apicode.WorkRevisionConflict},
		{workgraph.ErrReservationConflict, apicode.WorkReservationConflict},
		{workgraph.ErrBindingConflict, apicode.WorkBindingConflict},
		{workgraph.ErrOperationConflict, apicode.WorkOperationConflict},
		{workgraph.ErrConsentRequired, apicode.WorkConsentRequired},
	} {
		if errors.Is(err, mapping.target) {
			return errorf(mapping.code, "%s", err)
		}
	}
	return err
}

func canonicalIssueAccess(ctx context.Context, q queryer, viewer model.Viewer, key string) error {
	var visible bool
	if err := q.QueryRow(ctx, `select exists (select 1 from issues i where i.key = $1 and `+
		access.ProjectClause("i.project_key", "$2")+`)`, key, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		return err
	}
	if !visible {
		return workgraph.ErrNotFound
	}
	return nil
}

// canonicalUUID is whether id is a uuid in its canonical spelling, the one spelling a uuid
// column's text matches. A reader whose id a body or a stored record supplies answers any other
// spelling as missing, with no query, and compares a canonical one with the column itself, so the
// read uses the column's index.
func canonicalUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func readCanonicalWork(ctx context.Context, q queryer, id string) (workgraph.Work, error) {
	if !canonicalUUID(id) {
		return workgraph.Work{}, workgraph.ErrNotFound
	}
	var encoded []byte
	if err := q.QueryRow(ctx, `select to_jsonb(w) from canonical_works w where work_id = $1::uuid`, id).Scan(&encoded); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return workgraph.Work{}, workgraph.ErrNotFound
		}
		return workgraph.Work{}, err
	}
	var work workgraph.Work
	err := json.Unmarshal(encoded, &work)
	return work, err
}

func (s *server) getIssueWork(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Access and every part of this control view share one database snapshot.
	tx, err := pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("begin transaction: %w", err))
		return
	}
	defer tx.Rollback(r.Context())
	view, err := readVisibleIssueWork(r.Context(), tx, caller, r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	WriteJSON(w, http.StatusOK, issueWorkView(view))
}

// readVisibleIssueWork reads the canonical control view of the issue key, once caller sees that
// issue and every issue, document and work the view names. The first that caller does not see
// answers its refusal.
func readVisibleIssueWork(ctx context.Context, q queryer, caller model.Actor, key string) (workgraph.IssueWork, error) {
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return workgraph.IssueWork{}, err
	}
	if err := canonicalIssueAccess(ctx, q, viewer, key); err != nil {
		return workgraph.IssueWork{}, err
	}
	view, err := workgraph.ReadIssueWork(ctx, q, key)
	if err != nil {
		return workgraph.IssueWork{}, err
	}
	for _, work := range view.Works {
		if err := canonicalRecordAccess(ctx, q, viewer, work); err != nil {
			return workgraph.IssueWork{}, err
		}
	}
	for _, binding := range view.Bindings {
		if err := canonicalBindingAccess(ctx, q, viewer, binding); err != nil {
			return workgraph.IssueWork{}, err
		}
		if binding.ContainingWorkflowID != nil {
			if err := canonicalWorkAccess(ctx, q, viewer, *binding.ContainingWorkflowID); err != nil {
				return workgraph.IssueWork{}, err
			}
		}
	}
	for _, reservation := range view.Reservations {
		if err := canonicalIssueAccess(ctx, q, viewer, reservation.HolderClaimIssue); err != nil {
			return workgraph.IssueWork{}, err
		}
	}
	if view.Selection != nil {
		if err := canonicalSelectionAccess(ctx, q, viewer, *view.Selection); err != nil {
			return workgraph.IssueWork{}, err
		}
	}
	for _, disposition := range view.Dispositions {
		if err := canonicalIssueAccess(ctx, q, viewer, disposition.SelectionIssue); err != nil {
			return workgraph.IssueWork{}, err
		}
		if disposition.DestinationWorkID != nil {
			if err := canonicalWorkAccess(ctx, q, viewer, *disposition.DestinationWorkID); err != nil {
				return workgraph.IssueWork{}, err
			}
		}
	}
	return view, nil
}

// canonicalBindingAccess checks that viewer sees a binding's view issue, and its manager's claim
// issue and its definition document where it names them.
func canonicalBindingAccess(ctx context.Context, q queryer, viewer model.Viewer, binding workgraph.Binding) error {
	if err := canonicalIssueAccess(ctx, q, viewer, binding.ViewIssue); err != nil {
		return err
	}
	if binding.ManagerClaimIssue != "" {
		if err := canonicalIssueAccess(ctx, q, viewer, binding.ManagerClaimIssue); err != nil {
			return err
		}
	}
	if binding.DefinitionDocument != "" {
		_, err := canonicalDocumentAccess(ctx, q, viewer, binding.DefinitionDocument)
		return err
	}
	return nil
}

// issueWorkView is an issue's canonical control state as the route answers it: an issue with
// no selection answers a null one.
func issueWorkView(view workgraph.IssueWork) model.IssueWorkView {
	record := model.IssueWorkView{
		Works:           convertEach(view.Works, workRecord),
		Bindings:        convertEach(view.Bindings, workBindingRecord),
		Reservations:    convertEach(view.Reservations, workReservationRecord),
		Dispositions:    convertEach(view.Dispositions, workDispositionRecord),
		MergeInclusions: convertEach(view.MergeInclusions, workMergeInclusionRecord),
	}
	if view.Selection != nil {
		selection := workSelectionRecord(*view.Selection)
		record.Selection = &selection
	}
	return record
}

func workSelectionRecord(selection workgraph.Selection) model.WorkSelectionRecord {
	return model.WorkSelectionRecord{
		CompositionIssue: selection.CompositionIssue, CompositionWorkID: selection.CompositionWorkID,
		CompositionRevision: selection.CompositionRevision, SelectedVersions: selection.SelectedVersions,
		AgreedVerification: selection.AgreedVerification, Dispositions: convertEach(selection.Dispositions, workDispositionRecord),
		OperationID: selection.OperationID, UpdatedAt: selection.UpdatedAt,
	}
}

func workRecord(work workgraph.Work) model.WorkRecord {
	return model.WorkRecord(work)
}

func workBindingRecord(binding workgraph.Binding) model.WorkBindingRecord {
	return model.WorkBindingRecord(binding)
}

func workReservationRecord(reservation workgraph.Reservation) model.WorkReservationRecord {
	return model.WorkReservationRecord(reservation)
}

func workDispositionRecord(disposition workgraph.Disposition) model.WorkDispositionRecord {
	return model.WorkDispositionRecord(disposition)
}

func workMergeInclusionRecord(inclusion workgraph.MergeInclusion) model.WorkMergeInclusionRecord {
	return model.WorkMergeInclusionRecord(inclusion)
}

// convertEach is values converted one by one, in order. A nil list stays nil, so an answer
// keeps a null list null and an empty one [].
func convertEach[From, To any](values []From, convert func(From) To) []To {
	if values == nil {
		return nil
	}
	converted := make([]To, len(values))
	for index, value := range values {
		converted[index] = convert(value)
	}
	return converted
}

func canonicalSelectionAccess(ctx context.Context, q queryer, viewer model.Viewer, selection workgraph.Selection) error {
	var versions []canonicalSourceVersion
	if err := json.Unmarshal(selection.SelectedVersions, &versions); err != nil {
		return err
	}
	for _, version := range versions {
		if err := canonicalIssueAccess(ctx, q, viewer, version.Issue); err != nil {
			return err
		}
		if version.Document != "" {
			if _, err := canonicalDocumentAccess(ctx, q, viewer, version.Document); err != nil {
				return err
			}
		}
	}
	return canonicalWorkAccess(ctx, q, viewer, selection.CompositionWorkID)
}

func canonicalWorkAccess(ctx context.Context, q queryer, viewer model.Viewer, id string) error {
	work, err := readCanonicalWork(ctx, q, id)
	if err != nil {
		return err
	}
	return canonicalRecordAccess(ctx, q, viewer, work)
}

func canonicalRecordAccess(ctx context.Context, q queryer, viewer model.Viewer, work workgraph.Work) error {
	if err := canonicalIssueAccess(ctx, q, viewer, work.OriginIssue); err != nil {
		return err
	}
	if work.DefinitionDocument != "" {
		_, err := canonicalDocumentAccess(ctx, q, viewer, work.DefinitionDocument)
		return err
	}
	return nil
}

func canonicalDocumentAccess(ctx context.Context, q queryer, viewer model.Viewer, id string) ([]store.Owner, error) {
	if !canonicalUUID(id) {
		return nil, workgraph.ErrNotFound
	}
	var issue, project *string
	err := q.QueryRow(ctx, `select a.issue_key, a.project_key from artifacts a where a.id = $1::uuid and `+
		access.DocumentClause("a", "$2"), id, access.VisibilityArgument(viewer)).Scan(&issue, &project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, workgraph.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	owners := []store.Owner{}
	if owner := store.OwnerOf(issue, &id); owner != nil {
		owners = append(owners, *owner)
	}
	if project != nil {
		owners = append(owners, store.ProjectOwner(*project))
	}
	return owners, nil
}

// Work recovery stores this request's exact decision, rather than just its durable
// operation id, and its replay answers that decision as the request did
// (writeWorkOperation). In particular, the same HTTP key keeps its 202 after another
// key completes the operation. Request-key expiry never deletes the durable decision.
type workRecovery struct {
	Operation workgraph.Operation `json:"operation"`
}

func writeWorkOperation(w http.ResponseWriter, operation workgraph.Operation) {
	if operation.Status == workgraph.StatusRefused {
		WriteJSON(w, operation.HTTPStatus, operation.Receipt)
		return
	}
	WriteJSON(w, operation.HTTPStatus, workOperationReceipt(operation))
}

// workOperationReceipt is a durable decision as the routes answer it.
func workOperationReceipt(operation workgraph.Operation) model.WorkOperationReceipt {
	return model.WorkOperationReceipt{
		OperationID: operation.OperationID, ActorLogin: operation.ActorLogin, ActorSession: operation.ActorSession,
		OperationKind: operation.OperationKind, PayloadSHA256: operation.PayloadSHA256, ExpectedRevisions: operation.ExpectedRevisions,
		PreparedState: operation.PreparedState, Intent: operation.Intent, WorkIDs: operation.WorkIDs, ScopeIssues: operation.ScopeIssues,
		Required: convertEach(operation.Required, workConsent), Acknowledgements: convertEach(operation.Acknowledgements, workConsent),
		Status: operation.Status, HTTPStatus: operation.HTTPStatus, ErrorCode: operation.ErrorCode, Receipt: operation.Receipt,
		CreatedAt: operation.CreatedAt, UpdatedAt: operation.UpdatedAt,
	}
}

func workConsent(consent workgraph.Consent) model.WorkConsent {
	return model.WorkConsent(consent)
}

func (s *server) replayWorkOperation(w http.ResponseWriter, r *http.Request, point workRecovery, _ []byte) {
	if err := s.workOperationAccess(r, s.deps.Store.Pool, point.Operation); err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	writeWorkOperation(w, point.Operation)
}

func (s *server) getWorkOperation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("begin transaction: %w", err))
		return
	}
	defer tx.Rollback(r.Context())
	operation, err := workgraph.GetOperation(r.Context(), tx, r.PathValue("operation"))
	if err == nil {
		err = s.workOperationAccess(r, tx, operation)
	}
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	WriteJSON(w, http.StatusOK, workOperationReceipt(operation))
}

func (s *server) workOperationAccess(r *http.Request, q queryer, operation workgraph.Operation) error {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		return err
	}
	participant := requestKeyLogin(caller, human) == operation.ActorLogin
	if caller.Credential != nil && caller.Credential.Session != "" && caller.Credential.Session == caller.ID {
		for _, required := range operation.Required {
			if required.Session == caller.ID {
				participant = true
			}
		}
	}
	if !participant {
		return workgraph.ErrUnauthorized
	}
	viewer, err := access.Resolve(r.Context(), q, caller)
	if err != nil {
		return err
	}
	for _, issue := range operation.ScopeIssues {
		if err := canonicalIssueAccess(r.Context(), q, viewer, issue); err != nil {
			return err
		}
	}
	for _, participant := range operation.Required {
		if participant.Claim == "" {
			continue
		}
		if participant.ClaimIssue == "" {
			return workgraph.ErrUnauthorized
		}
		if err := canonicalIssueAccess(r.Context(), q, viewer, participant.ClaimIssue); err != nil {
			return err
		}
	}
	registrations, err := workgraph.SelectionRegistrations(operation)
	if err != nil {
		return err
	}
	// The binding's view is immutable, even when its manager changes.
	for _, id := range operation.WorkIDs {
		dependency, err := readCanonicalDependency(r.Context(), q, id)
		if errors.Is(err, workgraph.ErrNotFound) {
			for _, registration := range registrations {
				if registration.WorkID == id {
					dependency.Work, err = registration.Work(), nil
					break
				}
			}
		}
		if errors.Is(err, workgraph.ErrNotFound) && operation.Status == workgraph.StatusRefused {
			continue
		}
		if err != nil {
			return err
		}
		if err := canonicalRecordAccess(r.Context(), q, viewer, dependency.Work); err != nil {
			return err
		}
		if dependency.Binding != nil {
			if err := canonicalBindingAccess(r.Context(), q, viewer, *dependency.Binding); err != nil {
				return err
			}
		}
		for _, reservation := range dependency.Reservations {
			if err := canonicalIssueAccess(r.Context(), q, viewer, reservation.HolderClaimIssue); err != nil {
				return err
			}
		}
	}
	return nil
}

type canonicalSourceRegistration struct {
	Source canonicalWorkSource
	ID     string
	Writer string
}

// registration is the source's original, with writer as its recorded progress writer.
func (source canonicalSourceRegistration) registration(writer string) workgraph.WorkRegistration {
	return workgraph.WorkRegistration{WorkID: source.ID, Kind: source.Source.Kind,
		OriginProject: legionProjectOf(source.Source.Issue), OriginIssue: source.Source.Issue,
		OriginBlock: source.Source.Block, OriginGeneration: source.Source.Generation,
		DefinitionDocument: source.Source.DefinitionDocument, DefinitionVersion: source.Source.DefinitionVersion,
		SourceWriter: writer}
}

type canonicalBuild struct {
	Input           any
	Sources         []canonicalSourceRegistration
	Issues          []string
	Claims          []canonicalClaim
	ConsentedClaims []canonicalClaim
}

type canonicalClaim struct{ Session, Claim, Issue string }

type canonicalDependency struct {
	Work         workgraph.Work          `json:"work"`
	Binding      *workgraph.Binding      `json:"binding"`
	Reservations []workgraph.Reservation `json:"reservations"`
	Writer       string                  `json:"writer"`
}

// readCanonicalDependency reads a work's row, its active binding and its live reservations. Its
// recorded progress writer is canonicalSourceWriter's, which a resolution reads beside it.
func readCanonicalDependency(ctx context.Context, q queryer, id string) (canonicalDependency, error) {
	if !canonicalUUID(id) {
		return canonicalDependency{}, workgraph.ErrNotFound
	}
	var data []byte
	err := q.QueryRow(ctx, `select jsonb_build_object('work', to_jsonb(w),
		'binding', (select to_jsonb(b) from canonical_work_bindings b where b.work_id = w.work_id and b.active),
		'reservations', coalesce((select jsonb_agg(to_jsonb(r) order by r.kind, r.revision) from canonical_work_reservations r
			where r.work_id = w.work_id and r.state in ('active','consumed')), '[]'::jsonb))
		from canonical_works w where w.work_id = $1::uuid`, id).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return canonicalDependency{}, workgraph.ErrNotFound
	}
	if err != nil {
		return canonicalDependency{}, err
	}
	var dependency canonicalDependency
	if err := json.Unmarshal(data, &dependency); err != nil {
		return canonicalDependency{}, err
	}
	return dependency, nil
}

func canonicalSourceWriter(ctx context.Context, q queryer, work workgraph.Work, binding *workgraph.Binding) (string, error) {
	if binding != nil && binding.SourceWriter != "" {
		return binding.SourceWriter, nil
	}
	writer, err := workflowstore.PlanWriter(ctx, q, work.OriginIssue, work.OriginGeneration)
	if err != nil {
		return "", err
	}
	if writer == "" {
		writer = legionDaemonSessionOf(work.OriginIssue)
	}
	return writer, nil
}

func resolveCanonicalSource(ctx context.Context, q queryer, source canonicalWorkSource) (string, error) {
	var id string
	err := q.QueryRow(ctx, `select work_id::text from canonical_works where kind = $1 and origin_issue = $2
		and origin_block = $3 and origin_generation = $4`, source.Kind, source.Issue, source.Block, source.Generation).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return source.workID(), nil
	}
	return id, err
}

func (s *server) postWorkSelection(w http.ResponseWriter, r *http.Request) {
	body := v2Body[canonicalSelectionInput](r)
	s.writeCanonical(w, r, workgraph.OperationSelection, func(ctx context.Context, q queryer) (canonicalBuild, error) {
		if body.Composition.Kind != workgraph.KindWorkflow || body.CompositionIssue == "" {
			return canonicalBuild{}, workgraph.ErrInvalidInput
		}
		compositionID, err := resolveCanonicalSource(ctx, q, body.Composition)
		if err != nil {
			return canonicalBuild{}, err
		}
		versions, err := json.Marshal(body.SelectedVersions)
		if err != nil {
			return canonicalBuild{}, err
		}
		in := workgraph.SelectionInput{Operation: workgraph.OperationInput{ID: body.OperationID, PreparedState: body.PreparedState},
			CompositionIssue: body.CompositionIssue, CompositionWorkID: compositionID,
			ExpectedCompositionRevision: body.ExpectedCompositionRevision, SelectedVersions: versions,
			ExpectedManagementRevisions: body.ExpectedManagementRevisions, AgreedVerification: body.AgreedVerification}
		built := canonicalBuild{Sources: []canonicalSourceRegistration{{Source: body.Composition, ID: compositionID}}, Issues: []string{body.Composition.Issue, body.CompositionIssue}}
		for _, version := range body.SelectedVersions {
			source := canonicalWorkSource{Kind: workgraph.KindWorkflow, Issue: version.Issue, Generation: version.Generation,
				DefinitionDocument: version.Document, DefinitionVersion: version.Version}
			id, err := resolveCanonicalSource(ctx, q, source)
			if err != nil {
				return canonicalBuild{}, err
			}
			in.SourceWorkIDs = append(in.SourceWorkIDs, id)
			built.Sources = append(built.Sources, canonicalSourceRegistration{Source: source, ID: id})
			built.Issues = append(built.Issues, version.Issue)
		}
		for _, binding := range body.Bindings {
			id, err := resolveCanonicalSource(ctx, q, binding.Source)
			if err != nil {
				return canonicalBuild{}, err
			}
			built.Sources = append(built.Sources, canonicalSourceRegistration{Source: binding.Source, ID: id})
			built.Issues = append(built.Issues, binding.Source.Issue, binding.ViewIssue)
			built.Claims = append(built.Claims, canonicalClaim{binding.ManagerSession, binding.ManagerClaim, binding.ManagerClaimIssue})
			in.Bindings = append(in.Bindings, workgraph.BindWorkInput{WorkID: id, ViewIssue: binding.ViewIssue,
				ContainingWorkflowID: binding.ContainingWorkflowID, DefinitionDocument: binding.Source.DefinitionDocument,
				DefinitionVersion: binding.Source.DefinitionVersion, SourceWriter: binding.SourceWriter,
				ManagerSession: binding.ManagerSession, ManagerClaim: binding.ManagerClaim, ManagerClaimIssue: binding.ManagerClaimIssue, AssignedAllocation: binding.AssignedAllocation})
		}
		for _, reservation := range body.Reservations {
			in.Reservations = append(in.Reservations, reservation.write())
			built.Claims = append(built.Claims, canonicalClaim{reservation.HolderSession, reservation.HolderClaim, reservation.HolderClaimIssue})
		}
		for _, disposition := range body.Dispositions {
			in.Dispositions = append(in.Dispositions, disposition.write())
		}
		built.Input = in
		return built, nil
	})
}

func (s *server) postWorkReservation(w http.ResponseWriter, r *http.Request) {
	body := v2Body[canonicalReservationInput](r)
	if body.Action == "acknowledge" {
		s.acknowledgeCanonical(w, r, body)
		return
	}
	s.writeCanonical(w, r, workgraph.OperationReservation, func(context.Context, queryer) (canonicalBuild, error) {
		in := workgraph.ReservationInput{Operation: workgraph.OperationInput{ID: body.OperationID, PreparedState: body.PreparedState},
			WorkID: r.PathValue("id"), Kind: body.Kind, Action: body.Action, ExpectedRevision: body.ExpectedRevision,
			HolderSession: body.HolderSession, HolderClaim: body.HolderClaim, HolderClaimIssue: body.HolderClaimIssue, Allocation: body.Allocation, StepRef: body.StepRef}
		return canonicalBuild{Input: in, Claims: []canonicalClaim{{body.HolderSession, body.HolderClaim, body.HolderClaimIssue}}}, nil
	})
}

func (s *server) postWorkTransition(w http.ResponseWriter, r *http.Request) {
	body := v2Body[canonicalTransitionInput](r)
	s.writeCanonical(w, r, workgraph.OperationTransition, func(context.Context, queryer) (canonicalBuild, error) {
		in := workgraph.TransitionInput{Operation: workgraph.OperationInput{ID: body.OperationID, PreparedState: body.PreparedState},
			WorkID: r.PathValue("id"), ExpectedManagementRevision: body.ExpectedManagementRevision,
			ExpectedManagementRevisions: body.ExpectedManagementRevisions, CompositionIssue: body.CompositionIssue,
			ExpectedCompositionRevision: body.ExpectedCompositionRevision, ManagerSession: body.ManagerSession, ManagerClaim: body.ManagerClaim, ManagerClaimIssue: body.ManagerClaimIssue,
			ContainingWorkflowID: body.ContainingWorkflowID, AssignedAllocation: body.AssignedAllocation}
		if body.Disposition != nil {
			disposition := body.Disposition.write()
			in.Disposition = &disposition
		}
		built := canonicalBuild{Input: in, Claims: []canonicalClaim{{body.ManagerSession, body.ManagerClaim, body.ManagerClaimIssue}}}
		if body.CompositionIssue != "" {
			built.Issues = append(built.Issues, body.CompositionIssue)
		}
		return built, nil
	})
}

func setCanonicalActor(input any, actor workgraph.Actor, sources []string, writers map[string]string, registrations []workgraph.WorkRegistration) any {
	switch in := input.(type) {
	case workgraph.SelectionInput:
		in.Operation.Actor, in.Operation.SourceIssues = actor, sources
		in.Operation.SourceWriters, in.Registrations = writers, registrations
		return in
	case workgraph.ReservationInput:
		in.Operation.Actor, in.Operation.SourceIssues = actor, sources
		in.Operation.SourceWriters = writers
		return in
	case workgraph.TransitionInput:
		in.Operation.Actor, in.Operation.SourceIssues = actor, sources
		in.Operation.SourceWriters = writers
		return in
	}
	return input
}

type canonicalResolution struct {
	Built        canonicalBuild
	Dependencies []canonicalDependency
	Owners       []store.Owner
	Actor        workgraph.Actor
	Snapshot     []byte
}

func (s *server) canonicalCaller(r *http.Request) (model.Actor, workgraph.Actor, error) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}, workgraph.Actor{}, err
	}
	if caller.Credential == nil || caller.Credential.Session == "" || caller.Kind != "session" || caller.Credential.Session != caller.ID {
		return model.Actor{}, workgraph.Actor{}, workgraph.ErrUnauthorized
	}
	return caller, workgraph.Actor{Login: requestKeyLogin(caller, human), Session: caller.ID}, nil
}

func (s *server) canonicalResolution(ctx context.Context, r *http.Request, q queryer, built canonicalBuild, caller model.Actor, actor workgraph.Actor) (canonicalResolution, error) {
	resolved := canonicalResolution{Built: built, Actor: actor}
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return resolved, err
	}
	var documents []string
	var sourceIssues []string
	writers := make(map[string]string)
	issues := slices.Clone(built.Issues)
	for _, id := range workgraph.DecisionWorkIDs(built.Input) {
		dependency, err := readCanonicalDependency(ctx, q, id)
		if errors.Is(err, workgraph.ErrNotFound) {
			found := false
			for _, source := range built.Sources {
				if source.ID != id {
					continue
				}
				found = true
				dependency.Work = source.registration("").Work()
				dependency.Writer = source.Writer
				if dependency.Writer == "" {
					dependency.Writer, err = canonicalSourceWriter(ctx, q, dependency.Work, nil)
					if err != nil {
						return resolved, err
					}
				}
				break
			}
			if !found {
				return resolved, err
			}
		} else if err != nil {
			return resolved, err
		} else {
			dependency.Writer, err = canonicalSourceWriter(ctx, q, dependency.Work, dependency.Binding)
			if err != nil {
				return resolved, err
			}
		}
		writers[id] = dependency.Writer
		issues = append(issues, dependency.Work.OriginIssue)
		sourceIssues = append(sourceIssues, dependency.Work.OriginIssue)
		documents = append(documents, dependency.Work.DefinitionDocument)
		if dependency.Binding != nil {
			issues = append(issues, dependency.Binding.ViewIssue)
			documents = append(documents, dependency.Binding.DefinitionDocument)
			built.Claims = append(built.Claims, canonicalClaim{dependency.Binding.ManagerSession, dependency.Binding.ManagerClaim, dependency.Binding.ManagerClaimIssue})
			if dependency.Binding.ManagerSession == caller.ID && dependency.Binding.ManagerClaim != "" && dependency.Binding.ManagerClaimIssue != "" {
				resolved.Actor.Claims = append(resolved.Actor.Claims, workgraph.ClaimReference{Issue: dependency.Binding.ManagerClaimIssue, Reference: dependency.Binding.ManagerClaim})
			}
		}
		for _, reservation := range dependency.Reservations {
			built.Claims = append(built.Claims, canonicalClaim{reservation.HolderSession, reservation.HolderClaim, reservation.HolderClaimIssue})
			if reservation.HolderSession == caller.ID && reservation.HolderClaim != "" && reservation.HolderClaimIssue != "" {
				resolved.Actor.Claims = append(resolved.Actor.Claims, workgraph.ClaimReference{Issue: reservation.HolderClaimIssue, Reference: reservation.HolderClaim})
			}
		}
		if caller.Credential.Holds(model.ScopeLegionStatus) && caller.ID == dependency.Writer && s.isIssueDaemon(r, caller, dependency.Work.OriginIssue) {
			resolved.Actor.Sources = append(resolved.Actor.Sources, dependency.Work.OriginIssue)
		}
		resolved.Dependencies = append(resolved.Dependencies, dependency)
	}
	registrations := make([]workgraph.WorkRegistration, 0, len(built.Sources))
	for _, source := range built.Sources {
		documents = append(documents, source.Source.DefinitionDocument)
		registrations = append(registrations, source.registration(writers[source.ID]))
	}
	slices.Sort(documents)
	for _, document := range slices.Compact(documents) {
		if document == "" {
			continue
		}
		owners, err := canonicalDocumentAccess(ctx, q, viewer, document)
		if err != nil {
			return resolved, err
		}
		resolved.Owners = append(resolved.Owners, owners...)
	}
	for _, claim := range built.Claims {
		if claim.Claim == "" && claim.Session == "" && claim.Issue == "" {
			continue
		}
		if claim.Claim == "" || claim.Session == "" || claim.Issue == "" {
			return resolved, workgraph.ErrInvalidInput
		}
		issues = append(issues, claim.Issue)
	}
	slices.Sort(issues)
	issues = slices.Compact(issues)
	for _, issue := range issues {
		if err := canonicalIssueAccess(ctx, q, viewer, issue); err != nil {
			return resolved, err
		}
		resolved.Owners = append(resolved.Owners, store.ProjectOwner(legionProjectOf(issue)), store.IssueOwner(issue))
	}
	for _, claim := range built.ConsentedClaims {
		if claim.Session == caller.ID && claim.Claim != "" && claim.Issue != "" {
			resolved.Actor.Claims = append(resolved.Actor.Claims, workgraph.ClaimReference{Issue: claim.Issue, Reference: claim.Claim})
		}
	}
	resolved.Built.Claims = built.Claims
	slices.Sort(sourceIssues)
	resolved.Built.Input = setCanonicalActor(built.Input, resolved.Actor, slices.Compact(sourceIssues), writers, registrations)
	// Actor's authority is deliberately excluded from intent JSON, but the locked
	// resolution must still compare the current canonical claims and source proof.
	resolved.Snapshot, err = json.Marshal(struct {
		Built        canonicalBuild
		Dependencies []canonicalDependency
		Claims       []workgraph.ClaimReference
		Sources      []string
	}{resolved.Built, resolved.Dependencies, resolved.Actor.Claims, resolved.Actor.Sources})
	return resolved, err
}

func (s *server) writeCanonical(w http.ResponseWriter, r *http.Request, kind string, build func(context.Context, queryer) (canonicalBuild, error)) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if !s.deps.CanonicalWorkflowsEnabled {
		writeError(w, r, apicode.CanonicalWorkflowsDisabled, "canonical workflow entry is disabled")
		return
	}
	caller, actor, err := s.canonicalCaller(r)
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	var refused *canonicalResolution
	operation, err := resolveThenLock(r.Context(), func(ctx context.Context) (canonicalResolution, error) {
		built, err := build(ctx, s.deps.Store.Pool)
		if err != nil {
			return canonicalResolution{}, err
		}
		return s.canonicalResolution(ctx, r, s.deps.Store.Pool, built, caller, actor)
	}, func(ctx context.Context, resolved canonicalResolution) (workgraph.Operation, error) {
		tx, err := s.begin(ctx)
		if err != nil {
			return workgraph.Operation{}, err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwners(ctx, tx, resolved.Owners...); err != nil {
			return workgraph.Operation{}, err
		}
		built, err := build(ctx, tx)
		if err != nil {
			return workgraph.Operation{}, err
		}
		locked, err := s.canonicalResolution(ctx, r, tx, built, caller, actor)
		if err != nil {
			return workgraph.Operation{}, err
		}
		if !bytes.Equal(locked.Snapshot, resolved.Snapshot) {
			return workgraph.Operation{}, errStaleResolution
		}
		input := locked.Built.Input
		if prior, err := workgraph.LookupDecision(ctx, tx, input); err == nil && prior.Status != workgraph.StatusPending {
			if err := bindRequestKeyRecovery(ctx, tx, workRecovery{prior}); err != nil {
				return workgraph.Operation{}, err
			}
			return prior, tx.Commit(ctx)
		} else if err != nil && !errors.Is(err, workgraph.ErrNotFound) {
			return workgraph.Operation{}, err
		}
		refused = &locked
		if err := s.ensureCanonicalSources(ctx, tx, locked); err != nil {
			return workgraph.Operation{}, err
		}
		var result workgraph.Operation
		switch in := input.(type) {
		case workgraph.SelectionInput:
			result, err = workgraph.CommitSelection(ctx, tx, in)
		case workgraph.ReservationInput:
			result, err = workgraph.ApplyReservation(ctx, tx, in)
		case workgraph.TransitionInput:
			result, err = workgraph.ApplyTransition(ctx, tx, in)
		}
		if err != nil {
			return workgraph.Operation{}, err
		}
		if err := bindRequestKeyRecovery(ctx, tx, workRecovery{result}); err != nil {
			return workgraph.Operation{}, err
		}
		return result, tx.Commit(ctx)
	}, workgraph.ErrRevisionConflict)
	if err != nil && refused != nil {
		if errors.Is(err, workgraph.ErrRevisionConflict) || errors.Is(err, workgraph.ErrReservationConflict) || errors.Is(err, workgraph.ErrBindingConflict) {
			if receipt, kept, keepErr := s.keepCanonicalRefusal(r, *refused, kind, err); keepErr != nil {
				err = keepErr
			} else if kept {
				operation, err = receipt, nil
			}
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	writeWorkOperation(w, operation)
}

func (s *server) ensureCanonicalSources(ctx context.Context, tx pgx.Tx, resolved canonicalResolution) error {
	// The caller holds the owner lock of every source issue, which a plan write takes too, so each
	// issue's plan is read once.
	plans := make(map[string]*workflowstore.Plan)
	newestPlan := func(issue string) (*workflowstore.Plan, error) {
		if plan, read := plans[issue]; read {
			return plan, nil
		}
		plan, err := workflowstore.NewestPlan(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		plans[issue] = plan
		return plan, nil
	}
	for _, registration := range resolved.Built.Sources {
		source := registration.Source
		if source.Kind != workgraph.KindWorkflow && source.Kind != workgraph.KindTask || source.Issue == "" || source.Generation < 0 ||
			source.Kind == workgraph.KindWorkflow && source.Block != "" || source.Kind == workgraph.KindTask && source.Block == "" {
			return workgraph.ErrInvalidInput
		}
		plan, err := newestPlan(source.Issue)
		if err != nil {
			return err
		}
		if plan == nil {
			if source.Kind != workgraph.KindWorkflow || source.DefinitionDocument != "" || source.DefinitionVersion != 0 {
				return workgraph.ErrInvalidInput
			}
		} else {
			if plan.Generation != source.Generation {
				return workgraph.ErrRevisionConflict
			}
			if document, version := planDefinition(plan); source.DefinitionDocument != document || source.DefinitionVersion != version {
				return workgraph.ErrRevisionConflict
			}
			if source.Kind == workgraph.KindTask && !slices.ContainsFunc(plan.Tasks, func(task workflowstore.PlanTask) bool { return task.ID == source.Block }) {
				return workgraph.ErrInvalidInput
			}
		}
		for _, dependency := range resolved.Dependencies {
			if dependency.Work.WorkID != registration.ID {
				continue
			}
			if in, ok := resolved.Built.Input.(workgraph.SelectionInput); ok {
				for _, binding := range in.Bindings {
					if binding.WorkID == registration.ID && binding.SourceWriter != dependency.Writer {
						return workgraph.ErrUnauthorized
					}
				}
			}
		}
	}
	if in, ok := resolved.Built.Input.(workgraph.SelectionInput); ok {
		var versions []canonicalSourceVersion
		if err := json.Unmarshal(in.SelectedVersions, &versions); err != nil {
			return workgraph.ErrInvalidInput
		}
		for _, version := range versions {
			plan, err := newestPlan(version.Issue)
			if err != nil {
				return err
			}
			if plan == nil || plan.Generation != version.Generation {
				return workgraph.ErrRevisionConflict
			}
			if document, number := planDefinition(plan); version.Document != document || version.Version != number {
				return workgraph.ErrRevisionConflict
			}
		}
	}
	return nil
}

// planDefinition is the document and version a plan's definition names, or none.
func planDefinition(plan *workflowstore.Plan) (string, int) {
	if plan.Document == nil {
		return "", 0
	}
	return plan.Document.ArtifactID, plan.Document.Version
}

func (s *server) keepCanonicalRefusal(r *http.Request, resolved canonicalResolution, kind string, cause error) (workgraph.Operation, bool, error) {
	if _, err := workgraph.Intent(resolved.Built.Input); err != nil {
		return workgraph.Operation{}, false, nil
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		return workgraph.Operation{}, false, err
	}
	defer tx.Rollback(r.Context())
	if err := store.LockOwners(r.Context(), tx, resolved.Owners...); err != nil {
		return workgraph.Operation{}, false, err
	}
	caller, actor, err := s.canonicalCaller(r)
	if err != nil {
		return workgraph.Operation{}, false, err
	}
	current, err := s.canonicalResolution(r.Context(), r, tx, resolved.Built, caller, actor)
	if err != nil {
		return workgraph.Operation{}, false, err
	}
	for _, owner := range current.Owners {
		if !slices.Contains(resolved.Owners, owner) {
			return workgraph.Operation{}, false, nil
		}
	}
	intent, err := workgraph.Intent(current.Built.Input)
	if err != nil {
		return workgraph.Operation{}, false, err
	}
	mapped := canonicalError(cause)
	var refusal *apiError
	if !errors.As(mapped, &refusal) {
		return workgraph.Operation{}, false, mapped
	}
	operation, err := workgraph.RecordRefusal(r.Context(), tx, intent, kind, refusal.code.Status(), refusal.code.Name(),
		map[string]string{"code": refusal.code.Name(), "error": refusal.message})
	if err != nil {
		return workgraph.Operation{}, false, err
	}
	if err := bindRequestKeyRecovery(r.Context(), tx, workRecovery{operation}); err != nil {
		return workgraph.Operation{}, false, err
	}
	return operation, true, tx.Commit(r.Context())
}

func (s *server) acknowledgeCanonical(w http.ResponseWriter, r *http.Request, body canonicalReservationInput) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if !s.deps.CanonicalWorkflowsEnabled {
		writeError(w, r, apicode.CanonicalWorkflowsDisabled, "canonical workflow entry is disabled")
		return
	}
	caller, actor, err := s.canonicalCaller(r)
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	// The operation's immutable target set determines the locks and authority.
	// holder_claim_issue and holder_claim name a subject, never caller authority.
	resolve := func(ctx context.Context, q queryer) (canonicalResolution, error) {
		operation, err := workgraph.GetOperation(ctx, q, body.OperationID)
		if err != nil {
			return canonicalResolution{}, err
		}
		if operation.PayloadSHA256 != body.Digest {
			return canonicalResolution{}, workgraph.ErrOperationConflict
		}
		registrations, err := workgraph.SelectionRegistrations(operation)
		if err != nil {
			return canonicalResolution{}, err
		}
		in := workgraph.SelectionInput{CompositionWorkID: r.PathValue("id")}
		for _, id := range operation.WorkIDs {
			in.Reservations = append(in.Reservations, workgraph.ReservationInput{WorkID: id})
		}
		built := canonicalBuild{Input: in}
		built.Issues = append(built.Issues, operation.ScopeIssues...)
		for _, registration := range registrations {
			built.Sources = append(built.Sources, canonicalSourceRegistration{ID: registration.WorkID, Writer: registration.SourceWriter,
				Source: canonicalWorkSource{Kind: registration.Kind, Issue: registration.OriginIssue, Block: registration.OriginBlock,
					Generation: registration.OriginGeneration, DefinitionDocument: registration.DefinitionDocument, DefinitionVersion: registration.DefinitionVersion}})
		}
		sourcesAuthorized := true
		for _, required := range operation.Required {
			if required.Kind == workgraph.ConsentSource && !slices.Contains(operation.Acknowledgements, required) {
				sourcesAuthorized = false
			}
		}
		for _, required := range operation.Required {
			if required.Claim != "" {
				claim := canonicalClaim{required.Session, required.Claim, required.ClaimIssue}
				built.Claims = append(built.Claims, claim)
				if sourcesAuthorized {
					built.ConsentedClaims = append(built.ConsentedClaims, claim)
				}
			}
		}
		return s.canonicalResolution(ctx, r, q, built, caller, actor)
	}
	operation, err := resolveThenLock(r.Context(), func(ctx context.Context) (canonicalResolution, error) {
		return resolve(ctx, s.deps.Store.Pool)
	}, func(ctx context.Context, before canonicalResolution) (workgraph.Operation, error) {
		tx, err := s.begin(ctx)
		if err != nil {
			return workgraph.Operation{}, err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwners(ctx, tx, before.Owners...); err != nil {
			return workgraph.Operation{}, err
		}
		locked, err := resolve(ctx, tx)
		if err != nil {
			return workgraph.Operation{}, err
		}
		if !bytes.Equal(locked.Snapshot, before.Snapshot) {
			return workgraph.Operation{}, errStaleResolution
		}
		result, err := workgraph.AcknowledgeOperation(ctx, tx, workgraph.AcknowledgementInput{OperationID: body.OperationID,
			Digest: body.Digest, WorkID: r.PathValue("id"), Kind: body.Kind, Claim: body.HolderClaim, ClaimIssue: body.HolderClaimIssue, Actor: locked.Actor})
		if err != nil {
			return workgraph.Operation{}, err
		}
		if err := bindRequestKeyRecovery(ctx, tx, workRecovery{result}); err != nil {
			return workgraph.Operation{}, err
		}
		return result, tx.Commit(ctx)
	}, workgraph.ErrRevisionConflict)
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	writeWorkOperation(w, operation)
}

// projectOfCanonicalWork resolves the immutable original project, never the view's.
// The scope gate runs before body decoding, so an absent original takes its
// project from durable registrations, including refused ones kept for HTTP-key
// recovery. The handler checks the exact operation, writer and consent under
// the owner locks.
func (s *server) projectOfCanonicalWork(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	// The prefix layer has already written a whole id in its canonical spelling
	// (canonicalizeUUIDPath), so a path that does not parse is no WorkID and names no
	// original or registration: answer it as the missing original it is.
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return "", false, nil
	}
	project, private, err := scanProjectKey(q.QueryRow(ctx, `select p.key, p.visibility = 'private' from canonical_works w
		join projects p on p.key = w.origin_project where w.work_id = $1::uuid`, id.String()))
	if err != nil || project != "" {
		return project, private, err
	}
	return scanProjectKey(q.QueryRow(ctx, `select p.key, p.visibility = 'private' from projects p where p.key = (
		select min(i.project_key) from canonical_work_operations o
		cross join lateral jsonb_array_elements(coalesce(nullif(o.intent #> '{decision,registrations}', 'null'::jsonb), '[]'::jsonb)) registration
		join issues i on i.key = registration->>'origin_issue'
		where o.operation_kind = 'selection' and o.work_ids @> array[$1::text::uuid]
			and registration->>'work_id' = $1::text
		having count(distinct i.project_key) = 1
	)`, id.String()))
}

const canonicalWriteDescription = "New entry is disabled by default (409 CANONICAL_WORKFLOWS_DISABLED, with no canonical mutation). " +
	"The credential must prove its session. Source-daemon consent additionally requires legion-status and authority for the recorded source writer; " +
	"direct managers use the complete recorded claim under its proven session, including legitimate sub-owners. " +
	"operation_id is an opaque, nonblank key within the existing graph address bound and binds one immutable canonical intent digest, including source, destination, action, every expected revision and prepared_state. " +
	"Missing operation-bound consent returns a durable 202 without structural mutation; liveness supplies no consent and there is no forced release. " +
	"Reusing an HTTP Idempotency-Key replays that request's exact 202/4xx answer. A fresh HTTP key may re-evaluate the same pending intent. " +
	"A committed durable operation replays its stored receipt without a second structural write. A different intent under its operation_id is refused. " +
	"All originals, views, destinations and claim owners must be accessible under the owner locks. Final fact application and scheduling stay in the source daemon."

func canonicalWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{undeclaredKeyRefusal,
		{Condition: apicode.CanonicalEntryDisabled, Code: apicode.CanonicalWorkflowsDisabled},
		{Condition: apicode.CanonicalInputInvalid, Code: apicode.WorkInput},
		{Condition: apicode.CanonicalRecordMissing, Code: apicode.WorkNotFound},
		{Condition: apicode.CanonicalSourceUnauthorized, Code: apicode.WorkUnauthorized},
		{Condition: apicode.CanonicalRevisionChanged, Code: apicode.WorkRevisionConflict},
		{Condition: apicode.CanonicalReservationHeld, Code: apicode.WorkReservationConflict},
		{Condition: apicode.CanonicalBindingHeld, Code: apicode.WorkBindingConflict},
		{Condition: apicode.CanonicalOperationChanged, Code: apicode.WorkOperationConflict},
		{Condition: apicode.CanonicalConsentMissing, Code: apicode.WorkConsentRequired},
	}
}
