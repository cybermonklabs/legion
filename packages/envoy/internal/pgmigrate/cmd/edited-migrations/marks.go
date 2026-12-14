package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// An object's owner is its mark: the PostgreSQL owner of the object, a role of the run
// (scratchRun). PostgreSQL keeps an object's owner through a rename, a move to another schema and a
// create or replace, so the mark follows the object and not its name, and an index and a sequence a
// column owns take their table's.

// Shared catalog-policy predicates used by marks, session lookups, and the backstop snapshot so
// extension membership and column-owned sequences have one definition across every SQL context.
const (
	// userNamespacesSQL selects OIDs of schemas outside PostgreSQL's system and toast schemas and the
	// run's schema of the check (checkSchema).
	userNamespacesSQL = `select oid from pg_catalog.pg_namespace where nspname not in ('pg_catalog', 'information_schema', 'pg_toast', '` + checkSchema + `') and nspname !~ '^pg_toast_temp_'`

	// extensionMembersSQL selects the (classid, objid) pairs of every extension member.
	extensionMembersSQL = `select classid, objid from pg_catalog.pg_depend where deptype = 'e'`

	// columnOwnedSequencesSQL selects (seq, tab, col) for every sequence (relkind 'S') owned by a
	// table column. Requiring relkind = 'S' keeps index column dependencies out of owned sequences.
	columnOwnedSequencesSQL = `select d.objid as seq, d.refobjid as tab, d.refobjsubid as col
		from pg_catalog.pg_depend d
		join pg_catalog.pg_class s on s.oid = d.objid and s.relkind = 'S'
		where d.classid = 'pg_catalog.pg_class'::regclass
			and d.refclassid = 'pg_catalog.pg_class'::regclass
			and d.objsubid = 0
			and d.refobjsubid > 0
			and d.deptype in ('a', 'i')`
)

// isExtensionMemberSQL is a SQL boolean predicate reporting whether oidExpr in catalog belongs to
// any extension.
func isExtensionMemberSQL(catalog, oidExpr string) string {
	return `exists (select from (` + extensionMembersSQL + `) e where e.classid = 'pg_catalog.` + catalog + `'::regclass and e.objid = ` + oidExpr + `)`
}

// markable lists the objects of the kinds that the records and the owner files name, outside
// pg_catalog, information_schema and every extension's members: each table, view, materialized view,
// sequence no column owns, composite type, function, type and domain. Each row is the object's
// catalog, OID, kind (relkind, prokind or typtype), schema, name, the name ALTER … OWNER TO reads,
// and its owner's role. $1 is null for every such object, or the OIDs to read.
const markable = `with
	ns as (` + userNamespacesSQL + `),
	member as (` + extensionMembersSQL + `),
	owned as (` + columnOwnedSequencesSQL + `)
	select 'pg_class', c.oid, c.relkind::text, n.nspname::text, c.relname::text, pg_catalog.format('%I.%I', n.nspname, c.relname), c.relowner
	from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where c.relnamespace in (select oid from ns) and ($1::oid[] is null or c.oid = any ($1))
		and (c.relkind in ('r', 'p', 'f', 'v', 'm', 'c') or c.relkind = 'S' and not exists (select from owned o where o.seq = c.oid))
		and not exists (select from member m where m.classid = 'pg_catalog.pg_class'::regclass and m.objid = c.oid)
	union all
	select 'pg_proc', p.oid, p.prokind::text, n.nspname::text, p.proname::text,
		pg_catalog.format('%I.%I(%s)', n.nspname, p.proname, pg_catalog.pg_get_function_identity_arguments(p.oid)), p.proowner
	from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid = p.pronamespace
	where p.pronamespace in (select oid from ns) and ($1::oid[] is null or p.oid = any ($1))
		and not exists (select from member m where m.classid = 'pg_catalog.pg_proc'::regclass and m.objid = p.oid)
	union all
	select 'pg_type', t.oid, t.typtype::text, n.nspname::text, t.typname::text, pg_catalog.format('%I.%I', n.nspname, t.typname), t.typowner
	from pg_catalog.pg_type t join pg_catalog.pg_namespace n on n.oid = t.typnamespace
	where t.typnamespace in (select oid from ns) and ($1::oid[] is null or t.oid = any ($1))
		and t.typtype in ('b', 'd', 'e', 'r') and not (t.typelem <> 0 and t.typlen = -1)
		and not exists (select from member m where m.classid = 'pg_catalog.pg_type'::regclass and m.objid = t.oid)`

// markableObject is one row of markable.
type markableObject struct {
	catalog, kind, schema, name, qualified string
	oid, owner                             uint32
}

// registry is the kind under which the records and owner files name the object.
func (o markableObject) registry() ownerKind {
	switch {
	case o.catalog == "pg_proc":
		return ownerFunction
	case o.catalog == "pg_type" || o.kind == "c":
		return ownerType
	case o.kind == "v" || o.kind == "m":
		return ownerView
	case o.kind == "S":
		return ownerSequence
	}
	return ownerTable
}

