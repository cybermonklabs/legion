package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// definitionCatalogs are the catalogs of PostgreSQL 18 that hold the definition of an object of a
// database, as the backstop reads them before and after each statement of a judged file: each
// query answers, for each row, its key, the role of the owner of the object it belongs to, the
// object pg_describe_object names it by, and the MD5 of its definition columns. Each reads the
// definition only (name, schema, owner, ACL, definition, comment): no statistic and no flag that
// PostgreSQL derives from another catalog's rows (relhastriggers, relhasindex, relhasrules,
// relhassubclass, relchecks, relnatts, reltuples, relpages, relallvisible, relallfrozen,
// relfrozenxid, relminmxid, relfilenode, reltoastrelid, relispopulated, relrewrite, atthasdef,
// atthasmissing, attmissingval, indisvalid, indisready, indislive, indcheckxmin). It reads no
// shared catalog (pg_authid, pg_auth_members, pg_database, pg_db_role_setting, pg_tablespace,
// pg_shdescription, pg_shseclabel, pg_subscription, pg_replication_origin, pg_parameter_acl), which
// holds the server's objects and not the database's; no bookkeeping catalog (pg_depend,
// pg_shdepend, pg_init_privs); no statistics (pg_statistic, pg_statistic_ext_data); and no data
// (pg_largeobject, pg_subscription_rel). $1 is the role of platform, the owner of a schema, an
// extension, an extension's member, an event trigger, a publication and a default privilege.
// Every regproc column is cast to oid so row hashes do not vary with search_path.
var definitionCatalogs = []struct{ name, query string }{
	{"pg_namespace", `select n.oid::text, $1::oid, 'pg_catalog.pg_namespace'::regclass, n.oid, 0, pg_catalog.md5(row(n.nspname, n.nspowner, n.nspacl)::text)
		from pg_catalog.pg_namespace n where n.oid in (select oid from ns) and n.nspname !~ '^pg_temp_'`},
	{"pg_class", `select c.oid::text, r.owner, 'pg_catalog.pg_class'::regclass, c.oid, 0, pg_catalog.md5(row(c.relname, c.relnamespace, c.reltype, c.reloftype,
		c.relowner, c.relam, c.reltablespace, c.relpersistence, c.relkind, c.relrowsecurity, c.relforcerowsecurity, c.relreplident,
		c.relispartition, c.relacl, c.reloptions, c.relpartbound::text)::text)
		from pg_catalog.pg_class c join rel r on r.oid = c.oid`},
	{"pg_attribute", `select a.attrelid || '/' || a.attnum, r.owner, 'pg_catalog.pg_class'::regclass, a.attrelid, a.attnum, pg_catalog.md5(row(a.attname,
		a.atttypid, a.atttypmod, a.attndims, a.attnotnull, a.attidentity, a.attgenerated, a.attisdropped, a.attislocal, a.attinhcount,
		a.attcollation, a.attstattarget, a.attstorage, a.attcompression, a.attacl, a.attoptions, a.attfdwoptions)::text)
		from pg_catalog.pg_attribute a join rel r on r.oid = a.attrelid where a.attnum > 0`},
	{"pg_attrdef", `select d.adrelid || '/' || d.adnum, r.owner, 'pg_catalog.pg_attrdef'::regclass, d.oid, 0, pg_catalog.md5(d.adbin::text)
		from pg_catalog.pg_attrdef d join rel r on r.oid = d.adrelid`},
	{"pg_constraint", `select k.oid::text, c.owner, 'pg_catalog.pg_constraint'::regclass, k.oid, 0, pg_catalog.md5(row(k.conname, k.connamespace,
		k.contype, k.condeferrable, k.condeferred, k.convalidated, k.conenforced, k.conrelid, k.contypid, k.conindid, k.conparentid,
		k.confrelid, k.confupdtype, k.confdeltype, k.confmatchtype, k.conislocal, k.coninhcount, k.connoinherit, k.conperiod, k.conkey,
		k.confkey, k.conpfeqop, k.conppeqop, k.conffeqop, k.confdelsetcols, k.conexclop, k.conbin::text)::text)
		from pg_catalog.pg_constraint k join con c on c.oid = k.oid`},
	{"pg_index", `select i.indexrelid::text, r.owner, 'pg_catalog.pg_class'::regclass, i.indexrelid, 0, pg_catalog.md5(row(i.indrelid, i.indnatts,
		i.indnkeyatts, i.indisunique, i.indnullsnotdistinct, i.indisprimary, i.indisexclusion, i.indimmediate, i.indisclustered,
		i.indisreplident, i.indkey, i.indcollation, i.indclass, i.indoption, i.indexprs::text, i.indpred::text)::text)
		from pg_catalog.pg_index i join rel r on r.oid = i.indexrelid`},
	// An inheritance row is the child's and the parent's: one row for each.
	{"pg_inherits", `select i.inhrelid || '/' || i.inhparent || '/child', r.owner, 'pg_catalog.pg_class'::regclass, i.inhrelid, 0,
			pg_catalog.md5(row(i.inhseqno, i.inhdetachpending)::text)
		from pg_catalog.pg_inherits i join rel r on r.oid = i.inhrelid
		union all
		select i.inhrelid || '/' || i.inhparent || '/parent', r.owner, 'pg_catalog.pg_class'::regclass, i.inhparent, 0,
			pg_catalog.md5(row(i.inhseqno, i.inhdetachpending)::text)
		from pg_catalog.pg_inherits i join rel r on r.oid = i.inhparent`},
	{"pg_partitioned_table", `select p.partrelid::text, r.owner, 'pg_catalog.pg_class'::regclass, p.partrelid, 0, pg_catalog.md5(row(p.partstrat,
		p.partnatts, p.partdefid, p.partattrs, p.partclass, p.partcollation, p.partexprs::text)::text)
		from pg_catalog.pg_partitioned_table p join rel r on r.oid = p.partrelid`},
	// A trigger PostgreSQL makes for a constraint is the constraint's.
	{"pg_trigger", `select t.tgrelid || '/' || t.tgname, coalesce(c.owner, r.owner), 'pg_catalog.pg_trigger'::regclass, t.oid, 0,
			pg_catalog.md5(row(t.tgparentid, t.tgfoid, t.tgtype, t.tgenabled, t.tgisinternal, t.tgconstrrelid, t.tgconstrindid, t.tgconstraint,
			t.tgdeferrable, t.tginitdeferred, t.tgnargs, t.tgattr, t.tgargs, t.tgqual::text, t.tgoldtable, t.tgnewtable)::text)
		from pg_catalog.pg_trigger t join rel r on r.oid = t.tgrelid left join con c on t.tgisinternal and c.oid = t.tgconstraint`},
	{"pg_policy", `select p.polrelid || '/' || p.polname, r.owner, 'pg_catalog.pg_policy'::regclass, p.oid, 0, pg_catalog.md5(row(p.polcmd,
		p.polpermissive, p.polroles, p.polqual::text, p.polwithcheck::text)::text)
		from pg_catalog.pg_policy p join rel r on r.oid = p.polrelid`},
	{"pg_rewrite", `select w.ev_class || '/' || w.rulename, r.owner, 'pg_catalog.pg_rewrite'::regclass, w.oid, 0, pg_catalog.md5(row(w.ev_type,
		w.ev_enabled, w.is_instead, w.ev_qual::text, w.ev_action::text)::text)
		from pg_catalog.pg_rewrite w join rel r on r.oid = w.ev_class`},
	{"pg_statistic_ext", `select s.oid::text, r.owner, 'pg_catalog.pg_statistic_ext'::regclass, s.oid, 0, pg_catalog.md5(row(s.stxname,
		s.stxnamespace, s.stxowner, s.stxstattarget, s.stxkeys, s.stxkind, s.stxexprs::text)::text)
		from pg_catalog.pg_statistic_ext s join rel r on r.oid = s.stxrelid`},
	{"pg_proc", `select p.oid::text, o.owner, 'pg_catalog.pg_proc'::regclass, p.oid, 0, pg_catalog.md5(row(p.oid, p.proname, p.pronamespace,
		p.proowner, p.prolang, p.procost, p.prorows, p.provariadic, p.prosupport::oid, p.prokind, p.prosecdef, p.proleakproof, p.proisstrict,
		p.proretset, p.provolatile, p.proparallel, p.pronargs, p.pronargdefaults, p.prorettype, p.proargtypes, p.proallargtypes, p.proargmodes,
		p.proargnames, p.proargdefaults::text, p.protrftypes, p.prosrc, p.probin, p.prosqlbody::text, p.proconfig, p.proacl)::text)
		from pg_catalog.pg_proc p join pro o on o.oid = p.oid`},
	{"pg_type", `select t.oid::text, y.owner, 'pg_catalog.pg_type'::regclass, t.oid, 0, pg_catalog.md5(row(t.oid, t.typname, t.typnamespace,
		t.typowner, t.typlen, t.typbyval, t.typtype, t.typcategory, t.typispreferred, t.typisdefined, t.typdelim, t.typrelid, t.typsubscript::oid,
		t.typelem, t.typarray, t.typinput::oid, t.typoutput::oid, t.typreceive::oid, t.typsend::oid, t.typmodin::oid, t.typmodout::oid,
		t.typanalyze::oid, t.typalign, t.typstorage, t.typnotnull, t.typbasetype, t.typtypmod, t.typndims, t.typcollation, t.typdefaultbin::text,
		t.typdefault, t.typacl)::text)
		from pg_catalog.pg_type t join typ y on y.oid = t.oid`},
	{"pg_enum", `select e.oid::text, y.owner, 'pg_catalog.pg_type'::regclass, e.enumtypid, 0, pg_catalog.md5(e::text)
		from pg_catalog.pg_enum e join typ y on y.oid = e.enumtypid`},
	{"pg_range", `select g.rngtypid::text, y.owner, 'pg_catalog.pg_type'::regclass, g.rngtypid, 0, pg_catalog.md5(row(g.rngtypid, g.rngsubtype,
		g.rngmultitypid, g.rngcollation, g.rngsubopc, g.rngcanonical::oid, g.rngsubdiff::oid)::text)
		from pg_catalog.pg_range g join typ y on y.oid = g.rngtypid`},
	// A sequence's definition holds the column that owns it, which pg_depend alone records.
	{"pg_sequence", `select s.seqrelid::text, r.owner, 'pg_catalog.pg_class'::regclass, s.seqrelid, 0, pg_catalog.md5(row(s.seqtypid, s.seqstart,
			s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle, o.tab, o.col)::text)
		from pg_catalog.pg_sequence s join rel r on r.oid = s.seqrelid left join owned o on o.seq = s.seqrelid`},
	{"pg_description", `select d.classoid || '/' || d.objoid || '/' || d.objsubid, ` + describedOwner + `, d.classoid, d.objoid, d.objsubid,
			pg_catalog.md5(d.description)
		from pg_catalog.pg_description d where d.objoid >= 16384`},
	{"pg_seclabel", `select d.classoid || '/' || d.objoid || '/' || d.objsubid || '/' || d.provider, ` + describedOwner + `, d.classoid,
			d.objoid, d.objsubid, pg_catalog.md5(d.label)
		from pg_catalog.pg_seclabel d where d.objoid >= 16384`},
	{"pg_extension", `select e.extname::text, $1::oid, 'pg_catalog.pg_extension'::regclass, e.oid, 0, pg_catalog.md5(e::text)
		from pg_catalog.pg_extension e`},
	{"pg_event_trigger", `select e.evtname::text, $1::oid, 'pg_catalog.pg_event_trigger'::regclass, e.oid, 0, pg_catalog.md5(e::text)
		from pg_catalog.pg_event_trigger e`},
	{"pg_publication", `select p.pubname::text, $1::oid, 'pg_catalog.pg_publication'::regclass, p.oid, 0, pg_catalog.md5(p::text)
		from pg_catalog.pg_publication p`},
	{"pg_publication_rel", `select p.pubname || '/' || pr.prrelid, r.owner, 'pg_catalog.pg_publication_rel'::regclass, pr.oid, 0,
			pg_catalog.md5(row(pr.prqual::text, pr.prattrs)::text)
		from pg_catalog.pg_publication_rel pr join pg_catalog.pg_publication p on p.oid = pr.prpubid join rel r on r.oid = pr.prrelid`},
	{"pg_publication_namespace", `select p.pubname || '/' || pn.pnnspid, $1::oid, 'pg_catalog.pg_publication_namespace'::regclass, pn.oid, 0,
			pg_catalog.md5(pn::text)
		from pg_catalog.pg_publication_namespace pn join pg_catalog.pg_publication p on p.oid = pn.pnpubid`},
	{"pg_default_acl", `select a.oid::text, $1::oid, 'pg_catalog.pg_default_acl'::regclass, a.oid, 0, pg_catalog.md5(a::text)
		from pg_catalog.pg_default_acl a`},
	{"pg_foreign_table", `select f.ftrelid::text, r.owner, 'pg_catalog.pg_class'::regclass, f.ftrelid, 0, pg_catalog.md5(f::text)
		from pg_catalog.pg_foreign_table f join rel r on r.oid = f.ftrelid`},
	{"pg_foreign_data_wrapper", memberRows("pg_foreign_data_wrapper", "x", "x.oid >= 16384")},
	{"pg_foreign_server", memberRows("pg_foreign_server", "x", "x.oid >= 16384")},
	{"pg_user_mapping", memberRows("pg_user_mapping", "x", "x.oid >= 16384")},
	{"pg_collation", memberRows("pg_collation", "x", "x.collnamespace in (select oid from ns)")},
	{"pg_conversion", memberRows("pg_conversion", "x", "x.connamespace in (select oid from ns)",
		"oid", "conname", "connamespace", "conowner", "conforencoding", "contoencoding", "conproc::oid", "condefault")},
	{"pg_operator", memberRows("pg_operator", "x", "x.oprnamespace in (select oid from ns)",
		"oid", "oprname", "oprnamespace", "oprowner", "oprkind", "oprcanmerge", "oprcanhash", "oprleft", "oprright", "oprresult",
		"oprcom", "oprnegate", "oprcode::oid", "oprrest::oid", "oprjoin::oid")},
	{"pg_opclass", memberRows("pg_opclass", "x", "x.opcnamespace in (select oid from ns)")},
	{"pg_opfamily", memberRows("pg_opfamily", "x", "x.opfnamespace in (select oid from ns)")},
	{"pg_ts_config", memberRows("pg_ts_config", "x", "x.cfgnamespace in (select oid from ns)")},
	{"pg_ts_dict", memberRows("pg_ts_dict", "x", "x.dictnamespace in (select oid from ns)")},
	{"pg_ts_parser", memberRows("pg_ts_parser", "x", "x.prsnamespace in (select oid from ns)",
		"oid", "prsname", "prsnamespace", "prsstart::oid", "prstoken::oid", "prsend::oid", "prsheadline::oid", "prslextype::oid")},
	{"pg_ts_template", memberRows("pg_ts_template", "x", "x.tmplnamespace in (select oid from ns)",
		"oid", "tmplname", "tmplnamespace", "tmplinit::oid", "tmpllexize::oid")},
	// The cast that PostgreSQL makes from a range type to its multirange type depends internally on
	// the range type, and is the range type's.
	{"pg_cast", `select x.oid::text, case when exists (select from member m where m.classid = 'pg_catalog.pg_cast'::regclass
			and m.objid = x.oid) then $1::oid
			when exists (select from pg_catalog.pg_depend d where d.classid = 'pg_catalog.pg_cast'::regclass and d.objid = x.oid
			and d.refclassid = 'pg_catalog.pg_type'::regclass and d.refobjid = x.castsource and d.deptype = 'i')
			then coalesce((select y.owner from typ y where y.oid = x.castsource), 0::oid)
			else 0::oid end, 'pg_catalog.pg_cast'::regclass, x.oid, 0, pg_catalog.md5(x::text)
		from pg_catalog.pg_cast x where x.oid >= 16384`},
	{"pg_transform", memberRows("pg_transform", "x", "x.oid >= 16384",
		"oid", "trftype", "trflang", "trffromsql::oid", "trftosql::oid")},
	{"pg_language", memberRows("pg_language", "x", "x.oid >= 16384")},
	{"pg_am", memberRows("pg_am", "x", "x.oid >= 16384",
		"oid", "amname", "amhandler::oid", "amtype")},
	// pg_depend and pg_describe_object name a large object by pg_largeobject, not by its metadata's catalog.
	{"pg_largeobject_metadata", `select x.oid::text, case when exists (select from member m where m.classid = 'pg_catalog.pg_largeobject'::regclass
			and m.objid = x.oid) then $1::oid else 0::oid end, 'pg_catalog.pg_largeobject'::regclass, x.oid, 0, pg_catalog.md5(x::text)
		from pg_catalog.pg_largeobject_metadata x`},
	// An operator family's operators and support functions, and a text search configuration's
	// mappings, are their parent's.
	{"pg_amop", `select x.oid::text, case when exists (select from member m where m.classid = 'pg_catalog.pg_opfamily'::regclass
			and m.objid = x.amopfamily) then $1::oid else 0::oid end, 'pg_catalog.pg_amop'::regclass, x.oid, 0, pg_catalog.md5(x::text)
		from pg_catalog.pg_amop x where x.oid >= 16384`},
	{"pg_amproc", `select x.oid::text, case when exists (select from member m where m.classid = 'pg_catalog.pg_opfamily'::regclass
			and m.objid = x.amprocfamily) then $1::oid else 0::oid end, 'pg_catalog.pg_amproc'::regclass, x.oid, 0,
			pg_catalog.md5(row(x.oid, x.amprocfamily, x.amproclefttype, x.amprocrighttype, x.amprocnum, x.amproc::oid)::text)
		from pg_catalog.pg_amproc x where x.oid >= 16384`},
	{"pg_ts_config_map", `select x.mapcfg || '/' || x.maptokentype || '/' || x.mapseqno, case when exists (select from member m
			where m.classid = 'pg_catalog.pg_ts_config'::regclass and m.objid = x.mapcfg) then $1::oid else 0::oid end,
			'pg_catalog.pg_ts_config'::regclass, x.mapcfg, 0, pg_catalog.md5(x::text)
		from pg_catalog.pg_ts_config_map x where x.mapcfg >= 16384`},
}

