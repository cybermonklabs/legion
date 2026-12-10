package workgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}

// sourceDaemon writes each issue of ACME: the originals' issues (Sources), and each issue as a view
// it may bind a work into (Views).
var sourceDaemon = Actor{Login: "alice@example.com", Session: "source-daemon:ACME", Sources: []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4"},
	Views: []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4"}}

func newDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
		('ACME-1', 'ACME', 1, 'Source', '{"kind":"user","id":"alice@example.com"}', 'U1'),
		('ACME-2', 'ACME', 2, 'View', '{"kind":"user","id":"alice@example.com"}', 'U2'),
		('ACME-3', 'ACME', 3, 'Composition', '{"kind":"user","id":"alice@example.com"}', 'U3'),
		('ACME-4', 'ACME', 4, 'Destination', '{"kind":"user","id":"alice@example.com"}', 'U4');
	`); err != nil {
		t.Fatal(err)
	}
	return database
}

func inTransaction(t *testing.T, database *store.Store, write func(pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, write); err != nil {
		t.Fatal(err)
	}
}

func makeWork(t *testing.T, database *store.Store, kind, block string) WorkRecord {
	t.Helper()
	var work WorkRecord
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		work, err = ensureWork(t.Context(), tx, EnsureWorkInput{Kind: kind, OriginProject: "ACME",
			OriginIssue: "ACME-1", OriginBlock: block, OriginGeneration: 1,
			DefinitionDocument: "ACME-1/plan-md", DefinitionVersion: 1, Actor: sourceDaemon})
		return err
	})
	return work
}

func makeComposition(t *testing.T, database *store.Store, issue string) WorkRecord {
	t.Helper()
	var work WorkRecord
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		work, err = ensureWork(t.Context(), tx, EnsureWorkInput{Kind: KindWorkflow, OriginProject: "ACME",
			OriginIssue: issue, OriginGeneration: 1, DefinitionDocument: issue + "/plan-md",
			DefinitionVersion: 1, Actor: sourceDaemon})
		return err
	})
	return work
}

func bindingFor(work WorkRecord, view string) BindWorkInput {
	return BindWorkInput{WorkID: work.WorkID, ViewIssue: view, SourceWriter: sourceDaemon.Session,
		DefinitionDocument: work.DefinitionDocument, DefinitionVersion: work.DefinitionVersion,
		ManagerSession: "manager-a", ManagerClaim: "claim-a", ManagerClaimIssue: work.OriginIssue, AssignedAllocation: "allocation-a", Actor: sourceDaemon}
}

func bind(t *testing.T, database *store.Store, in BindWorkInput) WorkBindingRecord {
	t.Helper()
	var binding WorkBindingRecord
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		binding, err = bindWork(t.Context(), tx, in, nil)
		return err
	})
	return binding
}

func operation(id string) OperationInput {
	return OperationInput{ID: id, Actor: sourceDaemon,
		SourceIssues: sourceDaemon.Sources, PreparedState: json.RawMessage(`{"source_state":"prepared"}`)}
}

func registrationsFor(works ...WorkRecord) []WorkRegistration {
	registrations := make([]WorkRegistration, 0, len(works))
	for _, work := range works {
		registrations = append(registrations, WorkRegistration{WorkID: work.WorkID, Kind: work.Kind,
			OriginProject: work.OriginProject, OriginIssue: work.OriginIssue, OriginBlock: work.OriginBlock,
			OriginGeneration: work.OriginGeneration, DefinitionDocument: work.DefinitionDocument,
			DefinitionVersion: work.DefinitionVersion, SourceWriter: sourceDaemon.Session})
	}
	return registrations
}

func issueWork(t *testing.T, database *store.Store, issue string) IssueWorkView {
	t.Helper()
	view, err := ReadIssueWork(t.Context(), database.Pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func reserve(t *testing.T, database *store.Store, in ReservationInput) WorkReservationRecord {
	t.Helper()
	var result WorkOperationReceipt
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		result, err = commitDecision(t.Context(), tx, in)
		return err
	})
	var reservation WorkReservationRecord
	if err := json.Unmarshal(result.Receipt, &reservation); err != nil {
		t.Fatal(err)
	}
	return reservation
}

func commitDecision(ctx context.Context, tx pgx.Tx, input Decision) (WorkOperationReceipt, error) {
	intent, err := Intent(input)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	return Commit(ctx, tx, intent)
}

func requireRefusal(t *testing.T, database *store.Store, want error, write func(pgx.Tx) error) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), database.Pool, write)
	if !errors.Is(err, want) {
		t.Fatalf("refusal = %v, want %v", err, want)
	}
}

func TestOneCanonicalWorkHasOneBinding(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	first := bind(t, database, bindingFor(work, "ACME-2"))
	if replay := bind(t, database, bindingFor(work, "ACME-2")); !reflect.DeepEqual(replay, first) {
		t.Fatalf("binding replay = %+v, want %+v", replay, first)
	}
	other := makeWork(t, database, KindTask, "test")
	for _, refused := range []BindWorkInput{bindingFor(work, "ACME-3"), bindingFor(other, "ACME-2")} {
		requireRefusal(t, database, ErrBindingConflict, func(tx pgx.Tx) error {
			_, err := bindWork(t.Context(), tx, refused, nil)
			return err
		})
	}
	view := issueWork(t, database, "ACME-1")
	if len(view.Works) != 2 || len(view.Bindings) != 1 || view.Bindings[0].BindingID != first.BindingID {
		t.Fatalf("source view = %+v, want two originals and one binding", view)
	}
	if got := issueWork(t, database, "ACME-2"); len(got.Works) != 1 || got.Works[0].WorkID != work.WorkID {
		t.Fatalf("bound view = %+v, want the original task", got)
	}
}

func TestEnsureWorkKeepsItsOriginalIdentityAndGraph(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindWorkflow, "")
	inTransaction(t, database, func(tx pgx.Tx) error {
		replay, err := ensureWork(t.Context(), tx, EnsureWorkInput{WorkID: uuid.NewString(), Kind: KindWorkflow,
			OriginProject: "ACME", OriginIssue: "ACME-1", OriginGeneration: 1,
			DefinitionDocument: "ACME-3/plan-md", DefinitionVersion: 9, Actor: sourceDaemon})
		if err == nil && !reflect.DeepEqual(replay, work) {
			return fmt.Errorf("origin replay = %+v, want %+v", replay, work)
		}
		return err
	})
	var kind, supertag, project, state, visibility string
	if err := database.Pool.QueryRow(t.Context(), `select kind, supertag, project_key, state, visibility
		from graph_nodes where kind = 'canonical_work' and id = $1`, work.WorkID).
		Scan(&kind, &supertag, &project, &state, &visibility); err != nil {
		t.Fatal(err)
	}
	if kind != KindNode || supertag != KindNode || project != "ACME" || state != "live" || visibility != "project" {
		t.Fatalf("graph identity = %s %s %s %s %s", kind, supertag, project, state, visibility)
	}
	var tuples int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'canonical_work' and from_id = $1`, work.WorkID).Scan(&tuples); err != nil {
		t.Fatal(err)
	}
	if tuples != 9 {
		t.Fatalf("origin replay left %d tuples, want the original nine facts", tuples)
	}
	var blockType bool
	if err := database.Pool.QueryRow(t.Context(), `select attributes ? 'block_type' from graph_nodes where kind = 'supertag' and id = 'canonical_work'`).Scan(&blockType); err != nil || blockType {
		t.Fatalf("canonical_work block_type = %t, error %v; want no document block type", blockType, err)
	}
}

