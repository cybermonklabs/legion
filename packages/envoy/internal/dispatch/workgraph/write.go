package workgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ensureWork finds an immutable origin or creates it with its graph node and facts.
// Repeating an origin keeps its first id and definition provenance. A selection's commit
// calls it for each registered original, after every consent.
func ensureWork(ctx context.Context, tx pgx.Tx, in EnsureWorkInput) (WorkRecord, error) {
	if err := CheckOrigin(in); err != nil {
		return WorkRecord{}, err
	}
	if err := checkActor(in.Actor); err != nil {
		return WorkRecord{}, err
	}
	if !slices.Contains(in.Actor.Sources, in.OriginIssue) {
		return WorkRecord{}, ErrUnauthorized
	}
	if in.WorkID == "" {
		in.WorkID = OriginID(in)
	}
	if err := CheckID(in.WorkID); err != nil {
		return WorkRecord{}, err
	}
	var sourceExists bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1 and project_key = $2)`,
		in.OriginIssue, in.OriginProject).Scan(&sourceExists); err != nil {
		return WorkRecord{}, fmt.Errorf("read canonical work source: %w", err)
	}
	if !sourceExists {
		return WorkRecord{}, ErrNotFound
	}
	var encoded []byte
	err := tx.QueryRow(ctx, `insert into canonical_works
		(work_id, kind, origin_project, origin_issue, origin_block, origin_generation, definition_document, definition_version)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		on conflict (kind, origin_project, origin_issue, origin_block, origin_generation) do nothing
		returning to_jsonb(canonical_works)`, in.WorkID, in.Kind, in.OriginProject, in.OriginIssue,
		in.OriginBlock, in.OriginGeneration, in.DefinitionDocument, in.DefinitionVersion).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return readRecord[WorkRecord](ctx, tx, `select to_jsonb(w) from canonical_works w
			where kind = $1 and origin_project = $2 and origin_issue = $3 and origin_block = $4 and origin_generation = $5`,
			in.Kind, in.OriginProject, in.OriginIssue, in.OriginBlock, in.OriginGeneration)
	}
	if err != nil {
		return WorkRecord{}, fmt.Errorf("create canonical work: %w", err)
	}
	var work WorkRecord
	if err := json.Unmarshal(encoded, &work); err != nil {
		return WorkRecord{}, fmt.Errorf("decode canonical work: %w", err)
	}
	node := graphstore.Node{
		Kind: KindNode, ID: work.WorkID, Supertag: KindNode, Project: work.OriginProject,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
		MadeAt: work.CreatedAt, SourceEvent: in.SourceEvent,
		Attributes: graphstore.CanonicalWorkAttributes{
			WorkKind: work.Kind, OriginIssue: work.OriginIssue, OriginBlock: work.OriginBlock,
			OriginGeneration: work.OriginGeneration, DefinitionDocument: work.DefinitionDocument,
			DefinitionVersion: work.DefinitionVersion,
		},
	}
	node.MadeBy.Kind, node.MadeBy.ID = "session", in.Actor.Session
	tuples, err := graphstore.AttributeTuples(node)
	if err != nil {
		return WorkRecord{}, err
	}
	if err := writeCanonicalGraph(ctx, tx, []graphstore.Node{node}, tuples); err != nil {
		return WorkRecord{}, fmt.Errorf("write canonical work graph node: %w", err)
	}
	return work, nil
}

// bindWork makes one active contextual binding, its fact held in facts or written at once
// where facts is nil. It never rewrites a held binding; changing management or parentage
// requires a transition's revision check.
func bindWork(ctx context.Context, tx pgx.Tx, in BindWorkInput, facts *factBatch) (WorkBindingRecord, error) {
	if err := validateBinding(in); err != nil {
		return WorkBindingRecord{}, err
	}
	ids := []string{in.WorkID}
	if in.ContainingWorkflowID != nil {
		ids = append(ids, *in.ContainingWorkflowID)
	}
	works, err := lockWorks(ctx, tx, ids, nil)
	if err != nil {
		return WorkBindingRecord{}, err
	}
	if err := checkParent(in.WorkID, in.ContainingWorkflowID, works); err != nil {
		return WorkBindingRecord{}, err
	}
	if err := lockKeys(ctx, tx, "view", []string{in.ViewIssue}); err != nil {
		return WorkBindingRecord{}, err
	}
	if err := authorizeView(in.Actor, in.ViewIssue); err != nil {
		return WorkBindingRecord{}, err
	}
	held, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return WorkBindingRecord{}, err
	}
	if err := authorizeSource(in.Actor, works[in.WorkID], held); err != nil {
		return WorkBindingRecord{}, err
	}
	if err := checkBindingAvailable(ctx, tx, in); err != nil {
		return WorkBindingRecord{}, err
	}
	if held != nil {
		return *held, nil
	}
	if in.BindingID == "" {
		in.BindingID = uuid.NewString()
	}
	binding, err := readRecord[WorkBindingRecord](ctx, tx, `insert into canonical_work_bindings
		(binding_id, work_id, view_issue, containing_workflow_id, definition_document, definition_version,
		 source_writer, manager_session, manager_claim, manager_claim_issue, assigned_allocation)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) on conflict do nothing
		returning to_jsonb(canonical_work_bindings)`, in.BindingID, in.WorkID, in.ViewIssue,
		in.ContainingWorkflowID, in.DefinitionDocument, in.DefinitionVersion, in.SourceWriter,
		in.ManagerSession, in.ManagerClaim, in.ManagerClaimIssue, in.AssignedAllocation)
	if errors.Is(err, ErrNotFound) {
		return WorkBindingRecord{}, ErrBindingConflict
	}
	if err != nil {
		return WorkBindingRecord{}, err
	}
	if err := writeFact(ctx, tx, in.WorkID, "canonical_binding", binding, in.Actor, in.SourceEvent, facts); err != nil {
		return WorkBindingRecord{}, err
	}
	return binding, nil
}

func validateBinding(in BindWorkInput) error {
	if err := CheckID(in.WorkID); err != nil {
		return err
	}
	if in.BindingID != "" {
		if err := CheckID(in.BindingID); err != nil {
			return err
		}
	}
	if in.ViewIssue == "" || in.DefinitionVersion < 0 || (in.ManagerSession == "") != (in.ManagerClaim == "") ||
		(in.ManagerSession == "") != (in.ManagerClaimIssue == "") {
		return invalid("binding requires a view, a nonnegative version and a complete manager session, claim issue and opaque claim reference, or no manager")
	}
	if in.ContainingWorkflowID != nil {
		return CheckID(*in.ContainingWorkflowID)
	}
	return nil
}

// checkBindingAvailable is also backed by both partial unique indexes. A lock on
// the view serializes two different works competing for the same view.
func checkBindingAvailable(ctx context.Context, q store.Queryer, in BindWorkInput) error {
	rows, err := q.Query(ctx, `select to_jsonb(b) from canonical_work_bindings b
		where active and (work_id = $1 or view_issue = $2) order by binding_id`, in.WorkID, in.ViewIssue)
	if err != nil {
		return fmt.Errorf("check canonical binding uniqueness: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		var held WorkBindingRecord
		if err := json.Unmarshal(data, &held); err != nil {
			return err
		}
		if held.WorkID != in.WorkID || !sameBindingControl(held, in) ||
			held.DefinitionDocument != in.DefinitionDocument || held.DefinitionVersion != in.DefinitionVersion {
			return ErrBindingConflict
		}
	}
	return rows.Err()
}

// sameBindingControl is whether held already names in's view, parent, progress writer, manager
// and allocation: the fields of a binding only a prepared transition changes.
func sameBindingControl(held WorkBindingRecord, in BindWorkInput) bool {
	return held.ViewIssue == in.ViewIssue && sameOptionalID(held.ContainingWorkflowID, in.ContainingWorkflowID) &&
		held.SourceWriter == in.SourceWriter && held.ManagerSession == in.ManagerSession &&
		held.ManagerClaim == in.ManagerClaim && held.ManagerClaimIssue == in.ManagerClaimIssue && held.AssignedAllocation == in.AssignedAllocation
}

func activeBinding(ctx context.Context, q store.Queryer, workID string) (*WorkBindingRecord, error) {
	binding, err := readRecord[WorkBindingRecord](ctx, q, `select to_jsonb(b) from canonical_work_bindings b where work_id = $1 and active`, workID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &binding, nil
}

func checkActor(actor Actor) error {
	if actor.Login == "" || actor.Session == "" {
		return ErrUnauthorized
	}
	return nil
}

func authorizeSource(actor Actor, work WorkRecord, binding *WorkBindingRecord) error {
	if err := checkActor(actor); err != nil {
		return err
	}
	if slices.Contains(actor.Sources, work.OriginIssue) {
		return nil
	}
	if binding == nil || binding.ManagerSession != actor.Session || binding.ManagerClaim == "" || binding.ManagerClaimIssue == "" ||
		!slices.Contains(actor.Claims, ClaimReference{Issue: binding.ManagerClaimIssue, Reference: binding.ManagerClaim}) {
		return ErrUnauthorized
	}
	return nil
}

// authorizeView refuses a binding of the view issue unless actor is the recorded source writer of
// that issue itself (Actor.Views): a view takes that issue's one view slot. Actor.Sources grants
// no view. A selection checks each binding's view before it collects any consent, and bindWork
// and commitBinding check it again under the selection's locks.
func authorizeView(actor Actor, view string) error {
	if !slices.Contains(actor.Views, view) {
		return ErrUnauthorized
	}
	return nil
}

func checkRevision(expected, current int64) error {
	if expected != current {
		return fmt.Errorf("%w: expected %d, current %d", ErrRevisionConflict, expected, current)
	}
	return nil
}

// CheckOrigin checks the immutable coordinates and definition provenance of an original.
func CheckOrigin(in EnsureWorkInput) error {
	if !slices.Contains(WorkKinds, in.Kind) || in.OriginProject == "" ||
		!strings.HasPrefix(in.OriginIssue, in.OriginProject+"-") || in.OriginGeneration < 0 ||
		in.DefinitionVersion < 0 || (in.Kind == KindTask && in.OriginBlock == "") {
		return invalid("work requires a kind, source project/issue and nonnegative generation/version; a task also requires its original block")
	}
	if in.Kind == KindWorkflow && in.OriginBlock != "" {
		return invalid("a workflow names no original block")
	}
	return nil
}

// OriginID derives an original's identity from its coordinates, never its view,
// parent, manager or selected definition.
func OriginID(in EnsureWorkInput) string {
	encoded, _ := json.Marshal(struct {
		Kind       string
		Issue      string
		Block      string
		Generation int64
	}{in.Kind, in.OriginIssue, in.OriginBlock, in.OriginGeneration})
	return uuid.NewSHA1(uuid.NameSpaceURL, append([]byte("canonical-work/"), encoded...)).String()
}

// CheckID requires the nonzero, canonical spelling used by canonical work records.
func CheckID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil || parsed.String() != id {
		return invalid("work coordinates require a nonzero, canonical UUID")
	}
	return nil
}

func invalid(message string) error { return fmt.Errorf("%w: %s", ErrInvalidInput, message) }

func sameOptionalID(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// lockWorks serializes originals in UUID order, including absent originals named
// by validated registrations. Their coordinates are not written before consent.
// It sorts a copy of ids, so a caller's list keeps its order and its repeats.
func lockWorks(ctx context.Context, tx pgx.Tx, ids []string, registrations []WorkRegistration) (map[string]WorkRecord, error) {
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	for _, id := range ids {
		if err := CheckID(id); err != nil {
			return nil, err
		}
	}
	if len(registrations) != 0 {
		if err := lockKeys(ctx, tx, "work", ids); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `select to_jsonb(w) from canonical_works w
		where work_id = any($1::uuid[]) order by work_id for update`, ids)
	if err != nil {
		return nil, fmt.Errorf("lock canonical works: %w", err)
	}
	defer rows.Close()
	works := make(map[string]WorkRecord, len(ids))
	for rows.Next() {
		var encoded []byte
		var work WorkRecord
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(encoded, &work); err != nil {
			return nil, err
		}
		works[work.WorkID] = work
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, registration := range registrations {
		if _, exists := works[registration.WorkID]; exists {
			continue
		}
		if _, requested := slices.BinarySearch(ids, registration.WorkID); requested {
			works[registration.WorkID] = registration.Work()
		}
	}
	if len(works) != len(ids) {
		return nil, ErrNotFound
	}
	return works, nil
}

// lockKeys also serializes an absent composition, view or operation: SELECT FOR
// UPDATE alone cannot lock a row that has not been created yet. It locks a sorted copy
// of keys, so a caller's list keeps its order and its repeats.
func lockKeys(ctx context.Context, tx pgx.Tx, namespace string, keys []string) error {
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, "canonical-work/"+namespace+"/"+key); err != nil {
			return fmt.Errorf("lock canonical %s: %w", namespace, err)
		}
	}
	return nil
}

func checkParent(workID string, parent *string, works map[string]WorkRecord) error {
	if parent != nil && (*parent == workID || works[*parent].Kind != KindWorkflow) {
		return invalid("a containing work must be another canonical workflow")
	}
	return nil
}

type factKey struct{ workID, kind string }

type workFact struct {
	key         factKey
	value       any
	actor       Actor
	sourceEvent int64
}

// factBatch keeps the final projection of each fact in a selection. A selection
// may bind, reserve and dispose the same work, but one event states one final value
// of each kind rather than several competing values at the same source event.
type factBatch struct {
	facts     []workFact
	positions map[factKey]int
}

func writeFact(ctx context.Context, tx pgx.Tx, workID, kind string, value any, actor Actor, sourceEvent int64, batch *factBatch) error {
	fact := workFact{key: factKey{workID, kind}, value: value, actor: actor, sourceEvent: sourceEvent}
	if batch != nil {
		if index, held := batch.positions[fact.key]; held {
			batch.facts[index] = fact
		} else {
			if batch.positions == nil {
				batch.positions = make(map[factKey]int)
			}
			batch.positions[fact.key] = len(batch.facts)
			batch.facts = append(batch.facts, fact)
		}
		return nil
	}
	tuple, err := fact.tuple()
	if err != nil {
		return err
	}
	return writeCanonicalGraph(ctx, tx, nil, []graphstore.Tuple{tuple})
}

func (fact workFact) tuple() (graphstore.Tuple, error) {
	data, err := json.Marshal(fact.value)
	if err != nil {
		return graphstore.Tuple{}, fmt.Errorf("encode canonical %s: %w", fact.key.kind, err)
	}
	tuple := graphstore.Tuple{
		FromKind: KindNode, FromID: fact.key.workID, Kind: fact.key.kind, ToKind: graphstore.KindValue,
		ToID: string(data), At: time.Now().UTC(), SourceEvent: fact.sourceEvent, Asserted: true,
	}
	tuple.Who.Kind, tuple.Who.ID = "session", fact.actor.Session
	return tuple, nil
}

func flushFacts(ctx context.Context, tx pgx.Tx, batch factBatch) error {
	if len(batch.facts) == 0 {
		return nil
	}
	tuples := make([]graphstore.Tuple, 0, len(batch.facts))
	for _, fact := range batch.facts {
		tuple, err := fact.tuple()
		if err != nil {
			return err
		}
		tuples = append(tuples, tuple)
	}
	return writeCanonicalGraph(ctx, tx, nil, tuples)
}

// writeCanonicalGraph is the one graph writer callsite for canonical projections.
// Its node/tuple ordering is graphstore.Write's, after the caller's owner and work locks.
func writeCanonicalGraph(ctx context.Context, tx pgx.Tx, nodes []graphstore.Node, tuples []graphstore.Tuple) error {
	return graphstore.Write(ctx, tx, nodes, tuples)
}

// commitBinding lets selection replace definition provenance, but not manager,
// parent, view or progress writer. Those changes require a prepared transition.
// The selection checks each view's authority before it collects consent, and each path checks it
// again under the selection's locks: bindWork for a new binding, and this function for a held one.
func commitBinding(ctx context.Context, tx pgx.Tx, in BindWorkInput, expected int64, works map[string]WorkRecord, facts *factBatch) error {
	held, err := activeBinding(ctx, tx, in.WorkID)
	if err != nil {
		return err
	}
	if held == nil {
		if err := checkRevision(expected, 0); err != nil {
			return err
		}
		_, err := bindWork(ctx, tx, in, facts)
		return err
	}
	if err := authorizeSource(in.Actor, works[in.WorkID], held); err != nil {
		return err
	}
	if err := authorizeView(in.Actor, in.ViewIssue); err != nil {
		return err
	}
	if err := checkRevision(expected, held.ManagementRevision); err != nil {
		return err
	}
	if !sameBindingControl(*held, in) {
		return ErrBindingConflict
	}
	if held.DefinitionDocument == in.DefinitionDocument && held.DefinitionVersion == in.DefinitionVersion {
		return nil
	}
	updated, err := readRecord[WorkBindingRecord](ctx, tx, `update canonical_work_bindings set
		definition_document = $2, definition_version = $3,
		management_revision = management_revision + 1, updated_at = now()
		where binding_id = $1 returning to_jsonb(canonical_work_bindings)`,
		held.BindingID, in.DefinitionDocument, in.DefinitionVersion)
	if err != nil {
		return err
	}
	return writeFact(ctx, tx, in.WorkID, "canonical_binding", updated, in.Actor, in.SourceEvent, facts)
}

func checkOperationID(id string) error {
	if strings.TrimSpace(id) == "" || !graphstore.AddressFits(id) || strings.ContainsRune(id, 0) {
		return invalid("operation_id must be nonblank, contain no NUL and fit the graph address bound")
	}
	return nil
}
