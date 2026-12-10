package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

func (s *server) getWorkCapability(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, workgraph.WorkCapability{ProtocolVersion: workgraph.ProtocolVersion, Enabled: s.deps.CanonicalWorkflowsEnabled})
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
	WriteJSON(w, http.StatusOK, view)
}

// readVisibleIssueWork reads the canonical control view of the issue key, once caller sees that
// issue and every issue, document and work the view names. The first that caller does not see
// answers its refusal. An entry the view's selection embeds, an agreed check or a disposition, is
// left out instead (selectionEntryFilter).
func readVisibleIssueWork(ctx context.Context, q queryer, caller model.Actor, key string) (workgraph.IssueWorkView, error) {
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return workgraph.IssueWorkView{}, err
	}
	if err := canonicalIssueAccess(ctx, q, viewer, key); err != nil {
		return workgraph.IssueWorkView{}, err
	}
	view, err := workgraph.ReadIssueWork(ctx, q, key)
	if err != nil {
		return workgraph.IssueWorkView{}, err
	}
	if err := canonicalRecordsAccess(ctx, q, viewer, view.Works, view.Bindings, view.Reservations); err != nil {
		return workgraph.IssueWorkView{}, err
	}
	if view.Selection != nil {
		if err := canonicalSelectionAccess(ctx, q, viewer, *view.Selection); err != nil {
			return workgraph.IssueWorkView{}, err
		}
		selection, err := selectionEntryFilter(ctx, q, viewer).Selection(*view.Selection)
		if err != nil {
			return workgraph.IssueWorkView{}, err
		}
		view.Selection = &selection
	}
	// Each disposition's work is one of view.Works, which canonicalRecordsAccess checked.
	for _, disposition := range view.Dispositions {
		if err := canonicalDispositionAccess(ctx, q, viewer, disposition); err != nil {
			return workgraph.IssueWorkView{}, err
		}
	}
	return view, nil
}

// canonicalRecordsAccess applies the same visibility rules to an issue view and
// an operation's work, active bindings (including their parents) and reservations.
func canonicalRecordsAccess(ctx context.Context, q queryer, viewer model.Viewer, works []workgraph.WorkRecord, bindings []workgraph.WorkBindingRecord, reservations []workgraph.WorkReservationRecord) error {
	for _, work := range works {
		if err := canonicalRecordAccess(ctx, q, viewer, work); err != nil {
			return err
		}
	}
	for _, binding := range bindings {
		if err := canonicalBindingAccess(ctx, q, viewer, binding); err != nil {
			return err
		}
	}
	for _, reservation := range reservations {
		if err := canonicalIssueAccess(ctx, q, viewer, reservation.HolderClaimIssue); err != nil {
			return err
		}
	}
	return nil
}

// canonicalBindingRecords answers the issues and the documents a read of binding needs: its view
// issue, its manager's claim issue and its definition document where it names them, and, where it
// names a containing workflow, that workflow's origin issue and its definition document where it
// names one. The read checks this list (canonicalBindingAccess), and a write checks and locks the
// same list (canonicalResolution).
func canonicalBindingRecords(ctx context.Context, q queryer, binding workgraph.WorkBindingRecord) (issues, documents []string, err error) {
	issues = []string{binding.ViewIssue}
	if binding.ManagerClaimIssue != "" {
		issues = append(issues, binding.ManagerClaimIssue)
	}
	if binding.DefinitionDocument != "" {
		documents = append(documents, binding.DefinitionDocument)
	}
	if binding.ContainingWorkflowID != nil {
		containing, err := workgraph.ReadWork(ctx, q, *binding.ContainingWorkflowID)
		if err != nil {
			return nil, nil, err
		}
		issues = append(issues, containing.OriginIssue)
		if containing.DefinitionDocument != "" {
			documents = append(documents, containing.DefinitionDocument)
		}
	}
	return issues, documents, nil
}