// memberRows reads the rows of catalog that where selects, as alias: each an extension's member,
// and so platform's, or an object of no owner. Where columns is given, it hashes those column
// expressions instead of the whole row text so regproc references are cast to numeric OIDs and do
// not vary with search_path.
func memberRows(catalog, alias, where string, columns ...string) string {
	value := alias + `::text`
	if len(columns) > 0 {
		exprs := make([]string, len(columns))
		for i, col := range columns {
			exprs[i] = alias + `.` + col
		}
		value = `row(` + strings.Join(exprs, `, `) + `)::text`
	}
	return `select ` + alias + `.oid::text, case when exists (select from member m where m.classid = 'pg_catalog.` + catalog + `'::regclass
			and m.objid = ` + alias + `.oid) then $1::oid else 0::oid end, 'pg_catalog.` + catalog + `'::regclass, ` + alias + `.oid, 0,
			pg_catalog.md5(` + value + `)
		from pg_catalog.` + catalog + ` ` + alias + ` where ` + where
}

// describedOwner is the role of the owner of the object a comment or a security label is on.
const describedOwner = `case d.classoid
		when 'pg_catalog.pg_class'::regclass then (select owner from rel where oid = d.objoid)
		when 'pg_catalog.pg_proc'::regclass then (select owner from pro where oid = d.objoid)
		when 'pg_catalog.pg_type'::regclass then (select owner from typ where oid = d.objoid)
		when 'pg_catalog.pg_constraint'::regclass then (select owner from con where oid = d.objoid)
		when 'pg_catalog.pg_trigger'::regclass then (select r.owner from pg_catalog.pg_trigger t join rel r on r.oid = t.tgrelid where t.oid = d.objoid)
		when 'pg_catalog.pg_policy'::regclass then (select r.owner from pg_catalog.pg_policy p join rel r on r.oid = p.polrelid where p.oid = d.objoid)
		when 'pg_catalog.pg_rewrite'::regclass then (select r.owner from pg_catalog.pg_rewrite w join rel r on r.oid = w.ev_class where w.oid = d.objoid)
		when 'pg_catalog.pg_statistic_ext'::regclass then (select r.owner from pg_catalog.pg_statistic_ext s join rel r on r.oid = s.stxrelid where s.oid = d.objoid)
		when 'pg_catalog.pg_namespace'::regclass then $1::oid
		when 'pg_catalog.pg_extension'::regclass then $1::oid
		when 'pg_catalog.pg_event_trigger'::regclass then $1::oid
		when 'pg_catalog.pg_publication'::regclass then $1::oid
		else 0::oid end`

