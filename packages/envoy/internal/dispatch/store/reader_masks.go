package store

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// ReaderRelation describes columns eligible for migration-owned reader grants.
// Columns must also pass the deployment's independent credential exclusions.
// A MaskView is the only approved substitute for this relation's withheld actor columns.
type ReaderRelation struct {
	Name            string
	Columns         []string
	WithheldColumns []string
	MaskView        string
	oid             uint32
}

// ReaderReadMetadata inventories the complete public catalog against canonical row classes.
// It refuses unclassified relations, missing canonical relations and unfinished key migrations.
func ReaderReadMetadata(ctx context.Context, q Queryer) ([]ReaderRelation, error) {
	return readerReadMetadata(ctx, q, RowSecurityClasses)
}

func readerReadMetadata(ctx context.Context, q Queryer, classes RowSecurityList) ([]ReaderRelation, error) {
	keyRelations, err := readKeyCatalog(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := checkKeyCensus(classes, keyRelations); err != nil {
		return nil, err
	}
	expanded := maps.Clone(classes)
	for name := range keyRelations {
		if _, known := expanded[name]; known || name == "events_reader" {
			continue
		}
		table, _, known := effectiveRowSecurityTable(classes, keyRelations, name)
		if !known {
			return nil, keyNotHeld(name, "relation has no row security class")
		}
		expanded[name] = table
	}
	classes = expanded
	rows, err := q.Query(ctx, `with recursive json_types(oid) as (
		select oid from pg_catalog.pg_type where oid in ('pg_catalog.json'::regtype,'pg_catalog.jsonb'::regtype)
		union select t.oid from pg_catalog.pg_type t join json_types nested on t.typbasetype=nested.oid or t.typelem=nested.oid
	) select c.oid,c.relname,c.relkind::text,coalesce(parent.relname,''),a.attname,
		exists(select 1 from json_types j where j.oid=a.atttypid)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid=c.relnamespace
		join pg_catalog.pg_attribute a on a.attrelid=c.oid and a.attnum>0 and not a.attisdropped
		left join pg_catalog.pg_inherits i on i.inhrelid=c.oid
		left join pg_catalog.pg_class parent on parent.oid=i.inhparent
		where n.nspname='public' and c.relkind in ('r','p','v','m','f')
		and not exists(select 1 from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.deptype='e')
		order by c.relname,a.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read login: inventory relations: %w", err)
	}
	type catalogRelation struct {
		ReaderRelation
		kind   string
		parent string
		all    []string
	}
	var catalog []catalogRelation
	for rows.Next() {
		var oid uint32
		var name, kind, parent, column string
		var jsonColumn bool
		if err := rows.Scan(&oid, &name, &kind, &parent, &column, &jsonColumn); err != nil {
			rows.Close()
			return nil, err
		}
		if len(catalog) == 0 || catalog[len(catalog)-1].Name != name {
			catalog = append(catalog, catalogRelation{ReaderRelation: ReaderRelation{Name: name, oid: oid}, kind: kind, parent: parent})
		}
		relation := &catalog[len(catalog)-1]
		relation.all = append(relation.all, column)
		table, known := classes[name]
		if name == "events_reader" {
			relation.Columns = append(relation.Columns, column)
		} else if !known || table.View || table.Class == RowSecurityServer || readerWithholdsColumn(name, column, jsonColumn) {
			relation.WithheldColumns = append(relation.WithheldColumns, column)
		} else {
			relation.Columns = append(relation.Columns, column)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(catalog))
	result := make([]ReaderRelation, 0, len(catalog))
	for _, relation := range catalog {
		seen[relation.Name] = true
		if relation.Name == "events_reader" {
			if relation.kind != "v" {
				return nil, fmt.Errorf("read login: public.events_reader is not a view")
			}
			result = append(result, relation.ReaderRelation)
			continue
		}
		table, ok := classes[relation.Name]
		if !ok {
			return nil, fmt.Errorf("read login: unclassified relation public.%s", relation.Name)
		}
		if relation.kind != "r" && relation.kind != "p" && relation.kind != "v" {
			return nil, fmt.Errorf("read login: unsupported relation kind %s on public.%s", relation.kind, relation.Name)
		}
		if table.View != (relation.kind == "v") || table.PartitionOf != relation.parent && !(table.Retirable && relation.parent == "") {
			return nil, fmt.Errorf("read login: changed relation kind or partition parent on public.%s", relation.Name)
		}
		if _, err := readerPredicate(classes, relation.Name, ""); err != nil {
			return nil, err
		}
		if !table.View {
			for _, column := range RowSecurityColumns(classes, relation.Name) {
				if !slices.Contains(relation.all, column.Name) {
					return nil, fmt.Errorf("read login: public.%s lacks stored key column %s", relation.Name, column.Name)
				}
			}
		}
		if relation.Name == "events" {
			relation.MaskView = "events_reader"
		}
		result = append(result, relation.ReaderRelation)
	}
	for name, table := range classes {
		if seen[name] || table.Retirable && table.PartitionOf != "" && seen[table.PartitionOf] {
			continue
		}
		return nil, fmt.Errorf("read login: canonical relation public.%s is missing", name)
	}
	return result, nil
}

func readerWithholdsColumn(table, column string, jsonColumn bool) bool {
	if jsonColumn {
		return true
	}
	switch table {
	case "merge_bot_groups", "merge_bot_merges", "merge_bot_queue_reads", "merge_bot_run_causes", "merge_bot_stagings", "merge_bot_staging_pushes", "merge_bot_staging_cancels", "merge_window_code_owners", "merge_window_merge_groups", "merge_window_repositories":
		return column != "repo" && column != "size" && column != "queue_entries" && column != "queue_cap"
	case "agent_sessions":
		if column == "target_project_keys" {
			return true
		}
	case "event_message_ids":
		if column == "message_id_value" {
			return true
		}
	}
	switch column {
	case "actor", "author", "authors", "who", "made_by", "created_by", "updated_by", "added_by", "edited_by", "deleted_by", "resolved_by", "claimed_by", "recorded_by", "requested_by", "asked_by", "answered_by", "last_actor", "last_person", "last_editor", "editors", "actor_kind", "actor_id", "caller_kind", "caller_id", "act_session", "session", "session_id", "resolved_session_id", "sessions", "published_session", "status_session", "published_status_session", "owner", "parties", "subject_parties",
		"writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project",
		"reader_person", "copied_reader_people", "copied_project_keys", "copied_parties", "target_parties", "previous_project_key", "previous_parties",
		"target", "addressee", "destination", "writer", "dedupe_id", "event_owner", "published_destinations", "owed_keys", "publish_error",
		"person", "login", "kept_by", "author_login", "asked_of", "asked_of_by", "maker_key", "maker_project_key", "step_session", "card_person":
		return true
	}
	return false
}

// ReaderMaskSQL renders a migration-owned events_reader view with explicit public-only predicates.
// The migration must run as the table owner; the view deliberately does not use security_invoker.
// No function or grant is installed by this renderer.
func ReaderMaskSQL(ctx context.Context, q Queryer) (string, error) {
	return readerMaskSQL(ctx, q, RowSecurityClasses)
}

func readerMaskSQL(ctx context.Context, q Queryer, classes RowSecurityList) (string, error) {
	metadata, err := readerReadMetadata(ctx, q, classes)
	if err != nil {
		return "", err
	}
	for _, relation := range metadata {
		if relation.Name == "events" {
			return readerMaskDefinition(classes)
		}
	}
	return "", fmt.Errorf("read login: events table is missing")
}

func readerMaskDefinition(classes RowSecurityList) (string, error) {
	session, ok := classes["agent_sessions"]
	if !ok || session.View || session.Unkeyed || session.Class != RowSecurityOwned {
		return "", fmt.Errorf("read login: immutable agent_sessions project metadata is unavailable")
	}
	predicate, err := readerPredicate(classes, "events", "e")
	if err != nil {
		return "", err
	}
	sessionKey := pgx.Identifier{"session", session.KeyColumn()}.Sanitize()
	return `create view public.events_reader with (security_barrier=true, security_invoker=false) as
		select e.id,e.issue_key,e.seq,e.type,
		pg_catalog.jsonb_build_object('kind',e.actor->>'kind','id',case
			when e.actor->>'kind'='session' and not exists (
				select 1 from public.agent_sessions session join public.projects session_project
				on session_project.key=` + sessionKey + ` and session_project.visibility='public'
				where session.id=e.actor->>'id' and session.owner is null) then ''
			else e.actor->>'id' end) as actor,
		e.created_at,e.artifact_id,e.project_key
		from public.events e where ` + predicate + ";\n", nil
}

func checkReaderMask(ctx context.Context, q Queryer, expected rowSecurityExpectedRelation) error {
	if expected.Kind != "v" || expected.ViewDefinition == "" ||
		!slices.Equal(expected.ViewOptions, []string{"security_barrier=true", "security_invoker=false"}) {
		return fmt.Errorf("read login: generated mask view expectation is absent or unsafe")
	}
	var actual keyRelation
	var sameOwner bool
	if err := q.QueryRow(ctx, `select v.relkind::text,
		case when v.relkind='v' then pg_catalog.pg_get_viewdef(v.oid,false) else '' end,
		coalesce(array(select opt from unnest(v.reloptions) opt order by opt collate "C"),'{}'::text[]),
		v.relowner=e.relowner
		from pg_catalog.pg_class v cross join pg_catalog.pg_class e
		where v.oid='public.events_reader'::regclass and e.oid='public.events'::regclass`).Scan(&actual.kind, &actual.viewDefinition, &actual.viewOptions, &sameOwner); err != nil {
		return fmt.Errorf("read login: inspect mask view: %w", err)
	}
	if !sameOwner {
		return fmt.Errorf("read login: events_reader is not owned by the events table owner")
	}
	if err := checkExpectedView("events_reader", &actual, expected, false); err != nil {
		return fmt.Errorf("read login: %w", err)
	}
	return nil
}
