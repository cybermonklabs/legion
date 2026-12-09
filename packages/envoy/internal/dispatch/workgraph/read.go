package workgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadWork reads an original by its canonical identity. Invalid identities, like
// absent rows, answer ErrNotFound without a query.
func ReadWork(ctx context.Context, q store.Queryer, id string) (model.WorkRecord, error) {
	if CheckID(id) != nil {
		return model.WorkRecord{}, ErrNotFound
	}
	var encoded []byte
	if err := q.QueryRow(ctx, `select to_jsonb(w) from canonical_works w where work_id = $1::uuid`, id).Scan(&encoded); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.WorkRecord{}, ErrNotFound
		}
		return model.WorkRecord{}, err
	}
	var work model.WorkRecord
	err := json.Unmarshal(encoded, &work)
	return work, err
}

// ReadDependency reads an original, its active binding and its live reservations
// in one statement. The caller resolves its recorded progress writer separately.
func ReadDependency(ctx context.Context, q store.Queryer, id string) (Dependency, error) {
	if CheckID(id) != nil {
		return Dependency{}, ErrNotFound
	}
	var data []byte
	err := q.QueryRow(ctx, `select jsonb_build_object('work', to_jsonb(w),
		'binding', (select to_jsonb(b) from canonical_work_bindings b where b.work_id = w.work_id and b.active),
		'reservations', coalesce((select jsonb_agg(to_jsonb(r) order by r.kind, r.revision) from canonical_work_reservations r
			where r.work_id = w.work_id and r.state in ('active','consumed')), '[]'::jsonb))
		from canonical_works w where w.work_id = $1::uuid`, id).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return Dependency{}, ErrNotFound
	}
	if err != nil {
		return Dependency{}, err
	}
	var dependency Dependency
	if err := json.Unmarshal(data, &dependency); err != nil {
		return Dependency{}, err
	}
	return dependency, nil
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
func GetOperation(ctx context.Context, q store.Queryer, operationID string) (model.WorkOperationReceipt, error) {
	if err := checkOperationID(operationID); err != nil {
		return model.WorkOperationReceipt{}, err
	}
	return readRecord[model.WorkOperationReceipt](ctx, q, `select to_jsonb(o) from canonical_work_operations o where operation_id = $1`, operationID)
}

// lookupOperation never lets another person reuse an operation key. An equal
// payload returns the original decision, including a refusal or pending receipt.
func lookupOperation(ctx context.Context, q store.Queryer, operationID, actorLogin, payloadSHA256 string) (model.WorkOperationReceipt, error) {
	held, err := GetOperation(ctx, q, operationID)
	if err != nil {
		return model.WorkOperationReceipt{}, err
	}
	if held.ActorLogin != actorLogin {
		return model.WorkOperationReceipt{}, ErrUnauthorized
	}
	if held.PayloadSHA256 != payloadSHA256 {
		return model.WorkOperationReceipt{}, ErrOperationConflict
	}
	return held, nil
}

// SelectionRegistrations reads the immutable source coordinates and writers from
// the durable intent, including originals that a pending selection has not created.
func SelectionRegistrations(operation model.WorkOperationReceipt) ([]WorkRegistration, error) {
	if operation.OperationKind != OperationSelection {
		return nil, nil
	}
	var intent struct {
		Decision SelectionInput `json:"decision"`
	}
	if err := json.Unmarshal(operation.Intent, &intent); err != nil {
		return nil, fmt.Errorf("decode canonical selection registrations: %w", err)
	}
	return intent.Decision.Registrations, nil
}

// ReadIssueWork reads a consistent snapshot in one statement, including works
// originating on this issue even when their active view belongs to another one:
// the union of the works it originates and the works it views, each read through
// an index (canonical_works_origin_issue_idx, canonical_work_bindings_active_view_idx).
// Canonical control state is a present-only read; callers must not serve it at a
// historical cut without a history projection.
func ReadIssueWork(ctx context.Context, q store.Queryer, issueKey string) (model.IssueWorkView, error) {
	return readRecord[model.IssueWorkView](ctx, q, `with works as materialized (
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