func TestWorkSelectionCASIsAtomic(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	composition := makeComposition(t, database, "ACME-3")
	selection := SelectionInput{Operation: operation("select-first"), CompositionIssue: "ACME-3", CompositionWorkID: composition.WorkID,
		Registrations:      registrationsFor(composition, work),
		SelectedVersions:   []CanonicalSourceVersion{{Issue: "ACME-1", Version: 1}},
		AgreedVerification: []CanonicalAgreedCheck{{Issue: "ACME-1", Check: "build", Version: 1}},
		Bindings:           []BindWorkInput{bindingFor(work, "ACME-2")},
		Reservations:       []ReservationInput{{WorkID: work.WorkID, Kind: ReservationExecution, Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1"}}}
	absentStale := selection
	absentStale.ExpectedCompositionRevision = 1
	requireRefusal(t, database, ErrRevisionConflict, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, absentStale)
		return err
	})
	if view := issueWork(t, database, "ACME-3"); view.Selection != nil || len(view.Bindings) != 0 {
		t.Fatalf("stale absent composition activated %+v", view)
	}
	inTransaction(t, database, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, selection)
		return err
	})
	before := issueWork(t, database, "ACME-1")
	stale := selection
	stale.Operation = operation("select-stale")
	requireRefusal(t, database, ErrRevisionConflict, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, stale)
		return err
	})
	if after := issueWork(t, database, "ACME-1"); !reflect.DeepEqual(before, after) {
		t.Fatalf("stale selection changed work: before %+v, after %+v", before, after)
	}
	if _, err := GetOperation(t.Context(), database.Pool, stale.Operation.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled-back selection operation = %v, want not found", err)
	}
	// Two transactions with the same expected revision queue behind the composition's work row,
	// which the test holds, so both run their CAS before either commits. Only one composition CAS
	// commits; the losing transaction writes no receipt or binding.
	hold := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the composition's canonical_works row"},
		`select 1 from canonical_works where work_id = $1::uuid for update`, composition.WorkID)
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 2)
	for i := range 2 {
		candidate := SelectionInput{Operation: operation(fmt.Sprintf("race-%d", i)), CompositionIssue: "ACME-3", CompositionWorkID: composition.WorkID,
			Registrations:               registrationsFor(composition),
			ExpectedCompositionRevision: 1, SelectedVersions: []CanonicalSourceVersion{}}
		go func() {
			results <- result{id: candidate.Operation.ID, err: pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				_, err := commitDecision(t.Context(), tx, candidate)
				return err
			})}
		}()
	}
	storetest.WaitForLockWaiters(t, hold.Tx, 2)
	hold.Release()
	wins, loser := 0, ""
	for range 2 {
		result := <-results
		switch {
		case result.err == nil:
			wins++
		case errors.Is(result.err, ErrRevisionConflict):
			loser = result.id
		default:
			t.Fatal(result.err)
		}
	}
	if wins != 1 || loser == "" {
		t.Fatalf("CAS race: %d wins, loser %q; want one win and one conflict", wins, loser)
	}
	if _, err := GetOperation(t.Context(), database.Pool, loser); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the losing selection's receipt = %v, want none", err)
	}
	latest := issueWork(t, database, "ACME-3").Selection
	if latest == nil || latest.CompositionRevision != 2 || !slices.Contains(latest.AgreedVerification, CanonicalAgreedCheck{Issue: "ACME-1", Check: "build", Version: 1}) {
		t.Fatalf("latest selection = %+v, want revision 2 retaining the agreed check", latest)
	}
	t.Run("unregistered-source", func(t *testing.T) {
		database := newDatabase(t)
		composition := WorkRegistration{WorkID: uuid.NewString(), Kind: KindWorkflow,
			OriginProject: "ACME", OriginIssue: "ACME-3", OriginGeneration: 1, SourceWriter: sourceDaemon.Session}
		source := WorkRegistration{WorkID: uuid.NewString(), Kind: KindTask, OriginProject: "ACME",
			OriginIssue: "ACME-1", OriginBlock: "build", OriginGeneration: 1, SourceWriter: "source-daemon:OTHER"}
		request := SelectionInput{Operation: operation("unregistered-source"), CompositionIssue: composition.OriginIssue,
			CompositionWorkID: composition.WorkID, Registrations: []WorkRegistration{composition, source},
			SelectedVersions: []CanonicalSourceVersion{}}
		// The actor writes the composition and takes the view; another writer owns the source.
		request.Operation.Actor.Sources, request.Operation.Actor.Views = []string{composition.OriginIssue}, []string{"ACME-2"}
		binding := bindingFor(source.Work(), "ACME-2")
		binding.SourceWriter = source.SourceWriter
		request.Bindings = []BindWorkInput{binding}
		var pending WorkOperationReceipt
		inTransaction(t, database, func(tx pgx.Tx) (err error) {
			pending, err = commitDecision(t.Context(), tx, request)
			return err
		})
		if pending.Status != "pending" || pending.HTTPStatus != 202 || !slices.Contains(pending.Required,
			WorkConsent{WorkID: source.WorkID, Kind: "source", Session: source.SourceWriter}) {
			t.Fatalf("unregistered source preparation = %+v", pending)
		}
		for _, issue := range []string{composition.OriginIssue, source.OriginIssue} {
			if view := issueWork(t, database, issue); len(view.Works) != 0 || view.Selection != nil || len(view.Bindings) != 0 {
				t.Fatalf("preparation registered work: %+v", view)
			}
		}
		acknowledgePending(t, database, pending.OperationID)
		inTransaction(t, database, func(tx pgx.Tx) error {
			committed, err := commitDecision(t.Context(), tx, request)
			if err == nil && committed.Status != "committed" {
				return fmt.Errorf("consented registration = %+v", committed)
			}
			return err
		})
		if view := issueWork(t, database, source.OriginIssue); len(view.Works) != 1 || len(view.Bindings) != 1 ||
			view.Works[0].WorkID != source.WorkID || view.Bindings[0].SourceWriter != source.SourceWriter {
			t.Fatalf("consented source registration = %+v", view)
		}
	})
}

