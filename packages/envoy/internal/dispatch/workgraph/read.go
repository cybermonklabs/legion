package workgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadWork reads an original by its canonical identity. Invalid identities, like
// absent rows, answer ErrNotFound without a query.
func ReadWork(ctx context.Context, q store.Queryer, id string) (WorkRecord, error) {
	if CheckID(id) != nil {
		return WorkRecord{}, ErrNotFound
	}
	return readRecord[WorkRecord](ctx, q, `select to_jsonb(w) from canonical_works w where work_id = $1::uuid`, id)
}

// ReadDependency reads an original, its active binding and its live reservations
// in one statement. The caller resolves its recorded progress writer separately.
func ReadDependency(ctx context.Context, q store.Queryer, id string) (Dependency, error) {
	if CheckID(id) != nil {
		return Dependency{}, ErrNotFound
	}
	return readRecord[Dependency](ctx, q, `select jsonb_build_object('work', to_jsonb(w),
		'binding', (select to_jsonb(b) from canonical_work_bindings b where b.work_id = w.work_id and b.active),
		'reservations', coalesce((select jsonb_agg(to_jsonb(r) order by r.kind, r.revision) from canonical_work_reservations r
			where r.work_id = w.work_id and r.state in ('active','consumed')), '[]'::jsonb))
		from canonical_works w where w.work_id = $1::uuid`, id)
}

// ResolveOrigin keeps an existing original's identity, including identities
// supplied explicitly at registration, or derives the identity of an absent one.
func ResolveOrigin(ctx context.Context, q store.Queryer, in EnsureWorkInput) (string, error) {
	if err := CheckOrigin(in); err != nil {
		return "", err
	}
	var id string
	err := q.QueryRow(ctx, `select work_id::text from canonical_works where kind = $1 and origin_issue = $2
		and origin_block = $3 and origin_generation = $4`, in.Kind, in.OriginIssue, in.OriginBlock, in.OriginGeneration).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return OriginID(in), nil
	}
	return id, err
}