// snapshotOwners are the owners of the objects the catalogs' rows belong to: an index's and a
// sequence a column owns are its table's, a table's row type is the table's, a constraint is its
// relation's or its domain's, and an extension's member is platform's ($1).
const snapshotOwners = `with
	ns as (` + userNamespacesSQL + `),
	member as (` + extensionMembersSQL + `),
	owned as (` + columnOwnedSequencesSQL + `),
	rel as (select c.oid, case
			when m.objid is not null then $1::oid
			when c.relkind in ('i', 'I') then t.relowner
			when o.tab is not null then ot.relowner
			else c.relowner end as owner
		from pg_catalog.pg_class c
		left join member m on m.classid = 'pg_catalog.pg_class'::regclass and m.objid = c.oid
		left join pg_catalog.pg_index i on i.indexrelid = c.oid
		left join pg_catalog.pg_class t on t.oid = i.indrelid
		left join owned o on o.seq = c.oid
		left join pg_catalog.pg_class ot on ot.oid = o.tab
		where c.relnamespace in (select oid from ns) and c.relkind <> 't'),
	typ as (select t.oid, case when m.objid is not null then $1::oid when c.oid is not null then r.owner else t.typowner end as owner
		from pg_catalog.pg_type t
		left join member m on m.classid = 'pg_catalog.pg_type'::regclass and m.objid = t.oid
		left join pg_catalog.pg_class c on c.oid = t.typrelid and c.relkind <> 'c'
		left join rel r on r.oid = c.oid
		where t.typnamespace in (select oid from ns)),
	pro as (select p.oid, case when m.objid is not null then $1::oid else p.proowner end as owner
		from pg_catalog.pg_proc p left join member m on m.classid = 'pg_catalog.pg_proc'::regclass and m.objid = p.oid
		where p.pronamespace in (select oid from ns)),
	con as (select k.oid, coalesce(r.owner, y.owner, 0::oid) as owner from pg_catalog.pg_constraint k
		left join rel r on r.oid = k.conrelid left join typ y on y.oid = k.contypid
		where r.oid is not null or y.oid is not null)
`

