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
// It takes the advisory owner of each item before that item's row, so its caller holds no item row yet.
// Event message sources are locked before their events; changed sources or owners return an error for caller rollback.
func RefreshCopiedRowSecurity(ctx context.Context, tx pgx.Tx, relation string, whereSQL string, args ...any) error {
	_, err := refreshCopiedRows(ctx, tx, relation, whereSQL, args...)
	return err
}

// RefreshCopiedRowSecurityUnderOwners is RefreshCopiedRowSecurity for a caller that took owners before any item row.
// It takes no advisory lock, and an item of any other owner returns an error for caller rollback.
func RefreshCopiedRowSecurityUnderOwners(ctx context.Context, tx pgx.Tx, owners []Owner, relation string, whereSQL string, args ...any) error {
	_, err := refreshCopiedRowsWithOwners(ctx, tx, func(table string, ids []string) error {
		return checkCopiedItemOwners(ctx, tx, table, ids, owners)
	}, relation, whereSQL, args...)
	return err
}

func refreshCopiedRows(ctx context.Context, tx pgx.Tx, relation, whereSQL string, args ...any) (int64, error) {
	return refreshCopiedRowsWithOwners(ctx, tx, func(table string, ids []string) error {
		return lockCopiedItemOwners(ctx, tx, table, ids)
	}, relation, whereSQL, args...)
}

func refreshCopiedRowsWithOwners(ctx context.Context, tx pgx.Tx, holdOwners func(table string, ids []string) error, relation, whereSQL string, args ...any) (int64, error) {
	table, found := RowSecurityClasses[relation]
	if !found || !table.installed() || table.TargetOnly || len(table.CustomKeyColumns) != 0 || !table.HasTargets() {
		return 0, fmt.Errorf("refresh copied row security: %q is not an active generic copied-source table", relation)
	}
	copies, err := RowSecurityClasses.accumulatedCopies(relation)
	if err != nil {
		return 0, err
	}
	return refreshRowSecurityWithOwners(ctx, tx, holdOwners, relation, whereSQL, copies, args...)
}

func refreshRowSecurityWithOwners(ctx context.Context, tx pgx.Tx, holdOwners func(table string, ids []string) error, relation, whereSQL string, copies []accumulatedCopy, args ...any) (int64, error) {
	table := RowSecurityClasses[relation]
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
	name := pgx.Identifier{"public", relation}.Sanitize()
	lockWhere, lockArgs := whereSQL, args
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
		rows, err = tx.Query(ctx, "select p.id::text from public.messages p where exists (select from "+name+" t where t.id = any($1::bigint[]) and ("+messageOn+"))", eventIDs)
		if err != nil {
			return 0, fmt.Errorf("read copied source messages of %s: %w", relation, err)
		}
		messageIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, fmt.Errorf("read copied source message identities of %s: %w", relation, err)
		}
		if err := holdOwners("messages", messageIDs); err != nil {
			return 0, err
		}
		if err := lockCopiedMessages(ctx, tx, messageIDs); err != nil {
			return 0, fmt.Errorf("lock copied source messages of %s: %w", relation, err)
		}
	} else if item, found := copiedItems[relation]; found {
		rows, err := tx.Query(ctx, "select t."+item.key+"::text from "+name+" t where "+whereSQL, args...)
		if err != nil {
			return 0, fmt.Errorf("read copied rows of %s: %w", relation, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, fmt.Errorf("read copied row identities of %s: %w", relation, err)
		}
		if err := holdOwners(item.table, ids); err != nil {
			return 0, err
		}
		lockWhere = fmt.Sprintf("(%s) and t.%s = any($%d::uuid[])", whereSQL, item.key, len(args)+1)
		lockArgs = append(slices.Clone(args), ids)
	}
	places, err := lockCopiedRows(ctx, tx, name, lockWhere, lockArgs...)
	if err != nil {
		return 0, fmt.Errorf("lock copied rows of %s: %w", relation, err)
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
	if err := lockCopiedRowSources(ctx, tx, relation, name, table, places); err != nil {
		return 0, err
	}
	assignments := make([]string, len(copies))
	for index, copy := range copies {
		assignments[index] = copy.name + " = " + copy.accumulated
	}
	_, err = tx.Exec(ctx, "update "+name+" t set "+strings.Join(assignments, ", ")+" where t.ctid = any($1::text[]::tid[])", places)
	if err != nil {
		return 0, fmt.Errorf("refresh copied protection of %s: %w", relation, err)
	}
	return int64(len(places)), nil
}

type copiedItem struct{ table, key string }

var copiedItems = map[string]copiedItem{
	"messages":            {table: "messages", key: "id"},
	"message_block_state": {table: "messages", key: "message_id"},
	"comments":            {table: "comments", key: "id"},
	"comment_block_state": {table: "comments", key: "comment_id"},
	"asks":                {table: "asks", key: "id"},
	"ask_block_state":     {table: "asks", key: "ask_id"},
}

func lockCopiedItemOwners(ctx context.Context, tx pgx.Tx, table string, ids []string) error {
	owners, err := copiedItemOwners(ctx, tx, table, ids)
	if err != nil {
		return err
	}
	if err := LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	return checkCopiedItemOwners(ctx, tx, table, ids, owners)
}

func checkCopiedItemOwners(ctx context.Context, tx pgx.Tx, table string, ids []string, held []Owner) error {
	owners, err := copiedItemOwners(ctx, tx, table, ids)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if !slices.Contains(held, owner) {
			return fmt.Errorf("refresh copied row security: owners of %s changed before their rows were locked", table)
		}
	}
	return nil
}

