package pgmigrate

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// questionTupleTriggers are the question map's three triggers of graph_tuples, by name, each with
// its definition as 20261203165025_question_revisions_graph_tuples_triggers creates it and
// pg_get_triggerdef prints it, captured on PostgreSQL 18.6 under the search_path "$user", public.
// All three run graph_tuples_question_revisions. The inserted trigger runs after an insert only
// for a row whose kind is copied_from and whose to_kind is ask (its when clause), and the other two
// run only after an update or a delete, so an insert none of whose rows is a copied_from tuple to
// an ask runs none of them. boundedWrites admits a bounded insert into graph_tuples beside them
// where it proves that much of the migration's writes (questionTriggersUnfired). It reads no when
// clause: it compares each definition whole, so a trigger defined in any other way is refused.
//
// They are not entries of reviewedTriggers. An entry admits every bounded write beside its
// trigger, a copied_from tuple to an ask among them, and for such a tuple
// graph_tuples_question_revisions moves the revisions of every document whose document_blocks
// rows hold the tuple's from node: a fan-out with no fixed bound, and no person has approved one.
var questionTupleTriggers = map[string]string{
	"graph_tuples_question_revisions_changed":  "CREATE TRIGGER graph_tuples_question_revisions_changed AFTER UPDATE ON public.graph_tuples FOR EACH ROW WHEN ((((old.kind = 'copied_from'::text) AND (old.to_kind = 'ask'::text)) OR ((new.kind = 'copied_from'::text) AND (new.to_kind = 'ask'::text)))) EXECUTE FUNCTION graph_tuples_question_revisions()",
	"graph_tuples_question_revisions_deleted":  "CREATE TRIGGER graph_tuples_question_revisions_deleted AFTER DELETE ON public.graph_tuples FOR EACH ROW WHEN (((old.kind = 'copied_from'::text) AND (old.to_kind = 'ask'::text))) EXECUTE FUNCTION graph_tuples_question_revisions()",
	"graph_tuples_question_revisions_inserted": "CREATE TRIGGER graph_tuples_question_revisions_inserted AFTER INSERT ON public.graph_tuples FOR EACH ROW WHEN (((new.kind = 'copied_from'::text) AND (new.to_kind = 'ask'::text))) EXECUTE FUNCTION graph_tuples_question_revisions()",
}

// questionColumns are the columns of graph_tuples the inserted question trigger's when clause
// compares, in the order it names them, each with the one value it compares the column to: the
// trigger runs for a row only where every column holds its value.
var questionColumns = [...]struct{ name, value string }{{"kind", "copied_from"}, {"to_kind", "ask"}}

// questionTuplesQuery, Catalog read 10, reads by a table's oid the names of its enabled triggers,
// as Catalog read 8 names them, the definition of each, in the same order, and whether its columns
// kind and to_kind both compare by a deterministic collation. pg_get_triggerdef prints a function's
// name with its schema where the search_path would not find it without one, so the read runs in the
// census's transaction, under the search_path the census resolves every name under. It reads the
// trigger by the catalog's own snapshot, which can be newer than the transaction's, and answers
// null for a trigger dropped since; the read gives that as an empty text, which is no definition
// the census holds. A column of no collation, or one the table does not have, reads as not
// deterministic. It resolves no name.
const questionTuplesQuery = `with defined as (
		select t.tgname::text as name, coalesce(pg_get_triggerdef(t.oid), '') as definition
		from pg_trigger t
		where t.tgrelid = $1::oid and not t.tgisinternal and t.tgenabled <> 'D'
	)
	select coalesce((select array_agg(name order by name) from defined), '{}'),
		coalesce((select array_agg(definition order by name) from defined), '{}'),
		coalesce((select count(*) = 2 and bool_and(c.collisdeterministic) from pg_attribute a
			join pg_collation c on c.oid = a.attcollation
			where a.attrelid = $1::oid and a.attname in ('kind', 'to_kind') and not a.attisdropped), false)`

// relationKindQuery, Catalog read 11, reads the relkind of the relation the name $1 resolves to,
// and its oid, by which Catalog read 8 reads the keys of a table an update writes (questionWrite),
// Catalog reads 14 and 13 read the code and the referencing keys of a table the writes reach
// (reachOf), and Catalog read 14 reads the code of a table a statement reads (earlierRuns): an
// empty text and 0 where the name resolves to none or Postgres refuses it. It resolves the name,
// so it reads only in the migration's catalog (relationOf).
const relationKindQuery = `select coalesce((select c.relkind::text from pg_class c where c.oid = to_regclass($1)), ''),
	coalesce(to_regclass($1)::oid, 0::oid)`

// routineNamesQuery, Catalog read 12, says whether pg_catalog holds a routine, a function or a
// procedure, whose name is $1, and whether another schema does (codeChange, runs). It resolves no
// name, so it reads in the census's transaction, the catalog as it stands before any pending
// migration applies.
const routineNamesQuery = `select exists (select from pg_proc where proname = $1 and pronamespace = 'pg_catalog'::regnamespace),
	exists (select from pg_proc where proname = $1 and pronamespace <> 'pg_catalog'::regnamespace)`

// referencingKeysQuery, Catalog read 13, reads by a table's oid each foreign key that references
// the table with an action that writes the key's own table, a cascade, a set null or a set default
// on a delete or on an update of the row it references (reachOf): for each, in one order, the
// relname of the key's table, that relname after its schema and a dot where the schema is not
// public (as writtenName names a written table), the table's oid, the key's name, and its
// confdeltype and confupdtype. It resolves no name.
const referencingKeysQuery = `with referencing as (
		select r.relname::text as relname,
			case when n.nspname = 'public' then r.relname::text else n.nspname::text || '.' || r.relname::text end as name,
			f.conrelid as oid, f.conname::text as key, f.confdeltype::text as on_delete, f.confupdtype::text as on_update
		from pg_constraint f
		join pg_class r on r.oid = f.conrelid
		join pg_namespace n on n.oid = r.relnamespace
		where f.contype = 'f' and f.confrelid = $1::oid
			and (f.confdeltype in ('c', 'n', 'd') or f.confupdtype in ('c', 'n', 'd'))
	)
	select coalesce((select array_agg(relname order by name, key) from referencing), '{}'),
		coalesce((select array_agg(name order by name, key) from referencing), '{}'),
		coalesce((select array_agg(oid order by name, key) from referencing), '{}'),
		coalesce((select array_agg(key order by name, key) from referencing), '{}'),
		coalesce((select array_agg(on_delete order by name, key) from referencing), '{}'),
		coalesce((select array_agg(on_update order by name, key) from referencing), '{}')`

// tableCodeQuery, Catalog read 14, reads by a table's oid the code the catalog holds that a write
// of the table runs (reachOf): its enabled triggers, without those a foreign key makes
// (tgisinternal), by name, each with its tgtype, which holds its timing and its events; the
// columns of each UPDATE OF that names no generated column, as (trigger, column) pairs, so a
// trigger whose UPDATE OF names a generated column reads as one of every update; whether the table
// has a rule and row-level security, whether it is a partition or inherits from another table
// (pg_inherits), and whether it is partitioned or another table inherits from it; and, for its
// defaults, its checks, its generated columns and its policies, the first routine one of them
// calls that is outside pg_catalog or is one of $2, the routines of pg_catalog that run SQL or a
// type's input and domain checks (catalogCallers), each of which the read names after pg_catalog
// and a dot, "" where none does.
// The census reads no code of a partition or a child: a write of its parent can run it, so a
// parent's writes are unbounded (tableCode.unbounded). The defaults and the checks of the table
// include those of each domain the type of a column is or holds: the domain under a domain, an
// array's element, a range's subtype, a multirange's range and a composite type's attributes, to
// the end of the chain. A stored expression names each function it calls by oid, as ":funcid
// <oid>", and each operator's function as ":opfuncid <oid>"; a text of the expression that holds
// those words reads as a call too, which only refuses more. No row answers a table the catalog
// does not hold. It resolves no name.
const tableCodeQuery = `with recursive triggers as (
		select t.tgname::text as name, t.tgtype::integer as type, t.tgattr
		from pg_trigger t
		where t.tgrelid = $1::oid and not t.tgisinternal and t.tgenabled <> 'D'
	), columns as (
		select t.name, a.attname::text as column_name, a.attnum
		from triggers t join pg_attribute a on a.attrelid = $1::oid and a.attnum = any (t.tgattr)
		where not exists (select from pg_attribute g where g.attrelid = $1::oid and g.attnum = any (t.tgattr) and g.attgenerated <> '')
	), types(type) as (
		select a.atttypid from pg_attribute a where a.attrelid = $1::oid and a.attnum > 0 and not a.attisdropped
		union
		select under.type
		from types d join pg_type t on t.oid = d.type
		cross join lateral (
			select t.typbasetype where t.typtype = 'd'
			union all select t.typelem where t.typelem <> 0
			union all select r.rngsubtype from pg_range r where r.rngtypid = t.oid
			union all select r.rngtypid from pg_range r where r.rngmultitypid = t.oid
			union all select a.atttypid from pg_attribute a where t.typtype = 'c' and a.attrelid = t.typrelid and a.attnum > 0 and not a.attisdropped
		) under(type)
	), expressions as (
		select case when a.attgenerated = '' then 'default' else 'generated' end as kind, d.adbin::text as tree
		from pg_attrdef d join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
		where d.adrelid = $1::oid and not a.attisdropped
		union all
		select 'check', c.conbin::text from pg_constraint c where c.conrelid = $1::oid and c.contype = 'c'
		union all
		select 'policy', coalesce(p.polqual::text, '') || ' ' || coalesce(p.polwithcheck::text, '') from pg_policy p where p.polrelid = $1::oid
		union all
		select 'default', t.typdefaultbin::text from pg_type t where t.oid in (select type from types) and t.typdefaultbin is not null
		union all
		select 'check', c.conbin::text from pg_constraint c where c.contypid in (select type from types) and c.contype = 'c'
	), outside as (
		select e.kind, min(case when p.pronamespace = 'pg_catalog'::regnamespace then 'pg_catalog.' else '' end || p.proname::text) as routine
		from expressions e
		cross join lateral regexp_matches(e.tree, ':(?:op)?funcid ([0-9]+)', 'g') m
		join pg_proc p on p.oid = m[1]::oid
		where p.pronamespace <> 'pg_catalog'::regnamespace or p.proname = any ($2::text[])
		group by e.kind
	)
	select coalesce((select array_agg(name order by name) from triggers), '{}'),
		coalesce((select array_agg(type order by name) from triggers), '{}'),
		coalesce((select array_agg(name order by name, attnum) from columns), '{}'),
		coalesce((select array_agg(column_name order by name, attnum) from columns), '{}'),
		exists (select from pg_rewrite w where w.ev_class = r.oid),
		r.relrowsecurity,
		r.relispartition or exists (select from pg_inherits i where i.inhrelid = r.oid),
		r.relkind = 'p' or exists (select from pg_inherits i where i.inhparent = r.oid),
		coalesce((select routine from outside where kind = 'default'), ''),
		coalesce((select routine from outside where kind = 'check'), ''),
		coalesce((select routine from outside where kind = 'generated'), ''),
		coalesce((select routine from outside where kind = 'policy'), '')
	from pg_class r where r.oid = $1::oid`

// shapeFactsQuery, Catalog read 15, says what of the catalog the routines of reviewedShapes rest on
// does not hold, each fact in words, sorted; none where all of it holds (readWhole). The shapes are
// typed by their arguments and answers and by the columns of artifact_reviews they read, so each
// built-in they run, worked out by hand from those types, is held by its signature, and must be
// pg_catalog's own, of an oid below 16384, the first a database gives an object it makes:
//
//   - artifact_reviews, as the name resolves, is an ordinary table without row-level security, and
//     each column the shapes read is of the type they were reviewed over;
//   - regexp_match(text, text), which the named version matches a reason with; min(integer), the
//     carried version's answer; <(integer, integer), the named version's bound; =(integer,
//     integer), =(uuid, uuid), =(text, text) and ->>(jsonb, text), the carried version's
//     comparisons of versions, documents, states and actors, nullif's among them; and its sort's
//     <(boolean, boolean), >(bigint, bigint), >(timestamptz, timestamptz) and >(uuid, uuid), through
//     the default btree class of each type sorted; and ~~(text, text), the LIKE by which
//     reviewedBackfill matches a review's reason;
//   - text's input and output and integer's input (textin, textout, int4in): each constant is
//     text by textin, and the named version's cast of its match to integer converts by output and
//     input, since pg_cast holds no cast from text to integer; LIMIT 1's cast of an integer to
//     bigint, int8(integer); and text[]'s subscript, array_subscript_handler, which the match's [1]
//     runs;
//   - and no operator, cast, btree class or aggregate outside pg_catalog, or of an oid above the
//     built-ins, takes one of the types the shapes use, and no function there has the name of one
//     they call (regexp_match, min), whatever its language or its function's: Postgres can pick
//     such an object for a call, an operator, a cast or a sort of the shapes.
//
// It resolves artifact_reviews by name, so it reads only in the migration's catalog.
const shapeFactsQuery = `with reviewed(type) as (
		select unnest(array['pg_catalog.int4', 'pg_catalog.text', 'pg_catalog.uuid', 'pg_catalog.jsonb', 'pg_catalog.int8',
			'pg_catalog.timestamptz', 'pg_catalog.bool', 'pg_catalog._text']::regtype[])::oid
	), columns(name, type) as (
		values ('artifact_id', 'pg_catalog.uuid'::regtype), ('version', 'pg_catalog.int4'::regtype), ('state', 'pg_catalog.text'::regtype),
			('actor', 'pg_catalog.jsonb'::regtype), ('reason', 'pg_catalog.text'::regtype), ('event_seq', 'pg_catalog.int8'::regtype),
			('created_at', 'pg_catalog.timestamptz'::regtype), ('id', 'pg_catalog.uuid'::regtype)
	), routines(signature) as (
		values ('pg_catalog.regexp_match(text, text)'), ('pg_catalog.min(integer)')
	), operators(signature) as (
		values ('pg_catalog.<(integer, integer)'), ('pg_catalog.=(integer, integer)'), ('pg_catalog.=(uuid, uuid)'),
			('pg_catalog.=(text, text)'), ('pg_catalog.->>(jsonb, text)'), ('pg_catalog.<(boolean, boolean)'),
			('pg_catalog.>(bigint, bigint)'), ('pg_catalog.>(timestamp with time zone, timestamp with time zone)'), ('pg_catalog.>(uuid, uuid)'),
			('pg_catalog.~~(text, text)')
	), sorted(type) as (
		values ('pg_catalog.bool'::regtype), ('pg_catalog.int8'::regtype), ('pg_catalog.timestamptz'::regtype), ('pg_catalog.uuid'::regtype)
	), facts(fact) as (
		select 'artifact_reviews is no ordinary table without row-level security'
		where not exists (select from pg_class c where c.oid = to_regclass('artifact_reviews') and c.relkind = 'r' and not c.relrowsecurity)
		union all
		select format('the column %s of artifact_reviews is not of the type %s', l.name, l.type) from columns l
		where not exists (select from pg_attribute a where a.attrelid = to_regclass('artifact_reviews') and a.attname = l.name
			and not a.attisdropped and a.atttypid = l.type::oid)
		union all
		select format('%s is no built-in routine of pg_catalog', r.signature) from routines r
		where not exists (select from pg_proc p where p.oid = to_regprocedure(r.signature) and p.pronamespace = 'pg_catalog'::regnamespace and p.oid < 16384)
		union all
		select format('%s is no built-in operator of pg_catalog', o.signature) from operators o
		where not exists (select from pg_operator p where p.oid = to_regoperator(o.signature) and p.oprnamespace = 'pg_catalog'::regnamespace and p.oid < 16384)
		union all
		select format('the default btree operator class of %s is no built-in one of pg_catalog', s.type) from sorted s
		where not exists (select from pg_opclass c join pg_am m on m.oid = c.opcmethod
			where m.amname = 'btree' and c.opcdefault and c.opcintype = s.type::oid and c.opcnamespace = 'pg_catalog'::regnamespace and c.oid < 16384)
		union all
		select 'text does not read and print by pg_catalog.textin and pg_catalog.textout, or integer read by pg_catalog.int4in'
		where not exists (select from pg_type t where t.oid = 'pg_catalog.text'::regtype
				and t.typinput = 'pg_catalog.textin(cstring)'::regprocedure and t.typoutput = 'pg_catalog.textout(text)'::regprocedure)
			or not exists (select from pg_type t where t.oid = 'pg_catalog.int4'::regtype and t.typinput = 'pg_catalog.int4in(cstring)'::regprocedure)
		union all
		select 'a cast from text to integer exists, where the census reads the conversion by output and input'
		where exists (select from pg_cast c where c.castsource = 'pg_catalog.text'::regtype and c.casttarget = 'pg_catalog.int4'::regtype)
		union all
		select 'the cast from integer to bigint is not the built-in pg_catalog.int8(integer)'
		where not exists (select from pg_cast c where c.castsource = 'pg_catalog.int4'::regtype and c.casttarget = 'pg_catalog.int8'::regtype
			and c.oid < 16384 and c.castfunc = 'pg_catalog.int8(integer)'::regprocedure)
		union all
		select 'text[] does not subscript by pg_catalog.array_subscript_handler'
		where not exists (select from pg_type t where t.oid = 'pg_catalog._text'::regtype
			and t.typsubscript = 'pg_catalog.array_subscript_handler(internal)'::regprocedure)
		union all
		select format('the operator %s.%s(%s, %s), outside pg_catalog, takes a type the reviewed shapes use', n.nspname, o.oprname, o.oprleft::regtype, o.oprright::regtype)
		from pg_operator o join pg_namespace n on n.oid = o.oprnamespace
		where (n.nspname <> 'pg_catalog' or o.oid >= 16384) and (o.oprleft in (select type from reviewed) or o.oprright in (select type from reviewed))
		union all
		select format('the cast from %s to %s, outside pg_catalog, takes a type the reviewed shapes use', c.castsource::regtype, c.casttarget::regtype)
		from pg_cast c
		where c.oid >= 16384 and (c.castsource in (select type from reviewed) or c.casttarget in (select type from reviewed))
		union all
		select format('the btree operator class %s.%s, outside pg_catalog, indexes a type the reviewed shapes use', n.nspname, c.opcname)
		from pg_opclass c join pg_am m on m.oid = c.opcmethod join pg_namespace n on n.oid = c.opcnamespace
		where m.amname = 'btree' and (n.nspname <> 'pg_catalog' or c.oid >= 16384) and c.opcintype in (select type from reviewed)
		union all
		select format('the aggregate %s, outside pg_catalog, takes a type the reviewed shapes use', p.oid::regprocedure) from pg_proc p
		where p.prokind = 'a' and (p.pronamespace <> 'pg_catalog'::regnamespace or p.oid >= 16384)
			and p.proargtypes::oid[] && array(select type from reviewed)
		union all
		select format('the routine %s, outside pg_catalog, has the name of a built-in the reviewed shapes call', p.oid::regprocedure) from pg_proc p
		where p.proname in ('regexp_match', 'min') and (p.pronamespace <> 'pg_catalog'::regnamespace or p.oid >= 16384)
	)
	select coalesce(array_agg(fact order by fact), '{}') from facts`