// snapshotQuery reads every row of definitionCatalogs, each with its catalog's name.
var snapshotQuery = func() string {
	var query strings.Builder
	query.WriteString(snapshotOwners)
	for i, catalog := range definitionCatalogs {
		if i > 0 {
			query.WriteString("\nunion all\n")
		}
		fmt.Fprintf(&query, "select '%s', key, owner, classid::oid, objid, objsub, hash from (%s) %s(key, owner, classid, objid, objsub, hash)",
			catalog.name, catalog.query, catalog.name)
	}
	return query.String()
}()

// catalogRow is one row of a definition catalog: the role of its object's owner, the object
// pg_describe_object names, and the MD5 of its definition.
type catalogRow struct {
	owner                  uint32
	classid, objid, objsub uint32
	hash                   string
}

// snapshot is every row of the definition catalogs, by catalog and key: "<catalog> <key>".
type snapshot map[string]catalogRow

func rowKey(catalog, key string) string { return catalog + " " + key }

// triggerKey is the backstop's key of a trigger's row, by which a rule attributes it.
func triggerKey(table uint32, name string) string {
	return rowKey("pg_trigger", strconv.FormatUint(uint64(table), 10)+"/"+name)
}

// publicationKey is the backstop's key of a publication's row, by which a rule attributes it.
func publicationKey(name string) string { return rowKey("pg_publication", name) }