func copiedItemOwners(ctx context.Context, tx pgx.Tx, table string, ids []string) ([]Owner, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	document := "t.artifact_id::text"
	if table == "messages" {
		document = "null::text"
	}
	rows, err := tx.Query(ctx, "select distinct t.issue_key, "+document+" from "+pgx.Identifier{"public", table}.Sanitize()+" t where t.id = any($1::uuid[])", ids)
	if err != nil {
		return nil, fmt.Errorf("read the owners of %s: %w", table, err)
	}
	defer rows.Close()
	var owners []Owner
	for rows.Next() {
		var issue, artifact *string
		if err := rows.Scan(&issue, &artifact); err != nil {
			return nil, err
		}
		if owner := OwnerOf(issue, artifact); owner != nil {
			owners = append(owners, *owner)
		}
	}
	return owners, rows.Err()
}

func lockCopiedMessages(ctx context.Context, tx pgx.Tx, ids []string) error {
	return ExecLockWait(ctx, tx, "select 1 from public.messages where id = any($1::uuid[]) order by id for no key update", ids)
}

func lockCopiedRows(ctx context.Context, tx pgx.Tx, name, whereSQL string, args ...any) ([]string, error) {
	batch := &pgx.Batch{}
	QueueLockWait(batch, "", "select t.ctid::text from "+name+" t where "+whereSQL+" order by t.ctid for no key update of t", args...)
	results := tx.SendBatch(ctx, batch)
	defer results.Close()
	if err := readBeforeBound(results); err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		return nil, err
	}
	places, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return places, results.Close()
}

func lockCopiedRowSources(ctx context.Context, tx pgx.Tx, relation, name string, table RowSecurityTable, places []string) error {
	for _, parent := range slices.Concat(table.Parents, table.Targets) {
		if !parent.Copy || RowSecurityClasses[parent.Table].Unkeyed {
			continue
		}
		if err := ExecLockWait(ctx, tx, "select 1 from "+name+" t join "+pgx.Identifier{"public", parent.Table}.Sanitize()+" p on "+parent.On+" where t.ctid = any($1::text[]::tid[]) for key share of p", places); err != nil {
			return fmt.Errorf("lock copied source %s of %s: %w", parent.Table, relation, err)
		}
	}
	return nil
}

type accumulatedCopy struct{ name, accumulated string }

func (l RowSecurityList) accumulatedCopies(name string) ([]accumulatedCopy, error) {
	var copies []accumulatedCopy
	if l[name].HasTargets() {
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
		copies = []accumulatedCopy{
			{"copied_project_keys", "array(select distinct project from (" + projects + ") copied where project is distinct from '' order by project)"},
			{"copied_owner_required", "exists (select from (" + parties + ") required)"},
			{"copied_parties", ownerIntersection(parties)},
		}
	}
	if l[name].Reader {
		copies = append(copies, accumulatedCopy{"copied_reader_people", "array(select distinct person from (select unnest(t.copied_reader_people) as person union all " + l.readerRows(name, true) + ") readers where person is not null order by person)"})
	}
	return copies, nil
}