// eventTriggersQuery, Catalog read 16, names the enabled event triggers of every event, sorted,
// "" where there are none (codeChange): unlike ddlEventTriggersQuery, which reads only those that
// run on the catalog-only statements, it reads table_rewrite's too, since each runs code of its own
// that can call a routine by its name. It resolves no name.
const eventTriggersQuery = `select coalesce(string_agg(evtname, ', ' order by evtname), '') from pg_event_trigger where evtenabled <> 'D'`

// operatorsNamedQuery, Catalog read 17, names the first operator whose name is $1 that is outside
// pg_catalog or of an oid above the built-ins, as schema.name(left, right), "" where there is none
// (operatorNamed). It resolves no name.
const operatorsNamedQuery = `select coalesce(min(format('%s.%s(%s, %s)', n.nspname, o.oprname, o.oprleft::regtype, o.oprright::regtype)), '')
	from pg_operator o join pg_namespace n on n.oid = o.oprnamespace
	where o.oprname = $1 and (o.oprnamespace <> 'pg_catalog'::regnamespace or o.oid >= 16384)`

// columnTypesQuery, Catalog read 18, reads by a table's oid its columns, in their order, each with
// its type's oid, its type as format_type prints it and whether that type is a built-in of
// pg_catalog: of an oid below 16384, the first a database gives an object it makes, in pg_catalog,
// and no domain (columnTypesOf). It also names each cast, operator and operator class outside the
// built-ins, outside pg_catalog or of an oid of 16384 or above, that takes the table's row type or
// an array of it, sorted and joined with "and", "" where none does. It resolves no name.
const columnTypesQuery = `select coalesce(array_agg(a.attname::text order by a.attnum), '{}'),
	coalesce(array_agg(a.atttypid order by a.attnum), '{}'),
	coalesce(array_agg(format_type(a.atttypid, null) order by a.attnum), '{}'),
	coalesce(array_agg(t.oid < 16384 and t.typnamespace = 'pg_catalog'::regnamespace and t.typtype <> 'd' order by a.attnum), '{}'),
	coalesce((with row_types as (
			select r.reltype as oid from pg_class r where r.oid = $1::oid and r.reltype <> 0
			union all select rt.typarray from pg_class r join pg_type rt on rt.oid = r.reltype where r.oid = $1::oid and rt.typarray <> 0
		), taken as (
			select format('the cast from %s to %s', c.castsource::regtype, c.casttarget::regtype) as what from pg_cast c
				where c.oid >= 16384 and (c.castsource in (select oid from row_types) or c.casttarget in (select oid from row_types))
			union all select format('the operator %s.%s(%s, %s)', n.nspname, o.oprname, o.oprleft::regtype, o.oprright::regtype)
				from pg_operator o join pg_namespace n on n.oid = o.oprnamespace
				where (o.oprnamespace <> 'pg_catalog'::regnamespace or o.oid >= 16384)
					and (o.oprleft in (select oid from row_types) or o.oprright in (select oid from row_types))
			union all select format('the operator class %s.%s', n.nspname, c.opcname) from pg_opclass c join pg_namespace n on n.oid = c.opcnamespace
				where (c.opcnamespace <> 'pg_catalog'::regnamespace or c.oid >= 16384) and c.opcintype in (select oid from row_types)
		) select string_agg(what, ' and ' order by what) from taken), '')
	from pg_attribute a join pg_type t on t.oid = a.atttypid
	where a.attrelid = $1::oid and a.attnum > 0 and not a.attisdropped`

// builtinTypeQuery, Catalog read 19, says whether the type name $1 resolves to a built-in of
// pg_catalog, as Catalog read 18 judges a column's type, and to the type of which oid; false and 0
// where it resolves to none or Postgres refuses it (builtinType). It resolves the name, so it
// reads only in the migration's catalog.
const builtinTypeQuery = `select coalesce((select t.oid < 16384 and t.typnamespace = 'pg_catalog'::regnamespace and t.typtype <> 'd'
	from pg_type t where t.oid = to_regtype($1)), false), coalesce(to_regtype($1)::oid, 0::oid)`

// outsideCastQuery, Catalog read 20, names the first cast the catalog holds outside the built-ins,
// of an oid of 16384 or above, from one built-in type of pg_catalog to another, as Catalog read 18
// judges a type, as "source to target", "" where there is none (outsideCast). It resolves no name.
const outsideCastQuery = `select coalesce(min(format('%s to %s', c.castsource::regtype, c.casttarget::regtype)), '')
	from pg_cast c join pg_type s on s.oid = c.castsource join pg_type t on t.oid = c.casttarget
	where c.oid >= 16384
		and s.oid < 16384 and s.typnamespace = 'pg_catalog'::regnamespace and s.typtype <> 'd'
		and t.oid < 16384 and t.typnamespace = 'pg_catalog'::regnamespace and t.typtype <> 'd'`

// outsideClassQuery, Catalog read 21, names the first btree or hash operator class outside
// pg_catalog, or of an oid of 16384 or above, that is the default of its access method for a
// built-in type of pg_catalog, as Catalog read 18 judges a type, as "schema.name for type", ""
// where there is none (outsideClass). Postgres keeps one default class for a type and an access
// method, so a type pg_catalog gives one cannot have another, but a type it gives none, json, xml
// or point among them, can. It resolves no name.
const outsideClassQuery = `select coalesce(min(format('%s.%s for %s', n.nspname, c.opcname, c.opcintype::regtype)), '')
	from pg_opclass c join pg_am m on m.oid = c.opcmethod join pg_namespace n on n.oid = c.opcnamespace
	join pg_type t on t.oid = c.opcintype
	where m.amname in ('btree', 'hash') and c.opcdefault
		and (c.opcnamespace <> 'pg_catalog'::regnamespace or c.oid >= 16384)
		and t.oid < 16384 and t.typnamespace = 'pg_catalog'::regnamespace and t.typtype <> 'd'`

// typeCodeQuery, Catalog read 22, names by a type's oid the code the catalog holds for the type,
// each piece in words, sorted and joined with "and", "" where it holds none (typeCodeOf): each cast
// outside the built-ins, of an oid of 16384 or above, from or to the type or a domain's base type
// under it, to the end of the chain, as "the cast from S to T"; each check of the type and of each
// domain under it, by its name, as "the check C"; and each default of them that calls a routine
// outside pg_catalog, as "the default of D". A check or a default names the routines outside
// pg_catalog it calls, which its stored expression names by oid, as Catalog read 14 reads them
// (", which calls R"). It resolves no name.
const typeCodeQuery = `with recursive chain(type) as (
		select $1::oid
		union
		select t.typbasetype from chain c join pg_type t on t.oid = c.type where t.typtype = 'd'
	), expressions(what, is_check, tree) as (
		select format('the check %s', k.conname), true, k.conbin::text from pg_constraint k
		where k.contypid in (select type from chain) and k.contype = 'c'
		union all
		select format('the default of %s', t.oid::regtype), false, t.typdefaultbin::text from pg_type t
		where t.oid in (select type from chain) and t.typdefaultbin is not null
	), code(what) as (
		select format('the cast from %s to %s', c.castsource::regtype, c.casttarget::regtype) from pg_cast c
		where c.oid >= 16384 and (c.castsource in (select type from chain) or c.casttarget in (select type from chain))
		union all
		select e.what || coalesce(', which calls ' || r.calls, '')
		from expressions e cross join lateral (
			select string_agg(distinct p.proname::text, ' and ' order by p.proname::text) as calls
			from regexp_matches(e.tree, ':(?:op)?funcid ([0-9]+)', 'g') m join pg_proc p on p.oid = m[1]::oid
			where p.pronamespace <> 'pg_catalog'::regnamespace or p.oid >= 16384
		) r
		where e.is_check or r.calls is not null
	)
	select coalesce((select string_agg(what, ' and ' order by what) from code), '')`

// questionStatementsRule is what the proof's refusal of a statement of the migration says it is
// not, after the statement's place and kind (questionStatement).
const questionStatementsRule = "neither an insert of literal rows, an update by its primary key that sets columns to literals, nor a set or a reset of lock_timeout or statement_timeout, the only statements the census admits beside the question triggers"

// questionTriggersUnfired says why the census cannot prove that none of unreviewed, the enabled
// triggers of table, graph_tuples (found by oid), that are not on reviewedTriggers, runs for a row
// the migration writes, in words that follow a colon; "" where it proves it. touching holds the
// indexes in w.statements of the statements that touch the table, as the census reads touches
// (CensusTables, over each statement's own text), each a bounded insert or a bounded update
// (boundedWrites). read says, where it proves it, what it read whole of the code the earlier
// pending migrations run (earlierCode.report), in words that follow a semicolon; "" where it read
// none. The proof holds only where:
//
//   - each of unreviewed is one of questionTupleTriggers, defined exactly as that map holds it, as
//     Catalog read 10 reads the definitions before any pending migration applies;
//   - kind and to_kind each compare by a deterministic collation, under which two strings are equal
//     only where their bytes are, as Go compares them: under a nondeterministic one, 'Copied_From'
//     can equal 'copied_from'. Postgres alters the type of no column a trigger's when clause reads,
//     so a column's collation can change only where the triggers were made again after it did;
//   - the census reads the catalog for the migration (classifier.catalog): it resolves there the
//     names of the relations the migration writes and of the types and functions its literals
//     cast to and call, and an earlier pending migration that can change what a name resolves to
//     takes that catalog away;
//   - no earlier pending migration changes graph_tuples or another table of the migration's write
//     set, makes a view or a routine of a name that code the writes run can call, runs a routine
//     a pending migration makes that the census cannot read whole, or, after a pending declaration
//     of a routine of a new name, runs code that can call it by that name: code of the catalog
//     whose reach the census cannot bound, an operator of a name an operator outside pg_catalog
//     has, a cast to, a read of or a relation with a column of a type that is not a built-in of
//     pg_catalog, a relation whose row type code outside the built-ins takes, or a default
//     operator class outside the built-ins (questionEarlier);
//   - and every statement of the migration is one the proof reads whole (questionStatement).
//
// The proof runs only after boundedWrites has refused every migration that does not parse, and
// voided (writeReading.voided, which Census sets) every migration that holds, or follows an
// earlier pending migration that holds, a statement off the keep-on list (takesLaterExemptions,
// listedKind) or a statement whose names the census cannot read, every migration that follows one
// that does not parse, and every migration that holds a set or a reset of any setting but
// lock_timeout and statement_timeout (catalogReadsOff). So it reads only statements of the kinds on
// that list, each of whose names the census reads, and sets and resets, of the migration and of
// each earlier pending one: an insert, an update, a delete, a lock table, a create trigger, index,
// table or view, a select without INTO, an alter table of a table or an index, a rename of a
// table's column, a drop of an index, a trigger, a function, a table or a view, and a create
// function or procedure in plpgsql or sql. A CALL, a DO block, a rule, a policy, an ALTER DOMAIN,
// an event trigger, a PREPARE and, in the migration, a set or a reset of any other setting are
// refused by voided, whose words name what the migration does and no statement's place.
//
// The census reads no trigger's body and no function's but a pending one it reads whole, so the
// proof admits no statement that can make a write it does not judge: one that names the table in a
// spelling the reader of touched tables misses, a function, a procedure, a trigger or a view that
// the migration makes, a write of another relation that is no bounded write of an ordinary table
// (questionWrite), and of an earlier pending migration, each statement questionEarlier refuses.
// Code the catalog holds before the pending migrations apply, a trigger, a rule, a default or a
// policy of an ordinary table a statement writes, and an operator that an unqualified = resolves
// to, a cast function and a type input function outside pg_catalog, which a bounded write's values
// and key can run, is code production runs already, and the census does not read it, as it reads
// it for no bounded-write admission; it reads only which tables and routines such code can reach
// (reachOf).
func (w *writeReading) questionTriggersUnfired(table string, oid uint32, unreviewed []string, touching []int) (why, read string, err error) {
	var names, definitions []string
	var deterministic bool
	found, err := w.c.read(w.c.census, questionTuplesQuery, oid, &names, &definitions, &deterministic)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "the census could not read the definitions of its triggers and the collations of kind and to_kind", "", nil
	}
	for _, trigger := range unreviewed {
		known, ok := questionTupleTriggers[trigger]
		if !ok {
			return trigger + " is not one of the triggers whose definitions the census holds a proof for", "", nil
		}
		var definition string
		if i := slices.Index(names, trigger); i >= 0 {
			definition = definitions[i]
		}
		if definition != known {
			return fmt.Sprintf("%s is defined as %s, not as 20261203165025_question_revisions_graph_tuples_triggers defines it", trigger, definition), "", nil
		}
	}
	if !deterministic {
		return "kind or to_kind compares by a nondeterministic collation", "", nil
	}
	if w.c.catalog == nil {
		return "an earlier pending migration can change what a name resolves to, so the census cannot resolve the names the migration writes and calls", "", nil
	}
	code := newEarlierCode()
	if len(w.earlier) > 0 {
		// The relations that a statement of the migration names, but table, in order, so a refusal
		// names the same one on every census: no earlier pending migration may change them
		// (questionEarlier).
		var named []string
		for _, s := range w.statements {
			for _, relation := range s.names.relations {
				if relation.Relname != table && !slices.Contains(named, relation.Relname) {
					named = append(named, relation.Relname)
				}
			}
		}
		slices.Sort(named)
		for _, earlier := range w.earlier {
			if why, err := w.questionEarlier(earlier.Migration, table, oid, named, code); err != nil || why != "" {
				return why, "", err
			}
		}
	}
	for i, s := range w.statements {
		if why, err := w.questionStatement(i+1, s, table, slices.Contains(touching, i)); err != nil || why != "" {
			return why, "", err
		}
	}
	return "", code.report(), nil
}

// questionStatement says why statement n of the migration, s, counted from 1, is none the proof
// reads whole, in words that follow a colon; "" where it is one. touches says whether the census's
// reader of touched tables reads s as a touch of table, so that boundedWrites judged it a bounded
// insert or update of the table.
//
// No statement that does not touch table may name it in its parse tree, in any schema or none,
// quoted or not (questionNames). The reader of touched tables matches a name by its text, so a
// spelling it does not read as the table (public . graph_tuples, public."graph_tuples") would
// leave a write of the table unjudged, while the parse tree names the table however the statement
// spells it, in a WITH, a subquery, a DROP or as the table a write writes. The proof compares
// names and resolves none, so it refuses table in another schema too, which only refuses more.
//
// The proof reads these whole: an insert or an update that is a write it judges (questionWrite),
// and a SET or a RESET of lock_timeout or statement_timeout (timeoutSetting), which bounds how
// long a statement waits or runs. Every other statement it reads is refused, naming its place and
// its kind.
func (w *writeReading) questionStatement(n int, s statement, table string, touches bool) (string, error) {
	if spelling, ok := questionNames(s, table); ok && !touches {
		return fmt.Sprintf("statement %d of the migration names %s as %s, which the census's reader of touched tables does not read as a touch of the table, so the census judges nothing that statement does to the table", n, table, spelling), nil
	}
	switch s.node {
	case "VariableSetStmt":
		if timeoutSetting(s.tree.GetVariableSetStmt().GetName()) {
			return "", nil
		}
	case "InsertStmt", "UpdateStmt":
		why, err := w.questionWrite(s, table)
		if err != nil || why == "" {
			return "", err
		}
		return fmt.Sprintf("statement %d of the migration %s", n, why), nil
	}
	return fmt.Sprintf("statement %d of the migration (%s) is %s", n, statementKind(s.node), questionStatementsRule), nil
}

