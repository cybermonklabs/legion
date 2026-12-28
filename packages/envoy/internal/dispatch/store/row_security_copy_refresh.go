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
	_, err := refreshCopiedRowsWithOwners(ctx, tx, func(messages []string) error {
		return checkCopiedMessageOwners(ctx, tx, messages, owners)
	}, relation, whereSQL, args...)
	return err
}

func refreshCopiedRows(ctx context.Context, tx pgx.Tx, relation, whereSQL string, args ...any) (int64, error) {
	return refreshCopiedRowsWithOwners(ctx, tx, func(messages []string) error {
		return lockCopiedMessageOwners(ctx, tx, messages)
	}, relation, whereSQL, args...)
}

func refreshCopiedRowsWithOwners(ctx context.Context, tx pgx.Tx, holdOwners func(messages []string) error, relation, whereSQL string, args ...any) (int64, error) {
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
		if err := holdOwners(messageIDs); err != nil {
			return 0, err
		}
		if err := lockCopiedMessages(ctx, tx, messageIDs); err != nil {
			return 0, fmt.Errorf("lock copied source messages of %s: %w", relation, err)
		}
	} else if message, found := copiedMessageKeys[relation]; found {
		rows, err := tx.Query(ctx, "select t."+message+"::text from "+name+" t where "+whereSQL, args...)
		if err != nil {
			return 0, fmt.Errorf("read copied rows of %s: %w", relation, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, fmt.Errorf("read copied row identities of %s: %w", relation, err)
		}
		if err := holdOwners(ids); err != nil {
			return 0, err
		}
		lockWhere = fmt.Sprintf("(%s) and t.%s = any($%d::uuid[])", whereSQL, message, len(args)+1)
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
	if _, err := tx.Exec(ctx, "update "+name+" t set copied_project_keys = "+copies[0].accumulated+", copied_owner_required = "+copies[1].accumulated+", copied_parties = "+copies[2].accumulated+" where t.ctid = any($1::text[]::tid[])", places); err != nil {
		return 0, fmt.Errorf("refresh copied protection of %s: %w", relation, err)
	}
	return int64(len(places)), nil
}

// copiedMessageKeys are the relations that hold copies under a message's own lock, by the column that names the message.
var copiedMessageKeys = map[string]string{"messages": "id", "message_block_state": "message_id"}

func lockCopiedMessageOwners(ctx context.Context, tx pgx.Tx, messages []string) error {
	owners, err := copiedMessageOwners(ctx, tx, messages)
	if err != nil {
		return err
	}
	if err := LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	return checkCopiedMessageOwners(ctx, tx, messages, owners)
}

func checkCopiedMessageOwners(ctx context.Context, tx pgx.Tx, messages []string, held []Owner) error {
	owners, err := copiedMessageOwners(ctx, tx, messages)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if !slices.Contains(held, owner) {
			return fmt.Errorf("refresh copied row security: owners of messages changed before their rows were locked")
		}
	}
	return nil
}

func copiedMessageOwners(ctx context.Context, tx pgx.Tx, messages []string) ([]Owner, error) {
	if len(messages) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, "select distinct issue_key from public.messages where id = any($1::uuid[]) and issue_key is not null", messages)
	if err != nil {
		return nil, fmt.Errorf("read the owners of messages: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the owners of messages: %w", err)
	}
	owners := make([]Owner, len(issues))
	for index, issue := range issues {
		owners[index] = IssueOwner(issue)
	}
	return owners, nil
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
	targets, err := l.targetRowsFrom(name, true, nil)
	if err != nil {
		return nil, err
	}
	owners, err := l.ownerGuardRowsFrom(name, true, nil)
	if err != nil {
		return nil, err
	}
	projects := "select unnest(t.copied_project_keys) as project union all select project from (" + targets + ") source where project is not null" +
		" union all select null::text where not (" + l.copiedSourcesReady(name) + ")"
	parties := owners + " union all select t.copied_parties as parties where t.copied_owner_required"
	return []accumulatedCopy{
		{"copied_project_keys", "array(select distinct project from (" + projects + ") copied where project is distinct from '' order by project)"},
		{"copied_owner_required", "exists (select from (" + parties + ") required)"},
		{"copied_parties", ownerIntersection(parties)},
	}, nil
}