// canonicalBindingAccess checks that viewer sees each record a read of binding needs
// (canonicalBindingRecords): its issues, then its documents.
func canonicalBindingAccess(ctx context.Context, q queryer, viewer model.Viewer, binding workgraph.WorkBindingRecord) error {
	issues, documents, err := canonicalBindingRecords(ctx, q, binding)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if err := canonicalIssueAccess(ctx, q, viewer, issue); err != nil {
			return err
		}
	}
	for _, document := range documents {
		if _, err := canonicalDocumentAccess(ctx, q, viewer, document); err != nil {
			return err
		}
	}
	return nil
}

// canonicalSelectionAccess checks that viewer sees each source version a selection selected, its
// issue and its document, and the selection's composition. Its agreed checks and dispositions are
// selectionEntryFilter's to leave out.
func canonicalSelectionAccess(ctx context.Context, q queryer, viewer model.Viewer, selection workgraph.WorkSelectionRecord) error {
	for _, version := range selection.SelectedVersions {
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

// selectionEntryFilter is workgraph's filter of a selection's entries with viewer's two access
// predicates: an agreed check is shown to a viewer who sees its issue, each issue's visibility
// read once however many entries the filter judges, and a disposition as dispositionVisible
// judges it.
func selectionEntryFilter(ctx context.Context, q queryer, viewer model.Viewer) workgraph.SelectionEntryFilter {
	var visible map[string]bool
	return workgraph.SelectionEntryFilter{
		Check: func(check workgraph.CanonicalAgreedCheck) (bool, error) {
			if visible == nil {
				visible = make(map[string]bool)
			}
			if shown, read := visible[check.Issue]; read {
				return shown, nil
			}
			shown, err := seen(canonicalIssueAccess(ctx, q, viewer, check.Issue))
			if err != nil {
				return false, err
			}
			visible[check.Issue] = shown
			return shown, nil
		},
		Disposition: func(disposition workgraph.WorkDispositionRecord) (bool, error) {
			return dispositionVisible(ctx, q, viewer, disposition)
		},
	}
}

// dispositionVisible is whether viewer sees a disposition a selection embeds: its work, its
// selection's issue and its destination, as the view's own disposition rows are judged.
func dispositionVisible(ctx context.Context, q queryer, viewer model.Viewer, disposition workgraph.WorkDispositionRecord) (bool, error) {
	err := canonicalWorkAccess(ctx, q, viewer, disposition.WorkID)
	if err == nil {
		err = canonicalDispositionAccess(ctx, q, viewer, disposition)
	}
	return seen(err)
}

// seen reads an access check's answer: ErrNotFound is a record the viewer does not see, and any
// other error is answered.
func seen(err error) (bool, error) {
	if errors.Is(err, workgraph.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// canonicalDispositionAccess checks that viewer sees the issue of the selection that committed a
// disposition, and its destination where it names one. The disposition's work is the caller's to
// check.
func canonicalDispositionAccess(ctx context.Context, q queryer, viewer model.Viewer, disposition workgraph.WorkDispositionRecord) error {
	if err := canonicalIssueAccess(ctx, q, viewer, disposition.SelectionIssue); err != nil {
		return err
	}
	if disposition.DestinationWorkID != nil {
		return canonicalWorkAccess(ctx, q, viewer, *disposition.DestinationWorkID)
	}
	return nil
}

func canonicalWorkAccess(ctx context.Context, q queryer, viewer model.Viewer, id string) error {
	work, err := workgraph.ReadWork(ctx, q, id)
	if err != nil {
		return err
	}
	return canonicalRecordAccess(ctx, q, viewer, work)
}

func canonicalRecordAccess(ctx context.Context, q queryer, viewer model.Viewer, work workgraph.WorkRecord) error {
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
	if workgraph.CheckID(id) != nil {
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
	Operation workgraph.WorkOperationReceipt `json:"operation"`
}

func writeWorkOperation(w http.ResponseWriter, operation workgraph.WorkOperationReceipt) {
	if operation.Status == workgraph.StatusRefused {
		WriteJSON(w, operation.HTTPStatus, operation.Receipt)
		return
	}
	WriteJSON(w, operation.HTTPStatus, operation)
}

func (s *server) replayWorkOperation(w http.ResponseWriter, r *http.Request, point workRecovery, _ []byte) {
	caller, human, err := s.optionalActor(r)
	operation := point.Operation
	var viewer model.Viewer
	if err == nil {
		viewer, err = workOperationAccess(r.Context(), s.deps.Store.Pool, caller, human, operation)
	}
	if err == nil {
		operation, err = visibleWorkOperation(r.Context(), s.deps.Store.Pool, viewer, operation)
	}
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	writeWorkOperation(w, operation)
}

func (s *server) getWorkOperation(w http.ResponseWriter, r *http.Request) {
	// The caller is resolved before the transaction opens: resolving a person's sign-in records
	// them through the pool, which refuses a second connection to a request whose transaction
	// holds one.
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
	var viewer model.Viewer
	if err == nil {
		viewer, err = workOperationAccess(r.Context(), tx, caller, human, operation)
	}
	if err == nil {
		operation, err = visibleWorkOperation(r.Context(), tx, viewer, operation)
	}
	if err != nil {
		s.writeHandlerError(w, r, canonicalError(err))
		return
	}
	WriteJSON(w, http.StatusOK, operation)
}

// workOperationAccess lets caller, with human as optionalActor resolved them, read operation, as
// its actor or as a session whose consent it requires, once caller sees every issue and work it
// names, and answers caller's viewer. It reads through q alone, so its handler resolves caller
// before it takes a connection.
func workOperationAccess(ctx context.Context, q queryer, caller model.Actor, human bool, operation workgraph.WorkOperationReceipt) (model.Viewer, error) {
	participant := requestKeyLogin(caller, human) == operation.ActorLogin
	if caller.Credential != nil && caller.Credential.Session != "" && caller.Credential.Session == caller.ID {
		for _, required := range operation.Required {
			if required.Session == caller.ID {
				participant = true
			}
		}
	}
	if !participant {
		return model.Viewer{}, workgraph.ErrUnauthorized
	}
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return model.Viewer{}, err
	}
	for _, issue := range operation.ScopeIssues {
		if err := canonicalIssueAccess(ctx, q, viewer, issue); err != nil {
			return model.Viewer{}, err
		}
	}
	for _, participant := range operation.Required {
		if participant.Claim == "" {
			continue
		}
		if participant.ClaimIssue == "" {
			return model.Viewer{}, workgraph.ErrUnauthorized
		}
		if err := canonicalIssueAccess(ctx, q, viewer, participant.ClaimIssue); err != nil {
			return model.Viewer{}, err
		}
	}
	registrations, err := workgraph.SelectionRegistrations(operation)
	if err != nil {
		return model.Viewer{}, err
	}
	// The binding's view is immutable, even when its manager changes.
	for _, id := range operation.WorkIDs {
		dependency, err := readCanonicalDependency(ctx, q, id, registrations)
		if errors.Is(err, workgraph.ErrNotFound) && operation.Status == workgraph.StatusRefused {
			continue
		}
		if err != nil {
			return model.Viewer{}, err
		}
		var bindings []workgraph.WorkBindingRecord
		if dependency.Binding != nil {
			bindings = []workgraph.WorkBindingRecord{*dependency.Binding}
		}
		if err := canonicalRecordsAccess(ctx, q, viewer, []workgraph.WorkRecord{dependency.Work}, bindings, dependency.Reservations); err != nil {
			return model.Viewer{}, err
		}
	}
	return viewer, nil
}

// visibleWorkOperation is operation as viewer may read it: workOperationAccess checks none of the
// issues an agreed check names, and none of the earlier selections whose checks a committed
// selection's receipt carries. So a selection's intent and committed receipt hold only the agreed
// checks and dispositions viewer sees (selectionEntryFilter), and an operation that loses none is
// answered as stored. Every answer of an operation passes through here.
func visibleWorkOperation(ctx context.Context, q queryer, viewer model.Viewer, operation workgraph.WorkOperationReceipt) (workgraph.WorkOperationReceipt, error) {
	return selectionEntryFilter(ctx, q, viewer).Operation(operation)
}

type canonicalSourceRegistration struct {
	Source canonicalWorkSource
	ID     string
	Writer string
}

// registration is the source's original, with its Writer as its recorded progress writer.
func (source canonicalSourceRegistration) registration() workgraph.WorkRegistration {
	return workgraph.WorkRegistration{WorkID: source.ID, Kind: source.Source.Kind,
		OriginProject: legionProjectOf(source.Source.Issue), OriginIssue: source.Source.Issue,
		OriginBlock: source.Source.Block, OriginGeneration: source.Source.Generation,
		DefinitionDocument: source.Source.DefinitionDocument, DefinitionVersion: source.Source.DefinitionVersion,
		SourceWriter: source.Writer}
}

type canonicalBuild struct {
	Input            workgraph.Decision
	WorkIDs          []string
	Bindings         []workgraph.BindWorkInput
	SelectedVersions []workgraph.CanonicalSourceVersion
	Sources          []canonicalSourceRegistration
	Issues           []string
	Claims           []canonicalClaim
	ConsentedClaims  []canonicalClaim
}

type canonicalClaim struct{ Session, Claim, Issue string }

// named answers whether claim names a claim: false where it names none of its session, its claim
// and its claim issue, true where it names all three, and workgraph.ErrInvalidInput where it names
// some but not all of them.
func (claim canonicalClaim) named() (bool, error) {
	if claim.Session == "" && claim.Claim == "" && claim.Issue == "" {
		return false, nil
	}
	if claim.Session == "" || claim.Claim == "" || claim.Issue == "" {
		return false, fmt.Errorf("%w: a claim names its session, its claim and its claim issue, or none of them", workgraph.ErrInvalidInput)
	}
	return true, nil
}

type canonicalDependency struct {
	workgraph.Dependency
	Writer string `json:"writer"`
}

// readCanonicalDependency falls back to a durable or resolved registration only
// when the original has no row. A stored original always supplies its own state.
func readCanonicalDependency(ctx context.Context, q queryer, id string, registrations []workgraph.WorkRegistration) (canonicalDependency, error) {
	dependency, err := workgraph.ReadDependency(ctx, q, id)
	if errors.Is(err, workgraph.ErrNotFound) {
		for _, registration := range registrations {
			if registration.WorkID == id {
				return canonicalDependency{Dependency: workgraph.Dependency{Work: registration.Work()}, Writer: registration.SourceWriter}, nil
			}
		}
	}
	return canonicalDependency{Dependency: dependency}, err
}

func canonicalSourceWriter(ctx context.Context, q queryer, work workgraph.WorkRecord, binding *workgraph.WorkBindingRecord) (string, error) {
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

// canonicalViewWriter is the recorded source writer of the issue key, a binding's view: the writer
// canonicalSourceWriter answers for the issue's workflow at its newest plan's generation, which is
// its project's Legion daemon where the issue has no plan.
func canonicalViewWriter(ctx context.Context, q queryer, key string) (string, error) {
	workflow := workgraph.WorkRecord{OriginIssue: key}
	plan, err := workflowstore.NewestPlan(ctx, q, key)
	if err != nil {
		return "", err
	}
	if plan != nil {
		workflow.OriginGeneration = plan.Generation
	}
	return canonicalSourceWriter(ctx, q, workflow, nil)
}

func resolveCanonicalSource(ctx context.Context, q queryer, source canonicalWorkSource) (string, error) {
	id, err := workgraph.ResolveOrigin(ctx, q, source.original())
	if errors.Is(err, workgraph.ErrInvalidInput) {
		return "", workgraph.ErrInvalidInput
	}
	return id, err
}

func (s *server) postWorkSelection(w http.ResponseWriter, r *http.Request) {
	body := v2Body[canonicalSelectionInput](r)
	s.writeCanonical(w, r, workgraph.OperationSelection, func(ctx context.Context, q queryer) (canonicalBuild, error) {
		if body.Composition.Kind != workgraph.KindWorkflow || body.CompositionIssue == "" {
			return canonicalBuild{}, workgraph.ErrInvalidInput
		}
		agreed, err := body.agreedChecks()
		if err != nil {
			return canonicalBuild{}, err
		}
		compositionID, err := resolveCanonicalSource(ctx, q, body.Composition)
		if err != nil {
			return canonicalBuild{}, err
		}
		in := workgraph.SelectionInput{Operation: workgraph.OperationInput{ID: body.OperationID, PreparedState: body.PreparedState},
			CompositionIssue: body.CompositionIssue, CompositionWorkID: compositionID,
			ExpectedCompositionRevision: body.ExpectedCompositionRevision, SelectedVersions: body.SelectedVersions,
			ExpectedManagementRevisions: body.ExpectedManagementRevisions, AgreedVerification: agreed}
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
		built.Input, built.WorkIDs = in, workgraph.DecisionWorkIDs(in)
		built.Bindings, built.SelectedVersions = in.Bindings, in.SelectedVersions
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
		return canonicalBuild{Input: in, WorkIDs: workgraph.DecisionWorkIDs(in), Claims: []canonicalClaim{{body.HolderSession, body.HolderClaim, body.HolderClaimIssue}}}, nil
	})
}

func (s *server) postWorkTransition(w http.ResponseWriter, r *http.Request) {
	body := v2Body[canonicalTransitionInput](r)
	s.writeCanonical(w, r, workgraph.OperationTransition, func(context.Context, queryer) (canonicalBuild, error) {
		in := workgraph.TransitionInput{Operation: workgraph.OperationInput{ID: body.OperationID, PreparedState: body.PreparedState},
			WorkID: r.PathValue("id"), ExpectedManagementRevision: body.ExpectedManagementRevision,
			ExpectedManagementRevisions: body.ExpectedManagementRevisions, CompositionIssue: body.CompositionIssue,
			ExpectedCompositionRevision: body.ExpectedCompositionRevision, ManagerSession: body.ManagerSession, ManagerClaim: body.ManagerClaim, ManagerClaimIssue: body.ManagerClaimIssue,
			ParentChange: body.ParentChange, AllocationChange: body.AllocationChange}
		if body.Disposition != nil {
			disposition := body.Disposition.write()
			in.Disposition = &disposition
		}
		built := canonicalBuild{Input: in, WorkIDs: workgraph.DecisionWorkIDs(in), Claims: []canonicalClaim{{body.ManagerSession, body.ManagerClaim, body.ManagerClaimIssue}}}
		if body.CompositionIssue != "" {
			built.Issues = append(built.Issues, body.CompositionIssue)
		}
		return built, nil
	})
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
	// A claim the build returned that names some but not all of its parts is refused before any
	// named work's records are read: the 400 then depends on the request alone, so it never shows
	// whether a work the caller cannot see exists.
	for _, claim := range built.Claims {
		if _, err := claim.named(); err != nil {
			return resolved, err
		}
	}
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return resolved, err
	}
	var documents []string
	var sourceIssues []string
	writers := make(map[string]string)
	issues := slices.Clone(built.Issues)
	registrations := make([]workgraph.WorkRegistration, 0, len(built.Sources))
	for _, source := range built.Sources {
		registrations = append(registrations, source.registration())
	}
	// writes is whether caller is writer, the recorded source writer of issue: it proves writer's
	// session with a credential that holds legion-status and is issue's daemon (isIssueDaemon).
	writes := func(issue, writer string) bool {
		return caller.Credential.Holds(model.ScopeLegionStatus) && caller.ID == writer && s.isIssueDaemon(r, caller, issue)
	}
	for _, id := range built.WorkIDs {
		dependency, err := readCanonicalDependency(ctx, q, id, registrations)
		if err != nil {
			return resolved, err
		}
		if dependency.Writer == "" {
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
			// The write checks and locks the records a read of the binding needs
			// (canonicalBindingRecords) in the loops below, so no write answers a binding that
			// GET /api/v2/work-operations/{operation} then refuses to its caller, and who sees those
			// records cannot change before the write commits.
			bindingIssues, bindingDocuments, err := canonicalBindingRecords(ctx, q, *dependency.Binding)
			if err != nil {
				return resolved, err
			}
			issues = append(issues, bindingIssues...)
			documents = append(documents, bindingDocuments...)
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
		if writes(dependency.Work.OriginIssue, dependency.Writer) {
			resolved.Actor.Sources = append(resolved.Actor.Sources, dependency.Work.OriginIssue)
		}
		resolved.Dependencies = append(resolved.Dependencies, dependency)
	}
	for index, source := range built.Sources {
		documents = append(documents, source.Source.DefinitionDocument)
		registrations[index].SourceWriter = writers[source.ID]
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
		named, err := claim.named()
		if err != nil {
			return resolved, err
		}
		if named {
			issues = append(issues, claim.Issue)
		}
	}
	slices.Sort(issues)
	issues = slices.Compact(issues)
	for _, issue := range issues {
		if err := canonicalIssueAccess(ctx, q, viewer, issue); err != nil {
			return resolved, err
		}
		resolved.Owners = append(resolved.Owners, store.ProjectOwner(legionProjectOf(issue)), store.IssueOwner(issue))
	}
	// workgraph refuses a binding whose view is not one of the caller's views (authorizeView): an
	// issue whose own recorded source writer the caller is, the writer of that issue's newest plan
	// (canonicalViewWriter). An original's issue in Sources is no view.
	for _, binding := range built.Bindings {
		writer, err := canonicalViewWriter(ctx, q, binding.ViewIssue)
		if err != nil {
			return resolved, err
		}
		if writes(binding.ViewIssue, writer) {
			resolved.Actor.Views = append(resolved.Actor.Views, binding.ViewIssue)
		}
	}
	for _, claim := range built.ConsentedClaims {
		if claim.Session == caller.ID && claim.Claim != "" && claim.Issue != "" {
			resolved.Actor.Claims = append(resolved.Actor.Claims, workgraph.ClaimReference{Issue: claim.Issue, Reference: claim.Claim})
		}
	}
	resolved.Built.Claims = built.Claims
	slices.Sort(sourceIssues)
	if built.Input != nil {
		resolved.Built.Input = built.Input.WithAuthority(resolved.Actor, slices.Compact(sourceIssues), writers, registrations)
	}
	// Actor's authority is deliberately excluded from intent JSON, but the locked
	// resolution must still compare the current canonical claims, source proof and views.
	resolved.Snapshot, err = json.Marshal(struct {
		Built        canonicalBuild
		Dependencies []canonicalDependency
		Claims       []workgraph.ClaimReference
		Sources      []string
		Views        []string
	}{resolved.Built, resolved.Dependencies, resolved.Actor.Claims, resolved.Actor.Sources, resolved.Actor.Views})
	return resolved, err
}

func (s *server) writeCanonical(w http.ResponseWriter, r *http.Request, kind string, build func(context.Context, queryer) (canonicalBuild, error)) {
	s.writeLockedCanonical(w, r, kind, build, func(ctx context.Context, tx pgx.Tx, locked canonicalResolution) (workgraph.WorkOperationReceipt, error) {
		intent, err := workgraph.Intent(locked.Built.Input)
		if err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		if prior, err := workgraph.LookupDecision(ctx, tx, intent); err == nil && prior.Status != workgraph.StatusPending {
			return prior, nil
		} else if err != nil && !errors.Is(err, workgraph.ErrNotFound) {
			return workgraph.WorkOperationReceipt{}, err
		}
		if err := s.ensureCanonicalSources(ctx, tx, locked); err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		return workgraph.Commit(ctx, tx, intent)
	})
}

// writeLockedCanonical resolves and rechecks the same snapshot under all owner
// locks, then commits an apply step with its HTTP-key recovery. Only a decision
// kind records structural refusals; acknowledgements have no new decision.
func (s *server) writeLockedCanonical(w http.ResponseWriter, r *http.Request, kind string,
	build func(context.Context, queryer) (canonicalBuild, error),
	apply func(context.Context, pgx.Tx, canonicalResolution) (workgraph.WorkOperationReceipt, error),
) {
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
	}, func(ctx context.Context, resolved canonicalResolution) (workgraph.WorkOperationReceipt, error) {
		tx, err := s.begin(ctx)
		if err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwners(ctx, tx, resolved.Owners...); err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		built, err := build(ctx, tx)
		if err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		locked, err := s.canonicalResolution(ctx, r, tx, built, caller, actor)
		if err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		if !bytes.Equal(locked.Snapshot, resolved.Snapshot) {
			return workgraph.WorkOperationReceipt{}, errStaleResolution
		}
		refused = &locked
		result, err := apply(ctx, tx, locked)
		if err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		if err := bindRequestKeyRecovery(ctx, tx, workRecovery{result}); err != nil {
			return workgraph.WorkOperationReceipt{}, err
		}
		return result, tx.Commit(ctx)
	}, workgraph.ErrRevisionConflict)
	if err != nil && refused != nil && kind != "" {
		if errors.Is(err, workgraph.ErrRevisionConflict) || errors.Is(err, workgraph.ErrReservationConflict) || errors.Is(err, workgraph.ErrBindingConflict) {
			if receipt, kept, keepErr := s.keepCanonicalRefusal(r, caller, actor, *refused, kind, err); keepErr != nil {
				err = keepErr
			} else if kept {
				operation, err = receipt, nil
			}
		}
	}
	if err == nil {
		// The writer reads its own answer as every caller of an operation does.
		var viewer model.Viewer
		if viewer, err = access.Resolve(r.Context(), s.deps.Store.Pool, caller); err == nil {
			operation, err = visibleWorkOperation(r.Context(), s.deps.Store.Pool, viewer, operation)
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
			for _, binding := range resolved.Built.Bindings {
				if binding.WorkID == registration.ID && binding.SourceWriter != dependency.Writer {
					return workgraph.ErrUnauthorized
				}
			}
		}
	}
	for _, version := range resolved.Built.SelectedVersions {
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
	return nil
}

// planDefinition is the document and version a plan's definition names, or none.
func planDefinition(plan *workflowstore.Plan) (string, int) {
	if plan.Document == nil {
		return "", 0
	}
	return plan.Document.ArtifactID, plan.Document.Version
}

// keepCanonicalRefusal records cause as the refused decision of resolved's intent, under the owner
// locks, for caller and actor as writeLockedCanonical resolved them before any transaction opened.
func (s *server) keepCanonicalRefusal(r *http.Request, caller model.Actor, actor workgraph.Actor, resolved canonicalResolution, kind string, cause error) (workgraph.WorkOperationReceipt, bool, error) {
	if _, err := workgraph.Intent(resolved.Built.Input); err != nil {
		return workgraph.WorkOperationReceipt{}, false, nil
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		return workgraph.WorkOperationReceipt{}, false, err
	}
	defer tx.Rollback(r.Context())
	if err := store.LockOwners(r.Context(), tx, resolved.Owners...); err != nil {
		return workgraph.WorkOperationReceipt{}, false, err
	}
	current, err := s.canonicalResolution(r.Context(), r, tx, resolved.Built, caller, actor)
	if err != nil {
		return workgraph.WorkOperationReceipt{}, false, err
	}
	for _, owner := range current.Owners {
		if !slices.Contains(resolved.Owners, owner) {
			return workgraph.WorkOperationReceipt{}, false, nil
		}
	}
	intent, err := workgraph.Intent(current.Built.Input)
	if err != nil {
		return workgraph.WorkOperationReceipt{}, false, err
	}
	mapped := canonicalError(cause)
	var refusal *apiError
	if !errors.As(mapped, &refusal) {
		return workgraph.WorkOperationReceipt{}, false, mapped
	}
	operation, err := workgraph.RecordRefusal(r.Context(), tx, intent, kind, refusal.code.Status(), refusal.code.Name(),
		map[string]string{"code": refusal.code.Name(), "error": refusal.message})
	if err != nil {
		return workgraph.WorkOperationReceipt{}, false, err
	}
	if err := bindRequestKeyRecovery(r.Context(), tx, workRecovery{operation}); err != nil {
		return workgraph.WorkOperationReceipt{}, false, err
	}
	return operation, true, tx.Commit(r.Context())
}

func (s *server) acknowledgeCanonical(w http.ResponseWriter, r *http.Request, body canonicalReservationInput) {
	// The operation's immutable target set determines the locks and authority.
	// holder_claim_issue and holder_claim name a subject, never caller authority.
	build := func(ctx context.Context, q queryer) (canonicalBuild, error) {
		operation, err := workgraph.GetOperation(ctx, q, body.OperationID)
		if err != nil {
			return canonicalBuild{}, err
		}
		if operation.PayloadSHA256 != body.Digest {
			return canonicalBuild{}, workgraph.ErrOperationConflict
		}
		registrations, err := workgraph.SelectionRegistrations(operation)
		if err != nil {
			return canonicalBuild{}, err
		}
		ids := append([]string{r.PathValue("id")}, operation.WorkIDs...)
		slices.Sort(ids)
		built := canonicalBuild{WorkIDs: slices.Compact(ids)}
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
		return built, nil
	}
	s.writeLockedCanonical(w, r, "", build, func(ctx context.Context, tx pgx.Tx, locked canonicalResolution) (workgraph.WorkOperationReceipt, error) {
		return workgraph.AcknowledgeOperation(ctx, tx, workgraph.AcknowledgementInput{OperationID: body.OperationID,
			Digest: body.Digest, WorkID: r.PathValue("id"), Kind: body.Kind, Claim: body.HolderClaim, ClaimIssue: body.HolderClaimIssue, Actor: locked.Actor})
	})
}

// projectOfCanonicalWork resolves the immutable original project, never the view's.
// The scope gate runs before body decoding, so an absent original takes its
// project from durable registrations, including refused ones kept for HTTP-key
// recovery. The handler checks the exact operation, writer and consent under
// the owner locks.
func (s *server) projectOfCanonicalWork(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return workgraph.ProjectForWork(ctx, q, r.PathValue("id"))
}

const canonicalWriteDescription = "New entry is disabled by default (409 CANONICAL_WORKFLOWS_DISABLED, with no canonical mutation). " +
	"The credential must prove its session. Source-daemon consent additionally requires legion-status and authority for the recorded source writer; " +
	"direct managers use the complete recorded claim under its proven session, including legitimate sub-owners. " +
	"operation_id is an opaque, nonblank key within the existing graph address bound and binds one immutable canonical intent digest, including source, destination, action, every expected revision and prepared_state. " +
	"Missing operation-bound consent returns a durable 202 without structural mutation; liveness supplies no consent and there is no forced release. " +
	"Reusing an HTTP Idempotency-Key replays that request's stored 202/4xx answer, without evaluating it again, filtered for the caller as below. A fresh HTTP key may re-evaluate the same pending intent. " +
	"A committed durable operation replays its stored receipt without a second structural write. A different intent under its operation_id is refused. " +
	"All originals, views, destinations and claim owners must be accessible under the owner locks, and so must each named work's binding as a read of it walks it, its containing workflow included: " +
	"a write that names a work whose binding GET /api/v2/work-operations/{operation} would refuse its caller is refused with the read's refusal, and nothing changes. " +
	"A binding's view_issue must be an issue whose recorded source writer the caller is itself (the writer of that issue's newest plan, else its project's Legion daemon); " +
	"writing an original whose issue is that view is no such authority. Any other view is refused 403 WORK_UNAUTHORIZED before any consent is recorded, and nothing changes. " +
	"In the answer and in a replay of its key, an operation's intent holds only the agreed checks whose issue the caller can see, " +
	"and a committed selection's receipt only the agreed checks whose issue the caller can see and the dispositions whose work, selection issue and destination it can see. " +
	"Final fact application and scheduling stay in the source daemon."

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