// questionWrite says why s, an insert or an update of the migration or of an earlier pending
// migration, is no write the proof reads whole, in words that follow the statement's place
// ("statement 2 of the migration "); "" where it is one. The proof reads these whole:
//
//   - an insert into table, graph_tuples, that is a bounded insert of it (boundedInsert), none of
//     whose rows graph_tuples_question_revisions_inserted runs for (questionRowsUnfired). An
//     update of table is not one: graph_tuples_question_revisions_changed runs for an update by
//     the rows it meets, whose old values the census does not read. A write whose relation is
//     table in another schema is read as a write of table, which only refuses more;
//   - a bounded write of an ordinary table (relkind r, Catalog read 11) that the migration's
//     catalog holds: a bounded insert into it, or a bounded update of it by its primary key
//     (boundedUpdate), whose keys Catalog read 8 reads by the oid Catalog read 11 finds.
//
// A write into a view runs the view's rules or its INSTEAD OF triggers, or writes the table under
// it, and a partitioned or a foreign table hands its rows on to a partition or to another server,
// none of which the census reads. The catalog is the one before the pending migrations apply, so a
// table only a pending migration creates resolves to none. A bounded write names no relation but
// the one it writes, and its values and the key values of its WHERE clause are literals: no
// operator but the unqualified = or IN its WHERE clause compares each bare key column with
// (keyRows), no cast but of a constant to a type admittedType admits, which refuses a domain, and
// no call but of a function of pg_catalog with no argument (admittedCall). An insert's conflict
// target only names an arbiter index, which Postgres evaluates on no row. A bounded update sets no
// column of the key and no column a foreign key references, so it starts no ON UPDATE action of a
// foreign key, which would write a table the census does not judge.
func (w *writeReading) questionWrite(s statement, table string) (string, error) {
	insert, update := s.tree.GetInsertStmt(), s.tree.GetUpdateStmt()
	relation := update.GetRelation()
	if insert != nil {
		relation = insert.GetRelation()
	}
	if relation.GetRelname() == table {
		if insert == nil {
			return "updates " + table + ", and an update is no insert", nil
		}
		why, err := w.boundedInsert(insert, table)
		if err == nil && why == "" {
			why = questionRowsUnfired(insert)
		}
		if err != nil || why == "" {
			return "", err
		}
		return "inserts into " + table + ", and " + why, nil
	}
	name := rangeVarOf(relation).sanitized()
	relkind, oid, err := w.relationOf(name)
	if err != nil {
		return "", err
	}
	if relkind != "r" {
		return fmt.Sprintf("names %s, %s, where the census admits beside the question triggers only an ordinary table the database holds before the pending migrations apply", name, relationKind(relkind)), nil
	}
	var why string
	if insert != nil {
		why, err = w.boundedInsert(insert, writtenName(relation))
	} else {
		var facts boundedTable
		var found bool
		facts, found, err = w.boundedTableOf(oid)
		switch {
		case err != nil:
		case !found:
			why = "the census could not read its keys, rules and row-level security"
		default:
			why, err = w.boundedUpdate(update, writtenName(relation), facts)
		}
	}
	if err != nil || why == "" {
		return "", err
	}
	return fmt.Sprintf("writes %s, and %s", name, why), nil
}

// relationKind says what a relation of relkind is, as questionWrite's refusal names it, in words
// that follow the relation's name.
func relationKind(relkind string) string {
	switch relkind {
	case "":
		return "which resolves to no relation"
	case "v":
		return "a view"
	case "m":
		return "a materialized view"
	case "f":
		return "a foreign table"
	case "p":
		return "a partitioned table"
	}
	return "a relation of relkind " + relkind
}

// resolvedRelation is what Catalog read 11 finds of a relation's name: its relkind and its oid, ""
// and 0 where the name resolves to none or Postgres refuses it.
type resolvedRelation struct {
	relkind string
	oid     uint32
}

// relationOf reads the relkind and the oid of the relation spelling resolves to (Catalog read 11),
// once for the migration: "" and 0 where it resolves to none or Postgres refuses the name. Each
// read runs in a savepoint the census rolls back, so the catalog it reads does not change between
// two reads of one spelling.
func (w *writeReading) relationOf(spelling string) (relkind string, oid uint32, err error) {
	if held, ok := w.relations[spelling]; ok {
		return held.relkind, held.oid, nil
	}
	var held resolvedRelation
	if _, err := w.c.read(w.c.catalog, relationKindQuery, spelling, &held.relkind, &held.oid); err != nil {
		return "", 0, err
	}
	if w.relations == nil {
		w.relations = map[string]resolvedRelation{}
	}
	w.relations[spelling] = held
	return held.relkind, held.oid, nil
}

// questionNames says how statement s names table, a relation of any schema or none, quoted or
// not, as its parse tree gives the name: as a RangeVar (treeNamesOf), or in a DROP, whose objects
// the tree holds as names of strings, a DROP TRIGGER's or a DROP RULE's table among them, and no
// RangeVar. Any part of a dropped object's name that is table counts, the name of a schema among
// them, which only refuses more, and the spelling is the object's whole name.
func questionNames(s statement, table string) (string, bool) {
	if i := slices.IndexFunc(s.names.relations, func(r rangeVar) bool { return r.Relname == table }); i >= 0 {
		return s.names.relations[i].sanitized(), true
	}
	if s.node != "DropStmt" {
		return "", false
	}
	for _, object := range s.tree.GetDropStmt().GetObjects() {
		parts := []*pg_query.Node{object}
		switch {
		case object.GetList() != nil:
			parts = object.GetList().GetItems()
		case object.GetObjectWithArgs() != nil:
			parts = object.GetObjectWithArgs().GetObjname()
		case object.GetTypeName() != nil:
			parts = object.GetTypeName().GetNames()
		}
		if name := names(parts); slices.Contains(name, table) {
			return name.Sanitize(), true
		}
	}
	return "", false
}

// questionEarlier says why earlier, a pending migration that applies before this one, changes
// what the migration's writes meet, in words that follow a colon; "" where it does not. named are
// the relations that a statement of the migration names, but table, by name, sorted, and oid is
// table's. code is what the earlier pending statements before earlier made, to which
// questionEarlier adds what earlier's make (earlierCode.record). The census reads graph_tuples'
// triggers and columns, and resolves every name, in the catalog as it stands before any pending
// migration applies, and it reads no trigger's body, nor a default or a check, so a statement of
// an earlier pending migration moves what the proof reads where it, in this order:
//
//   - names a table of the migration's write set in its parse tree, in any schema or none, quoted
//     or not (questionNames), and is no insert or update the proof reads whole (questionWrite), as
//     it reads a write of the migration's own. The set is table, the relations of named, and each
//     table the triggers and the foreign-key actions of their writes reach (writeSetOf), or every
//     table where the census cannot tell which those are. For table, that refuses a rename of kind
//     and to_kind, which the when clauses read by number, a foreign key ON UPDATE CASCADE, by which
//     an update of the table it references updates graph_tuples, and a view over the table, which a
//     write into the view writes through. For another table of the set, it refuses a trigger, a
//     default, a check or row-level security of it, which a write of it runs for each row, a
//     foreign key of another table that references it with an action, and a create or a drop of it;
//   - makes a view, or makes or replaces a routine of a name that code a write of the migration
//     runs can call (codeChange);
//   - or can run code a pending statement before it makes that the census cannot read whole, or
//     code the catalog holds that can call a routine a pending statement before it declares
//     (earlierRuns).
//
// A table that a bounded write of the migration reaches only through a foreign key is not in the
// set: such a write sets no column a foreign key references and deletes no row, so no action of a
// key writes that table. Code that an earlier pending statement attaches to a table outside the
// set runs for no write of the migration, and earlierRuns judges each later earlier-pending
// statement that can run it.
//
// voided refuses a migration after one that does not parse before the proof runs
// (questionTriggersUnfired), so earlier parses; a migration parseStatements does not read is
// refused here all the same, since the proof holds only where it reads every statement.
func (w *writeReading) questionEarlier(earlier Migration, table string, oid uint32, named []string, code *earlierCode) (string, error) {
	statements, ok := parseStatements(earlier.SQL)
	if !ok {
		return fmt.Sprintf("the earlier pending migration %s, which applies before %s, does not parse, so the census cannot read what it changes", earlier.Name, w.migration), nil
	}
	at := func(j int) string {
		return fmt.Sprintf("statement %d of the earlier pending migration %s, which applies before %s,", j+1, earlier.Name, w.migration)
	}
	for j, s := range statements {
		name, ok, err := w.earlierNameOf(s, table, oid, named)
		if err != nil {
			return "", err
		}
		switch {
		case !ok:
		case s.node == "InsertStmt" || s.node == "UpdateStmt":
			why, err := w.questionWrite(s, table)
			if err != nil {
				return "", err
			}
			if why != "" {
				return at(j) + " " + why, nil
			}
		default:
			return fmt.Sprintf("%s names %s as %s%s, and an earlier pending migration may name it only in an insert or an update the proof reads whole: %s is not one", at(j), name.relation, name.spelling, name.joined, statementKind(s.node)), nil
		}
		made := earlierCodeOf(s)
		place := fmt.Sprintf("statement %d of the earlier pending migration %s", j+1, earlier.Name)
		does, err := w.codeChange(s, table, oid)
		if err == nil && does == "" {
			does, err = w.earlierRuns(s, place, made, oid, code)
		}
		if err != nil {
			return "", err
		}
		if does != "" {
			return at(j) + " " + does, nil
		}
		code.record(s, place, made)
		code.noteShapeTable(s, place)
	}
	return "", nil
}

// earlierName is how a statement of an earlier pending migration names a table of the migration's
// write set (questionEarlier): the table's relname, the statement's spelling of it
// (questionNames), and how the table joined the set, in words that follow the spelling; "" for
// table and the relations of named, which the migration's statements name themselves.
type earlierName struct{ relation, spelling, joined string }

// earlierNameOf reads how s names a table of the migration's write set, ok false where it names
// none. It reads the set (writeSetOf) only for a statement that names a relation outside table and
// named, by a RangeVar or a drop's object, and codeChange reads it only for a create of a routine
// of a new name, so a census whose earlier pending statements do neither reads nothing more. Where
// the census cannot bound the set, the first relation s names stands for it (anyRelation).
func (w *writeReading) earlierNameOf(s statement, table string, oid uint32, named []string) (earlierName, bool, error) {
	if spelling, ok := questionNames(s, table); ok {
		return earlierName{relation: table, spelling: spelling}, true, nil
	}
	for _, name := range named {
		if spelling, ok := questionNames(s, name); ok {
			return earlierName{relation: name, spelling: spelling}, true, nil
		}
	}
	if len(s.names.relations) == 0 && s.node != "DropStmt" {
		return earlierName{}, false, nil
	}
	set, err := w.writeSetOf(table, oid)
	if err != nil {
		return earlierName{}, false, err
	}
	if set.unbounded != "" {
		relation, spelling, ok := anyRelation(s)
		return earlierName{relation, spelling, ", and a write of the migration can write " + set.unbounded + ", so the census cannot tell which tables its writes write"}, ok, nil
	}
	for _, name := range set.names {
		if spelling, ok := questionNames(s, name); ok {
			return earlierName{name, spelling, ", which a write of the migration can write through " + set.through[name]}, true, nil
		}
	}
	return earlierName{}, false, nil
}

// anyRelation reads the first relation s names: its first RangeVar, as treeNamesOf sorts them, or
// the relation the first object of a drop of a table, a view, an index or a trigger names, a
// trigger by its table; ok false where s names none, a drop of a function among them.
func anyRelation(s statement) (relation, spelling string, ok bool) {
	if len(s.names.relations) > 0 {
		return s.names.relations[0].Relname, s.names.relations[0].sanitized(), true
	}
	drop := s.tree.GetDropStmt()
	if len(drop.GetObjects()) == 0 {
		return "", "", false
	}
	parts := names(drop.GetObjects()[0].GetList().GetItems())
	if drop.GetRemoveType() == pg_query.ObjectType_OBJECT_TRIGGER && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return "", "", false
	}
	return parts[len(parts)-1], parts.Sanitize(), true
}

// codeChange says what statement s, of an earlier pending migration, makes of the code a write of
// the migration can run while the census reads none of it, in words that follow the statement's
// place; "" where it makes none. It refuses:
//
//   - a create or a replace of a view, whose query and rules a write into the view runs;
//   - a create or a replace of a function or a procedure whose name, the last part of the
//     routine's, a routine of the catalog has, in any schema, pg_catalog among them (Catalog read
//     12): a replace keeps the routine's oid, by which a trigger, a default, a check or a policy of
//     the catalog names the function it runs, so it changes the body they run, and a new overload,
//     or a routine of a pg_catalog function's name in another schema, can take a call made by name.
//     Catalog read 5 (keepsReadsOn, catalogOrCastFunction) already takes the catalog away from
//     every migration after a pending create of a name pg_catalog holds, before the proof runs, so
//     the pg_catalog half of this read only guards against a change of that rule;
//   - such a create of a new name where code that calls a routine by a name it resolves when it
//     runs can run after it: an enabled event trigger of any event, table_rewrite among them, which
//     runs for the create and for each later statement of its kind (Catalog read 16); code the
//     writes of the migration run whose reach the census cannot bound (reach.unbounded); and a
//     reviewed trigger those writes run that calls that name (reviewedTrigger.calls).
//
// No trigger, default, check or policy the catalog holds names a routine of a new name, and a
// statement the proof admits calls only a function of pg_catalog with no argument (admittedCall),
// whose names the catalog holds. A later earlier-pending statement that can run the routine, or can
// run code of the catalog that can call it by its name, is judged there (earlierRuns). The proof
// reads only statements of the keep-on list (questionTriggersUnfired), so these are all the forms
// of code it meets: a rule, an event trigger, a policy, a cast, an operator, an ALTER of a view, a
// function, a procedure, a trigger or a domain, and a rename or a move of one of them, are off the
// list, and voided refuses the migration after one before the proof runs.
func (w *writeReading) codeChange(s statement, table string, oid uint32) (string, error) {
	switch s.node {
	case "ViewStmt":
		return "creates or replaces a view, whose code a write of the migration can run while the census does not read it", nil
	case "CreateFunctionStmt":
	default:
		return "", nil
	}
	create := s.tree.GetCreateFunctionStmt()
	name := lastName(create.GetFuncname())
	routine := "function " + name
	if create.GetIsProcedure() {
		routine = "procedure " + name
	}
	held, err := w.routineNamesOf(name)
	if err != nil {
		return "", err
	}
	if held.inCatalog || held.outside {
		return fmt.Sprintf("creates or replaces the %s, a name the catalog already holds, so it can change code that a write of the migration runs, while the census does not read it", routine), nil
	}
	triggers, err := w.eventTriggersOf()
	if err != nil {
		return "", err
	}
	if triggers != "" {
		return fmt.Sprintf("creates or replaces the %s, and the catalog holds the enabled event triggers %s, whose code can run for this statement and for later ones and call it by its name, while the census does not read that code", routine, triggers), nil
	}
	set, err := w.writeSetOf(table, oid)
	if err != nil {
		return "", err
	}
	if set.unbounded != "" {
		return fmt.Sprintf("creates or replaces the %s, and a write of the migration can write %s, so the census cannot tell which routines its writes call by name", routine, set.unbounded), nil
	}
	if via, ok := set.calls[name]; ok {
		return fmt.Sprintf("creates or replaces the %s, which %s, on the census's reviewed list, calls by that name, so a write of the migration can run it while the census does not read it", routine, via), nil
	}
	return "", nil
}

// earlierRuns says why statement s of an earlier pending migration, at place, can run code the
// census does not read, in words that follow the statement's place; "" where it runs none. made is
// what s runs and attaches (earlierCodeOf), and code what the earlier pending statements before s
// made. It refuses, in this order:
//
//   - a call of a routine a pending statement made that the census cannot read whole (readWhole);
//   - where a pending statement before s declares a routine of a new name, code s can run that can
//     call a routine by a name it resolves when it runs, none of which the census reads: a call of
//     a routine outside pg_catalog or of one of pg_catalog that runs SQL (sqlTextRoutines) or a
//     type's input and domain checks (inputRoutines); a read of a view or of a table with
//     row-level security, whose query or policies can call any routine; and an operator, a cast or
//     a domain check whose function the census does not read (operatorsAndCasts). The census's
//     reviewed back-fill (readsBackfill), which it records for the report, is judged by every one
//     of these but the operators it uses: its operands are of the types the shape facts hold to
//     built-ins;
//   - and for each write of s, at any depth (writesOf), what it reaches (reachOf): with such a
//     declaration, code whose reach the census cannot bound (reach.unbounded) and a reviewed
//     trigger that calls the declared name (reviewedTrigger.calls); and each piece of attached code
//     that runs, whose calls run as a call of s does and, with such a declaration, whose operators
//     run as an operator s uses does, but for the reviewed back-fill's run of a default or a check
//     of artifact_reviews, which noteShapeTable read as a constant or a comparison of reviewed
//     types, so the shape facts hold it to built-ins. Where the census cannot bound the reach,
//     every piece of attached code counts as one that runs.
//
// A routine the catalog holds stays unread where s runs it only through code the census reads as
// bounded: a reviewed trigger's function, whose reviewer names its calls, and a trigger's when
// clause, of which the census reads only the calls and the operators.
func (w *writeReading) earlierRuns(s statement, place string, made madeCode, graphTuples uint32, code *earlierCode) (string, error) {
	if len(code.routines) == 0 && len(code.attached) == 0 {
		return "", nil
	}
	for _, routine := range made.runs {
		if why, err := w.runs(routine, "by a call", code); err != nil || why != "" {
			return why, err
		}
	}
	backfill := false
	if len(code.declared) > 0 {
		declared := code.created(code.declared[0])
		for _, relation := range s.names.relations {
			relkind, oid, err := w.relationOf(relation.sanitized())
			if err != nil {
				return "", err
			}
			is := ""
			switch relkind {
			case "v":
				is = "a view, whose query"
			case "r", "p":
				held, err := w.tableCodeOf(oid)
				switch {
				case err != nil:
					return "", err
				case held == nil:
					is = "a table whose code the census cannot read, and that code"
				case held.rowSecurity:
					is = "a table with row-level security, whose policies"
				}
			}
			if is != "" {
				return fmt.Sprintf("reads %s, %s can call %s, by its name when it runs", relation.Relname, is, declared), nil
			}
		}
		var err error
		if backfill, err = readsBackfill(s, code); err != nil {
			return "", err
		}
		operators := made.operators
		if backfill {
			code.backfills = append(code.backfills, place)
			operators = nil
		}
		if why, err := w.operatorsAndCasts(s, operators, declared, code); err != nil || why != "" {
			return why, err
		}
	}
	for _, write := range writesOf(s.tree, true) {
		r, err := w.reachOf([]reachedWrite{write}, graphTuples, code)
		if err != nil {
			return "", err
		}
		runs, how := r.runs, ""
		if r.unbounded != "" {
			if len(code.declared) > 0 {
				return fmt.Sprintf("can write %s, and that code can call %s, by its name when it runs", r.unbounded, code.created(code.declared[0])), nil
			}
			runs, how = code.allAttached(), ", since it can write "+r.unbounded+", so the census cannot tell which tables its writes reach"
		}
		for _, name := range code.declared {
			if via, ok := r.calls[name]; ok {
				return fmt.Sprintf("can run %s, on the census's reviewed list, which calls %s, by that name", via, code.created(name)), nil
			}
		}
		for _, attached := range runs {
			for _, routine := range attached.routines {
				if why, err := w.runs(routine, "through "+attached.how+how, code); err != nil || why != "" {
					return why, err
				}
			}
			if len(code.declared) > 0 && !(backfill && attached.table == shapesTable && attached.trigger == "") {
				if why, err := w.operatorRuns(attached.operators, "through "+attached.how, code.created(code.declared[0])); err != nil || why != "" {
					return why, err
				}
			}
		}
	}
	return "", nil
}