// alter is the statement that gives the object role's mark.
func (o markableObject) alter(role string) string {
	var kind string
	switch o.catalog + " " + o.kind {
	case "pg_class r", "pg_class p":
		kind = "table"
	case "pg_class f":
		kind = "foreign table"
	case "pg_class v":
		kind = "view"
	case "pg_class m":
		kind = "materialized view"
	case "pg_class S":
		kind = "sequence"
	case "pg_class c", "pg_type b", "pg_type e", "pg_type r":
		kind = "type"
	case "pg_type d":
		kind = "domain"
	case "pg_proc p":
		kind = "procedure"
	case "pg_proc a":
		kind = "aggregate"
	default:
		kind = "function"
	}
	return "alter " + kind + " " + o.qualified + " owner to " + pgx.Identifier{role}.Sanitize()
}

func (s *session) markable(oids []uint32) ([]markableObject, error) {
	return readMarkable(s.ctx, s.q(), oids)
}

func readMarkable(ctx context.Context, q querier, oids []uint32) ([]markableObject, error) {
	var filter any
	if oids != nil {
		filter = oids
	}
	rows, err := q.Query(ctx, markable, filter)
	if err != nil {
		return nil, fmt.Errorf("read the objects to mark: %w", err)
	}
	var objects []markableObject
	var o markableObject
	_, err = pgx.ForEachRow(rows, []any{&o.catalog, &o.oid, &o.kind, &o.schema, &o.name, &o.qualified, &o.owner}, func() error {
		objects = append(objects, o)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the objects to mark: %w", err)
	}
	return objects, nil
}

// sharedNames are the names, by registry kind and name, that objects of more than one schema hold.
// A record or an owner-file entry names an object by its kind and name alone, so it names the one of
// public among them, and no other: the overloads of a function, one schema's, are one name.
func sharedNames(objects []markableObject) map[ownerObject][]markableObject {
	byName := map[ownerObject][]markableObject{}
	for _, o := range objects {
		key := ownerObject{o.registry(), o.name}
		byName[key] = append(byName[key], o)
	}
	shared := map[ownerObject][]markableObject{}
	for key, named := range byName {
		for _, o := range named[1:] {
			if o.schema != named[0].schema {
				shared[key] = named
				break
			}
		}
	}
	return shared
}

// mark gives each of objects the mark of the owner that owner names for it, where it does not have
// it yet. It answers whether it gave any.
func (s *session) mark(objects []markableObject, owner func(markableObject) string) (bool, error) {
	marked := false
	for _, o := range objects {
		target := owner(o)
		if s.run.roles[target] == "" {
			target = unowned
		}
		if s.run.owner(o.owner) == target {
			continue
		}
		if err := s.asSuperuser(o.alter(s.run.roles[target])); err != nil {
			return marked, fmt.Errorf("give the objects their marks: %w", err)
		}
		marked = true
	}
	return marked, nil
}

// markBase gives each object of the base's database, before the first added file, its owner's mark.
// The records and owner files name an object by its kind and name alone, and they name the object
// of public. So an object of public takes the head's entry of its kind and name, else the base's,
// else unowned. An object the base set moved out of public takes the base's entry alone, else
// unowned: an entry that the head adds names the relation of public that an added file creates, and
// hands over no relation that the base moved out of public. Where objects of more than one schema
// hold the name (sharedNames), the entry names the one of public, and each other takes unowned.
// Then it grants the owners' roles their reads (grantReads) and gives each trigger function its
// owner's rights (definers).
func (r *scratchRun) markBase(ctx context.Context, base, head *tables.Set) error {
	s, err := r.openSession(ctx, false, "")
	if err != nil {
		return err
	}
	objects, err := s.markable(nil)
	if err == nil {
		shared := sharedNames(objects)
		_, err = s.mark(objects, func(o markableObject) string {
			kind := o.registry()
			if o.schema != "public" {
				if _, ok := shared[ownerObject{kind, o.name}]; ok {
					return unowned
				}
				return kind.owner(base, o.name)
			}
			if owner := kind.owner(head, o.name); owner != "" {
				return owner
			}
			return kind.owner(base, o.name)
		})
	}
	if err == nil {
		err = s.grantReads()
	}
	if err == nil {
		_, err = s.definers(nil)
	}
	return finishSession(s, err)
}

// giveExecutionRoles gives each function that both functions baselines list its execution role
// (executionRoles), before the first added file.
func (r *scratchRun) giveExecutionRoles(ctx context.Context, functions functionBaselines) error {
	s, err := r.openSession(ctx, false, "")
	if err != nil {
		return err
	}
	return finishSession(s, s.executionRoles(functions))
}

// finishSession commits s where err is nil, and answers err joined with what the finish failed with.
func finishSession(s *session, err error) error {
	if finishErr := s.finish(err == nil); err == nil {
		return finishErr
	}
	return err
}

// createdObjects are the objects of the kinds the records name that found adds: each takes a mark
// after the statement that created it (mark).
func (s *session) createdObjects(found []change) ([]markableObject, error) {
	var oids []uint32
	for _, catalog := range []string{"pg_class", "pg_proc", "pg_type"} {
		oids = append(oids, addedOIDs(found, catalog)...)
	}
	if len(oids) == 0 {
		return nil, nil
	}
	return s.markable(oids)
}