// snapshot reads every row of the definition catalogs in the session, through the schema of the
// check, which reads catalogs that the file's role may not read.
func (s *session) snapshot() (snapshot, error) {
	rows, err := s.q().Query(s.ctx, "select catalog, key, owner, classid, objid, objsub, hash from "+checkSchema+".snapshot($1)", s.run.platform)
	if err != nil {
		return nil, fmt.Errorf("read the catalogs: %w", err)
	}
	snap := snapshot{}
	var catalog, key string
	var row catalogRow
	var objsub int32
	_, err = pgx.ForEachRow(rows, []any{&catalog, &key, &row.owner, &row.classid, &row.objid, &objsub, &row.hash}, func() error {
		row.objsub = uint32(objsub)
		snap[rowKey(catalog, key)] = row
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the catalogs: %w", err)
	}
	return snap, nil
}

// change is a row a statement added, changed or removed, with the owner the row's object had before
// the statement, or, for an added row, has after it.
type change struct {
	key   string
	row   catalogRow
	added bool
}

// changes are the rows that differ between before and after, in key order.
func changes(before, after snapshot) []change {
	var found []change
	for key, row := range before {
		if next, ok := after[key]; !ok || next.hash != row.hash || next.owner != row.owner {
			found = append(found, change{key: key, row: row})
		}
	}
	for key, row := range after {
		if _, ok := before[key]; !ok {
			found = append(found, change{key: key, row: row, added: true})
		}
	}
	slices.SortFunc(found, func(a, b change) int { return strings.Compare(a.key, b.key) })
	return found
}

// backstop refuses each change of statement to an object of another owner than the file's that no
// rule attributed to the file's owner. A changed or removed row's owner is its object's mark before
// the statement; an added row's is its object's mark after it, or the file's owner for an object the
// statement created and nothing has marked yet.
func (s *session) backstop(statement int, found []change, owner string, attributed map[string]bool) error {
	var refused []string
	for _, c := range found {
		rowOwner := s.run.owner(c.row.owner)
		if c.added && rowOwner == "" && c.row.owner != 0 {
			rowOwner = owner
		}
		if rowOwner == owner && owner != "" || attributed[c.key] {
			continue
		}
		refused = append(refused, s.describe(c, rowOwner))
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("statement %d changes what no rule attributes to owner %q: %s", statement, owner, strings.Join(refused, "; "))
}

// describe names a changed row for a refusal: the object it belongs to, as pg_describe_object names
// it, and its owner.
func (s *session) describe(c change, owner string) string {
	what := "a row of " + c.key
	var description *string
	if err := s.q().QueryRow(s.ctx, "select pg_catalog.pg_describe_object($1, $2, $3)", c.row.classid, c.row.objid, int32(c.row.objsub)).Scan(&description); err == nil && description != nil {
		what = *description + " (" + c.key + ")"
	}
	if owner == "" {
		return what + ", which has no owner"
	}
	return fmt.Sprintf("%s, owned by %q", what, owner)
}

// addedOIDs are the OIDs of the rows of catalog that found adds.
func addedOIDs(found []change, catalog string) []uint32 {
	var oids []uint32
	for _, c := range found {
		if key, ok := strings.CutPrefix(c.key, catalog+" "); ok && c.added {
			if oid, err := strconv.ParseUint(key, 10, 32); err == nil {
				oids = append(oids, uint32(oid))
			}
		}
	}
	return oids
}