func TestAKeyedWorkTransitionKeepsItsCommittedReceipt(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	composition := makeComposition(t, database, "ACME-3")
	bindingInput := bindingFor(work, "ACME-2")
	bindingInput.ContainingWorkflowID = &composition.WorkID
	binding := bind(t, database, bindingInput)
	reservation := reserve(t, database, ReservationInput{Operation: operation("worker-acquire"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", Allocation: "allocation-a"})
	reservation = reserve(t, database, ReservationInput{Operation: operation("worker-start"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "consume", ExpectedRevision: reservation.Revision,
		HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", StepRef: "ACME-1/1/build/1/worker-claim"})
	// The handover names no parent change and no allocation change, so it keeps both as stored.
	transition := TransitionInput{Operation: operation("handover"), WorkID: work.WorkID,
		ExpectedManagementRevision: binding.ManagementRevision, ManagerSession: "manager-b", ManagerClaim: "claim-b", ManagerClaimIssue: "ACME-4"}
	before := issueWork(t, database, "ACME-1")
	inTransaction(t, database, func(tx pgx.Tx) error {
		pending, err := commitDecision(t.Context(), tx, transition)
		if err == nil && (pending.Status != "pending" || pending.HTTPStatus != 202) {
			return fmt.Errorf("unacknowledged handover = %+v, want pending", pending)
		}
		return err
	})
	if after := issueWork(t, database, "ACME-1"); !reflect.DeepEqual(before, after) {
		t.Fatal("unacknowledged handover changed canonical work")
	}
	acknowledgePending(t, database, transition.Operation.ID)
	var committed WorkOperationReceipt
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		committed, err = commitDecision(t.Context(), tx, transition)
		return err
	})
	inTransaction(t, database, func(tx pgx.Tx) error {
		replay, err := commitDecision(t.Context(), tx, transition)
		if err == nil && !reflect.DeepEqual(replay, committed) {
			return fmt.Errorf("replayed receipt differs: %+v != %+v", replay, committed)
		}
		return err
	})
	held, err := lookupOperation(t.Context(), database.Pool, transition.Operation.ID, sourceDaemon.Login, committed.PayloadSHA256)
	if err != nil || !reflect.DeepEqual(held, committed) {
		t.Fatalf("recovered receipt = %+v, error %v, want %+v", held, err, committed)
	}
	if _, err := lookupOperation(t.Context(), database.Pool, transition.Operation.ID, sourceDaemon.Login, strings.Repeat("0", 64)); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("conflicting payload = %v, want operation conflict", err)
	}
	if _, err := lookupOperation(t.Context(), database.Pool, transition.Operation.ID, "bob@example.com", committed.PayloadSHA256); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("other actor = %v, want unauthorized", err)
	}
	view := issueWork(t, database, "ACME-1")
	if view.Bindings[0].ManagerSession != "manager-b" || view.Bindings[0].ManagementRevision != binding.ManagementRevision+1 {
		t.Fatalf("handover binding = %+v", view.Bindings[0])
	}
	if handed := view.Bindings[0]; !sameOptionalID(handed.ContainingWorkflowID, binding.ContainingWorkflowID) || handed.AssignedAllocation != binding.AssignedAllocation {
		t.Fatalf("a handover whose body names no parent change and no allocation change left the work under %s with the allocation %q, want %s and %q as stored",
			workflowName(handed.ContainingWorkflowID), handed.AssignedAllocation, workflowName(binding.ContainingWorkflowID), binding.AssignedAllocation)
	}
	executionFound := false
	for _, current := range view.Reservations {
		if current.Kind != ReservationExecution {
			continue
		}
		executionFound = true
		if reservationInUTC(current) != reservationInUTC(reservation) {
			t.Fatalf("handover changed the running attempt: %+v != %+v", current, reservation)
		}
	}
	if !executionFound {
		t.Fatalf("handover lost the original execution reservation: %+v", reservation)
	}
}

// TestAParentChangeWaitsForTheManagerOfTheWorkflowTheWorkLeaves: a reparent and a detach each
// change the workflow the work leaves, so each needs that workflow's manager's consent beside every
// other consent it needs. Without it the operation stays pending, 202, and changes no binding; with
// it the same operation commits and moves the work. A manager of both the work and the workflow
// it leaves consents once.
func TestAParentChangeWaitsForTheManagerOfTheWorkflowTheWorkLeaves(t *testing.T) {
	t.Parallel()
	// managed binds the composition workflow of issue to issue itself, under manager.
	managed := func(t *testing.T, database *store.Store, issue, manager string) (WorkRecord, WorkBindingRecord) {
		t.Helper()
		workflow := makeComposition(t, database, issue)
		input := bindingFor(workflow, issue)
		input.ManagerSession, input.ManagerClaim = manager, manager+"-claim"
		return workflow, bind(t, database, input)
	}
	// under binds work to the view ACME-2 inside parent, under manager's claim, or under no manager
	// for a zero manager.
	under := func(t *testing.T, database *store.Store, work WorkRecord, parent *string, manager WorkBindingRecord) WorkBindingRecord {
		t.Helper()
		input := bindingFor(work, "ACME-2")
		input.ContainingWorkflowID = parent
		input.ManagerSession, input.ManagerClaim, input.ManagerClaimIssue = manager.ManagerSession, manager.ManagerClaim, manager.ManagerClaimIssue
		return bind(t, database, input)
	}
	for _, row := range []struct {
		name string
		// joins is whether the work moves into ACME-4's workflow, whose manager consents first;
		// otherwise it detaches.
		joins bool
	}{{name: "a reparent", joins: true}, {name: "a detach"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := newDatabase(t)
			work := makeWork(t, database, KindTask, "build")
			left, leftBinding := managed(t, database, "ACME-3", "left-manager")
			workBinding := under(t, database, work, &left.WorkID, WorkBindingRecord{})
			change := &CanonicalParentChange{Kind: ParentDetach, ExpectedContainingWorkflowID: &left.WorkID}
			revisions := map[string]int64{left.WorkID: leftBinding.ManagementRevision}
			if row.joins {
				joined, joinedBinding := managed(t, database, "ACME-4", "joined-manager")
				change = &CanonicalParentChange{Kind: ParentReparent, ExpectedContainingWorkflowID: &left.WorkID, ContainingWorkflowID: &joined.WorkID}
				revisions[joined.WorkID] = joinedBinding.ManagementRevision
			}
			transition := TransitionInput{Operation: operation("parent-change"), WorkID: work.WorkID,
				ExpectedManagementRevision: workBinding.ManagementRevision, ParentChange: change, ExpectedManagementRevisions: revisions}
			leaving := managerConsent(&leftBinding)[0]
			// What the work's view and binding history hold before the operation: neither its
			// preparation nor a re-check without the leaving manager's consent may change them.
			before := issueWork(t, database, "ACME-2")
			beforeFacts := readFactHistory[WorkBindingRecord](t, database, work.WorkID, "canonical_binding")
			var pending WorkOperationReceipt
			inTransaction(t, database, func(tx pgx.Tx) (err error) {
				pending, err = commitDecision(t.Context(), tx, transition)
				return err
			})
			if pending.Status != StatusPending || !slices.Contains(pending.Required, leaving) {
				t.Fatalf("%s = %s requiring %+v; want it pending on the consent of the manager of the workflow the work leaves, %+v",
					row.name, pending.Status, pending.Required, leaving)
			}
			for _, participant := range pending.Required {
				if participant != leaving && !slices.Contains(pending.Acknowledgements, participant) {
					acknowledgeParticipant(t, database, pending, participant)
				}
			}
			inTransaction(t, database, func(tx pgx.Tx) error {
				waiting, err := commitDecision(t.Context(), tx, transition)
				if err == nil && (waiting.Status != StatusPending || waiting.HTTPStatus != 202) {
					return fmt.Errorf("%s with every consent but that of the manager of the workflow the work leaves = %s %d, want pending 202",
						row.name, waiting.Status, waiting.HTTPStatus)
				}
				return err
			})
			after := issueWork(t, database, "ACME-2")
			if facts := readFactHistory[WorkBindingRecord](t, database, work.WorkID, "canonical_binding"); !reflect.DeepEqual(before, after) || len(facts) != len(beforeFacts) {
				t.Fatalf("%s that the manager of the workflow the work leaves has not consented to changed canonical work: before %+v and %d binding facts, after %+v and %d",
					row.name, before, len(beforeFacts), after, len(facts))
			}
			acknowledgeParticipant(t, database, pending, leaving)
			var committed WorkOperationReceipt
			inTransaction(t, database, func(tx pgx.Tx) (err error) {
				committed, err = commitDecision(t.Context(), tx, transition)
				return err
			})
			if moved := issueWork(t, database, "ACME-2").Bindings[0]; committed.Status != StatusCommitted ||
				!sameOptionalID(moved.ContainingWorkflowID, change.ContainingWorkflowID) || moved.ManagementRevision != workBinding.ManagementRevision+1 {
				t.Fatalf("%s that every manager consented to = %s, leaving the work under %s at management revision %d; want it committed, under %s at %d",
					row.name, committed.Status, workflowName(moved.ContainingWorkflowID), moved.ManagementRevision,
					workflowName(change.ContainingWorkflowID), workBinding.ManagementRevision+1)
			}
		})
	}
	t.Run("one manager of the work and of the workflow it leaves", func(t *testing.T) {
		t.Parallel()
		database := newDatabase(t)
		work := makeWork(t, database, KindTask, "build")
		left, leftBinding := managed(t, database, "ACME-3", "left-manager")
		workBinding := under(t, database, work, &left.WorkID, leftBinding)
		transition := TransitionInput{Operation: operation("detach-by-one-manager"), WorkID: work.WorkID,
			ExpectedManagementRevision:  workBinding.ManagementRevision,
			ParentChange:                &CanonicalParentChange{Kind: ParentDetach, ExpectedContainingWorkflowID: &left.WorkID},
			ExpectedManagementRevisions: map[string]int64{left.WorkID: leftBinding.ManagementRevision}}
		var pending WorkOperationReceipt
		inTransaction(t, database, func(tx pgx.Tx) (err error) {
			pending, err = commitDecision(t.Context(), tx, transition)
			return err
		})
		var managers []WorkConsent
		for _, participant := range pending.Required {
			if participant.Kind == ConsentManager {
				managers = append(managers, participant)
			}
		}
		if want := managerConsent(&workBinding); pending.Status != StatusPending || !reflect.DeepEqual(managers, want) {
			t.Fatalf("a detach by the manager of the work and of the workflow it leaves = %s requiring the manager consents %+v; want it pending on that manager's one consent %+v",
				pending.Status, managers, want)
		}
		acknowledgePending(t, database, pending.OperationID)
		var committed WorkOperationReceipt
		inTransaction(t, database, func(tx pgx.Tx) (err error) {
			committed, err = commitDecision(t.Context(), tx, transition)
			return err
		})
		if moved := issueWork(t, database, "ACME-2").Bindings[0]; committed.Status != StatusCommitted || moved.ContainingWorkflowID != nil {
			t.Fatalf("a detach its one manager consented to once = %s, leaving the work under %s; want it committed, under no workflow",
				committed.Status, workflowName(moved.ContainingWorkflowID))
		}
	})
}

// workflowName is the containing workflow id names, or "no workflow" for none.
func workflowName(id *string) string {
	if id == nil {
		return "no workflow"
	}
	return *id
}

func TestWorkOwnershipIsNotAnIssueAnnotation(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	unbound := bindingFor(work, "ACME-2")
	unbound.Actor = Actor{Login: sourceDaemon.Login, Session: "annotated-owner", Claims: []ClaimReference{{Issue: "ACME-1", Reference: "claimed-in-body"}}}
	requireRefusal(t, database, ErrUnauthorized, func(tx pgx.Tx) error {
		_, err := bindWork(t.Context(), tx, unbound, nil)
		return err
	})
	empty := bindingFor(work, "ACME-2")
	empty.ManagerSession, empty.ManagerClaim, empty.ManagerClaimIssue = "", "", ""
	bind(t, database, empty)
	requireRefusal(t, database, ErrUnauthorized, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, TransitionInput{Operation: OperationInput{ID: operation("annotation").ID,
			Actor: unbound.Actor, PreparedState: operation("annotation").PreparedState}, WorkID: work.WorkID,
			ManagerSession: "annotated-owner", ManagerClaim: "claimed-in-body", ManagerClaimIssue: "ACME-1"})
		return err
	})
	if got := issueWork(t, database, "ACME-1"); got.Bindings[0].ManagerSession != "" || len(got.Reservations) != 0 {
		t.Fatalf("annotation obtained canonical authority: %+v", got)
	}
}