// ProjectForWork reads an original's project and its visibility, never a view's.
// Before registration, durable selection registrations supply the project, also
// for a refused operation whose HTTP-key recovery still needs its scope.
func ProjectForWork(ctx context.Context, q store.Queryer, id string) (string, bool, error) {
	// The route's prefix layer canonicalizes UUID paths before its scope check.
	if CheckID(id) != nil {
		return "", false, nil
	}
	var project string
	var private bool
	err := q.QueryRow(ctx, `select p.key, p.visibility = 'private' from canonical_works w
		join projects p on p.key = w.origin_project where w.work_id = $1::uuid`, id).Scan(&project, &private)
	if !errors.Is(err, pgx.ErrNoRows) {
		return project, private, err
	}
	err = q.QueryRow(ctx, `select p.key, p.visibility = 'private' from projects p where p.key = (
		select min(i.project_key) from canonical_work_operations o
		cross join lateral jsonb_array_elements(coalesce(nullif(o.intent #> '{decision,registrations}', 'null'::jsonb), '[]'::jsonb)) registration
		join issues i on i.key = registration->>'origin_issue'
		where o.operation_kind = 'selection' and o.work_ids @> array[$1::text::uuid]
			and registration->>'work_id' = $1::text
		having count(distinct i.project_key) = 1
	)`, id).Scan(&project, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return project, private, err
}

// GetOperation reads the durable decision. The API checks the returned actor and
// source visibility before exposing it to an authenticated caller.
func GetOperation(ctx context.Context, q store.Queryer, operationID string) (WorkOperationReceipt, error) {
	if err := checkOperationID(operationID); err != nil {
		return WorkOperationReceipt{}, err
	}
	return readRecord[WorkOperationReceipt](ctx, q, `select to_jsonb(o) from canonical_work_operations o where operation_id = $1`, operationID)
}

// lookupOperation never lets another person reuse an operation key. An equal
// payload returns the original decision, including a refusal or pending receipt.
func lookupOperation(ctx context.Context, q store.Queryer, operationID, actorLogin, payloadSHA256 string) (WorkOperationReceipt, error) {
	held, err := GetOperation(ctx, q, operationID)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if held.ActorLogin != actorLogin {
		return WorkOperationReceipt{}, ErrUnauthorized
	}
	if held.PayloadSHA256 != payloadSHA256 {
		return WorkOperationReceipt{}, ErrOperationConflict
	}
	return held, nil
}

// SelectionRegistrations reads the immutable source coordinates and writers from
// the durable intent, including originals that a pending selection has not created.
func SelectionRegistrations(operation WorkOperationReceipt) ([]WorkRegistration, error) {
	if operation.OperationKind != OperationSelection {
		return nil, nil
	}
	var intent operationIntent[SelectionInput]
	if err := json.Unmarshal(operation.Intent, &intent); err != nil {
		return nil, fmt.Errorf("decode canonical selection registrations: %w", err)
	}
	return intent.Decision.Registrations, nil
}

// SelectionEntryFilter leaves out of a selection the entries its reader does not see: each agreed
// check Check answers false for, and each disposition Disposition answers false for. The caller
// gives the two access predicates; this package knows where the entries stand in a record.
type SelectionEntryFilter struct {
	Check       func(CanonicalAgreedCheck) (bool, error)
	Disposition func(WorkDispositionRecord) (bool, error)
}

// Selection is selection less each agreed check and each disposition its reader does not see.
func (filter SelectionEntryFilter) Selection(selection WorkSelectionRecord) (WorkSelectionRecord, error) {
	var err error
	if selection.AgreedVerification, err = visibleEntries(selection.AgreedVerification, filter.Check); err != nil {
		return WorkSelectionRecord{}, err
	}
	if selection.Dispositions, err = visibleEntries(selection.Dispositions, filter.Disposition); err != nil {
		return WorkSelectionRecord{}, err
	}
	return selection, nil
}

// Operation is operation less the entries its reader does not see. For a selection those are the
// agreed checks of its intent's decision, and once it has committed, its receipt's agreed checks
// and dispositions, the receipt being the selection record it wrote; any other operation holds
// none. An operation that loses no entry is answered as stored, byte for byte. One that loses an
// entry is re-encoded only in the members that changed: the intent's kind, each other member of its
// decision and of its receipt, and each entry kept keep their stored bytes (visibleMember).
func (filter SelectionEntryFilter) Operation(operation WorkOperationReceipt) (WorkOperationReceipt, error) {
	if operation.OperationKind != OperationSelection {
		return operation, nil
	}
	var intent operationIntent[json.RawMessage]
	if err := json.Unmarshal(operation.Intent, &intent); err != nil {
		return WorkOperationReceipt{}, fmt.Errorf("decode canonical selection intent: %w", err)
	}
	// agreed_verification and dispositions are the members of SelectionInput and of
	// WorkSelectionRecord that hold these entries.
	decision, changed, err := visibleMember(intent.Decision, "agreed_verification", filter.Check)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if changed {
		intent.Decision = decision
		if operation.Intent, err = json.Marshal(intent); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	if operation.Status != StatusCommitted {
		return operation, nil
	}
	var receipt map[string]json.RawMessage
	if err := json.Unmarshal(operation.Receipt, &receipt); err != nil {
		return WorkOperationReceipt{}, fmt.Errorf("decode a canonical selection's agreed_verification: %w", err)
	}
	checksChanged, err := filterMember(receipt, "agreed_verification", filter.Check)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	dispositionsChanged, err := filterMember(receipt, "dispositions", filter.Disposition)
	if err != nil {
		return WorkOperationReceipt{}, err
	}
	if checksChanged || dispositionsChanged {
		if operation.Receipt, err = json.Marshal(receipt); err != nil {
			return WorkOperationReceipt{}, err
		}
	}
	return operation, nil
}

// visibleEntries is entries less each one visible answers false for.
func visibleEntries[T any](entries []T, visible func(T) (bool, error)) ([]T, error) {
	kept := make([]T, 0, len(entries))
	for _, entry := range entries {
		shown, err := visible(entry)
		if err != nil {
			return nil, err
		}
		if shown {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

// visibleMember is object, a stored JSON object, with its member name, an array of T, less each
// entry visible answers false for, and whether it left one out. Where it leaves one out, object is
// re-encoded with that member replaced by the entries kept, each of them and every other member
// keeping its stored bytes up to the compaction and escaping every answer's encoding applies to a
// stored value; where it leaves none out, or object holds no such member or a null one, it answers
// object itself.
func visibleMember[T any](object json.RawMessage, name string, visible func(T) (bool, error)) (json.RawMessage, bool, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(object, &members); err != nil {
		return nil, false, fmt.Errorf("decode a canonical selection's %s: %w", name, err)
	}
	changed, err := filterMember(members, name, visible)
	if err != nil {
		return nil, false, err
	}
	if !changed {
		return object, false, nil
	}
	encoded, err := json.Marshal(members)
	return encoded, true, err
}

// filterMember leaves in members[name] only the entries visible answers true for, keeping each
// entry's stored bytes. It replaces that member only if an entry was left out and reports whether
// it did so; an absent or null member stays as stored.
func filterMember[T any](members map[string]json.RawMessage, name string, visible func(T) (bool, error)) (bool, error) {
	var entries []json.RawMessage
	if held, ok := members[name]; ok {
		if err := json.Unmarshal(held, &entries); err != nil {
			return false, fmt.Errorf("decode a canonical selection's %s: %w", name, err)
		}
	}
	kept, err := visibleEntries(entries, func(entry json.RawMessage) (bool, error) {
		var value T
		if err := json.Unmarshal(entry, &value); err != nil {
			return false, fmt.Errorf("decode a canonical selection's %s: %w", name, err)
		}
		return visible(value)
	})
	if err != nil {
		return false, err
	}
	if len(kept) == len(entries) {
		return false, nil
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return false, err
	}
	members[name] = encoded
	return true, nil
}

// ReadIssueWork reads a consistent snapshot in one statement, including works
// originating on this issue even when their active view belongs to another one:
// the union of the works it originates and the works it views, each read through
// an index (canonical_works_origin_issue_idx, canonical_work_bindings_active_view_idx).
// Canonical control state is a present-only read; callers must not serve it at a
// historical cut without a history projection.
func ReadIssueWork(ctx context.Context, q store.Queryer, issueKey string) (IssueWorkView, error) {
	return readRecord[IssueWorkView](ctx, q, `with works as materialized (
		select w.* from canonical_works w where w.origin_issue = $1
		union
		select w.* from canonical_works w join canonical_work_bindings b on b.work_id = w.work_id
		where b.active and b.view_issue = $1
	)
	select jsonb_build_object(
		'works', coalesce((select jsonb_agg(to_jsonb(w) order by w.work_id) from works w), '[]'::jsonb),
		'bindings', coalesce((select jsonb_agg(to_jsonb(b) order by b.work_id, b.binding_id)
			from canonical_work_bindings b join works w using (work_id) where b.active), '[]'::jsonb),
		'reservations', coalesce((select jsonb_agg(to_jsonb(r) order by r.work_id, r.kind)
			from canonical_work_reservations r join works w using (work_id) where r.state in ('active', 'consumed')), '[]'::jsonb),
		'selection', (select to_jsonb(s) from canonical_work_selections s where composition_issue = $1),
		'dispositions', coalesce((select jsonb_agg(to_jsonb(d) order by d.work_id, d.selection_issue, d.selection_revision)
			from canonical_work_dispositions d join works w using (work_id)), '[]'::jsonb),
		'merge_inclusions', coalesce((select jsonb_agg(to_jsonb(m) order by m.work_id, m.inclusion_id)
			from canonical_work_merge_inclusions m join works w using (work_id)), '[]'::jsonb)
	)`, issueKey)
}

func readRecord[T any](ctx context.Context, q store.Queryer, sql string, args ...any) (T, error) {
	var record T
	var data []byte
	if err := q.QueryRow(ctx, sql, args...).Scan(&data); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return record, ErrNotFound
		}
		return record, fmt.Errorf("read canonical work record: %w", err)
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, fmt.Errorf("decode canonical work record: %w", err)
	}
	return record, nil
}
