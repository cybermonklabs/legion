package workgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GetOperation reads the durable decision. The API checks the returned actor and
// source visibility before exposing it to an authenticated caller.
func GetOperation(ctx context.Context, q store.Queryer, operationID string) (Operation, error) {
	if err := checkOperationID(operationID); err != nil {
		return Operation{}, err
	}
	return readRecord[Operation](ctx, q, `select to_jsonb(o) from canonical_work_operations o where operation_id = $1`, operationID)
}

// LookupOperation never lets another person reuse an operation key. An equal
// payload returns the original decision, including a refusal or pending receipt.
func LookupOperation(ctx context.Context, q store.Queryer, operationID, actorLogin, payloadSHA256 string) (Operation, error) {
	held, err := GetOperation(ctx, q, operationID)
	if err != nil {
		return Operation{}, err
	}
	if held.ActorLogin != actorLogin {
		return Operation{}, ErrUnauthorized
	}
	if held.PayloadSHA256 != payloadSHA256 {
		return Operation{}, ErrOperationConflict
	}
	return held, nil
}

// SelectionRegistrations reads the immutable source coordinates and writers from
// the durable intent, including originals that a pending selection has not created.
func SelectionRegistrations(operation Operation) ([]WorkRegistration, error) {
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
func ReadIssueWork(ctx context.Context, q store.Queryer, issueKey string) (IssueWork, error) {
	return readRecord[IssueWork](ctx, q, `with works as materialized (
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