func TestWorkReservationRefusesAnUnauthorizedSource(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bind(t, database, bindingFor(work, "ACME-2"))
	for _, actor := range []Actor{
		{Login: sourceDaemon.Login, Session: "other-daemon", Sources: []string{"OTHER-1"}},
		{Login: sourceDaemon.Login, Session: "manager-a", Claims: []ClaimReference{{Issue: "ACME-1", Reference: "wrong-claim"}}},
		{Login: sourceDaemon.Login, Session: "unrelated", Claims: []ClaimReference{{Issue: "ACME-1", Reference: "claim-a"}}},
	} {
		request := ReservationInput{Operation: operation("unauthorized-" + actor.Session), WorkID: work.WorkID,
			Kind: ReservationExecution, Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1"}
		request.Operation.Actor = actor
		requireRefusal(t, database, ErrUnauthorized, func(tx pgx.Tx) error {
			_, err := commitDecision(t.Context(), tx, request)
			return err
		})
	}
	if got := issueWork(t, database, "ACME-1"); len(got.Reservations) != 0 {
		t.Fatalf("unauthorized source left reservations: %+v", got.Reservations)
	}
}

func TestReservationLifecycleUsesExactRevisions(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bind(t, database, bindingFor(work, "ACME-2"))
	request := ReservationInput{Operation: operation("acquire"), WorkID: work.WorkID, Kind: ReservationExecution,
		Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", Allocation: "allocation-a"}
	acquired := reserve(t, database, request)
	request.Operation = operation("competing-acquire")
	request.ExpectedRevision = acquired.Revision
	requireRefusal(t, database, ErrReservationConflict, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, request)
		return err
	})
	// A holder consents to a specific release operation, not to its standing reservation.
	release := request
	release.Action, release.Operation = "release", operation("prepared-release")
	inTransaction(t, database, func(tx pgx.Tx) error {
		pending, err := commitDecision(t.Context(), tx, release)
		if err == nil && pending.Status != "pending" {
			return fmt.Errorf("release = %+v, want pending", pending)
		}
		return err
	})
	acknowledgePending(t, database, release.Operation.ID)
	acknowledged := issueWork(t, database, "ACME-1").Reservations[0]
	if reservationInUTC(acknowledged) != reservationInUTC(acquired) {
		t.Fatalf("operation consent changed the standing reservation: %+v != %+v", acknowledged, acquired)
	}
	request.Action, request.StepRef, request.Operation = "consume", "ACME-1/1/build/1/worker-claim", operation("consume")
	request.ExpectedRevision = 0
	requireRefusal(t, database, ErrRevisionConflict, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, request)
		return err
	})
	request.ExpectedRevision = acknowledged.Revision
	consumed := reserve(t, database, request)
	if consumed.Revision != 2 || consumed.State != StateConsumed || consumed.StepRef != request.StepRef || consumed.HolderClaim != "worker-claim" {
		t.Fatalf("consumed = %+v", consumed)
	}
	request.Action, request.Operation, request.ExpectedRevision = "release", operation("release"), consumed.Revision
	prepareTestConsent(t, database, request)
	released := reserve(t, database, request)
	if released.Revision != 3 || released.State != StateReleased || released.StepRef != consumed.StepRef {
		t.Fatalf("released = %+v", released)
	}
	request.Action, request.Operation, request.ExpectedRevision = "acquire", operation("reacquire"), released.Revision
	reacquired := reserve(t, database, request)
	if reacquired.Revision != 4 || reacquired.ReservationID == released.ReservationID {
		t.Fatalf("reacquired = %+v, want a new reservation at revision 4", reacquired)
	}
}

