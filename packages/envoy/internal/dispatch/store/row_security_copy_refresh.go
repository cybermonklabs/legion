package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RefreshCopiedRowSecurity accumulates current copied-source protection without removing its history.
// The transaction must already run as the table owner; whereSQL is caller-authored SQL over alias t.
// Event message sources are locked before their events; busy owners or changed sources require caller rollback.
// Callers that already hold item rows must use RefreshCopiedRowSecurityUnderOwners.
func RefreshCopiedRowSecurity(ctx context.Context, tx pgx.Tx, relation string, whereSQL string, args ...any) error {
	_, err := refreshCopiedRows(ctx, tx, relation, whereSQL, args...)
	return err
}

// RefreshCopiedRowSecurityUnderOwners is RefreshCopiedRowSecurity for a caller that acquired all supplied owners before any item row.
// It acquires no advisory lock and refuses destination or copied-source item owners outside the supplied set.
// The caller must roll back the transaction on error.
func RefreshCopiedRowSecurityUnderOwners(ctx context.Context, tx pgx.Tx, owners []Owner, relation string, whereSQL string, args ...any) error {
	_, err := refreshCopiedRowsWithOwners(ctx, tx, func(current []Owner) ([]Owner, error) {
		if slices.ContainsFunc(current, func(owner Owner) bool { return !slices.Contains(owners, owner) }) {
			return nil, &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.LockNotAvailable, Message: "refresh copied row security: an item owner of " + relation + " is not held"}
		}
		return owners, nil
	}, relation, whereSQL, args...)
	return err
}

func refreshCopiedRows(ctx context.Context, tx pgx.Tx, relation, whereSQL string, args ...any) (int64, error) {
	return refreshCopiedRowsWithOwners(ctx, tx, func(owners []Owner) ([]Owner, error) {
		held, err := TryLockOwners(ctx, tx, owners...)
		if err != nil {
			return nil, err
		}
		if len(held) != len(owners) {
			return nil, &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.LockNotAvailable, Message: "refresh copied row security: an item owner of " + relation + " is busy"}
		}
		return owners, nil
	}, relation, whereSQL, args...)
}

func refreshCopiedRowsWithOwners(ctx context.Context, tx pgx.Tx, holdOwners func([]Owner) ([]Owner, error), relation, whereSQL string, args ...any) (int64, error) {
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
	owners, err := readCopiedRowOwners(ctx, tx, relation, whereSQL, args...)
	if err != nil {
		return 0, err
	}
	owners, err = holdOwners(owners)
	if err != nil {
		return 0, err
	}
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
	if err := lockCopiedSources(ctx, tx, relation, places); err != nil {
		return 0, err
	}
	lockedOwners, err := readCopiedRowOwners(ctx, tx, relation, "t.ctid = any($1::text[]::tid[])", places)
	if err != nil {
		return 0, err
	}
	if slices.ContainsFunc(lockedOwners, func(owner Owner) bool { return !slices.Contains(owners, owner) }) {
		return 0, &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.LockNotAvailable, Message: "refresh copied row security: an item owner of " + relation + " changed before its rows were locked"}
	}
	if table.Reader {
		err = refreshCopiedReaderRows(ctx, tx, name, places, copies)
	} else {
		_, err = tx.Exec(ctx, "update "+name+" t set (copied_project_keys, copied_owner_required, copied_parties) = ("+
			copies[0].accumulated+", "+copies[1].accumulated+", "+copies[2].accumulated+") where t.ctid = any($1::text[]::tid[])", places)
	}
	if err != nil {
		return 0, fmt.Errorf("refresh copied protection of %s: %w", relation, err)
	}
	return int64(len(places)), nil
}

func refreshCopiedReaderRows(ctx context.Context, tx pgx.Tx, name string, places []string, copies []accumulatedCopy) error {
	_, err := tx.Exec(ctx, "update "+name+" t set (copied_project_keys, copied_owner_required, copied_parties, copied_reader_people) = ("+
		copies[0].accumulated+", "+copies[1].accumulated+", "+copies[2].accumulated+", "+copies[3].accumulated+") where t.ctid = any($1::text[]::tid[])", places)
	return err
}

func copiedParents(relation string) []RowSecurityParent {
	table := RowSecurityClasses[relation]
	return slices.DeleteFunc(slices.Concat(table.Parents, table.Targets), func(parent RowSecurityParent) bool {
		return !parent.Copy || RowSecurityClasses[parent.Table].Unkeyed
	})
}

func lockCopiedSources(ctx context.Context, tx pgx.Tx, relation string, places []string) error {
	name := pgx.Identifier{"public", relation}.Sanitize()
	sources := copiedParents(relation)
	if item := copiedItemOfRow(relation); item.Table != "" && item.Table != relation {
		sources = append(sources, item)
	}
	for _, source := range sources {
		lock := " for key share of p"
		if copiedItemOwnerColumns(source.Table) != "" {
			lock = " for share of p nowait"
		}
		if err := ExecLockWait(ctx, tx, "select 1 from "+name+" t join "+pgx.Identifier{"public", source.Table}.Sanitize()+" p on "+source.On+" where t.ctid = any($1::text[]::tid[])"+lock, places); err != nil {
			return fmt.Errorf("lock copied source %s of %s: %w", source.Table, relation, err)
		}
	}
	return nil
}

func copiedItemOwnerColumns(relation string) string {
	switch relation {
	case "messages":
		return "p.issue_key, null::text as artifact_id"
	case "comments", "asks":
		return "p.issue_key, p.artifact_id::text"
	}
	return ""
}

func copiedItemOfRow(relation string) RowSecurityParent {
	switch relation {
	case "messages", "comments":
		return rowOf(relation, "p.id = t.id")
	case "message_block_state":
		return rowOf("messages", "p.id = t.message_id")
	case "comment_block_state":
		return rowOf("comments", "p.id = t.comment_id")
	case "ask_block_state":
		return rowOf("asks", "p.id = t.ask_id")
	}
	return RowSecurityParent{}
}

func readCopiedRowOwners(ctx context.Context, tx pgx.Tx, relation, whereSQL string, args ...any) ([]Owner, error) {
	items := copiedParents(relation)
	if item := copiedItemOfRow(relation); item.Table != "" {
		items = append(items, item)
	}
	var sources []string
	for _, item := range items {
		columns := copiedItemOwnerColumns(item.Table)
		if columns == "" {
			continue
		}
		source := "select " + columns + " from public." + item.Table + " p where " + item.On
		if !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, "select distinct owned.issue_key, owned.artifact_id from "+pgx.Identifier{"public", relation}.Sanitize()+
		" t cross join lateral ("+strings.Join(sources, " union ")+") owned(issue_key, artifact_id) where "+whereSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("read the item owners of %s: %w", relation, err)
	}
	var owners []Owner
	var issueKey, artifactID *string
	if _, err := pgx.ForEachRow(rows, []any{&issueKey, &artifactID}, func() error {
		if owner := OwnerOf(issueKey, artifactID); owner != nil && !slices.Contains(owners, *owner) {
			owners = append(owners, *owner)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the item owners of %s: %w", relation, err)
	}
	return owners, nil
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
