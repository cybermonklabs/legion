package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// liveRowSecurityKeyFills repairs the rows that a summary of undelivered notes reaches, once every table has had its
// fill. A summary, its replies, their deliveries, their events and the notes about those events copy from each other in
// that order, so the notes come last of these, and their fill carries each repair around the loop.
func liveRowSecurityKeyFills(existing []keyFill) []keyFill {
	order := []string{"messages", "message_deliveries", "events", "outbox_role_undelivered_notes"}
	for _, fill := range existing {
		if slices.Contains(liveRowSecurityReached, fill.table) && !slices.Contains(order, fill.table) {
			order = append(order, fill.table)
		}
	}
	fills := []keyFill{{table: "messages", progress: "messages_undelivered_identities", run: fillUndeliveredIdentities}}
	for _, name := range order {
		table := RowSecurityClasses[name]
		if table.Unkeyed || table.View || table.PartitionOf != "" || table.Surface != "" && !table.Activated || !table.HasTargets() || len(table.CustomKeyColumns) != 0 {
			continue
		}
		fill := keyFill{table: name, progress: name + "_undelivered_copies", run: fillUndeliveredCopies(name)}
		if name == "outbox_role_undelivered_notes" {
			fill.progress, fill.run = "outbox_role_undelivered_notes_copies", fillUndeliveredNotes
		}
		fills = append(fills, fill)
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
		stale, err := undeliveredCopiesStale(name)
		if err != nil {
			return 0, err
		}
		return refreshCopiedRows(ctx, tx, name, "t.ctid >= $1::tid and t.ctid < $2::tid and "+stale, first, past)
	}
}

// undeliveredCopiesStale is whether a row, t, that a summary reaches lacks a copy that its sources now give it.
func undeliveredCopiesStale(name string) (string, error) {
	copies, err := RowSecurityClasses.accumulatedCopies(name)
	if err != nil {
		return "", err
	}
	// accumulatedCopies keeps the null of a row that waits for a source, so a source that is ready and adds no project
	// changes none of its columns. The stamp drops that null when it writes the unfilled row again.
	stale := []string{"(" + RowSecurityClasses.unfilledRow(name, "t") + ") and array_position(t.copied_project_keys, null) is not null and (" + RowSecurityClasses.copiedSourcesReady(name) + ")"}
	for _, column := range copies {
		stale = append(stale, "t."+column.name+" is distinct from "+column.accumulated)
	}
	return "case when " + undeliveredLineage(name, "t", nil) + " then " + strings.Join(stale, " or ") + " else false end", nil
}

// fillUndeliveredNotes refreshes the span's notes that are behind their events, and in the same batch what copies from
// them: the summaries that name them, the replies that quote those, and the deliveries and events of each. An event
// repaired here can be the source of another note. The next walk of the notes finds that one, so the fill ends once no
// note is behind, and no round reads the whole event log.
func fillUndeliveredNotes(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
	stale, err := undeliveredCopiesStale("outbox_role_undelivered_notes")
	if err != nil {
		return 0, err
	}
	var sources []int64
	var roles, messages []string
	if err := tx.QueryRow(ctx, `with recursive note as materialized (
			select t.event_id, t.role, t.message_id from public.outbox_role_undelivered_notes t
			where t.ctid >= $1::tid and t.ctid < $2::tid and `+stale+`
		), reached as (
			select note.message_id as id from note where note.message_id is not null
			union
			select reply.id from reached join public.messages reply on reply.in_reply_to = reached.id
			where reply.replies_to_quote is not null or reply.replies_to_block is not null
		) select array(select event_id from note order by event_id, role), array(select role from note order by event_id, role),
			array(select id::text from reached)`, first, past).Scan(&sources, &roles, &messages); err != nil {
		return 0, fmt.Errorf("read the undelivered notes that are behind their events: %w", err)
	}
	if len(sources) == 0 {
		return 0, nil
	}
	if err := lockCopiedItemOwners(ctx, tx, "messages", messages); err != nil {
		return 0, err
	}
	changed, err := refreshUndeliveredCopies(ctx, tx, "outbox_role_undelivered_notes",
		"(t.event_id, t.role) in (select * from unnest($1::bigint[], $2::text[]))", sources, roles)
	if err != nil || len(messages) == 0 {
		return changed, err
	}
	if _, err := refreshUndeliveredCopies(ctx, tx, "messages", "t.id = any($1::uuid[])", messages); err != nil {
		return 0, err
	}
	if _, err := refreshUndeliveredCopies(ctx, tx, "message_deliveries", "t.message_id = any($1::uuid[])", messages); err != nil {
		return 0, err
	}
	var events []int64
	if err := tx.QueryRow(ctx, `with recursive reached as (
			select event.id from public.events event
			where event.type like 'message.%' and coalesce(event.payload ->> 'message_id', event.payload ->> 'id') = any($1::text[])
			union
			select record.id from reached join public.events record
				on record.type = 'role.undelivered' and record.payload ->> 'event_id' = reached.id::text
		) select array(select id from reached)`, messages).Scan(&events); err != nil {
		return 0, fmt.Errorf("read the events of the messages that name undelivered notes: %w", err)
	}
	if _, err := refreshUndeliveredCopies(ctx, tx, "events", "t.id = any($1::bigint[])", events); err != nil {
		return 0, err
	}
	return changed, nil
}

// refreshUndeliveredCopies refreshes rows of name until none is stale, since one of them can copy from another.
func refreshUndeliveredCopies(ctx context.Context, tx pgx.Tx, name, rows string, args ...any) (int64, error) {
	stale, err := undeliveredCopiesStale(name)
	if err != nil {
		return 0, err
	}
	var total int64
	for {
		changed, err := refreshCopiedRows(ctx, tx, name, "("+rows+") and "+stale, args...)
		if err != nil || changed == 0 {
			return total, err
		}
		total += changed
	}
}

var rowAlias = regexp.MustCompile(`\b[tp]\.`)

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