// operatorRuns says why running the operators names, as how says ("" for the statement's own use,
// "through the trigger T of X" for attached code), can call declared, a routine a pending
// statement declares, in its created words, while the census does not read the operator's
// function, in words that follow the statement's place; "" where no operator outside pg_catalog
// has one of their names (Catalog read 17). Postgres picks an operator by its name and the types of
// its operands, which the census does not read.
func (w *writeReading) operatorRuns(names []string, how, declared string) (string, error) {
	for _, name := range names {
		held, err := w.operatorNamed(name)
		if err != nil {
			return "", err
		}
		if held == "" {
			continue
		}
		uses := "uses the operator " + name
		if how != "" {
			uses = "can run the operator " + name + " " + how
		}
		return fmt.Sprintf("%s, a name the operator %s outside pg_catalog has, and that operator's function can call %s, by its name when it runs", uses, held, declared), nil
	}
	return "", nil
}

// operatorsAndCasts says why s, a statement after a pending declaration of a routine of a new name,
// can run an operator's, a cast's or a domain's function that the census does not read, which can
// call that routine by its name when it runs, in words that follow the statement's place; "" where
// it runs none. operators are those s runs at once (madeCode.operators), none for the reviewed
// back-fill, and declared is the routine in its created words. A CREATE FUNCTION runs none of
// them (earlierCodeOf). It refuses, in this order:
//
//   - any statement while the catalog holds a btree or hash operator class outside the built-ins
//     that is the default for a built-in type (Catalog read 21): Postgres compares and sorts by a
//     type's default class wherever a statement compares without naming an operator;
//   - an operator of a name an operator outside pg_catalog has (operatorRuns);
//   - an explicit cast (TypeCast) to a type that is not a built-in of pg_catalog (Catalog read 19),
//     or whose name the census cannot read (typeNameOf);
//   - an added column, or a column whose type an ALTER TABLE changes, of a type that is not such a
//     built-in, whose rows the statement fills through a cast or a domain check;
//   - a write that assigns a column whose type is not such a built-in (assignmentWhy), through an
//     assignment cast or a domain check;
//   - a relation s names whose columns or row type such code can take (relationsWhy): a read of a
//     column of a type that is not such a built-in among them;
//   - and any statement while the catalog holds a cast outside the built-ins between two built-in
//     types (Catalog read 20), which a value of s can take without naming it.
func (w *writeReading) operatorsAndCasts(s statement, operators []string, declared string, code *earlierCode) (string, error) {
	if s.node == "CreateFunctionStmt" {
		return "", nil
	}
	class, err := w.outsideClass()
	if err != nil {
		return "", err
	}
	if class != "" {
		return fmt.Sprintf("can compare by the operator class %s, which the catalog holds outside the built-ins as the default for a built-in type, and its functions can call %s, by its name when it runs", class, declared), nil
	}
	if why, err := w.operatorRuns(operators, "", declared); err != nil || why != "" {
		return why, err
	}
	_, m, _ := nodeOf(s.tree)
	var casts []*pg_query.TypeName
	walk(m, func(msg protoreflect.Message) {
		if cast, ok := msg.Interface().(*pg_query.TypeCast); ok {
			casts = append(casts, cast.GetTypeName())
		}
	})
	for _, target := range casts {
		name, builtin, err := w.typeOf(target)
		if err != nil || builtin {
			if err != nil {
				return "", err
			}
			continue
		}
		return fmt.Sprintf("casts to %s, so the cast can run a function that can call %s, by its name when it runs", name, declared), nil
	}
	for _, item := range s.tree.GetAlterTableStmt().GetCmds() {
		command := item.GetAlterTableCmd()
		column := command.GetDef().GetColumnDef()
		switch command.GetSubtype() {
		case pg_query.AlterTableType_AT_AddColumn:
		case pg_query.AlterTableType_AT_AlterColumnType:
			column = &pg_query.ColumnDef{Colname: command.GetName(), TypeName: column.GetTypeName()}
		default:
			continue
		}
		name, builtin, err := w.typeOf(column.GetTypeName())
		if err != nil {
			return "", err
		}
		if !builtin {
			return fmt.Sprintf("gives the column %s of %s %s, so filling it can run a cast or a domain check that can call %s, by its name when it runs",
				column.GetColname(), writtenName(s.tree.GetAlterTableStmt().GetRelation()), name, declared), nil
		}
	}
	for _, assigned := range assignmentsOf(s.tree) {
		if why, err := w.assignmentWhy(assigned, declared, code); err != nil || why != "" {
			return why, err
		}
	}
	if why, err := w.relationsWhy(s, declared, code); err != nil || why != "" {
		return why, err
	}
	cast, err := w.outsideCast()
	if err != nil || cast == "" {
		return "", err
	}
	return fmt.Sprintf("can take the cast from %s, which the catalog holds outside the built-ins, and its function can call %s, by its name when it runs", cast, declared), nil
}

// typeOf reads t, a type a statement names, as words that follow "casts to" or "gives the column C
// of T", and whether it is a built-in of pg_catalog (Catalog read 19): the type and the code the
// catalog holds for it where it is none (notBuiltin), or "a type the census cannot read" where
// typeNameOf cannot read it.
func (w *writeReading) typeOf(t *pg_query.TypeName) (words string, builtin bool, err error) {
	if t == nil {
		return "a type the census cannot read", false, nil
	}
	name, _, ok := typeNameOf(t)
	if !ok {
		return "a type the census cannot read", false, nil
	}
	resolved, err := w.builtinType(name)
	if err != nil || resolved.builtin {
		return "", resolved.builtin, err
	}
	words, err = w.notBuiltin(name, resolved.oid)
	return words, false, err
}

// assignment is what one write of a statement assigns (assignmentsOf): the relation it writes and
// the columns it assigns, every column of the relation where all is set.
type assignment struct {
	relation *pg_query.RangeVar
	columns  []string
	all      bool
}

// assignmentsOf reads the assignment of each write node holds at any depth, a WITH's among them:
// an insert assigns the columns its column list names, every column where it names none, and
// those its ON CONFLICT … DO UPDATE sets; an update assigns those it sets.
func assignmentsOf(node *pg_query.Node) []assignment {
	_, m, ok := nodeOf(node)
	if !ok {
		return nil
	}
	var found []assignment
	walk(m, func(msg protoreflect.Message) {
		var a assignment
		var targets []*pg_query.Node
		switch n := msg.Interface().(type) {
		case *pg_query.InsertStmt:
			a.relation, a.all = n.GetRelation(), len(n.GetCols()) == 0
			targets = append(slices.Clone(n.GetCols()), n.GetOnConflictClause().GetTargetList()...)
		case *pg_query.UpdateStmt:
			a.relation, targets = n.GetRelation(), n.GetTargetList()
		default:
			return
		}
		for _, target := range targets {
			a.columns = append(a.columns, target.GetResTarget().GetName())
		}
		found = append(found, a)
	})
	return found
}

// assignmentWhy says why a, a write's assignment, can run a cast's function or a domain's check that
// the census does not read and that can call declared, a routine a pending statement declares, in
// its created words, in words that follow the statement's place; "" where each column a assigns is
// of a built-in type of pg_catalog (columnWhy). A column it knows by no type, and a write of a table
// whose columns it cannot read, are refused.
func (w *writeReading) assignmentWhy(a assignment, declared string, code *earlierCode) (string, error) {
	table := writtenName(a.relation)
	columns, err := w.columnsOf(rangeVarOf(a.relation), code, nil)
	if err != nil {
		return "", err
	}
	if columns.unread() {
		return fmt.Sprintf("writes %s, whose columns the census cannot read, so an assignment can run a cast or a domain check that can call %s, by its name when it runs", table, declared), nil
	}
	names := a.columns
	if a.all {
		names = append(columns.all(), names...)
	}
	for _, column := range names {
		known, why, err := w.columnWhy(columns, column)
		if err != nil {
			return "", err
		}
		if !known {
			why = "whose type the census cannot read"
		}
		if why != "" {
			return fmt.Sprintf("writes the column %s of %s, %s, so its assignment can run a cast or a domain check that can call %s, by its name when it runs", column, table, why, declared), nil
		}
	}
	return "", nil
}

// relationsWhy says why a value of a relation s names can run a cast's, an operator's or a
// domain's function the census does not read that can call declared, a routine a pending
// statement declares, in its created words, in words that follow the statement's place; "" where
// none can. It reads what the census knows of the columns of every relation s names (columnsOf),
// the columns a CREATE TABLE or an ALTER TABLE of s gives among them, and refuses, in this order:
//
//   - a relation whose columns the census cannot read;
//   - a read, by a ColumnRef or a star, of a column of a type that is not a built-in of pg_catalog,
//     whose cast to a built-in type the census does not read: a column of that name of any of the
//     relations is judged, which judges a qualified name by every relation and only refuses more,
//     a star reads every column of every relation, and a name the census places in none of them is
//     refused. Such a value reaches s only from a column: a typed constant is a cast
//     (operatorsAndCasts), and a routine s calls is read whole or refused (runs). The column names
//     of an insert's column list and of an update's SET list, and the rows of a VALUES list, are no
//     ColumnRef;
//   - a relation one of whose columns is of such a type, read or not: a write of it runs that
//     type's domain checks and defaults, and a value of its rows can take a cast or an operator of
//     the type without naming the column;
//   - and a relation whose row type, or an array of it, a cast, an operator or an operator class
//     outside the built-ins takes (Catalog read 18), which a value of its rows can take.
func (w *writeReading) relationsWhy(s statement, declared string, code *earlierCode) (string, error) {
	type read struct {
		spelled, column string
		star            bool
	}
	var reads []read
	_, m, _ := nodeOf(s.tree)
	walk(m, func(msg protoreflect.Message) {
		ref, ok := msg.Interface().(*pg_query.ColumnRef)
		if !ok || len(ref.GetFields()) == 0 {
			return
		}
		var parts []string
		for _, field := range ref.GetFields() {
			part := field.GetString_().GetSval()
			if field.GetAStar() != nil {
				part = "*"
			}
			parts = append(parts, part)
		}
		column := parts[len(parts)-1]
		reads = append(reads, read{spelled: strings.Join(parts, "."), column: column, star: column == "*"})
	})
	given := newEarlierCode()
	given.recordColumns(s)
	tables := make([]tableColumns, len(s.names.relations))
	for i, relation := range s.names.relations {
		var err error
		if tables[i], err = w.columnsOf(relation, code, given.columns); err != nil {
			return "", err
		}
		if tables[i].unread() {
			return fmt.Sprintf("names %s, whose columns the census cannot read, so a value of it can run a cast, an operator or a domain check that can call %s, by its name when it runs", relation.Relname, declared), nil
		}
	}
	for _, r := range reads {
		placed := false
		for i, columns := range tables {
			candidates := []string{r.column}
			if r.star {
				candidates = columns.all()
			}
			for _, column := range candidates {
				known, why, err := w.columnWhy(columns, column)
				if err != nil {
					return "", err
				}
				if why != "" {
					return fmt.Sprintf("reads the column %s of %s, %s, so a cast of its value can run a function that can call %s, by its name when it runs", column, s.names.relations[i].Relname, why, declared), nil
				}
				placed = placed || known
			}
		}
		if !placed && !r.star {
			return fmt.Sprintf("reads %s, which the census places as a column of no relation the statement names, so a cast of its value can run a function that can call %s, by its name when it runs", r.spelled, declared), nil
		}
	}
	for i, columns := range tables {
		for _, column := range columns.all() {
			_, why, err := w.columnWhy(columns, column)
			if err != nil {
				return "", err
			}
			if why != "" {
				return fmt.Sprintf("names %s, and its column %s, %s, can run a cast, an operator or a domain check that can call %s, by its name when it runs", s.names.relations[i].Relname, column, why, declared), nil
			}
		}
		if columns.held != nil && columns.held.rowTypeTaken != "" {
			return fmt.Sprintf("names %s, for whose row type the catalog holds %s, outside the built-ins, and that code can call %s, by its name when it runs", s.names.relations[i].Relname, columns.held.rowTypeTaken, declared), nil
		}
	}
	return "", nil
}

// tableColumns is what the census knows of the columns of one table a statement names
// (columnsOf): the types the catalog holds for them (Catalog read 18), nil where the catalog holds
// no such table or Postgres refuses the read; the types pending statements give them, by name,
// those the statement itself gives among them (earlierCode.columns); and, for each column a pending
// statement renames, the name it had (earlierCode.renamed). Pending columns are read by the
// table's relname, in any schema, which only judges more.
type tableColumns struct {
	held             *columnTypes
	pending, renamed map[string]string
}

// columnsOf reads what the census knows of the columns of relation, where given holds, by relname,
// the column types the statement being judged gives itself, nil where it gives none.
func (w *writeReading) columnsOf(relation rangeVar, code *earlierCode, given map[string]map[string]string) (tableColumns, error) {
	columns := tableColumns{pending: maps.Clone(code.columns[relation.Relname]), renamed: code.renamed[relation.Relname]}
	if own := given[relation.Relname]; own != nil {
		if columns.pending == nil {
			columns.pending = map[string]string{}
		}
		maps.Copy(columns.pending, own)
	}
	_, oid, err := w.relationOf(relation.sanitized())
	if err != nil || oid == 0 {
		return columns, err
	}
	columns.held, err = w.columnTypesOf(oid)
	return columns, err
}

// unread says whether the census cannot read the columns: of a table the catalog does not hold
// and no pending statement gives columns, or one a pending CREATE TABLE gives columns it does not
// read (earlierCode.columns' column "").
func (c tableColumns) unread() bool {
	_, unread := c.pending[""]
	return unread || c.held == nil && c.pending == nil
}

// all names every column the census knows of the table: the catalog's, then the pending ones.
func (c tableColumns) all() []string {
	var names []string
	if c.held != nil {
		names = slices.Clone(c.held.names)
	}
	return append(names, slices.Sorted(maps.Keys(c.pending))...)
}

// columnWhy says what the census knows of the type of column: known false where it knows it by no
// type, and why, in words that follow the column's name and a comma, where a type it knows it by
// is not a built-in of pg_catalog, with the code the catalog holds for that type (notBuiltin). It
// judges every type it knows the column by: the type a pending statement gives it (Catalog read
// 19), and the type the catalog holds for it (Catalog read 18) under the name it had before the
// pending renames.
func (w *writeReading) columnWhy(columns tableColumns, column string) (known bool, why string, err error) {
	if typ, ok := columns.pending[column]; ok {
		if typ == "" {
			return true, "whose type the census cannot read", nil
		}
		resolved, err := w.builtinType(typ)
		if err != nil {
			return true, "", err
		}
		if !resolved.builtin {
			words, err := w.notBuiltin(typ, resolved.oid)
			return true, "of " + words, err
		}
		known = true
	}
	name := column
	for range columns.renamed {
		old, ok := columns.renamed[name]
		if !ok {
			break
		}
		name = old
	}
	if columns.held != nil {
		if i := slices.Index(columns.held.names, name); i >= 0 {
			if !columns.held.builtin[i] {
				words, err := w.notBuiltin(columns.held.types[i], columns.held.typeOids[i])
				return true, "of " + words, err
			}
			known = true
		}
	}
	return known, "", nil
}

// pendingColumnsWhy says why the census cannot bound what a write of a table runs through pending,
// the column types pending statements give the table (earlierCode.columns), in words that follow
// the table's name; "" where each is a built-in of pg_catalog (columnWhy). A column of any other
// type can run a cast or a domain check where a write fills it, and the columns a CREATE TABLE
// gives that the census does not read can be of any type.
func (w *writeReading) pendingColumnsWhy(pending map[string]string) (string, error) {
	if _, unread := pending[""]; unread {
		return ", whose columns a pending statement gives in a way the census does not read, so a write of it can run a cast or a domain check", nil
	}
	for _, column := range slices.Sorted(maps.Keys(pending)) {
		_, why, err := w.columnWhy(tableColumns{pending: pending}, column)
		if err != nil {
			return "", err
		}
		if why != "" {
			return fmt.Sprintf(", whose column %s a pending statement gives, %s, so a write of it can run a cast or a domain check", column, why), nil
		}
	}
	return "", nil
}