func TestSelectionFailureRollsBackBindingsAndReservations(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	first := makeWork(t, database, KindTask, "first")
	second := makeWork(t, database, KindTask, "second")
	bind(t, database, bindingFor(second, "ACME-2"))
	composition := makeComposition(t, database, "ACME-3")
	request := SelectionInput{Operation: operation("partial-selection"), CompositionIssue: "ACME-3", CompositionWorkID: composition.WorkID,
		Registrations:    registrationsFor(composition, first, second),
		SelectedVersions: []CanonicalSourceVersion{}, ExpectedManagementRevisions: map[string]int64{first.WorkID: 0, second.WorkID: 0},
		Bindings: []BindWorkInput{bindingFor(first, "ACME-4"), bindingFor(second, "ACME-4")}}
	before := issueWork(t, database, "ACME-1")
	requireRefusal(t, database, ErrBindingConflict, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, request)
		return err
	})
	if after := issueWork(t, database, "ACME-1"); !reflect.DeepEqual(before, after) {
		t.Fatalf("failed selection partially committed: before %+v, after %+v", before, after)
	}
	if view := issueWork(t, database, "ACME-3"); view.Selection != nil {
		t.Fatalf("failed selection committed revision %+v", view.Selection)
	}
}

func TestSelectionCommitsPreparedDispositionAndDefinition(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bindingInput := bindingFor(work, "ACME-2")
	binding := bind(t, database, bindingInput)
	prepared := TransitionInput{Operation: operation("prepare-cancel"), WorkID: work.WorkID,
		ExpectedManagementRevision: binding.ManagementRevision,
		Disposition:                &WorkDispositionRecord{WorkID: work.WorkID, Kind: "cancel", Reason: "No longer required", ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"abc"}]`)}}
	inTransaction(t, database, func(tx pgx.Tx) error {
		receipt, err := commitDecision(t.Context(), tx, prepared)
		if err == nil && receipt.Status != "pending" {
			return fmt.Errorf("prepared status = %q, want pending", receipt.Status)
		}
		return err
	})
	acknowledgePending(t, database, prepared.Operation.ID)
	if view := issueWork(t, database, "ACME-1"); len(view.Dispositions) != 0 || !view.Bindings[0].Active {
		t.Fatalf("preparation activated disposition: %+v", view)
	}
	bindingInput.DefinitionVersion = 2
	composition := makeComposition(t, database, "ACME-3")
	selection := SelectionInput{Operation: operation("cancel-selection"), CompositionIssue: "ACME-3", CompositionWorkID: composition.WorkID,
		Registrations:    registrationsFor(composition, work),
		SelectedVersions: []CanonicalSourceVersion{}, ExpectedManagementRevisions: map[string]int64{work.WorkID: 0},
		Bindings: []BindWorkInput{bindingInput}, Dispositions: []WorkDispositionRecord{*prepared.Disposition}}
	prepareTestConsent(t, database, selection)
	inTransaction(t, database, func(tx pgx.Tx) error {
		if err := tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('ACME-3', 1, 'issue.updated', '{"kind":"session","id":"source-daemon:ACME"}', '{}', false)
			returning id`).Scan(&selection.Operation.SourceEvent); err != nil {
			return err
		}
		_, err := commitDecision(t.Context(), tx, selection)
		return err
	})
	view := issueWork(t, database, "ACME-1")
	if len(view.Bindings) != 0 || len(view.Dispositions) != 1 || view.Dispositions[0].SelectionRevision != 1 || view.Dispositions[0].SelectionIssue != "ACME-3" {
		t.Fatalf("committed disposition = %+v", view)
	}
	var version int
	if err := database.Pool.QueryRow(t.Context(), `select definition_version from canonical_work_bindings where work_id = $1`, work.WorkID).Scan(&version); err != nil || version != 2 {
		t.Fatalf("selected definition version = %d, error %v; want 2", version, err)
	}
	var bindingFacts int
	var active bool
	if err := database.Pool.QueryRow(t.Context(), `select count(*), bool_or((to_id::jsonb->>'active')::boolean)
		from graph_tuples where from_kind = 'canonical_work' and from_id = $1
		and kind = 'canonical_binding' and source_event = $2`, work.WorkID, selection.Operation.SourceEvent).
		Scan(&bindingFacts, &active); err != nil {
		t.Fatal(err)
	}
	if bindingFacts != 1 || active {
		t.Fatalf("selection stated %d binding facts, active %t; want only its final inactive binding", bindingFacts, active)
	}
}

func TestDurableRefusalKeepsTheFirstDecision(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "refused")
	bind(t, database, bindingFor(work, "ACME-2"))
	in, err := Intent(ReservationInput{Operation: operation("refused-reservation"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "acquire", ExpectedRevision: 3, HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1"})
	if err != nil {
		t.Fatal(err)
	}
	var first WorkOperationReceipt
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		first, err = RecordRefusal(t.Context(), tx, in, "reservation",
			409, "WORK_REVISION_CONFLICT", map[string]string{"error": "revision changed"})
		return err
	})
	inTransaction(t, database, func(tx pgx.Tx) error {
		replay, err := RecordRefusal(t.Context(), tx, in, "reservation", 403, "WORK_UNAUTHORIZED", map[string]string{})
		if err == nil && !reflect.DeepEqual(replay, first) {
			return fmt.Errorf("replay replaced the durable refusal: %+v != %+v", replay, first)
		}
		return err
	})
	if first.Status != "refused" || first.HTTPStatus != 409 || first.ErrorCode != "WORK_REVISION_CONFLICT" {
		t.Fatalf("durable refusal = %+v", first)
	}
}

