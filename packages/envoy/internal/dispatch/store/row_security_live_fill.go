package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// boundedTx is the transaction of a fill that sends several statements. It gives each what the earlier ones left of the
// transaction's time. Under one limit for all of them, statements that each keep to it can reach transaction_timeout
// together, which closes the connection.
type boundedTx struct{ pgx.Tx }

// limit bounds the parse of statements and then their run, each by what the transaction has left at that moment.
func (tx boundedTx) limit(ctx context.Context, statements ...string) error {
	if err := boundStatement(ctx, tx.Tx); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Tx.Prepare(ctx, statement, statement); err != nil {
			return err
		}
	}
	return boundStatement(ctx, tx.Tx)
}

func (tx boundedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := tx.limit(ctx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx boundedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := tx.limit(ctx, sql); err != nil {
		return nil, err
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx boundedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := tx.limit(ctx, sql); err != nil {
		return errRow{err: err}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// SendBatch gives the whole batch one limit, since these fills send a batch for one lock and the settings around it.
func (tx boundedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	statements := make([]string, len(batch.QueuedQueries))
	for index, queued := range batch.QueuedQueries {
		statements[index] = queued.SQL
	}
	if err := tx.limit(ctx, statements...); err != nil {
		return errBatchResults{err: err}
	}
	return tx.Tx.SendBatch(ctx, batch)
}

func liveRowSecurityKeyFills(existing []keyFill) []keyFill {
	order := []string{"messages", "events"}
	for _, fill := range existing {
		if slices.Contains(liveRowSecurityReached, fill.table) && !slices.Contains(order, fill.table) {
			order = append(order, fill.table)
		}
	}
	fills := []keyFill{
		{table: "outbox_role_undelivered_notes", progress: "outbox_role_undelivered_notes_copies", run: fillUndeliveredCopies("outbox_role_undelivered_notes"), keepPlans: true},
		{table: "messages", progress: "messages_undelivered_identities", run: fillUndeliveredIdentities},
	}
	for _, name := range order {
		table := RowSecurityClasses[name]
		if name == "outbox_role_undelivered_notes" || table.Unkeyed || table.View || table.PartitionOf != "" || table.Surface != "" && !table.Activated || !table.HasTargets() || len(table.CustomKeyColumns) != 0 {
			continue
		}
		fills = append(fills, keyFill{table: name, progress: name + "_undelivered_copies", run: fillUndeliveredCopies(name), keepPlans: true})
	}
	return fills
}

const undeliveredIdentitiesOfNotes = `with changed as (
	update public.messages t set undelivered_role = source.role, undelivered_event_ids = source.event_ids
	from (
		select m.id, min(n.role) as role, array_agg(n.event_id order by n.event_id) as event_ids
		from public.messages m
		join public.outbox_role_undelivered_notes n on n.message_id = m.id
		left join public.events original on original.id = n.event_id
		where m.id = any($1::uuid[]) and m.undelivered_role is null and m.undelivered_event_ids is null
		group by m.id
		having count(distinct n.role) = 1 and count(original.id) = count(*) and min(n.event_id) > 0
			and bool_and(n.issue_key is not distinct from m.issue_key) and btrim(min(n.role)) <> ''
	) source
	where t.id = source.id and t.undelivered_role is null and t.undelivered_event_ids is null
	returning 1
) select count(*) from changed`

func fillUndeliveredIdentities(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
	tx = boundedTx{tx}
	rows, err := tx.Query(ctx, `select t.id::text from public.messages t
		where t.ctid >= $1::tid and t.ctid < $2::tid and t.undelivered_role is null and t.undelivered_event_ids is null
		  and exists (select from public.outbox_role_undelivered_notes n where n.message_id = t.id)`, first, past)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := lockCopiedItemOwners(ctx, tx, "messages", ids); err != nil {
		return 0, err
	}
	var changed int64
	err = tx.QueryRow(ctx, undeliveredIdentitiesOfNotes, ids).Scan(&changed)
	return changed, err
}

func fillUndeliveredCopies(name string) func(context.Context, pgx.Tx, string, string) (int64, error) {
	return func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		copies, err := RowSecurityClasses.accumulatedCopies(name)
		if err != nil {
			return 0, err
		}
		stale := make([]string, len(copies))
		for index, column := range copies {
			stale[index] = "t." + column.name + " is distinct from " + column.accumulated
		}
		where := "t.ctid >= $1::tid and t.ctid < $2::tid and case when " + undeliveredLineage(name, "t", nil) + " then " + strings.Join(stale, " or ") + " else false end"
		return refreshCopiedRows(ctx, boundedTx{tx}, name, where, first, past)
	}
}

func undeliveredLineage(name, alias string, path []string) string {
	switch name {
	case "outbox_role_undelivered_notes":
		return "true"
	case "messages":
		return `exists (with recursive quoted as (
			select source.id, source.in_reply_to,
				(source.undelivered_role is not null or source.author @> '{"kind":"system","id":"dispatch-outbox"}') as summary,
				source.replies_to_quote is not null or source.replies_to_block is not null as quotes
			from public.messages source where source.id = ` + alias + `.id
			union
			select source.id, source.in_reply_to,
				source.undelivered_role is not null or source.author @> '{"kind":"system","id":"dispatch-outbox"}',
				source.replies_to_quote is not null or source.replies_to_block is not null
			from quoted join public.messages source on quoted.quotes and source.id = quoted.in_reply_to
		) select from quoted where quoted.summary)`
	case "events":
		named := "coalesce(" + alias + ".payload ->> 'message_id', " + alias + ".payload ->> 'id')"
		return "(" + alias + ".type = 'role.undelivered' or exists (select from public.messages named_message where named_message.id = case when " +
			alias + ".type like 'message.%' and " + named + " ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then " + named + "::uuid end and " +
			undeliveredLineage("messages", "named_message", nil) + "))"
	}
	if slices.Contains(path, name) {
		return "false"
	}
	path = append(slices.Clone(path), name)
	conditions := []string{"false"}
	for index, parent := range slices.Concat(RowSecurityClasses[name].Parents, RowSecurityClasses[name].Targets) {
		if !slices.Contains(liveRowSecurityReached, parent.Table) || RowSecurityClasses[parent.Table].Unkeyed {
			continue
		}
		above := fmt.Sprintf("above_%d_%d", len(path), index)
		on := rowAlias.ReplaceAllStringFunc(parent.On, func(held string) string {
			if held == "t." {
				return alias + "."
			}
			return above + "."
		})
		conditions = append(conditions, "exists (select from "+pgx.Identifier{"public", parent.Table}.Sanitize()+" "+above+" where ("+on+") and "+undeliveredLineage(parent.Table, above, path)+")")
	}
	return "(" + strings.Join(conditions, " or ") + ")"
}