// sqlTextRoutines are the routines of pg_catalog that run SQL: query_to_xml and the others of its
// family run the query they are given, or a query of their own over each table, view or schema they
// are given, cursor_to_xml and cursor_to_xmlschema fetch from a cursor whose query runs as they
// fetch, and ts_stat and ts_rewrite run the query they are given as text. SQL that such a routine
// runs can call any routine by its name, so where a pending statement has declared a routine of a
// new name, a later one may call none of them (runs).
var sqlTextRoutines = []string{
	"cursor_to_xml", "cursor_to_xmlschema",
	"database_to_xml", "database_to_xml_and_xmlschema", "database_to_xmlschema",
	"query_to_xml", "query_to_xml_and_xmlschema", "query_to_xmlschema",
	"schema_to_xml", "schema_to_xml_and_xmlschema", "schema_to_xmlschema",
	"table_to_xml", "table_to_xml_and_xmlschema", "table_to_xmlschema",
	"ts_rewrite", "ts_stat",
}

// inputRoutines are the routines of pg_catalog that resolve a type they are given by name as text
// and run its input function and, for a domain, its checks: pg_input_is_valid and
// pg_input_error_info. A domain's check can call any routine by its name, so where a pending
// statement has declared a routine of a new name, a later one may call neither (runs).
var inputRoutines = []string{"pg_input_error_info", "pg_input_is_valid"}

// catalogCallers are the routines of pg_catalog that can call a routine by a name they resolve when
// they run, sqlTextRoutines and inputRoutines, which Catalog read 14 counts in table code as it
// counts a routine outside pg_catalog.
var catalogCallers = slices.Concat(sqlTextRoutines, inputRoutines)

// runs says why an earlier pending statement can run routine, how ("by a call", "through the
// trigger T of X"), while the census does not read it, in words that follow the statement's place;
// "" where it reads it (earlierRuns). A routine a pending statement made must be one the census
// reads whole. After a pending statement has declared a routine of a new name, a routine of the
// catalog outside pg_catalog, and one of pg_catalog that runs SQL (sqlTextRoutines) or a type's
// input and domain checks (inputRoutines), may not run: each can call the declared routine by its
// name.
func (w *writeReading) runs(routine, how string, code *earlierCode) (string, error) {
	if _, ok := code.routines[routine]; ok {
		why, err := w.readWhole(routine, code, map[string]bool{})
		if err != nil || why == "" {
			return "", err
		}
		return fmt.Sprintf("can run %s, %s, and the census cannot read it whole: %s", code.created(routine), how, why), nil
	}
	if len(code.declared) == 0 {
		return "", nil
	}
	declared := code.created(code.declared[0])
	if slices.Contains(sqlTextRoutines, routine) {
		return fmt.Sprintf("can run %s, a routine of pg_catalog that runs SQL, %s, and that SQL can call %s, by its name when it runs", routine, how, declared), nil
	}
	if slices.Contains(inputRoutines, routine) {
		return fmt.Sprintf("can run %s, a routine of pg_catalog that runs the input function and the domain checks of a type it is given by name, %s, and that code can call %s, by its name when it runs", routine, how, declared), nil
	}
	held, err := w.routineNamesOf(routine)
	if err != nil || !held.outside {
		return "", err
	}
	return fmt.Sprintf("can run %s, a routine the catalog holds outside pg_catalog, %s, and it can call %s, by its name when it runs", routine, how, declared), nil
}

// readWhole says why the census cannot read whole the routines of name that pending statements
// create (code.routines), in words that follow "cannot read it whole: "; "" where it reads them,
// and then it records name for the report (earlierCode.report). It reads no routine's body: it
// reads whole only a routine of reviewedShapes, every pending create of whose name is the shape's
// statement exactly (sameShape, over the shape as shapeOf prints it once for the call), each
// routine whose body the shape calls read whole too, over a table no pending statement before has
// named in an unread way (earlierCode.shapeTableUnread) and a catalog that holds what the shapes
// rest on (shapeFactsOf). seen holds the names being read, so a call back into one of them reads
// nothing again.
func (w *writeReading) readWhole(name string, code *earlierCode, seen map[string]bool) (string, error) {
	if seen[name] {
		return "", nil
	}
	seen[name] = true
	i := slices.IndexFunc(reviewedShapes, func(shape reviewedShape) bool { return shape.name == name })
	if i < 0 {
		return "it is none of the routines whose create statement a person has reviewed (reviewedShapes)", nil
	}
	creates := code.routines[name]
	if len(creates) == 0 {
		return "no earlier pending statement creates it", nil
	}
	shape, err := shapeOf(reviewedShapes[i].create)
	if err != nil {
		return "", err
	}
	for _, routine := range creates {
		if !sameShape(shape, routine.tree, routine.text) {
			return routine.at + " creates it otherwise than the census's reviewed shape of it (reviewedShapes)", nil
		}
	}
	if code.shapeTableUnread != "" {
		return code.shapeTableUnread, nil
	}
	facts, err := w.shapeFactsOf()
	if err != nil {
		return "", err
	}
	if facts != "" {
		return "the catalog does not hold what the census's reviewed shapes rest on: " + facts, nil
	}
	for _, callee := range reviewedShapes[i].calls {
		why, err := w.readWhole(callee, code, seen)
		if err != nil {
			return "", err
		}
		if why != "" {
			return fmt.Sprintf("it calls %s, which the census cannot read whole: %s", callee, why), nil
		}
	}
	code.readWhole = append(code.readWhole, name)
	return "", nil
}

// reviewedShape is a routine whose whole create statement a person has read (reviewedShapes): its
// name, the statement as its migration writes it, and the reviewed routines its body calls.
type reviewedShape struct {
	name, create string
	calls        []string
}

// reviewedShapes are the routines the census reads whole by their create statements alone, without
// reading a body: the two sql functions of 20261130181700_artifact_reviews_carries_version, which
// the update of 20261130181734_artifact_reviews_carries_version_backfill calls. A person read each
// body as written here, over artifact_reviews' columns of the types shapeFactsQuery holds them to:
// each selects from artifact_reviews and from its own WITH alone, writes no table, and calls no
// routine but the built-ins shapeFactsQuery reads and, for the carried version, the named one. Each
// statement is held whole, every constant, name, type and option of it; a pending create that
// differs in anything is no reviewed routine. A change to either function in a later migration
// changes what was reviewed, so that migration's shape is read and written here before a census
// reads it whole.
var reviewedShapes = []reviewedShape{
	{name: "artifact_review_named_version", create: `create function artifact_review_named_version(review_version integer, review_reason text)
returns integer language sql immutable as $$
  select named.version
  from (select (regexp_match(review_reason,
    '^Carried forward from the approval of version ([1-9][0-9]{0,8}): (?:the answer to a decision block was the whole change since it|this version''s text is that version''s, unchanged|this version''s text is that version''s, with the questions it showed resolved open again|this version''s text is version [1-9][0-9]{0,8}''s, unchanged, which that approval was carried to|.+, were the whole change since it|.+, were the whole change since version [1-9][0-9]{0,8}, which that approval was carried to)[.]$'))[1]::integer) named (version)
  where named.version < review_version
$$`},
	{name: "artifact_review_carried_version", calls: []string{"artifact_review_named_version"}, create: `create function artifact_review_carried_version(
  review_artifact_id uuid, review_version integer, review_state text, review_actor jsonb, review_reason text
) returns integer language sql stable as $$
  with recursive walk (version, reason) as (
    select review_version, review_reason
    where review_state = 'approved'
    union all
    select step.version, step.reason
    from walk
    cross join lateral (
      select approval.version, approval.reason
      from artifact_reviews approval
      where approval.artifact_id = review_artifact_id
        and approval.version = artifact_review_named_version(walk.version, walk.reason)
        and approval.state = 'approved'
        and approval.actor->>'kind' = review_actor->>'kind'
        and approval.actor->>'id' = review_actor->>'id'
      order by
        exists (
          select 1
          from artifact_reviews carried
          where carried.artifact_id = review_artifact_id
            and carried.version = artifact_review_named_version(approval.version, approval.reason)
            and carried.state = 'approved'
            and carried.actor->>'kind' = review_actor->>'kind'
            and carried.actor->>'id' = review_actor->>'id'
        ),
        approval.event_seq desc nulls last, approval.created_at desc, approval.id desc
      limit 1
    ) step
  )
  select nullif(min(walk.version), review_version) from walk
$$`},
}

// reviewedBackfill is the one statement the census admits after a pending declaration of a routine
// of a new name although it uses operators whose name an operator outside pg_catalog has (vector's
// =, among them): the update of 20261130181734_artifact_reviews_carries_version_backfill, held as
// its migration writes it, every constant of it. A person read it: it updates artifact_reviews
// alone, and its operands are columns of artifact_reviews, constants and calls of the two
// reviewedShapes, all of the types shapeFactsQuery holds them to, beside carries_version, a column
// a pending statement added as pg_catalog.int4, so the shape facts prove that only operators of
// pg_catalog take them: no operator or btree class outside pg_catalog takes one of those types
// (readsBackfill). Every rule of casts, column types and domains still judges it
// (operatorsAndCasts).
const reviewedBackfill = `update artifact_reviews
set carries_version = artifact_review_carried_version(artifact_id, version, state, actor, reason)
where state = 'approved'
  and reason like 'Carried forward from the approval of version %'
  and carries_version is distinct from artifact_review_carried_version(artifact_id, version, state, actor, reason)`

// readsBackfill says whether s is reviewedBackfill exactly (sameShape) over a table to which a
// pending statement added carries_version as pg_catalog.int4, no domain
// (earlierCode.addedShapeColumns). The shapes it calls are read whole before (readWhole), so the
// shape facts hold.
func readsBackfill(s statement, code *earlierCode) (bool, error) {
	if s.node != "UpdateStmt" || code.addedShapeColumns["carries_version"] != "int4" {
		return false, nil
	}
	printed, err := shapeOf(reviewedBackfill)
	return err == nil && sameShape(printed, s.tree, s.text), err
}

// shapeOf prints sql, a reviewed statement (reviewedShapes, reviewedBackfill), as Postgres's own
// deparser prints its parse tree (deparseTree), which sameShape compares a pending statement with.
func shapeOf(sql string) (string, error) {
	held, err := parseTree(sql)
	if err != nil {
		return "", fmt.Errorf("parse a reviewed statement: %w", err)
	}
	shape, err := deparseTree(held, sql)
	if err != nil {
		return "", fmt.Errorf("deparse a reviewed statement: %w", err)
	}
	return shape, nil
}

// sameShape says whether tree, a statement a pending migration holds as text, is a reviewed
// statement exactly, shape as shapeOf prints it: Postgres's own deparser prints the two parse
// trees the same (deparseTree), every constant, a body's text among them, and every name, type
// and option, a function's language, volatility, strictness, security, parallel and leakproof
// marks and settings among them. A tree the deparser cannot print is no reviewed statement.
func sameShape(shape string, tree *pg_query.Node, text string) bool {
	pending, err := deparseTree(&pg_query.ParseResult{Stmts: []*pg_query.RawStmt{{Stmt: tree}}}, text)
	return err == nil && pending == shape
}

// deparseTree prints tree, the parse tree of sql, as SQL with go-pgquery's Deparse, Postgres's own
// deparser, and keeps parseTree's guard of the parser: once go-pgquery has panicked in this
// process it answers a parserTrappedError and calls Deparse no more, and it turns a panic of its
// own into errParserPanicked, keeping sql's firstLine as the text that trapped, which every later
// parse and deparse then answers as a trap.
func deparseTree(tree *pg_query.ParseResult, sql string) (output string, err error) {
	if first := trappedLine.Load(); first != nil {
		return "", parserTrappedError{first: *first}
	}
	defer func() {
		if recover() != nil {
			line := firstLine(sql)
			trappedLine.CompareAndSwap(nil, &line)
			output, err = "", errParserPanicked
		}
	}()
	return pgquery.Deparse(tree)
}

// shapeFactsOf reads, once for the migration, the first of what the routines of reviewedShapes
// rest on that the catalog does not hold (Catalog read 15), in words; "" where it holds all of it.
func (w *writeReading) shapeFactsOf() (string, error) {
	if w.shapeFacts != nil {
		return *w.shapeFacts, nil
	}
	var facts []string
	found, err := w.c.readInSavepoint(w.c.catalog, func(tx pgx.Tx) error {
		return tx.QueryRow(w.c.ctx, shapeFactsQuery).Scan(&facts)
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", errors.New("read what the census's reviewed shapes rest on: Postgres refused the read")
	}
	first := ""
	if len(facts) > 0 {
		first = facts[0]
	}
	w.shapeFacts = &first
	return first, nil
}

// routineNames is what Catalog read 12 finds of a routine name: whether pg_catalog holds a routine
// of it, and whether another schema does.
type routineNames struct{ inCatalog, outside bool }

// routineNamesOf reads the routineNames of name (Catalog read 12), once for the migration.
func (w *writeReading) routineNamesOf(name string) (routineNames, error) {
	if held, ok := w.routineNames[name]; ok {
		return held, nil
	}
	var held routineNames
	found, err := w.c.read(w.c.census, routineNamesQuery, name, &held.inCatalog, &held.outside)
	if err != nil {
		return held, err
	}
	if !found {
		return held, fmt.Errorf("read the routines named %s: Postgres refused the read", name)
	}
	if w.routineNames == nil {
		w.routineNames = map[string]routineNames{}
	}
	w.routineNames[name] = held
	return held, nil
}

// eventTriggersOf names the enabled event triggers of the catalog, of every event (Catalog read
// 16), once for the migration, "" where it holds none.
func (w *writeReading) eventTriggersOf() (string, error) {
	if w.eventTriggers != nil {
		return *w.eventTriggers, nil
	}
	var triggers string
	found, err := w.c.readInSavepoint(w.c.census, func(tx pgx.Tx) error {
		return tx.QueryRow(w.c.ctx, eventTriggersQuery).Scan(&triggers)
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", errors.New("read the enabled event triggers: Postgres refused the read")
	}
	w.eventTriggers = &triggers
	return triggers, nil
}

// operatorNamed reads the first operator outside pg_catalog whose name is name (Catalog read 17),
// once for the migration, "" where there is none.
func (w *writeReading) operatorNamed(name string) (string, error) {
	if held, ok := w.operatorsNamed[name]; ok {
		return held, nil
	}
	var held string
	found, err := w.c.read(w.c.census, operatorsNamedQuery, name, &held)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("read the operators named %s: Postgres refused the read", name)
	}
	if w.operatorsNamed == nil {
		w.operatorsNamed = map[string]string{}
	}
	w.operatorsNamed[name] = held
	return held, nil
}

// columnTypes is what Catalog read 18 finds of a table's columns: their names, in order, each
// column's type's oid, its type as format_type prints it, and whether that type is a built-in of
// pg_catalog; and rowTypeTaken, each cast, operator and operator class outside the built-ins that
// takes the table's row type or an array of it, in words, "" where none does.
type columnTypes struct {
	names        []string
	typeOids     []uint32
	types        []string
	builtin      []bool
	rowTypeTaken string
}

// columnTypesOf reads the columnTypes of the table of oid (Catalog read 18), once for the
// migration; nil where Postgres refuses the read.
func (w *writeReading) columnTypesOf(oid uint32) (*columnTypes, error) {
	if held, ok := w.columnTypes[oid]; ok {
		return held, nil
	}
	held := &columnTypes{}
	found, err := w.c.read(w.c.census, columnTypesQuery, oid, &held.names, &held.typeOids, &held.types, &held.builtin, &held.rowTypeTaken)
	if err != nil {
		return nil, err
	}
	if !found {
		held = nil
	}
	if w.columnTypes == nil {
		w.columnTypes = map[uint32]*columnTypes{}
	}
	w.columnTypes[oid] = held
	return held, nil
}

// resolvedType is what Catalog read 19 finds of a type name: whether it resolves to a built-in of
// pg_catalog, and the oid of the type it resolves to, 0 where it resolves to none.
type resolvedType struct {
	builtin bool
	oid     uint32
}

// builtinType reads the resolvedType of the type name, as typeNameOf spells it (Catalog read 19),
// once for the migration; not built-in and 0 where it resolves to none or Postgres refuses it.
func (w *writeReading) builtinType(name string) (resolvedType, error) {
	if held, ok := w.builtinTypes[name]; ok {
		return held, nil
	}
	var held resolvedType
	if _, err := w.c.read(w.c.catalog, builtinTypeQuery, name, &held.builtin, &held.oid); err != nil {
		return resolvedType{}, err
	}
	if w.builtinTypes == nil {
		w.builtinTypes = map[string]resolvedType{}
	}
	w.builtinTypes[name] = held
	return held, nil
}

// notBuiltin words a type that is not a built-in of pg_catalog, name as the refusal spells it and
// oid its oid, 0 where it resolves to none, with the code the catalog holds for it (typeCodeOf),
// in words that follow "of" or "casts to": "the type X, which is no built-in type of pg_catalog",
// then " and for which the catalog holds" and that code where it holds any.
func (w *writeReading) notBuiltin(name string, oid uint32) (string, error) {
	words := "the type " + name + ", which is no built-in type of pg_catalog"
	code, err := w.typeCodeOf(oid)
	if code != "" {
		words += " and for which the catalog holds " + code
	}
	return words, err
}

// typeCodeOf names the code the catalog holds for the type of oid (Catalog read 22), once for the
// migration, in words; "" where it holds none or oid is 0.
func (w *writeReading) typeCodeOf(oid uint32) (string, error) {
	if oid == 0 {
		return "", nil
	}
	if held, ok := w.typeCodes[oid]; ok {
		return held, nil
	}
	var held string
	found, err := w.c.read(w.c.census, typeCodeQuery, oid, &held)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("read the code the catalog holds for the type of oid %d: Postgres refused the read", oid)
	}
	if w.typeCodes == nil {
		w.typeCodes = map[uint32]string{}
	}
	w.typeCodes[oid] = held
	return held, nil
}

