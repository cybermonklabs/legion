package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RefreshCopiedRowSecurity accumulates current copied-source protection without removing its history.
// The transaction must already run as the table owner; whereSQL is caller-authored SQL over alias t.
// Event message sources are locked before their events; changed sources return an error for caller rollback.
func RefreshCopiedRowSecurity(ctx context.Context, tx pgx.Tx, relation string, whereSQL string, args ...any) error {
	_, err := refreshCopiedRows(ctx, tx, relation, whereSQL, args...)
	return err
}

func refreshCopiedRows(ctx context.Context, tx pgx.Tx, relation, whereSQL string, args ...any) (int64, error) {
	table, found := RowSecurityClasses[relation]
	if !found || !table.Keyed() || table.Unkeyed || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 || !table.HasTargets() || table.Surface != "" && !table.Activated {
		return 0, fmt.Errorf("refresh copied row security: %q is not an active generic copied-source table", relation)
	}
	if strings.TrimSpace(whereSQL) == "" {
		return 0, fmt.Errorf("refresh copied row security: supply a row predicate for %s", relation)
	}
	if requestRoleOf(tx) != nil {
		return 0, fmt.Errorf("refresh copied row security: the transaction must run as the table owner")
	}
	var owner bool
	if err := tx.QueryRow(ctx, `select current_user = pg_get_userbyid(c.relowner)
		from pg_catalog.pg_class c where c.oid = $1::text::regclass`, "public."+relation).Scan(&owner); err != nil {
		return 0, fmt.Errorf("read the owner of %s: %w", relation, err)
	}
	if !owner {
		return 0, fmt.Errorf("refresh copied row security: the transaction must run as the table owner")
	}
	copies, err := RowSecurityClasses.accumulatedCopies(relation)
	if err != nil {
		return 0, err
	}
	name := pgx.Identifier{"public", relation}.Sanitize()
	var messageOn string
	var messageIDs []string
	if relation == "events" {
		var conditions []string
		for _, parent := range slices.Concat(table.Parents, table.Targets) {
			if parent.Copy && parent.Table == "messages" && !slices.Contains(conditions, parent.On) {
				conditions = append(conditions, parent.On)
			}
		}
		messageOn = "(" + strings.Join(conditions, ") or (") + ")"
		rows, err := tx.Query(ctx, "select t.id from "+name+" t where "+whereSQL, args...)
		if err != nil {
			return 0, fmt.Errorf("read copied rows of %s: %w", relation, err)
		}
		eventIDs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return 0, fmt.Errorf("read copied row identities of %s: %w", relation, err)
		}
		rows, err = tx.Query(ctx, "select p.id::text from public.messages p where exists (select from "+name+" t where t.id = any($1::bigint[]) and ("+messageOn+")) order by p.id for no key update of p", eventIDs)
		if err != nil {
			return 0, fmt.Errorf("lock copied source messages of %s: %w", relation, err)
		}
		messageIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, fmt.Errorf("read locked copied messages of %s: %w", relation, err)
		}
	}
	rows, err := tx.Query(ctx, "select t.ctid::text from "+name+" t where "+whereSQL+" order by t.ctid for no key update of t", args...)
	if err != nil {
		return 0, fmt.Errorf("lock copied rows of %s: %w", relation, err)
	}
	places, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read locked copied rows of %s: %w", relation, err)
	}
	if len(places) == 0 {
		return 0, nil
	}
	if relation == "events" {
		var uncovered bool
		if err := tx.QueryRow(ctx, "select exists (select from "+name+" t join public.messages p on "+messageOn+" where t.ctid = any($1::text[]::tid[]) and not (p.id = any(coalesce($2::text[]::uuid[], '{}'))))", places, messageIDs).Scan(&uncovered); err != nil {
			return 0, fmt.Errorf("check copied sources of %s: %w", relation, err)
		}
		if uncovered {
			return 0, fmt.Errorf("refresh copied row security: copied message sources of %s changed before their rows were locked", relation)
		}
	}
	for _, parent := range slices.Concat(table.Parents, table.Targets) {
		if !parent.Copy || RowSecurityClasses[parent.Table].Unkeyed {
			continue
		}
		if _, err := tx.Exec(ctx, "select 1 from "+name+" t join "+pgx.Identifier{"public", parent.Table}.Sanitize()+" p on "+parent.On+" where t.ctid = any($1::text[]::tid[]) for key share of p", places); err != nil {
			return 0, fmt.Errorf("lock copied source %s of %s: %w", parent.Table, relation, err)
		}
	}
	assignments := make([]string, len(copies))
	for index, column := range copies {
		assignments[index] = column.name + " = " + column.accumulated
	}
	if _, err := tx.Exec(ctx, "update "+name+" t set "+strings.Join(assignments, ", ")+" where t.ctid = any($1::text[]::tid[])", places); err != nil {
		return 0, fmt.Errorf("refresh copied protection of %s: %w", relation, err)
	}
	return int64(len(places)), nil
}

type accumulatedCopy struct{ name, accumulated string }

func (l RowSecurityList) accumulatedCopies(name string) ([]accumulatedCopy, error) {
	targets, err := l.targetRows(name, true)
	if err != nil {
		return nil, err
	}
	owners, err := l.ownerGuardRows(name, true)
	if err != nil {
		return nil, err
	}
	projects := "select unnest(t.copied_project_keys) as project union all select project from (" + targets + ") source where project is not null" +
		" union all select null::text where not (" + l.copiedSourcesReady(name) + ")"
	parties := owners + " union all select t.copied_parties as parties where t.copied_owner_required"
	copies := []accumulatedCopy{
		{"copied_project_keys", "array(select distinct project from (" + projects + ") copied where project is distinct from '' order by project)"},
		{"copied_owner_required", "exists (select from (" + parties + ") required)"},
		{"copied_parties", ownerIntersection(parties)},
	}
	if l[name].Reader {
		copies = append(copies, accumulatedCopy{"copied_reader_people", "array(select distinct person from (select unnest(t.copied_reader_people) as person union all " + l.readerRows(name, true) + ") readers where person is not null order by person)"})
	}
	return copies, nil
}