func TestIssueWorkIncludesActualMergeInclusions(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bind(t, database, bindingFor(work, "ACME-2"))
	inclusionID := uuid.NewString()
	if _, err := database.Pool.Exec(t.Context(), `insert into canonical_work_merge_inclusions
		(inclusion_id, work_id, repository, source_heads, pull_request_number, merge_commit)
		values ($1, $2, 'acme/widget', '["source-head"]', 17, 'actual-merge')`, inclusionID, work.WorkID); err != nil {
		t.Fatal(err)
	}
	for _, issue := range []string{"ACME-1", "ACME-2"} {
		view := issueWork(t, database, issue)
		if len(view.MergeInclusions) != 1 || view.MergeInclusions[0].InclusionID != inclusionID ||
			view.MergeInclusions[0].WorkID != work.WorkID || view.MergeInclusions[0].PullRequestNumber != 17 ||
			view.MergeInclusions[0].MergeCommit != "actual-merge" {
			t.Fatalf("%s merge inclusions = %+v", issue, view.MergeInclusions)
		}
	}
}

func TestCanonicalProjectionIndexesRejectAnotherLiveHolder(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bind(t, database, bindingFor(work, "ACME-2"))
	reserve(t, database, ReservationInput{Operation: operation("exclusive"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1"})
	// Exercise the independent database invariant, not the library's earlier check.
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		var inserted bool
		if err := tx.QueryRow(t.Context(), `with inserted as (
			insert into canonical_work_reservations
			(reservation_id, work_id, kind, holder_session, holder_claim, holder_claim_issue, revision, state)
			values ($1, $2, 'execution', 'another-worker', 'another-claim', 'ACME-1', 2, 'consumed')
			on conflict do nothing returning 1)
			select exists (select 1 from inserted)`, uuid.NewString(), work.WorkID).Scan(&inserted); err != nil {
			return err
		}
		if inserted {
			return errors.New("unique reservation index allowed a second live holder")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readFactHistory[T any](t *testing.T, database *store.Store, workID, kind string) []T {
	t.Helper()
	history, err := readRecord[[]T](t.Context(), database.Pool, `select
		coalesce(jsonb_agg(to_id::jsonb order by seq), '[]'::jsonb)
		from graph_tuples where from_kind = 'canonical_work' and from_id = $1 and kind = $2`, workID, kind)
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func reservationInUTC(reservation WorkReservationRecord) WorkReservationRecord {
	reservation.CreatedAt = reservation.CreatedAt.UTC()
	reservation.UpdatedAt = reservation.UpdatedAt.UTC()
	return reservation
}

func TestEverySelectionIsAGraphFactOnItsCompositionWorkflow(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	composition := makeComposition(t, database, "ACME-3")
	vectors := [][]CanonicalSourceVersion{
		{},
		{{Issue: "ACME-1", Version: 2}},
		{},
	}
	var committed []WorkSelectionRecord
	for index, vector := range vectors {
		request := SelectionInput{Operation: operation(fmt.Sprintf("selection-history-%d", index)),
			Registrations:    registrationsFor(composition),
			CompositionIssue: "ACME-3", CompositionWorkID: composition.WorkID,
			ExpectedCompositionRevision: int64(index), SelectedVersions: vector}
		inTransaction(t, database, func(tx pgx.Tx) error {
			if err := tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('ACME-3', $1, 'issue.updated', '{"kind":"session","id":"source-daemon:ACME"}', '{}', false)
				returning id`, index+1).Scan(&request.Operation.SourceEvent); err != nil {
				return err
			}
			receipt, err := commitDecision(t.Context(), tx, request)
			if err != nil {
				return err
			}
			var selection WorkSelectionRecord
			if err := json.Unmarshal(receipt.Receipt, &selection); err != nil {
				return err
			}
			selection.UpdatedAt = selection.UpdatedAt.UTC()
			committed = append(committed, selection)
			return nil
		})
	}
	history := readFactHistory[WorkSelectionRecord](t, database, composition.WorkID, "composition_selection")
	for index := range history {
		history[index].UpdatedAt = history[index].UpdatedAt.UTC()
	}
	if !reflect.DeepEqual(history, committed) {
		t.Fatalf("selection history = %+v, want all committed empty/version-only selections %+v", history, committed)
	}
	for index, selection := range history {
		if selection.CompositionWorkID != composition.WorkID || selection.CompositionIssue != "ACME-3" ||
			selection.CompositionRevision != int64(index+1) {
			t.Fatalf("history entry %d is not on the original composition workflow: %+v", index, selection)
		}
	}
	view := issueWork(t, database, "ACME-3")
	if view.Selection == nil {
		t.Fatal("latest selection projection is absent")
	}
	view.Selection.UpdatedAt = view.Selection.UpdatedAt.UTC()
	if !reflect.DeepEqual(*view.Selection, committed[len(committed)-1]) {
		t.Fatalf("selection projection = %+v, want latest graph fact %+v", *view.Selection, committed[len(committed)-1])
	}
	if len(view.Works) != 1 || view.Works[0].WorkID != composition.WorkID ||
		len(view.Bindings) != 0 || len(view.Reservations) != 0 {
		t.Fatalf("empty/version-only selections invented work or activation: %+v", view)
	}
	var workflows, tasks, runs int
	if err := database.Pool.QueryRow(t.Context(), `select
		count(*) filter (where kind = 'workflow'), count(*) filter (where kind = 'task'),
		(select count(*) from workflow_nodes) from canonical_works`).Scan(&workflows, &tasks, &runs); err != nil {
		t.Fatal(err)
	}
	if workflows != 1 || tasks != 0 || runs != 0 {
		t.Fatalf("selection created %d workflows, %d tasks and %d workflow records; want the one existing workflow only",
			workflows, tasks, runs)
	}
	task := makeWork(t, database, KindTask, "not-a-composition")
	bind(t, database, bindingFor(task, "ACME-3"))
	requireRefusal(t, database, ErrInvalidInput, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, SelectionInput{Operation: operation("task-as-composition"),
			Registrations:    registrationsFor(task),
			CompositionIssue: "ACME-3", CompositionWorkID: task.WorkID,
			ExpectedCompositionRevision: 3, SelectedVersions: []CanonicalSourceVersion{}})
		return err
	})
}

func TestDefinitionSelectionFencesStaleContendersAcrossCompositions(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bindingInput := bindingFor(work, "ACME-2")
	binding := bind(t, database, bindingInput)
	running := reserve(t, database, ReservationInput{Operation: operation("definition-worker-acquire"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", Allocation: "allocation-a"})
	running = reserve(t, database, ReservationInput{Operation: operation("definition-worker-consume"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "consume", ExpectedRevision: running.Revision,
		HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", StepRef: "ACME-1/1/build/1/worker-claim"})
	compositions := []WorkRecord{makeComposition(t, database, "ACME-3"), makeComposition(t, database, "ACME-4")}
	requests := make([]SelectionInput, len(compositions))
	for index, composition := range compositions {
		definition := bindingInput
		definition.DefinitionVersion = index + 2
		requests[index] = SelectionInput{Operation: operation(fmt.Sprintf("definition-contender-%d", index)),
			Registrations:    registrationsFor(composition, work),
			CompositionIssue: composition.OriginIssue, CompositionWorkID: composition.WorkID,
			SelectedVersions:            []CanonicalSourceVersion{{Issue: "ACME-1", Version: definition.DefinitionVersion}},
			ExpectedManagementRevisions: map[string]int64{work.WorkID: binding.ManagementRevision},
			Bindings:                    []BindWorkInput{definition}}
	}
	type result struct {
		index int
		err   error
	}
	// Both contenders queue behind the work's row, which the test holds, so each runs its definition
	// fence before either commits.
	hold := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the work's canonical_works row"},
		`select 1 from canonical_works where work_id = $1::uuid for update`, work.WorkID)
	results := make(chan result, len(requests))
	ctx := t.Context()
	for index, request := range requests {
		go func() {
			results <- result{index: index, err: pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := commitDecision(ctx, tx, request)
				return err
			})}
		}()
	}
	storetest.WaitForLockWaiters(t, hold.Tx, len(requests))
	hold.Release()
	winner, conflicts := -1, 0
	for range requests {
		result := <-results
		switch {
		case result.err == nil:
			if winner != -1 {
				t.Fatal("two compositions replaced the same prepared binding revision")
			}
			winner = result.index
		case errors.Is(result.err, ErrRevisionConflict):
			conflicts++
		default:
			t.Fatal(result.err)
		}
	}
	if winner == -1 || conflicts != 1 {
		t.Fatalf("definition race winner = %d, conflicts = %d; want one winner and one conflict", winner, conflicts)
	}
	view := issueWork(t, database, "ACME-1")
	if len(view.Bindings) != 1 || view.Bindings[0].DefinitionVersion != winner+2 ||
		view.Bindings[0].ManagementRevision != binding.ManagementRevision+1 {
		t.Fatalf("definition fence did not advance exactly once: %+v", view.Bindings)
	}
	if len(view.Reservations) != 1 || reservationInUTC(view.Reservations[0]) != reservationInUTC(running) {
		t.Fatalf("definition selection changed the running reservation: %+v, want %+v", view.Reservations, running)
	}
	selected := issueWork(t, database, requests[winner].CompositionIssue).Selection
	if selected == nil || selected.CompositionWorkID != requests[winner].CompositionWorkID || selected.CompositionRevision != 1 {
		t.Fatalf("winning definition selection = %+v, want its composition's first revision", selected)
	}
	loser := requests[1-winner]
	if projection := issueWork(t, database, loser.CompositionIssue).Selection; projection != nil {
		t.Fatalf("stale contender committed a selection: %+v", projection)
	}
	if _, err := GetOperation(t.Context(), database.Pool, loser.Operation.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale contender receipt = %v, want no committed receipt", err)
	}
	requireRefusal(t, database, ErrRevisionConflict, func(tx pgx.Tx) error {
		_, err := commitDecision(t.Context(), tx, TransitionInput{Operation: operation("stale-definition-preparation"),
			WorkID: work.WorkID, ExpectedManagementRevision: binding.ManagementRevision,
			ManagerSession: "manager-b", ManagerClaim: "claim-b", ManagerClaimIssue: "ACME-4"})
		return err
	})
}

func TestTransferHistoryKeepsCompositionQualifiedRevisions(t *testing.T) {
	t.Parallel()
	database := newDatabase(t)
	work := makeWork(t, database, KindTask, "build")
	bind(t, database, bindingFor(work, "ACME-2"))
	compositions := []WorkRecord{makeComposition(t, database, "ACME-3"), makeComposition(t, database, "ACME-4")}
	managers := []string{"manager-b", "manager-c"}
	claims := []string{"claim-b", "claim-c"}
	for index, composition := range compositions {
		destination := bindingFor(composition, composition.OriginIssue)
		destination.ManagerSession, destination.ManagerClaim = managers[index], claims[index]
		destination.AssignedAllocation = fmt.Sprintf("allocation-%d", index+2)
		bind(t, database, destination)
	}
	running := reserve(t, database, ReservationInput{Operation: operation("transfer-worker-acquire"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "acquire", HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", Allocation: "allocation-a"})
	running = reserve(t, database, ReservationInput{Operation: operation("transfer-worker-consume"), WorkID: work.WorkID,
		Kind: ReservationExecution, Action: "consume", ExpectedRevision: running.Revision,
		HolderSession: "worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1", StepRef: "ACME-1/1/build/1/worker-claim"})
	// Each transfer gathers fresh consent; the previous transfer supplies none. From the second
	// transfer on, the work leaves the destination of the transfer before, so each request names that
	// workflow's expected management revision too.
	var receipts []WorkOperationReceipt
	for index, composition := range compositions {
		destinationID := composition.WorkID
		disposition := WorkDispositionRecord{WorkID: work.WorkID, Kind: "transfer", Reason: "Continue under the destination workflow",
			DestinationWorkID: &destinationID}
		prepared := map[string]int64{destinationID: 0}
		selected := map[string]int64{work.WorkID: int64(index), destinationID: 0}
		if index > 0 {
			prepared[compositions[index-1].WorkID], selected[compositions[index-1].WorkID] = 0, 0
		}
		preparation := operation(fmt.Sprintf("prepare-transfer-%d", index))
		inTransaction(t, database, func(tx pgx.Tx) error {
			receipt, err := commitDecision(t.Context(), tx, TransitionInput{Operation: preparation,
				WorkID: work.WorkID, ExpectedManagementRevision: int64(index), Disposition: &disposition,
				ExpectedManagementRevisions: prepared})
			if err == nil && receipt.Status != "pending" {
				return fmt.Errorf("transfer preparation = %s, want pending", receipt.Status)
			}
			return err
		})
		commit := operation(fmt.Sprintf("commit-transfer-%d", index))
		acknowledgePending(t, database, preparation.ID)
		selection := SelectionInput{Operation: commit, CompositionIssue: composition.OriginIssue, CompositionWorkID: composition.WorkID,
			Registrations:    registrationsFor(composition, work),
			SelectedVersions: []CanonicalSourceVersion{}, ExpectedManagementRevisions: selected,
			Dispositions: []WorkDispositionRecord{disposition}}
		prepareTestConsent(t, database, selection)
		inTransaction(t, database, func(tx pgx.Tx) error {
			receipt, err := commitDecision(t.Context(), tx, selection)
			if err == nil {
				receipts = append(receipts, receipt)
			}
			return err
		})
	}
	// The second transfer's selection takes the work out of the first destination, whose manager,
	// manager-b, is the work's own manager after the first transfer: manager-b consents once.
	var asked []WorkConsent
	for _, participant := range receipts[1].Required {
		if participant.Kind == ConsentManager && participant.Session == "manager-b" {
			asked = append(asked, participant)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("the second transfer's selection asked manager-b, the manager of the work and of the workflow it leaves, for %d consents %+v, want one",
			len(asked), asked)
	}
	view := issueWork(t, database, "ACME-1")
	history := readFactHistory[WorkDispositionRecord](t, database, work.WorkID, "canonical_disposition")
	if len(view.Dispositions) != 2 || len(history) != 2 {
		t.Fatalf("transfers retained %d projection rows and %d graph decisions, want both transfers",
			len(view.Dispositions), len(history))
	}
	for index, composition := range compositions {
		for _, disposition := range []WorkDispositionRecord{view.Dispositions[index], history[index]} {
			if disposition.WorkID != work.WorkID || disposition.SelectionIssue != composition.OriginIssue ||
				disposition.SelectionRevision != 1 || disposition.Kind != "transfer" ||
				disposition.DestinationWorkID == nil || *disposition.DestinationWorkID != composition.WorkID ||
				disposition.CommittedAt.IsZero() {
				t.Fatalf("transfer %d lost its composition-qualified decision: %+v", index, disposition)
			}
		}
		projection := issueWork(t, database, composition.OriginIssue).Selection
		if projection == nil || projection.CompositionWorkID != composition.WorkID || projection.CompositionRevision != 1 {
			t.Fatalf("%s selection = %+v, want its own revision 1", composition.OriginIssue, projection)
		}
		recovered, err := GetOperation(t.Context(), database.Pool, receipts[index].OperationID)
		if err != nil || !reflect.DeepEqual(recovered, receipts[index]) {
			t.Fatalf("transfer %d durable receipt changed: %+v, error %v", index, recovered, err)
		}
	}
	if len(view.Bindings) != 1 || view.Bindings[0].ManagerSession != "manager-c" ||
		view.Bindings[0].ManagementRevision != 2 || view.Bindings[0].ContainingWorkflowID == nil ||
		*view.Bindings[0].ContainingWorkflowID != compositions[1].WorkID {
		t.Fatalf("latest transfer binding = %+v", view.Bindings)
	}
	var execution *WorkReservationRecord
	for index := range view.Reservations {
		if view.Reservations[index].Kind == ReservationExecution {
			execution = &view.Reservations[index]
		}
	}
	if execution == nil || reservationInUTC(*execution) != reservationInUTC(running) {
		t.Fatalf("transfers changed the running execution reservation: %+v, want %+v", execution, running)
	}
}

func acknowledgePending(t *testing.T, database *store.Store, id string) {
	t.Helper()
	pending, err := GetOperation(t.Context(), database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, participant := range pending.Required {
		if !slices.Contains(pending.Acknowledgements, participant) {
			acknowledgeParticipant(t, database, pending, participant)
		}
	}
}

// acknowledgeParticipant gives pending participant's consent, as participant's own session with
// the authority it consents by: the source daemon's sources, or the claim it names.
func acknowledgeParticipant(t *testing.T, database *store.Store, pending WorkOperationReceipt, participant WorkConsent) {
	t.Helper()
	actor := Actor{Login: sourceDaemon.Login, Session: participant.Session}
	if participant.Kind == "source" {
		actor.Sources = sourceDaemon.Sources
	} else {
		actor.Claims = []ClaimReference{{Issue: participant.ClaimIssue, Reference: participant.Claim}}
	}
	inTransaction(t, database, func(tx pgx.Tx) error {
		_, err := AcknowledgeOperation(t.Context(), tx, AcknowledgementInput{OperationID: pending.OperationID,
			Digest: pending.PayloadSHA256, WorkID: participant.WorkID, Kind: participant.Kind, Claim: participant.Claim, ClaimIssue: participant.ClaimIssue, Actor: actor})
		return err
	})
}

func prepareTestConsent(t *testing.T, database *store.Store, input Decision) {
	t.Helper()
	var pending WorkOperationReceipt
	inTransaction(t, database, func(tx pgx.Tx) (err error) {
		pending, err = commitDecision(t.Context(), tx, input)
		if err == nil && pending.Status != "pending" {
			return fmt.Errorf("preparation = %+v, want pending", pending)
		}
		return err
	})
	acknowledgePending(t, database, pending.OperationID)
}

// TestASelectionEntryFilterReencodesOnlyTheMembersThatLoseAnEntry: a committed selection the
// filter leaves whole is answered as stored, byte for byte. One that loses an agreed check of its
// intent's decision, and an agreed check and a disposition of its receipt, is re-encoded only in
// those members: the intent's kind, each other member of its decision and of its receipt, and each
// entry kept keep their stored bytes, compacted as every answer is.
func TestASelectionEntryFilterReencodesOnlyTheMembersThatLoseAnEntry(t *testing.T) {
	t.Parallel()
	kept, hidden := `{"issue": "ACME-1", "check": "build", "version": 1}`, `{"issue": "OTHER-1", "check": "build", "version": 1}`
	stored := WorkOperationReceipt{OperationID: "filtered-selection", OperationKind: OperationSelection, Status: StatusCommitted,
		Intent: json.RawMessage(`{"kind": "selection", "decision": {"composition_issue": "ACME-3", "operation": {"prepared_state": {"z": 2, "a": 1}}, ` +
			`"agreed_verification": [` + kept + `, ` + hidden + `]}}`),
		Receipt: json.RawMessage(`{"composition_issue": "ACME-3", "composition_revision": 2, "agreed_verification": [` + hidden + `, ` + kept + `], ` +
			`"dispositions": [{"work_id": "shown-work", "reason": "Kept"}, {"work_id": "hidden-work", "reason": "Left out"}]}`)}
	filter := func(hides bool) SelectionEntryFilter {
		return SelectionEntryFilter{
			Check: func(check CanonicalAgreedCheck) (bool, error) { return !hides || check.Issue != "OTHER-1", nil },
			Disposition: func(disposition WorkDispositionRecord) (bool, error) {
				return !hides || disposition.WorkID != "hidden-work", nil
			},
		}
	}
	whole, err := filter(false).Operation(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(whole.Intent, stored.Intent) || !bytes.Equal(whole.Receipt, stored.Receipt) {
		t.Fatalf("an operation that loses no entry was re-encoded:\nintent %s\nreceipt %s\nwant\nintent %s\nreceipt %s", whole.Intent, whole.Receipt, stored.Intent, stored.Receipt)
	}
	filtered, err := filter(true).Operation(stored)
	if err != nil {
		t.Fatal(err)
	}
	// members is object's members by name, each compacted.
	members := func(object string) map[string]string {
		t.Helper()
		var held map[string]json.RawMessage
		if err := json.Unmarshal([]byte(object), &held); err != nil {
			t.Fatal(err)
		}
		compacted := make(map[string]string, len(held))
		for name, value := range held {
			var buffer bytes.Buffer
			if err := json.Compact(&buffer, value); err != nil {
				t.Fatal(err)
			}
			compacted[name] = buffer.String()
		}
		return compacted
	}
	compact := func(value string) string {
		t.Helper()
		var buffer bytes.Buffer
		if err := json.Compact(&buffer, []byte(value)); err != nil {
			t.Fatal(err)
		}
		return buffer.String()
	}
	storedIntent, filteredIntent := members(string(stored.Intent)), members(string(filtered.Intent))
	wantDecision := members(storedIntent["decision"])
	wantDecision["agreed_verification"] = compact(`[` + kept + `]`)
	if filteredIntent["kind"] != storedIntent["kind"] || len(filteredIntent) != len(storedIntent) ||
		!reflect.DeepEqual(members(filteredIntent["decision"]), wantDecision) {
		t.Fatalf("the filtered intent is %s, want %s with its decision's agreed checks %s alone", filtered.Intent, stored.Intent, kept)
	}
	wantReceipt := members(string(stored.Receipt))
	wantReceipt["agreed_verification"] = compact(`[` + kept + `]`)
	wantReceipt["dispositions"] = compact(`[{"work_id": "shown-work", "reason": "Kept"}]`)
	if got := members(string(filtered.Receipt)); !reflect.DeepEqual(got, wantReceipt) {
		t.Fatalf("the filtered receipt's members are %q, want %q", got, wantReceipt)
	}
}