// outsideCast names the first cast the catalog holds outside the built-ins between two built-in
// types of pg_catalog (Catalog read 20), once for the migration, "" where it holds none.
func (w *writeReading) outsideCast() (string, error) {
	if w.builtinCast != nil {
		return *w.builtinCast, nil
	}
	var cast string
	found, err := w.c.readInSavepoint(w.c.census, func(tx pgx.Tx) error {
		return tx.QueryRow(w.c.ctx, outsideCastQuery).Scan(&cast)
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", errors.New("read the casts outside the built-ins: Postgres refused the read")
	}
	w.builtinCast = &cast
	return cast, nil
}

// outsideClass names the first default btree or hash operator class of a built-in type that the
// catalog holds outside the built-ins (Catalog read 21), once for the migration, "" where it holds
// none.
func (w *writeReading) outsideClass() (string, error) {
	if w.builtinClass != nil {
		return *w.builtinClass, nil
	}
	var class string
	found, err := w.c.readInSavepoint(w.c.census, func(tx pgx.Tx) error {
		return tx.QueryRow(w.c.ctx, outsideClassQuery).Scan(&class)
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", errors.New("read the default operator classes outside the built-ins: Postgres refused the read")
	}
	w.builtinClass = &class
	return class, nil
}

// events are the writes of a table that a piece of code runs for, or the kinds of one write: an
// insert, an update and a delete, and for an update the columns it names, none for every column:
// those a trigger's UPDATE OF names, or those an update sets.
type events struct {
	insert, update, delete bool
	columns                []string
}

// meets says whether code that runs for e runs for write: for an insert or a delete where e holds
// that kind, and for an update where e holds one and either names no columns, the update names
// none, or the update sets a column e names.
func (e events) meets(write events) bool {
	switch {
	case write.insert && e.insert, write.delete && e.delete:
		return true
	case write.update && e.update:
		return len(e.columns) == 0 || len(write.columns) == 0 ||
			slices.ContainsFunc(write.columns, func(column string) bool { return slices.Contains(e.columns, column) })
	}
	return false
}

// String names the writes e holds as a trigger's events read: "insert or update of a, b".
func (e events) String() string {
	var kinds []string
	if e.insert {
		kinds = append(kinds, "insert")
	}
	if e.update {
		update := "update"
		if len(e.columns) > 0 {
			update += " of " + strings.Join(e.columns, ", ")
		}
		kinds = append(kinds, update)
	}
	if e.delete {
		kinds = append(kinds, "delete")
	}
	return strings.Join(kinds, " or ")
}

// triggerEvents reads the events and the timing a trigger's bits hold, as pg_trigger.tgtype and a
// CREATE TRIGGER's timing and events hold them: insert 4, delete 8 and update 16; before 2 and
// instead of 64, after where neither is set. A truncate runs no trigger the proof meets, since a
// TRUNCATE is off the keep-on list.
func triggerEvents(timing, kinds int32) (events, string) {
	runs := events{insert: kinds&4 != 0, update: kinds&16 != 0, delete: kinds&8 != 0}
	switch {
	case timing&2 != 0:
		return runs, "before"
	case timing&64 != 0:
		return runs, "instead of"
	}
	return runs, "after"
}

// reachedWrite is one write reachOf follows: of the table relname names, which questionNames
// compares, and name names as writtenName does, for the reviewed list and the refusals, found by
// oid, or by resolving spelling in the migration's catalog (Catalog read 11) where oid is 0; of the
// kinds of write it is; following the actions of the table's foreign keys where keys is set; and
// joined to the reach through, in words that follow "through", "" for a write reachOf starts from.
type reachedWrite struct {
	relname, name, spelling string
	oid                     uint32
	kinds                   events
	keys                    bool
	through                 string
}

// writesOf reads each write node holds at any depth, a WITH's among them: an insert, and an update
// of the columns its ON CONFLICT … DO UPDATE sets; an update of the columns it sets; and a delete;
// each of the table its RangeVar names, as the statement spells it, in the order of the spellings.
// keys says whether reachOf follows the table's foreign keys from the write: a write of the
// migration, a bounded one, starts no key's action (questionWrite), and one of an earlier pending
// migration can.
func writesOf(node *pg_query.Node, keys bool) []reachedWrite {
	_, m, ok := nodeOf(node)
	if !ok {
		return nil
	}
	var writes []reachedWrite
	walk(m, func(msg protoreflect.Message) {
		var relation *pg_query.RangeVar
		var kinds events
		switch n := msg.Interface().(type) {
		case *pg_query.InsertStmt:
			relation, kinds = n.GetRelation(), events{insert: true}
			if n.GetOnConflictClause().GetAction() == pg_query.OnConflictAction_ONCONFLICT_UPDATE {
				kinds.update = true
				for _, target := range n.GetOnConflictClause().GetTargetList() {
					kinds.columns = append(kinds.columns, target.GetResTarget().GetName())
				}
			}
		case *pg_query.UpdateStmt:
			relation, kinds = n.GetRelation(), events{update: true}
			for _, target := range n.GetTargetList() {
				kinds.columns = append(kinds.columns, target.GetResTarget().GetName())
			}
		case *pg_query.DeleteStmt:
			relation, kinds = n.GetRelation(), events{delete: true}
		default:
			return
		}
		writes = append(writes, reachedWrite{relname: relation.GetRelname(), name: writtenName(relation), spelling: rangeVarOf(relation).sanitized(), kinds: kinds, keys: keys})
	})
	slices.SortStableFunc(writes, func(a, b reachedWrite) int { return strings.Compare(a.spelling, b.spelling) })
	return writes
}

// reach is what a set of writes reaches (reachOf). through says, by relname, how each table the
// writes do not name joined it, in words that follow "through" ("the trigger T of R", "its
// foreign key K to R"), and names holds those relnames sorted, so a refusal names the same table on
// every census. unbounded says, in words that follow "can write", why the census cannot tell which
// tables the writes reach and which routines they call by name; "" where it can. calls names, by
// each routine name a reviewed trigger the writes run calls (reviewedTrigger.calls), that trigger,
// and runs is the code earlier pending statements attached that the writes run.
type reach struct {
	through   map[string]string
	names     []string
	unbounded string
	calls     map[string]string
	runs      []attachedCode
}

// reachOf follows writes to a fixpoint, through the code each written table runs for the write, as
// the catalog holds it before the pending migrations apply (Catalog read 14) and, where code is not
// nil, as the earlier pending statements read so far attached it:
//
//   - an enabled trigger whose events the write meets (events.meets), its when clause unread, and
//     one whose UPDATE OF names a generated column for every update, since the column changes with
//     the columns it is computed from: a reviewed one writes the tables its entry names
//     (reviewedTrigger.writes), each by any write, and calls the routines its entry names;
//     graph_tuples' question triggers (graphTuples is its oid) write none, since the proof refuses
//     the table unless none of them runs; any other one makes the reach unbounded;
//   - a partitioned table or a parent of inheritance, whose partitions' and children's code a write
//     of it can run unread, a rule, and a default, a check, a generated column or a policy that
//     calls a routine outside pg_catalog or one of pg_catalog that runs SQL, which can write any
//     table and call any routine by name: unbounded (tableCode.unbounded);
//   - where keys is set, each foreign key that references the table with an action the write starts
//     (referencingKey.started, Catalog read 13), which writes the key's table, whose own keys the
//     reach follows on;
//   - each piece of attached code whose events the write meets runs (reach.runs), and a trigger
//     whose events it does not meet is recorded for the report (earlierCode.unrun). The census
//     counts an attached trigger's UPDATE OF as every update, since it does not read whether a
//     column it names is generated;
//   - where keys is set, each foreign key with an action that an earlier pending statement adds
//     (earlierCode.keys) and that references the table, which the reach follows as it follows the
//     catalog's, to the key's table, by its name;
//   - where an earlier pending statement renamed a column of the table (earlierCode.renamed), an
//     update of it reads as one of every column: Postgres keeps the columns of an UPDATE OF by
//     their numbers, so the names the catalog gives them before the rename are stale;
//   - where an earlier pending statement adds a foreign key with an action, a table that is a
//     partition or inherits from another (Catalog read 14) makes the reach unbounded: a pending
//     key that references a table it inherits from can reach its rows under that table's name,
//     which the census does not follow to it. A pending PARTITION OF, INHERITS, ATTACH PARTITION
//     or INHERIT makes every later reach unbounded already (recordKeys);
//   - and where code is not nil, a table to which an earlier pending statement gives a column of a
//     type that is not a built-in of pg_catalog, or columns the census does not read, makes the
//     reach unbounded (pendingColumnsWhy): the catalog's code of the table holds no such column's
//     domain checks and defaults.
//
// A table whose name resolves to none holds no code of the catalog: a write of it fails, or it is
// one a pending statement creates, whose code is the attached code.
func (w *writeReading) reachOf(writes []reachedWrite, graphTuples uint32, code *earlierCode) (*reach, error) {
	r := &reach{through: map[string]string{}, calls: map[string]string{}}
	if code != nil && code.unreadKey != "" {
		r.unbounded = "a table through a foreign key that " + code.unreadKey + ", which the census does not read"
		return r, nil
	}
	seen := map[string]bool{}
	for len(writes) > 0 && r.unbounded == "" {
		t := writes[0]
		writes = writes[1:]
		if t.oid == 0 && t.spelling != "" {
			var err error
			if _, t.oid, err = w.relationOf(t.spelling); err != nil {
				return nil, err
			}
		}
		if code != nil && len(code.renamed[t.relname]) > 0 {
			t.kinds.columns = nil
		}
		visit := fmt.Sprint(t.relname, "\x00", t.oid, "\x00", t.kinds, "\x00", t.keys)
		if seen[visit] {
			continue
		}
		seen[visit] = true
		if _, ok := r.through[t.relname]; t.through != "" && !ok {
			r.through[t.relname] = t.through
		}
		if code != nil {
			for _, attached := range code.attached[t.relname] {
				switch {
				case attached.runs.meets(t.kinds):
					r.runs = append(r.runs, attached)
				case attached.trigger != "":
					code.unrun = append(code.unrun, fmt.Sprintf("%s of %s, which runs %s %s", attached.trigger, t.name, attached.timing, attached.runs))
				}
			}
			for _, key := range code.keys[t.relname] {
				if kinds, ok := key.started(t.kinds); ok && t.keys {
					writes = append(writes, reachedWrite{relname: key.relname, name: key.name, spelling: key.spelling, kinds: kinds, keys: true, through: "its foreign key to " + t.name + ", which " + key.at + " adds"})
				}
			}
			why, err := w.pendingColumnsWhy(code.columns[t.relname])
			if err != nil {
				return nil, err
			}
			if why != "" {
				r.unbounded = t.name + why
				break
			}
		}
		if t.oid == 0 {
			continue
		}
		held, err := w.tableCodeOf(t.oid)
		if err != nil {
			return nil, err
		}
		if why := held.unbounded(t.kinds); why != "" {
			r.unbounded = t.name + why
			break
		}
		if code != nil && len(code.keys) > 0 && held.inherits {
			r.unbounded = t.name + ", which is a partition or inherits from another table, so a foreign key an earlier pending statement adds can reach it under that table's name"
			break
		}
		for _, trigger := range held.triggers {
			if !trigger.runs.meets(t.kinds) {
				continue
			}
			_, question := questionTupleTriggers[trigger.name]
			switch i := slices.IndexFunc(w.reviewed, func(entry reviewedTrigger) bool { return entry.table == t.name && entry.trigger == trigger.name }); {
			case i >= 0:
				via := "the trigger " + trigger.name + " of " + t.name
				for _, written := range w.reviewed[i].writes {
					writes = append(writes, reachedWrite{relname: written, name: written, spelling: rangeVar{Relname: written}.sanitized(), kinds: events{insert: true, update: true, delete: true}, keys: true, through: via})
				}
				for _, call := range w.reviewed[i].calls {
					if _, ok := r.calls[call]; !ok {
						r.calls[call] = via
					}
				}
			case question && t.oid == graphTuples:
			default:
				r.unbounded = fmt.Sprintf("%s, whose trigger %s is not on the census's reviewed list", t.name, trigger.name)
			}
			if r.unbounded != "" {
				break
			}
		}
		if r.unbounded != "" || !t.keys {
			continue
		}
		keys, found, err := w.referencingKeysOf(t.oid)
		if err != nil {
			return nil, err
		}
		if !found {
			r.unbounded = t.name + ", whose foreign keys the census cannot read"
			break
		}
		for _, key := range keys {
			if kinds, ok := key.started(t.kinds); ok {
				writes = append(writes, reachedWrite{relname: key.relname, name: key.name, oid: key.oid, kinds: kinds, keys: true, through: "its foreign key " + key.key + " to " + t.name})
			}
		}
	}
	r.names = slices.Sorted(maps.Keys(r.through))
	return r, nil
}

// writeSetOf reads the migration's write set once and keeps it (writeReading.writeSet): what the
// migration's writes reach (reachOf), from its insert into table, graph_tuples, found by oid, and
// each other insert and update of the migration (writesOf), whose table Catalog read 11 resolves.
// A bounded write starts no action of a foreign key, so the set follows keys only from the tables
// a trigger or a key's action writes.
func (w *writeReading) writeSetOf(table string, oid uint32) (*reach, error) {
	if w.writeSet != nil {
		return w.writeSet, nil
	}
	start := []reachedWrite{{relname: table, name: table, oid: oid, kinds: events{insert: true}}}
	for _, s := range w.statements {
		for _, write := range writesOf(s.tree, false) {
			if write.relname != table {
				start = append(start, write)
			}
		}
	}
	set, err := w.reachOf(start, oid, nil)
	if err != nil {
		return nil, err
	}
	w.writeSet = set
	return set, nil
}

// tableCode is what Catalog read 14 finds of the code a write of a table runs (reachOf): its
// enabled triggers, without those a foreign key makes, sorted by name; whether it has a rule and
// row-level security, whether it is a partition or inherits from another table, and whether it is
// partitioned or another table inherits from it; and the first routine outside pg_catalog, or of
// pg_catalog that runs SQL, one of its defaults, checks, generated columns or policies calls, a
// domain's among them, as the read names it, "" for each kind where none does.
type tableCode struct {
	triggers                              []catalogTrigger
	ruled, rowSecurity, inherits, parent  bool
	defaults, checks, generated, policies string
}

// catalogTrigger is one enabled trigger of a table as Catalog read 14 reads it: its name and the
// writes it runs for, every update where its UPDATE OF names a generated column.
type catalogTrigger struct {
	name string
	runs events
}

// unbounded says why the census cannot bound what a write of kinds of the table c is of reaches,
// in words that follow the table's name; "" where it can: a table whose code it cannot read; a
// partitioned table or a parent of inheritance, a write of which routes rows into its partitions
// or writes its children's, whose triggers, defaults, checks and policies the census does not
// read, before any code of its own; a rule, which can run any statement beside the write or in its
// place; and a default an insert or an update can run, a check or a generated column either runs,
// or a policy any write runs, that calls a routine outside pg_catalog or one of pg_catalog that
// runs SQL (calledRoutine).
func (c *tableCode) unbounded(write events) string {
	writes := write.insert || write.update
	switch {
	case c == nil:
		return ", whose code the census cannot read"
	case c.parent:
		return ", which has partitions or tables that inherit from it, whose code the census does not read"
	case c.ruled:
		return ", which has a rule"
	case writes && c.defaults != "":
		return ", whose default calls " + calledRoutine(c.defaults)
	case writes && c.checks != "":
		return ", whose check calls " + calledRoutine(c.checks)
	case writes && c.generated != "":
		return ", whose generated column calls " + calledRoutine(c.generated)
	case c.policies != "":
		return ", whose policy calls " + calledRoutine(c.policies)
	}
	return ""
}

// calledRoutine names routine, a routine table code calls as Catalog read 14 names it, in words
// that follow "calls": one outside pg_catalog, or one of pg_catalog that runs SQL
// (sqlTextRoutines) or a type's input and domain checks (inputRoutines), which the read names
// after pg_catalog and a dot.
func calledRoutine(routine string) string {
	name, ok := strings.CutPrefix(routine, "pg_catalog.")
	switch {
	case !ok:
		return routine + ", a routine outside pg_catalog"
	case slices.Contains(inputRoutines, name):
		return name + ", a routine of pg_catalog that runs the input function and the domain checks of a type it is given by name"
	}
	return name + ", a routine of pg_catalog that runs SQL"
}

// tableCodeOf reads the tableCode of the table of oid (Catalog read 14), once for the migration;
// nil where the read finds none.
func (w *writeReading) tableCodeOf(oid uint32) (*tableCode, error) {
	if held, ok := w.tableCodes[oid]; ok {
		return held, nil
	}
	var names, columnTriggers, columns []string
	var types []int32
	held := &tableCode{}
	found, err := w.c.readInSavepoint(w.c.census, func(tx pgx.Tx) error {
		return tx.QueryRow(w.c.ctx, tableCodeQuery, oid, catalogCallers).Scan(&names, &types, &columnTriggers, &columns, &held.ruled, &held.rowSecurity,
			&held.inherits, &held.parent, &held.defaults, &held.checks, &held.generated, &held.policies)
	})
	if err != nil {
		return nil, err
	}
	if !found {
		held = nil
	} else {
		for i, name := range names {
			runs, _ := triggerEvents(types[i], types[i])
			for j, trigger := range columnTriggers {
				if trigger == name {
					runs.columns = append(runs.columns, columns[j])
				}
			}
			held.triggers = append(held.triggers, catalogTrigger{name: name, runs: runs})
		}
	}
	if w.tableCodes == nil {
		w.tableCodes = map[uint32]*tableCode{}
	}
	w.tableCodes[oid] = held
	return held, nil
}

// referencingKey is one foreign key that references a table with an action: one the catalog holds
// (Catalog read 13), or one an earlier pending statement adds (earlierCode.keys). It holds the
// key's table, by relname, by the name writtenName would give it, by oid, 0 for a pending key, and
// by its spelling, which resolves a pending key's table; the key's name, "" for a pending key; its
// actions on a delete and on an update of the row it references, as pg_constraint's confdeltype
// and confupdtype, and the parse tree's fk_del_action and fk_upd_action, give them; and, for a
// pending key, the place of the statement that adds it.
type referencingKey struct {
	relname, name, spelling string
	oid                     uint32
	key                     string
	onDelete, onUpdate      string
	at                      string
}

// foreignKeyActions are the actions a foreign key takes on a delete or an update of the row it
// references, as pg_constraint's confdeltype and confupdtype and the parse tree's fk_del_action
// and fk_upd_action give them: no action, restrict, cascade, set null and set default.
var foreignKeyActions = []string{"a", "r", "c", "n", "d"}

// writingAction says whether a, one of foreignKeyActions, writes the key's own table: a cascade, a
// set null or a set default.
func writingAction(a string) bool { return a == "c" || a == "n" || a == "d" }

// started says what write of the key's table a write of the referenced table, of kinds, starts
// through the key's actions: a delete's cascade deletes, its set null or set default updates, and
// an update's cascade, set null or set default updates, each of the key's columns, read as any
// column; ok false where it starts none. The census does not read which columns an update sets
// against those the key references, which only counts more.
func (k referencingKey) started(write events) (events, bool) {
	var induced events
	if write.delete {
		induced.delete = k.onDelete == "c"
		induced.update = k.onDelete == "n" || k.onDelete == "d"
	}
	if write.update && writingAction(k.onUpdate) {
		induced.update = true
	}
	return induced, induced.delete || induced.update
}

// referencingKeysOf reads the referencingKeys of the table of oid (Catalog read 13), once for the
// migration, found false where the read fails.
func (w *writeReading) referencingKeysOf(oid uint32) ([]referencingKey, bool, error) {
	if keys, ok := w.referencingKeys[oid]; ok {
		return keys, true, nil
	}
	var relnames, names, keyNames, onDelete, onUpdate []string
	var oids []uint32
	found, err := w.c.read(w.c.census, referencingKeysQuery, oid, &relnames, &names, &oids, &keyNames, &onDelete, &onUpdate)
	if err != nil || !found {
		return nil, false, err
	}
	keys := make([]referencingKey, len(relnames))
	for i := range relnames {
		keys[i] = referencingKey{relname: relnames[i], name: names[i], oid: oids[i], key: keyNames[i], onDelete: onDelete[i], onUpdate: onUpdate[i]}
	}
	if w.referencingKeys == nil {
		w.referencingKeys = map[uint32][]referencingKey{}
	}
	w.referencingKeys[oid] = keys
	return keys, true, nil
}

// earlierCode is what the proof reads of the code the earlier pending migrations make, statement
// by statement in the order they apply (questionEarlier), so that it judges each later statement
// that can run that code (earlierRuns), and what it read whole of it, for the report.
type earlierCode struct {
	// routines are the routines the pending statements read so far create, by name, the last part
	// of the routine's: each create of that name, an overload or a replace among them, with the
	// statement's place; declared are their names, in the order of their first create.
	routines map[string][]pendingRoutine
	declared []string
	// attached is the code the statements attach to a table, by the table's relname
	// (earlierCodeOf).
	attached map[string][]attachedCode
	// keys are the foreign keys with an action, a cascade, a set null or a set default, that the
	// statements add, by the relname of the table each references (record, reachOf).
	keys map[string][]referencingKey
	// unreadKey says which statement can add, change or carry a foreign key the census cannot
	// read whole (recordKeys). Every reach after it is unbounded (reachOf).
	unreadKey string
	// shapeTableUnread says, in words that follow "cannot read it whole: ", the first statement
	// before the one being read that names shapesTable in a way the census does not read
	// (noteShapeTable); "" where none does. addedShapeColumns are the columns of a reviewed type
	// the statements add to the table, each with its type's name as shapeColumnType gives it,
	// which a check of the table may compare (shapeCheck).
	shapeTableUnread  string
	addedShapeColumns map[string]string
	// columns are the types the statements give columns, by the table's relname and the column's
	// name, each the type's name as typeNameOf spells it, "" where the census cannot read it; the
	// column "" stands for the columns a CREATE TABLE gives that the census does not read (LIKE,
	// INHERITS, PARTITION OF, OF a type). renamed are the columns the statements rename, by the
	// table's relname, each new name with the name it had (recordColumns, assignmentWhy, reachOf).
	columns, renamed map[string]map[string]string
	// backfills are the places of the statements the census read as its reviewed back-fill
	// (readsBackfill), for the report.
	backfills []string
	// readWhole names each pending routine the census read whole, and unrun each trigger a pending
	// statement attached that a write met and does not run, in words, for the report.
	readWhole, unrun []string
}

// newEarlierCode makes the earlierCode of no pending statement, its maps made for record and
// noteShapeTable to fill.
func newEarlierCode() *earlierCode {
	return &earlierCode{routines: map[string][]pendingRoutine{}, attached: map[string][]attachedCode{}, keys: map[string][]referencingKey{},
		addedShapeColumns: map[string]string{}, columns: map[string]map[string]string{}, renamed: map[string]map[string]string{}}
}

// created names name, a routine a pending statement declares, with the place of its first create,
// in words that end "creates": "census_later, which statement 1 of … creates".
func (c *earlierCode) created(name string) string {
	return name + ", which " + c.routines[name][0].at + " creates"
}

// pendingRoutine is one create of a routine by an earlier pending statement: its parse node, the
// statement's text, whose firstLine a panic of the deparser keeps (deparseTree), and the
// statement's place, "statement 1 of the earlier pending migration <name>".
type pendingRoutine struct {
	tree     *pg_query.Node
	text, at string
}

// attachedCode is one piece of code an earlier pending statement attaches to a table to run on its
// writes: the table's relname, the routines it calls, the operators it uses (operatorNames), how it
// runs, in words that follow "through" ("the trigger T of X", "a default of X"), the writes it
// runs for, and, for a trigger, the trigger's name and timing, "" for code of another kind.
type attachedCode struct {
	table               string
	routines, operators []string
	how                 string
	runs                events
	trigger, timing     string
}

// madeCode is what a statement of an earlier pending migration runs when it applies and what it
// attaches to a table to run later (earlierCodeOf): runs names each routine it calls, by the last
// part of its name, operators each operator it uses (operatorNames), and attached each piece of
// code it attaches.
type madeCode struct {
	runs, operators []string
	attached        []attachedCode
}

// earlierCodeOf reads the madeCode of s, which the proof admits. An operator a stored expression
// uses is code attached to its table, as a call there is, run where a later write runs the
// expression and run at once where s computes it:
//
//   - a CREATE TRIGGER attaches its function, and each routine its when clause calls and each
//     operator it uses, to its table, for the writes its events name, every update where it names
//     UPDATE OF columns;
//   - a CREATE TABLE attaches the routines and operators of its columns' defaults, checks and
//     generated columns and of its table checks, for an insert and an update, and runs each other
//     routine it names and each other operator it uses, of a partition bound or key among them;
//   - an ALTER TABLE attaches the routines and operators of a set default and of a check, which it
//     also runs where it validates the check over the rows already there, runs and attaches those
//     of an added column's default, check and generated column, which it computes for each row
//     already there, and runs every other routine it names and operator it uses, of an ALTER
//     COLUMN … TYPE's USING among them;
//   - a CREATE FUNCTION runs and attaches nothing: its body runs only where it is called
//     (readWhole);
//   - every other statement runs each routine it calls and each operator it uses, of a CREATE
//     INDEX's expressions and predicate among them.
func earlierCodeOf(s statement) madeCode {
	var made madeCode
	switch s.node {
	case "CreateFunctionStmt":
	case "CreateTrigStmt":
		trigger := s.tree.GetCreateTrigStmt()
		table := trigger.GetRelation().GetRelname()
		runs, timing := triggerEvents(trigger.GetTiming(), trigger.GetEvents())
		when := trigger.GetWhenClause().ProtoReflect()
		made.attached = append(made.attached, attachedCode{
			table:     table,
			routines:  append([]string{lastName(trigger.GetFuncname())}, callNames(when)...),
			operators: operatorNames(when),
			how:       "the trigger " + trigger.GetTrigname() + " of " + table,
			runs:      runs, trigger: trigger.GetTrigname(), timing: timing,
		})
	case "CreateStmt":
		create := s.tree.GetCreateStmt()
		table := create.GetRelation().GetRelname()
		for _, element := range create.GetTableElts() {
			constraints := element.GetColumnDef().GetConstraints()
			if element.GetConstraint() != nil {
				constraints = []*pg_query.Node{element}
			}
			for _, constraint := range constraints {
				made.attach(table, constraint.GetConstraint(), false)
			}
		}
		made.run(create.GetPartbound().ProtoReflect())
		made.run(create.GetPartspec().ProtoReflect())
	case "AlterTableStmt":
		alter := s.tree.GetAlterTableStmt()
		table := alter.GetRelation().GetRelname()
		for _, item := range alter.GetCmds() {
			command := item.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_ColumnDefault:
				made.attachExpr(table, "a default of "+table, command.GetDef().ProtoReflect(), false)
			case pg_query.AlterTableType_AT_AddConstraint:
				constraint := command.GetDef().GetConstraint()
				made.attach(table, constraint, !constraint.GetSkipValidation())
			case pg_query.AlterTableType_AT_AddColumn:
				for _, constraint := range command.GetDef().GetColumnDef().GetConstraints() {
					made.attach(table, constraint.GetConstraint(), true)
				}
			default:
				made.run(command.ProtoReflect())
			}
		}
	default:
		made.run(s.tree.ProtoReflect())
	}
	slices.Sort(made.operators)
	made.operators = slices.Compact(made.operators)
	return made
}

// run adds to m the routines expr calls and the operators it uses, which the statement runs at
// once.
func (m *madeCode) run(expr protoreflect.Message) {
	m.runs = append(m.runs, callNames(expr)...)
	m.operators = append(m.operators, operatorNames(expr)...)
}

// attach adds to m the code of constraint, of the table of relname table: a default, a check or a
// generated column attaches its routines and operators (attachExpr), and runs them too where now
// says the statement computes them over the rows already there; any other constraint runs them. A
// check the statement names is named so in the words of a refusal.
func (m *madeCode) attach(table string, constraint *pg_query.Constraint, now bool) {
	var how string
	switch constraint.GetContype() {
	case pg_query.ConstrType_CONSTR_DEFAULT:
		how = "a default of " + table
	case pg_query.ConstrType_CONSTR_CHECK:
		how = "a check of " + table
		if name := constraint.GetConname(); name != "" {
			how = "the check " + name + " of " + table
		}
	case pg_query.ConstrType_CONSTR_GENERATED:
		how = "a generated column of " + table
	default:
		m.run(constraint.ProtoReflect())
		return
	}
	m.attachExpr(table, how, constraint.GetRawExpr().ProtoReflect(), now)
}

// attachExpr adds to m the routines expr calls and the operators it uses as one piece of code
// attached to the table of relname table to run how, in words that follow "through", for an insert
// and an update, and run at once too where now says the statement computes expr over the rows
// already there. An expression that calls nothing and uses no operator attaches nothing.
func (m *madeCode) attachExpr(table, how string, expr protoreflect.Message, now bool) {
	code := attachedCode{table: table, routines: callNames(expr), operators: operatorNames(expr), how: how, runs: events{insert: true, update: true}}
	if len(code.routines) == 0 && len(code.operators) == 0 {
		return
	}
	m.attached = append(m.attached, code)
	if now {
		m.runs = append(m.runs, code.routines...)
		m.operators = append(m.operators, code.operators...)
	}
}

// implicitOperators are the operators Postgres can compare with where an expression names none: a
// CASE with an argument, DISTINCT, GROUP BY, ORDER BY without USING, a set operation without ALL,
// a window, an aggregate's DISTINCT, a join's USING or NATURAL, and GREATEST or LEAST.
var implicitOperators = []string{"<", "=", ">"}

// operatorNames names each operator under m, sorted and each once, by the name Postgres picks it
// by, so a refusal names the same operator on every census: an A_Expr's, OPERATOR(schema.op)
// among them, IN, DISTINCT, NULLIF, LIKE, ILIKE and SIMILAR as the operators the parser names
// them by, and a BETWEEN as <= and >=; a SortBy's USING operator; a SubLink's operator; an
// exclusion constraint's operators; and implicitOperators where m compares without naming one.
func operatorNames(m protoreflect.Message) []string {
	var operators []string
	implicit := func() { operators = append(operators, implicitOperators...) }
	walk(m, func(msg protoreflect.Message) {
		switch n := msg.Interface().(type) {
		case *pg_query.A_Expr:
			switch n.GetKind() {
			case pg_query.A_Expr_Kind_AEXPR_BETWEEN, pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN,
				pg_query.A_Expr_Kind_AEXPR_BETWEEN_SYM, pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM:
				operators = append(operators, "<=", ">=")
			default:
				operators = append(operators, lastName(n.GetName()))
			}
		case *pg_query.SortBy:
			if len(n.GetUseOp()) > 0 {
				operators = append(operators, lastName(n.GetUseOp()))
			} else {
				implicit()
			}
		case *pg_query.SubLink:
			operators = append(operators, lastName(n.GetOperName()))
		case *pg_query.CaseExpr:
			if n.GetArg() != nil {
				implicit()
			}
		case *pg_query.SelectStmt:
			setOperation := n.GetOp() == pg_query.SetOperation_SETOP_UNION || n.GetOp() == pg_query.SetOperation_SETOP_INTERSECT ||
				n.GetOp() == pg_query.SetOperation_SETOP_EXCEPT
			if len(n.GetDistinctClause()) > 0 || len(n.GetGroupClause()) > 0 || len(n.GetWindowClause()) > 0 || setOperation && !n.GetAll() {
				implicit()
			}
		case *pg_query.WindowDef:
			if len(n.GetPartitionClause()) > 0 {
				implicit()
			}
		case *pg_query.FuncCall:
			if n.GetAggDistinct() {
				implicit()
			}
		case *pg_query.JoinExpr:
			if len(n.GetUsingClause()) > 0 || n.GetIsNatural() {
				implicit()
			}
		case *pg_query.MinMaxExpr:
			implicit()
		case *pg_query.Constraint:
			for _, pair := range n.GetExclusions() {
				if items := pair.GetList().GetItems(); len(items) == 2 {
					operators = append(operators, lastName(items[1].GetList().GetItems()))
				}
			}
		}
	})
	operators = slices.DeleteFunc(operators, func(operator string) bool { return operator == "" })
	slices.Sort(operators)
	return slices.Compact(operators)
}

// callNames names each routine a FuncCall under m calls, by the last part of its name, sorted and
// each once, so a refusal names the same routine on every census.
func callNames(m protoreflect.Message) []string {
	var calls []string
	walk(m, func(msg protoreflect.Message) {
		if call, ok := msg.Interface().(*pg_query.FuncCall); ok {
			calls = append(calls, lastName(call.GetFuncname()))
		}
	})
	slices.Sort(calls)
	return slices.Compact(calls)
}

// lastName is the last part of a name as the parse tree gives it, "" for none.
func lastName(parts []*pg_query.Node) string {
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1].GetString_().GetSval()
}

// record adds to c what statement s, at place, which the proof admits, makes for the statements
// after it: the routine it creates, the code it attaches to tables (made), the foreign keys it
// adds (recordKeys), and the column types it gives and the columns it renames (recordColumns).
func (c *earlierCode) record(s statement, place string, made madeCode) {
	if s.node == "CreateFunctionStmt" {
		name := lastName(s.tree.GetCreateFunctionStmt().GetFuncname())
		if _, ok := c.routines[name]; !ok {
			c.declared = append(c.declared, name)
		}
		c.routines[name] = append(c.routines[name], pendingRoutine{tree: s.tree, text: s.text, at: place})
	}
	for _, attached := range made.attached {
		c.attached[attached.table] = append(c.attached[attached.table], attached)
	}
	c.recordKeys(s, place)
	c.recordColumns(s)
}

// recordColumns adds to c the column types s gives, a CREATE TABLE's, an added column's and an
// altered column's, and the columns s renames, for the writes of later statements (assignmentWhy)
// and the UPDATE OF triggers of a table whose column s renames (reachOf).
func (c *earlierCode) recordColumns(s statement) {
	give := func(table, column string, typ *pg_query.TypeName) {
		if c.columns[table] == nil {
			c.columns[table] = map[string]string{}
		}
		name := ""
		if typ != nil {
			if spelled, _, ok := typeNameOf(typ); ok {
				name = spelled
			}
		}
		c.columns[table][column] = name
	}
	switch s.node {
	case "CreateStmt":
		create := s.tree.GetCreateStmt()
		table := create.GetRelation().GetRelname()
		if create.GetPartbound() != nil || len(create.GetInhRelations()) > 0 || create.GetOfTypename() != nil {
			give(table, "", nil)
		}
		for _, element := range create.GetTableElts() {
			switch {
			case element.GetColumnDef() != nil:
				give(table, element.GetColumnDef().GetColname(), element.GetColumnDef().GetTypeName())
			case element.GetTableLikeClause() != nil:
				give(table, "", nil)
			}
		}
	case "AlterTableStmt":
		table := s.tree.GetAlterTableStmt().GetRelation().GetRelname()
		for _, item := range s.tree.GetAlterTableStmt().GetCmds() {
			command := item.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_AddColumn:
				give(table, command.GetDef().GetColumnDef().GetColname(), command.GetDef().GetColumnDef().GetTypeName())
			case pg_query.AlterTableType_AT_AlterColumnType:
				give(table, command.GetName(), command.GetDef().GetColumnDef().GetTypeName())
			}
		}
	case "RenameStmt":
		rename := s.tree.GetRenameStmt()
		if rename.GetRenameType() != pg_query.ObjectType_OBJECT_COLUMN {
			return
		}
		table, old, renamed := rename.GetRelation().GetRelname(), rename.GetSubname(), rename.GetNewname()
		if c.renamed[table] == nil {
			c.renamed[table] = map[string]string{}
		}
		c.renamed[table][renamed] = old
		if typ, ok := c.columns[table][old]; ok {
			c.columns[table][renamed] = typ
			delete(c.columns[table], old)
		}
	}
}

// recordKeys reads the foreign keys s adds, at place, for statements after it. It reads a CREATE
// TABLE's column and table constraints, and an ALTER TABLE's ADD CONSTRAINT and ADD COLUMN
// constraints. It matches referenced tables by relname, in any schema, which only follows more.
// An unread key, and a statement that can add, change or carry keys in any other way, makes every
// later reach unbounded: partition attachment and detachment, inheritance, LIKE and ALTER
// CONSTRAINT among them. Keys with no writing action are read whole too, then need no walk.
func (c *earlierCode) recordKeys(s statement, place string) {
	var table *pg_query.RangeVar
	var constraints []*pg_query.Constraint
	var unread string
	switch s.node {
	case "CreateStmt":
		create := s.tree.GetCreateStmt()
		table = create.GetRelation()
		switch {
		case create.GetPartbound() != nil:
			unread = "creates a partition"
		case len(create.GetInhRelations()) > 0:
			unread = "creates a table with inheritance"
		}
		for _, elements := range [][]*pg_query.Node{create.GetTableElts(), create.GetConstraints()} {
			for _, element := range elements {
				switch {
				case element.GetTableLikeClause() != nil:
					unread = "creates a table with LIKE"
				case element.GetConstraint() != nil:
					constraints = append(constraints, element.GetConstraint())
				case element.GetColumnDef() != nil:
					for _, constraint := range element.GetColumnDef().GetConstraints() {
						constraints = append(constraints, constraint.GetConstraint())
					}
				default:
					unread = "creates a table with an unread element"
				}
			}
		}
	case "AlterTableStmt":
		table = s.tree.GetAlterTableStmt().GetRelation()
		for _, item := range s.tree.GetAlterTableStmt().GetCmds() {
			command := item.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_AddConstraint:
				constraints = append(constraints, command.GetDef().GetConstraint())
			case pg_query.AlterTableType_AT_AddColumn:
				for _, constraint := range command.GetDef().GetColumnDef().GetConstraints() {
					constraints = append(constraints, constraint.GetConstraint())
				}
			case pg_query.AlterTableType_AT_AttachPartition, pg_query.AlterTableType_AT_DetachPartition,
				pg_query.AlterTableType_AT_DetachPartitionFinalize, pg_query.AlterTableType_AT_AddInherit,
				pg_query.AlterTableType_AT_DropInherit, pg_query.AlterTableType_AT_AlterConstraint,
				pg_query.AlterTableType_AT_ReAddConstraint, pg_query.AlterTableType_ALTER_TABLE_TYPE_UNDEFINED:
				unread = "holds the alter table subcommand " + strings.TrimPrefix(command.GetSubtype().String(), "AT_")
			}
		}
	}
	_, m, _ := nodeOf(s.tree)
	walk(m, func(msg protoreflect.Message) {
		if key, ok := msg.Interface().(*pg_query.Constraint); ok && key.GetContype() == pg_query.ConstrType_CONSTR_FOREIGN && !slices.Contains(constraints, key) {
			unread = "holds a foreign key in an unread form"
		}
	})
	for _, key := range constraints {
		if key.GetContype() != pg_query.ConstrType_CONSTR_FOREIGN {
			continue
		}
		if table.GetRelname() == "" || key.GetPktable().GetRelname() == "" ||
			!slices.Contains(foreignKeyActions, key.GetFkDelAction()) || !slices.Contains(foreignKeyActions, key.GetFkUpdAction()) {
			unread = "holds a foreign key whose tables or actions the census cannot read"
			continue
		}
		if !writingAction(key.GetFkDelAction()) && !writingAction(key.GetFkUpdAction()) {
			continue
		}
		referenced := key.GetPktable().GetRelname()
		c.keys[referenced] = append(c.keys[referenced], referencingKey{relname: table.GetRelname(), name: writtenName(table), spelling: rangeVarOf(table).sanitized(),
			onDelete: key.GetFkDelAction(), onUpdate: key.GetFkUpdAction(), at: place})
	}
	if unread != "" && c.unreadKey == "" {
		c.unreadKey = place + " " + unread
	}
}

// shapesTable is the table the routines of reviewedShapes read, whose kind, row-level security and
// column types the census reads before the pending migrations apply (shapeFactsQuery), and
// shapesColumns are the columns of it the shapes read, which shapeFactsQuery holds to their types.
const shapesTable = "artifact_reviews"

var shapesColumns = []string{"artifact_id", "version", "state", "actor", "reason", "event_seq", "created_at", "id"}

// noteShapeTable records in c, as shapeTableUnread, statement s at place where it is the first
// that names shapesTable, in any schema, which only refuses more, in a way the census does not read
// (shapeTableChange). The census reads the table's columns, kind and row-level security before
// the pending migrations apply, so a routine a reviewed shape runs after such a statement reads a
// table the census did not read (readWhole).
func (c *earlierCode) noteShapeTable(s statement, place string) {
	if c.shapeTableUnread != "" {
		return
	}
	if _, ok := questionNames(s, shapesTable); !ok {
		return
	}
	if what := shapeTableChange(s, c.addedShapeColumns); what != "" {
		c.shapeTableUnread = fmt.Sprintf("%s names %s in %s, which the census does not read, so it did not read the table the reviewed shapes run over", place, shapesTable, what)
	}
}

// shapeTableChange says what s, a statement that names shapesTable, does to the table that the
// census does not read, in words that follow "names artifact_reviews in "; "" where s is one it
// reads: an ALTER TABLE of the table each of whose subcommands adds a column with no default or a
// constant one and no constraint but NOT NULL, NULL and a check shapeCheck reads, sets a column's
// default to a constant, or adds a check shapeCheck reads, NOT VALID or not; and a CREATE TRIGGER
// on the table, whose code the census judges as attached code (earlierRuns). The four statements
// of 20261130181700_artifact_reviews_carries_version on the table are of these. added are the
// columns of a reviewed type the pending statements have added to the table so far, to which an
// added column of a reviewed type joins (shapeColumnType).
func shapeTableChange(s statement, added map[string]string) string {
	switch s.node {
	case "CreateTrigStmt":
		if s.tree.GetCreateTrigStmt().GetRelation().GetRelname() == shapesTable {
			return ""
		}
	case "AlterTableStmt":
		alter := s.tree.GetAlterTableStmt()
		if alter.GetRelation().GetRelname() != shapesTable {
			return "an alter of another table, a reference to it among them"
		}
		for _, item := range alter.GetCmds() {
			if what := shapeTableCommand(item.GetAlterTableCmd(), added); what != "" {
				return what
			}
		}
		return ""
	case "CreateStmt":
		if s.tree.GetCreateStmt().GetRelation().GetRelname() == shapesTable {
			return "a create of a table of its name"
		}
		return "a create of another table, a reference to it among them"
	case "RenameStmt":
		return "a rename"
	case "DropStmt":
		return "a drop"
	}
	return statementKind(s.node)
}

// shapeCheckRule is what a check of shapesTable must be for the census to read it (shapeCheck),
// in words that follow "a check that is ".
const shapeCheckRule = "no comparison of the reviewed columns and constants by =, <>, !=, <, <=, > or >="

// shapeTableCommand says what command, a subcommand of an ALTER TABLE of shapesTable, does that
// the census does not read, in words that follow "names artifact_reviews in "; "" where it is one
// shapeTableChange reads.
func shapeTableCommand(command *pg_query.AlterTableCmd, added map[string]string) string {
	switch command.GetSubtype() {
	case pg_query.AlterTableType_AT_AddColumn:
		column := command.GetDef().GetColumnDef()
		if typ := shapeColumnType(column.GetTypeName()); typ != "" {
			added[column.GetColname()] = typ
		}
		for _, item := range column.GetConstraints() {
			constraint := item.GetConstraint()
			switch constraint.GetContype() {
			case pg_query.ConstrType_CONSTR_NOTNULL, pg_query.ConstrType_CONSTR_NULL:
			case pg_query.ConstrType_CONSTR_DEFAULT:
				if constraint.GetRawExpr().GetAConst() == nil {
					return "an added column whose default is no constant"
				}
			case pg_query.ConstrType_CONSTR_CHECK:
				if !shapeCheck(constraint.GetRawExpr(), added) {
					return "an added column whose check is " + shapeCheckRule
				}
			default:
				return "an added column with a constraint other than NOT NULL, NULL, a constant default or a check"
			}
		}
	case pg_query.AlterTableType_AT_ColumnDefault:
		if command.GetDef().GetAConst() == nil {
			return "a default that is no constant"
		}
	case pg_query.AlterTableType_AT_AddConstraint:
		constraint := command.GetDef().GetConstraint()
		switch {
		case constraint.GetContype() == pg_query.ConstrType_CONSTR_FOREIGN:
			return "a foreign key"
		case constraint.GetContype() != pg_query.ConstrType_CONSTR_CHECK:
			return "a constraint other than a check"
		case !shapeCheck(constraint.GetRawExpr(), added):
			return "a check that is " + shapeCheckRule
		}
	case pg_query.AlterTableType_AT_AlterColumnType:
		return "an alter of a column's type"
	case pg_query.AlterTableType_AT_EnableRowSecurity, pg_query.AlterTableType_AT_DisableRowSecurity,
		pg_query.AlterTableType_AT_ForceRowSecurity, pg_query.AlterTableType_AT_NoForceRowSecurity:
		return "a change of its row-level security"
	case pg_query.AlterTableType_AT_DropColumn:
		return "a drop of a column"
	default:
		return "an alter table subcommand " + strings.TrimPrefix(command.GetSubtype().String(), "AT_")
	}
	return ""
}

// shapeCheck says whether expr, the expression of a check of shapesTable, is one the census reads:
// integer, string, boolean and NULL constants, NULL tests, boolean tests and AND, OR and NOT over
// comparisons by =, <>, <, <=, > or >=, unqualified or of pg_catalog, of shapesColumns, or of
// added, the columns of a reviewed type pending statements added, and those constants. The grammar
// reads != as <>, so a check written with != is read too. Each column has a type shapeFactsQuery
// holds no operator outside pg_catalog of, so the operator is its own; a call, a cast and a
// subquery are refused.
func shapeCheck(expr *pg_query.Node, added map[string]string) bool {
	_, m, ok := nodeOf(expr)
	if !ok {
		return false
	}
	holds := true
	walk(m, func(msg protoreflect.Message) {
		switch node := msg.Interface().(type) {
		case *pg_query.Node, *pg_query.String, *pg_query.A_Const, *pg_query.Integer, *pg_query.Boolean,
			*pg_query.BoolExpr, *pg_query.NullTest, *pg_query.BooleanTest:
		case *pg_query.ColumnRef:
			fields := node.GetFields()
			holds = holds && len(fields) == 1 && fields[0].GetString_() != nil &&
				(slices.Contains(shapesColumns, fields[0].GetString_().GetSval()) || added[fields[0].GetString_().GetSval()] != "")
		case *pg_query.A_Expr:
			parts := names(node.GetName())
			holds = holds && node.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP && (len(parts) == 1 || len(parts) == 2 && parts[0] == "pg_catalog") &&
				slices.Contains([]string{"=", "<>", "<", "<=", ">", ">="}, parts[len(parts)-1])
		default:
			holds = false
		}
	})
	return holds
}

// shapeColumnType names the type t names where it is one of shapeFactsQuery's reviewed types
// explicitly in pg_catalog, with no array bounds, modifier, SETOF or %TYPE: int4, int8, text, bool,
// uuid, jsonb and timestamptz, by the name the parser gives it; "" for any other type. The parser
// qualifies the SQL names integer, bigint and boolean itself; a bare type name the parser leaves
// unqualified could resolve to a type outside pg_catalog.
func shapeColumnType(t *pg_query.TypeName) string {
	parts := names(t.GetNames())
	if len(parts) == 2 && parts[0] == "pg_catalog" && len(t.GetArrayBounds()) == 0 && len(t.GetTypmods()) == 0 &&
		!t.GetSetof() && !t.GetPctType() && slices.Contains([]string{"int4", "int8", "text", "bool", "uuid", "jsonb", "timestamptz"}, parts[1]) {
		return parts[1]
	}
	return ""
}

// allAttached is every piece of code the pending statements attached, by table in the order of
// the tables' relnames.
func (c *earlierCode) allAttached() []attachedCode {
	var all []attachedCode
	for _, table := range slices.Sorted(maps.Keys(c.attached)) {
		all = append(all, c.attached[table]...)
	}
	return all
}

// report says what the proof read whole of the code the earlier pending migrations run, in words
// that follow a semicolon, for the line of the admission (TableCensus.Read): the pending routines
// it matched to their reviewed shapes (readWhole), over a catalog that holds what the shapes rest
// on, the statements it matched to its reviewed back-fill (readsBackfill), and the triggers
// pending statements attached that the writes they met do not run; "" where it read none of them.
func (c *earlierCode) report() string {
	routines := slices.Compact(slices.Sorted(slices.Values(c.readWhole)))
	unrun := slices.Compact(slices.Sorted(slices.Values(c.unrun)))
	var parts []string
	if len(routines) > 0 {
		parts = append(parts, "it matched "+strings.Join(routines, ", ")+", which earlier pending migrations run, to the census's reviewed shapes, over a catalog that holds what those shapes rest on")
	}
	if len(c.backfills) > 0 {
		parts = append(parts, "it matched "+strings.Join(c.backfills, ", ")+" to the census's reviewed back-fill of carries_version, whose operators and casts only built-ins of pg_catalog take")
	}
	if len(unrun) > 0 {
		parts = append(parts, "the writes of the earlier pending migrations do not run these pending triggers of the tables they write: "+strings.Join(unrun, "; "))
	}
	return strings.Join(parts, ", and ")
}

// questionRowsUnfired says why the census cannot prove that graph_tuples_question_revisions_inserted
// runs for no row of insert, a bounded insert into graph_tuples (boundedInsert), in words that
// follow "and"; "" where it proves it. The words name no statement: the insert can be of the
// migration or of an earlier pending one, and questionWrite's caller names the statement and its
// migration. The insert must name kind and to_kind in its column list, since a column the list
// leaves out takes its default, which the census does not read, and each row must give each of
// them as a bare string constant (bareString), read by the column list's place of the column,
// never by the place another migration gives it. A row whose kind is copied_from and whose to_kind
// is ask is one the trigger runs for. Rows are counted from 1.
func questionRowsUnfired(insert *pg_query.InsertStmt) string {
	var columns []string
	for _, col := range insert.GetCols() {
		columns = append(columns, col.GetResTarget().GetName())
	}
	var places [len(questionColumns)]int
	for i, column := range questionColumns {
		if places[i] = slices.Index(columns, column.name); places[i] < 0 {
			return "its column list names no " + column.name
		}
	}
	for r, row := range insert.GetSelectStmt().GetSelectStmt().GetValuesLists() {
		values := row.GetList().GetItems()
		if len(values) != len(columns) {
			return fmt.Sprintf("its row %d gives %d values for the %d columns its column list names", r+1, len(values), len(columns))
		}
		runs := true
		for i, column := range questionColumns {
			value, ok := bareString(values[places[i]])
			if !ok {
				return fmt.Sprintf("its row %d gives %s as something other than a bare string constant", r+1, column.name)
			}
			runs = runs && value == column.value
		}
		if runs {
			return fmt.Sprintf("its row %d is a copied_from tuple to an ask, which graph_tuples_question_revisions_inserted runs for", r+1)
		}
	}
	return ""
}

// bareString reads value as a string constant with no cast and no COLLATE, whose type Postgres
// takes from the column it fills: an A_Const of the constant allow-list (aConst) that holds a
// string. ok is false for any other value, NULL among them, and for a cast, which can change the
// string: Postgres truncates 'copied_fromX'::varchar(11) to copied_from.
func bareString(value *pg_query.Node) (string, bool) {
	c := value.GetAConst()
	if _, ok := aConst(c); !ok || c.GetSval() == nil {
		return "", false
	}
	return c.GetSval().GetSval(), true
}
