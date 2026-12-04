package pgmigrate

import (
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// catalogReadsOff is the classifier's first pass, over every statement of the migration before
// any is judged, since a statement anywhere in it can change what the names of all of them
// resolve to. readsThrough is the number of initial statements that may read the catalog. A
// confirmed table rename can read the relation it renames, but turns off the reads after it.
// later says that no pending migration after this one may read the catalog either, which Census
// keeps (catalogTrusted). off says why no pending migration after this one may be exempt from
// the limit, in the words of the first statement that takes their exemptions
// (takesLaterExemptions); its zero value means no statement does.
// The pass asks that of every statement, also of the statements after the one that turns the
// reads off. The census resolves names on its own connection, in the catalog as it stands before
// any pending migration applies. A read is the one the migration meets only while no statement
// before it has changed what a name resolves to, so the pass keeps the reads on only after a
// statement it knows to leave the names as they are:
//
//   - a SET or a RESET keeps them on only when it names lock_timeout or statement_timeout. A SET
//     or a RESET of any other setting, a RESET ALL, and a SET node the pass cannot read turn them
//     off. A setting can change what the names of a later statement resolve to, as search_path
//     does (the default search_path starts with "$user"), or how the server reads the text of a
//     later migration, as standard_conforming_strings off does wherever a runner does not set the
//     text settings (textSettings). The census cannot list every setting that does one or the
//     other, so it holds a list of the two settings it knows to do neither: each bounds how long
//     a statement waits or runs. A SET LOCAL ends with the migration's transaction, so it turns
//     off the reads of its own migration alone. A session SET, a RESET and a RESET ALL turn off
//     the reads of their own migration and of every later one. Such a setting stays on the
//     runner's connection after its migration's transaction ends, until the runner resets the
//     session (ResetSession) before the connection goes back to its pool, so no later migration
//     meets it. The pass still turns off the reads of the later migrations, which only refuses
//     more. Of the seven settings that the runner gives each migration (resetSettings and
//     pinSettings), the pass tells only lock_timeout from the rest;
//   - a catalog-confirmed table rename changes the table's name and its row type's name, so it
//     turns off the reads of the statements after it, in this migration and in every later one;
//   - every other statement keeps them on only where it takes no exemption and keepsReadsOn
//     names it, and turns them off for its own migration and every later one where it does not,
//     except where a table rename has already turned them off for the remaining statements. A
//     pending migration could drop an enum and create a domain with a constraint under its name,
//     and Postgres would then rewrite a table for a column the census admitted. The catalog
//     checks for CREATE TABLE, CREATE VIEW, CREATE FUNCTION and for the relations a statement
//     names resolve no name: they compare the last part of a name with the names that the catalog
//     holds (catalogRelation, catalogTypeName, catalogOrCastFunction), even after a SET LOCAL.
//     takesLaterExemptions checks relation names after the reads that resolve names are off, in
//     the census's own transaction, and resolves a table rename (listedKind) only while they are on.
//
// The pass holds a list of the statements that leave the names as they are, not a list of the
// statements that change them. A statement that a list of the second kind misses admits a column
// that Postgres rewrites the table for. A statement that keepsReadsOn does not name costs the
// later migrations their catalog reads, so their added columns are judged on size: a refusal,
// which is the safer failure. The pass reads every statement that the migration's text shows,
// whoever may run it, a superuser included. It also reads the query of every view and every rule
// of a relation that a statement names, for a relation of pg_catalog and for a call of set_config
// (catalogRelation). A statement of a kind off the list (listedKind), a DO block and a CALL among
// them, also takes the exemptions of every later pending migration, since the census cannot see
// whether the code it runs creates or enables an event trigger. The census does not read the body
// of a function, whether a statement, a view's query or a rule calls it, and it does not read a
// trigger's body. Nor does it read the other places where the catalog holds code that a
// statement runs, such as a column's default, a check constraint, or a domain's check or
// default. Such code can call set_config and change search_path, role or
// session_authorization for the session. The runner gives those settings their reset values at
// the start of each migration (resetSettings), and it resets the session after each migration
// (ResetSession), so the change does not reach the names of a later migration. Neither reset
// runs between two statements of one migration. But in a migration that the census exempts, only
// an added column's default runs code, and catalogOnlyColumn holds that default to a constant, a
// cast of a constant, an SQL value function or a stable or immutable pg_catalog function with no
// argument. So the change does not reach the names of a later statement of the same migration
// either, except through a cast whose function is user-written and not volatile. Only an earlier
// release can have created such a cast, because a pending CREATE CAST is off the keep-on list.
// What such code can do besides that, such as create a type or enable an event trigger, the
// census does not see.
//
// It also answers the table rename that listedKind confirmed, the statement the reads end with
// (readsThrough - 1), or nil where the migration holds none.
func (c *classifier) catalogReadsOff(statements []statement) (readsThrough int, later bool, off exemptionsOff, rename *tableRename, err error) {
	readsThrough = len(statements)
	for i, s := range statements {
		if s.node == "VariableSetStmt" {
			set := s.tree.GetVariableSetStmt()
			if timeoutSetting(set.GetName()) {
				continue
			}
			// A session SET stays on the runner's connection after its migration's transaction
			// ends, until the runner resets the session (ResetSession), so no later migration meets
			// it. The later migrations' reads still go off, which only refuses more.
			if !later {
				readsThrough = 0
			}
			later = later || set.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL || !set.GetIsLocal()
			continue
		}
		reason, setConfig, confirmed, err := c.takesLaterExemptions(s, !later && readsThrough != 0)
		if err != nil {
			return 0, false, exemptionsOff{}, nil, err
		}
		if reason.does != "" {
			if !later {
				readsThrough = 0
			}
			return readsThrough, true, reason, rename, nil
		}
		if later {
			continue
		}
		if confirmed != nil {
			rename = confirmed
			readsThrough, later = i+1, true
			continue
		}
		keeps, err := c.keepsReadsOn(statements, i, setConfig)
		if err != nil {
			return 0, false, exemptionsOff{}, nil, err
		}
		if !keeps {
			readsThrough, later = 0, true
		}
	}
	return readsThrough, later, exemptionsOff{}, rename, nil
}

// timeoutSetting says whether a SET or a RESET that names name sets lock_timeout or
// statement_timeout, the two settings the census knows to change neither what a name resolves to
// nor how the server reads a migration's text: each bounds how long a statement waits or runs
// (catalogReadsOff). The parser keeps the case of a quoted name (set "Lock_Timeout" = x gives
// Lock_Timeout), and Postgres finds a setting by its name without regard to case, so the name is
// compared folded to lower case. strings.ToLower folds more letters than Postgres does, so a name
// it folds to one of these two can be a name Postgres finds no setting for, and Postgres refuses
// to set or reset such a name.
func timeoutSetting(name string) bool {
	name = strings.ToLower(name)
	return name == "lock_timeout" || name == "statement_timeout"
}

// keepsReadsOn says whether the catalog reads can stay on after a statement other than SET or
// RESET. It checks how type, function and cast names resolve, the schemas a role's lookup searches
// and every setting. For CREATE SEQUENCE it also checks later relation names. catalogReadsOff
// handles SET and RESET itself and keeps the reads on only for lock_timeout or statement_timeout.
// Any kind not on the keep-on list or any unreadable node turns the reads off. listedKind reads
// the kinds below from the parse node, and reads the catalog for an ALTER TABLE … RENAME TO
// (resolveTableRename), since its parse node does not tell a table from a view, an index or a
// sequence. keepsReadsOn reads the catalog for the name that a CREATE TABLE, a CREATE VIEW or a
// CREATE FUNCTION gives:
//
//   - INSERT, UPDATE, DELETE and SELECT, a WITH included, since a WITH is a field of each. A
//     SELECT … INTO is not on the list (selectInto): it creates a table and fills it with the rows
//     its query reads, as CREATE TABLE … AS does, and the list holds neither form of a table that
//     a query fills;
//   - LOCK TABLE, CREATE TRIGGER and CREATE INDEX, none of which makes or changes a type or a
//     function;
//   - CREATE TABLE and CREATE VIEW, with or without OR REPLACE, of a name that pg_catalog holds as
//     the name of no type (catalogTypeName). The new row type can hide a type of its name in a
//     later schema of the search_path, which the census then reads in its place. But no cast
//     targets the new row type, since a cast needs a CREATE CAST, which is not on the list, and a
//     row type is no domain, so Postgres adds a column of it in the catalog alone. A row type with
//     the name of a pg_catalog type is off the list all the same: the census reads a later
//     column's type of that name as the pg_catalog type, and under a search_path that lists
//     pg_catalog after the new table's schema, Postgres resolves the name to the row type;
//   - CREATE SEQUENCE without OWNED BY. On PostgreSQL 14 and later a sequence has no row type,
//     so it creates no type that a later name can resolve to. It creates no function, cast,
//     user schema or setting, and cannot create or enable an event trigger. TEMP can initialize
//     the session's temporary namespace, but the sequence is still the only new relation.
//     The sequence can hide a relation in a later schema of the search_path. The reads stay on
//     only if no statement after it, in this or any later pending migration, names a relation
//     whose last part matches the sequence's after clipping to 63 bytes (TruncateIdentifier).
//     A string literal in nextval('s') is not a relation name;
//   - ALTER TABLE of a table, and ALTER INDEX, which renames nothing (a rename is a RenameStmt),
//     with no subcommand of CASCADE. DROP COLUMN … CASCADE and DROP CONSTRAINT … CASCADE drop
//     objects the statement does not name, as a DROP … CASCADE does: a function with an
//     SQL-standard body that reads the column, say, and with it a range type whose subtype_diff it
//     is. ALTER TYPE, ALTER VIEW, ALTER MATERIALIZED VIEW, ALTER SEQUENCE and ALTER FOREIGN TABLE
//     parse as this node too, and none of them is on the list;
//   - RENAME COLUMN of a table, which renames an attribute of the table's row type and no type.
//     A table rename is on the list only through the rename itself. A rename of a table, a view,
//     a materialized view or a foreign table renames the relation's row type, which keeps every
//     cast that targets it, so a later migration's type name can resolve to that row type in an
//     earlier schema of the search_path, through a cast the census never read. All other renames
//     are off the list;
//   - DROP INDEX, DROP TRIGGER, DROP FUNCTION, DROP TABLE and DROP VIEW, with RESTRICT. Without
//     CASCADE, Postgres refuses to drop a function a cast calls, and a table or a view whose row
//     type a cast or a function names. A name the dropped row type held resolved to the row type
//     of a relation in the catalog the census reads, which admittedType refuses;
//   - CREATE FUNCTION or CREATE PROCEDURE, with or without OR REPLACE, in plpgsql or sql
//     (catalogOnlyFunction), of a name whose last part names no function of pg_catalog and no
//     function a cast calls, in any schema (catalogOrCastFunction). admittedCall admits a default's
//     unqualified call only where no function outside pg_catalog has its name, and it reads the
//     catalog as it stands before the pending migrations: a function of that name that a pending
//     migration creates in another schema can take the call, and a replace of the pg_catalog
//     function can make it volatile. On PostgreSQL 18.6, after a replace of pg_catalog.now() with
//     a volatile function, Postgres rewrote a table for an added column whose default calls
//     now(). A replace of a cast's function can make the cast's function volatile. A function in
//     another language runs code the census does not read when it is created: a C function loads
//     its library, which can run any code, and plperl's validator runs the body's BEGIN blocks.
//
// A statement on the list keeps the reads on only while it names no relation of pg_catalog and
// calls no set_config, in its whole parse tree (treeNames) and in the rules of the relations it
// names (catalogRelation):
//
//   - a relation of pg_catalog, or one whose rules read one (catalogRelation): a view over
//     pg_proc, a view of information_schema, a table with a rule. A write to pg_proc or pg_cast,
//     by a superuser or through such a view, can make a cast's function volatile or add a cast,
//     and an update of pg_settings changes a setting, while the census reads the catalog as it
//     stood before. The census does not tell a read of such a relation from a write: every
//     statement that names one is off the list, which only refuses more. Such a statement also
//     takes the exemptions of every later pending migration (takesLaterExemptions). The walk
//     finds a relation wherever the statement names it: in a FROM, a JOIN or a WITH, as the table
//     that an INSERT, an UPDATE, a DELETE or a MERGE writes, in a LOCK, as the table of a CREATE
//     INDEX or a CREATE TRIGGER, in a REFERENCES, a LIKE or an INHERITS, and in an SQL-standard
//     function body;
//   - a call of set_config, which changes a setting as a SET does, search_path among them,
//     wherever the statement makes it: in a SELECT, in an INSERT's values, in a default or a check
//     of a CREATE TABLE or an ALTER TABLE, and in an SQL-standard function body. A call in the
//     query of a view or a rule of a relation that the statement names counts as a call of the
//     statement, through views over views to any depth (catalogRelation): a SELECT of a view runs
//     the view's query, and an INSERT, an UPDATE or a DELETE runs the rules of its table. The
//     census does not tell which rules a statement runs: every rule of a relation it names counts,
//     which only refuses more. On PostgreSQL 18.6, after a SELECT of a view whose query called
//     set_config to put a schema first in the search_path, an added column's type name resolved
//     to a domain with a check in that schema, and Postgres rewrote the table for a column that
//     the census exempted.
//
// catalogReadsOff asks keepsReadsOn only about a statement that takes no exemption of a later
// migration (takesLaterExemptions): its kind is on the list (listedKind), and it names no
// relation that catalogRelation counts. takesLaterExemptions asks catalogRelation about each
// relation name of the statement once, and gives keepsReadsOn its answer for set_config
// (setConfig): whether the statement calls set_config, in its parse tree or in a rule of a
// relation it names. keepsReadsOn reads the rest.
func (c *classifier) keepsReadsOn(statements []statement, i int, setConfig bool) (bool, error) {
	s := statements[i]
	switch s.node {
	case "CreateStmt", "ViewStmt":
		name := s.tree.GetCreateStmt().GetRelation().GetRelname()
		if s.node == "ViewStmt" {
			name = s.tree.GetViewStmt().GetView().GetRelname()
		}
		if held, err := c.catalogTypeName(name); err != nil || held {
			return false, err
		}
	case "CreateSeqStmt":
		name := TruncateIdentifier(s.tree.GetCreateSeqStmt().GetSequence().GetRelname())
		if c.hasLaterRelationUse(statements, i, name) {
			return false, nil
		}
	case "CreateFunctionStmt":
		if shared, err := c.catalogOrCastFunction(names(s.tree.GetCreateFunctionStmt().GetFuncname())); err != nil || shared {
			return false, err
		}
	}
	return !setConfig, nil
}

// hasLaterRelationUse says whether any statement after statements[i] (in this migration, or in a
// later pending migration when Census supplies relationUses) names a relation whose clipped last
// part equals name.
func (c *classifier) hasLaterRelationUse(statements []statement, i int, name string) bool {
	if c.relationUses != nil {
		return c.relationUses[name] > c.statementOffset+i
	}
	for _, later := range statements[i+1:] {
		for _, relation := range later.names.relations {
			if TruncateIdentifier(relation.Relname) == name {
				return true
			}
		}
	}
	return false
}

// listedKind says whether statement s is of a kind on the keep-on list (keepsReadsOn lists the
// kinds), generally as its parse node shows with no catalog read: an INSERT, an UPDATE, a DELETE,
// a LOCK TABLE, a CREATE TRIGGER, a CREATE INDEX, a CREATE TABLE, a CREATE VIEW, a SELECT without INTO,
// an ALTER TABLE of a table or an index with no subcommand of CASCADE, a RENAME COLUMN of a table,
// a DROP INDEX, DROP TRIGGER, DROP FUNCTION, DROP TABLE or DROP VIEW with RESTRICT, and a CREATE
// FUNCTION or CREATE PROCEDURE in plpgsql or sql. An ALTER TABLE … RENAME TO is on the list only
// where canResolve says that reads are on and the catalog finds its source as an ordinary or
// partitioned table. listedKind then answers that rename too, which stops the reads after itself
// (catalogReadsOff). CREATE SEQUENCE without OWNED BY is on the list: on PostgreSQL 14 and later
// it creates no row type and so introduces no type name. It creates no function, cast, user
// schema or setting, and cannot create or enable an event trigger. keepsReadsOn checks for a
// later relation name it can hide. A node it cannot read is off the list.
func (c *classifier) listedKind(s statement, canResolve bool) (bool, *tableRename, error) {
	switch s.node {
	case "InsertStmt", "UpdateStmt", "DeleteStmt", "LockStmt", "CreateTrigStmt", "IndexStmt", "CreateStmt", "ViewStmt":
		return true, nil, nil
	case "CreateSeqStmt":
		kind, _ := c.catalogOnlySequence(s.tree)
		return kind != "", nil, nil
	case "SelectStmt":
		return !selectInto(s.tree.GetSelectStmt()), nil, nil
	case "AlterTableStmt":
		alter := s.tree.GetAlterTableStmt()
		if alter.GetObjtype() != pg_query.ObjectType_OBJECT_TABLE && alter.GetObjtype() != pg_query.ObjectType_OBJECT_INDEX {
			return false, nil, nil
		}
		for _, item := range alter.GetCmds() {
			if item.GetAlterTableCmd().GetBehavior() == pg_query.DropBehavior_DROP_CASCADE {
				return false, nil, nil
			}
		}
		return true, nil, nil
	case "RenameStmt":
		rename := s.tree.GetRenameStmt()
		if rename.GetRenameType() == pg_query.ObjectType_OBJECT_TABLE && canResolve && c.catalog != nil {
			confirmed, err := c.resolveTableRename(rename, s.end)
			return confirmed != nil, confirmed, err
		}
		return rename.GetRenameType() == pg_query.ObjectType_OBJECT_COLUMN && rename.GetRelationType() == pg_query.ObjectType_OBJECT_TABLE, nil, nil
	case "DropStmt":
		drop := s.tree.GetDropStmt()
		return drop.GetBehavior() == pg_query.DropBehavior_DROP_RESTRICT &&
			slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_INDEX, pg_query.ObjectType_OBJECT_TRIGGER, pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW}, drop.GetRemoveType()), nil, nil
	case "CreateFunctionStmt":
		kind, err := c.catalogOnlyFunction(s.tree)
		return err == nil && kind != "", nil, nil
	}
	return false, nil, nil
}

// catalogOnlySequence admits a CREATE SEQUENCE with no OWNED BY option (catalogOnlyStatements).
// It does not add to classifier.created: the sequence has a row, and cannot have an index.
func (*classifier) catalogOnlySequence(node *pg_query.Node) (string, error) {
	sequence := node.GetCreateSeqStmt()
	if sequence.GetSequence().GetRelname() == "" {
		return "", nil
	}
	for _, option := range sequence.GetOptions() {
		element := option.GetDefElem()
		if element == nil || element.GetDefname() == "owned_by" {
			return "", nil
		}
	}
	return "create sequence", nil
}

// resolveTableRename identifies the source of an ALTER TABLE … RENAME TO for listedKind.
// An ALTER TABLE can name a view, an index or a sequence with the same parse node; the catalog
// must find an ordinary or partitioned table. The first pass keeps the result for both admission
// and the later size and lock checks, so the source resolves only once.
//
// Census records a catalog-confirmed rename (classification.rename, pendingTableRenames) and
// reads a later pending statement that names the new name against the renamed table. Its size
// and lock holders would otherwise go unread because every pending migration is judged against
// the database as it stands before any of them applies.
func (c *classifier) resolveTableRename(rename *pg_query.RenameStmt, end int) (*tableRename, error) {
	table := tableRename{name: rename.GetNewname(), end: end}
	source := rangeVarOf(rename.GetRelation()).sanitized()
	found, err := c.read(c.catalog, renameTableQuery, []string{source, table.name}, &table.source, &table.database, &table.schema, &table.visible)
	if err != nil || !found {
		return nil, err
	}
	return &table, nil
}

// renameTableQuery resolves the source only if it is an ordinary or partitioned table, and
// checks whether the new name will find it without a schema in the reset search_path.
const renameTableQuery = `
	select c.oid::regclass::text, current_database(), n.nspname,
		n.nspname = any(current_schemas(true)) and not exists (
			select from pg_class other join pg_namespace ns on ns.oid = other.relnamespace
			where other.relname = ($1::text[])[2]
				and array_position(current_schemas(true), ns.nspname) < array_position(current_schemas(true), n.nspname))
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where c.oid = to_regclass(($1::text[])[1]) and c.relkind in ('r', 'p')`

// cannotSeeAnEventTrigger ends the words of an exemptionsOff that leaves the census unable to see
// whether the migration creates or alters an event trigger: a statement whose effect on the event
// triggers the census cannot read, and a migration that does not parse.
const cannotSeeAnEventTrigger = ", so the census cannot see whether it creates or alters an event trigger"

// exemptionsOff is why no pending migration after one may be exempt from the limit
// (takesLaterExemptions, classification.laterExemptionsOff), in its two parts: does is what the
// migration does, in words that follow its name, and unseen says that what it does leaves the
// census unable to see whether it creates or alters an event trigger. A refusal that names what
// the migration does reads does alone; one that names what can run code on a later migration
// reads both (String). The zero value stops no exemption.
type exemptionsOff struct {
	does   string
	unseen bool
}

// String is the whole of why: what the migration does, and, where that leaves the census unable to
// see whether it creates or alters an event trigger, that it cannot see it.
func (e exemptionsOff) String() string {
	if e.unseen {
		return e.does + cannotSeeAnEventTrigger
	}
	return e.does
}

// takesLaterExemptions says why statement s takes the table-size exemption and the concurrent
// index exception from every pending migration after its own (exemptionsOff), and answers the
// zero exemptionsOff where it takes neither. An event trigger runs code of its own on the
// statements of every later migration, as an enabled one does (ddlEventTriggersQuery), and that
// code can read any table. The census reads pg_event_trigger as it stands before any pending
// migration applies, so it does not see an event trigger that a pending statement creates or
// enables. A statement takes the exemptions where it:
//
//   - creates or alters an event trigger, whatever the trigger's tags and whether it is enabled;
//   - names a relation of pg_catalog, or a relation whose rules read one (catalogRelation),
//     anywhere in its parse tree (treeNames), whether its kind is on the keep-on list or not, and
//     whether or not the census reads the catalog for its migration. An UPDATE of
//     pg_event_trigger, or of a view over it, enables a disabled event trigger, as ALTER EVENT
//     TRIGGER … ENABLE does. On PostgreSQL 18.6, the census exempted a DROP COLUMN after such an
//     UPDATE, and when the migration applied, the trigger counted every row of the table;
//   - is of a kind off the keep-on list (listedKind). A DO block and a CALL run code that the
//     census does not read. A CREATE EXTENSION and an ALTER EXTENSION run the extension's script,
//     and some extensions create an event trigger when they install, as pg_graphql and Citus do.
//     The census does not know a statement of any other kind off the list to leave every event
//     trigger as it is.
//
// The words name the relation in the second case, and in the third case they name a DO block, a
// CALL and a statement of an extension. Some statements turn the catalog reads off and take no
// exemption. A SET or a RESET creates and enables no event trigger, and the census counts every
// event trigger that is not disabled, whatever session_replication_role a setting gives. So
// catalogReadsOff reads every SET and RESET itself and never passes one here. A statement of a
// kind on the list that creates a table, a view or a function with a name that pg_catalog holds,
// or that calls set_config itself or through a view or a rule (keepsReadsOn), creates and enables
// no event trigger either: a function that it replaces runs only when a statement calls it. None
// of these statements changes which relation names catalogRelation counts after it, since that
// read does not depend on the catalog reads. On PostgreSQL 18.6, a census that counted only a
// pg_catalog name after such a statement exempted a DROP COLUMN after an UPDATE of a view over
// pg_event_trigger, and the trigger that the UPDATE enabled counted every row of a 1.2 GiB table.
//
// Where s takes neither, setConfig says whether s calls set_config, in its parse tree or in the
// query of a view or a rule of a relation it names (catalogRelation), and catalogReadsOff gives
// that answer to keepsReadsOn. So keepsReadsOn reads no relation name again, and where
// classifier.catalogRelations is not nil, catalogRelation reads each relation name at most once
// in a census.
//
// A table rename is off the list where the catalog reads that resolve names are off
// (catalogReadsOff), or where a view's query or a rule of the relation it renames calls
// set_config. Where the rename is on the list, takesLaterExemptions answers it (listedKind).
func (c *classifier) takesLaterExemptions(s statement, canResolve bool) (reason exemptionsOff, setConfig bool, rename *tableRename, err error) {
	switch s.node {
	case "CreateEventTrigStmt", "AlterEventTrigStmt":
		return exemptionsOff{does: "creates or alters an event trigger"}, false, nil, nil
	}
	setConfig = s.names.setConfig
	for _, relation := range s.names.relations {
		catalog, calls, err := c.catalogRelation(relation)
		if err != nil {
			return exemptionsOff{}, false, nil, err
		}
		if catalog {
			return exemptionsOff{does: "names " + relation.sanitized() + ", which can resolve to a relation of pg_catalog or to a relation whose rules read one", unseen: true}, false, nil, nil
		}
		setConfig = setConfig || calls
	}
	switch {
	case s.node == "DoStmt":
		return exemptionsOff{does: "runs a DO block", unseen: true}, false, nil, nil
	case s.node == "CallStmt":
		return exemptionsOff{does: "calls a procedure", unseen: true}, false, nil, nil
	case s.node == "CreateExtensionStmt" || s.node == "AlterExtensionStmt" || s.node == "AlterExtensionContentsStmt":
		return exemptionsOff{does: "creates or alters an extension", unseen: true}, false, nil, nil
	}
	if s.namesOK {
		listed, rename, err := c.listedKind(s, canResolve && !setConfig)
		if err != nil {
			return exemptionsOff{}, false, nil, err
		}
		if listed {
			return exemptionsOff{}, setConfig, rename, nil
		}
	}
	return exemptionsOff{does: "holds a statement that is off the list of statements that keep the catalog reads on", unseen: true}, false, nil, nil
}

// selectInto says whether a SelectStmt holds an INTO, which Postgres takes from the leftmost
// SELECT of a set operation (select 1 into t union select 2) and refuses anywhere else. A node it
// cannot read counts as one that does.
func selectInto(s *pg_query.SelectStmt) bool {
	for {
		if s == nil {
			return true
		}
		if s.GetIntoClause() != nil {
			return true
		}
		if s.GetLarg() == nil {
			return false
		}
		s = s.GetLarg()
	}
}

// catalogRelationAnswer is one answer of catalogRelation's read (Catalog read 7), kept in
// classifier.catalogRelations.
type catalogRelationAnswer struct {
	catalog   bool
	setConfig bool
}

// catalogRelation reads relation, a name that a statement gives (Catalog read 7). catalog says
// whether the name may name a relation of pg_catalog or a relation whose rules read one, and
// setConfig whether it may name a relation whose rules call pg_catalog.set_config (keepsReadsOn):
// a SELECT of a view runs the view's query, and a write to a table runs the table's rules. Both
// answers follow the relations that the rules read, to any depth. A name with pg_catalog as its
// schema counts as both without a read. For any other name, the census reads in its own
// transaction every relation of the name's last part, in every schema, whatever schema the name
// gives and whatever the search_path, and counts the name where any of them is one of these. The
// read resolves no name, so it holds whether or not the census reads the catalog for the
// migration (classifier.census): after a statement that turns the reads off, a name that a view
// over pg_event_trigger has still counts. A name that no relation has is neither: the statement
// that creates the relation was judged itself. An error Postgres raises for the read counts as
// both, and so does every name where the classifier has no transaction, as in a unit test. Where
// c.catalogRelations is not nil, a name whose read answered earlier in the census is answered
// from it with no read; a read Postgres raises an error for is not kept, so the name is read
// again.
func (c *classifier) catalogRelation(relation rangeVar) (catalog, setConfig bool, err error) {
	if relation.Schemaname == "pg_catalog" || c.census == nil {
		return true, true, nil
	}
	if answer, ok := c.catalogRelations[relation.Relname]; ok {
		return answer.catalog, answer.setConfig, nil
	}
	var answer catalogRelationAnswer
	found, err := c.readCatalogRelations([]string{relation.Relname}, func(_ string, read catalogRelationAnswer) {
		answer = read
	})
	if !found {
		return true, true, err
	}
	if c.catalogRelations != nil {
		c.catalogRelations[relation.Relname] = answer
	}
	return answer.catalog, answer.setConfig, nil
}

// readCatalogRelations runs Catalog read 7 in one savepoint and passes one answer per name to take.
// If Postgres rejects the read or an error is returned, the caller must discard all answers,
// including partial results.
func (c *classifier) readCatalogRelations(names []string, take func(string, catalogRelationAnswer)) (bool, error) {
	return c.readInSavepoint(c.census, func(tx pgx.Tx) error {
		rows, err := tx.Query(c.ctx, catalogRelationQuery, names)
		if err != nil {
			return err
		}
		var name string
		var answer catalogRelationAnswer
		_, err = pgx.ForEachRow(rows, []any{&name, &answer.catalog, &answer.setConfig}, func() error {
			take(name, answer)
			return nil
		})
		return err
	})
}

// catalogTypeName says whether pg_catalog holds a type of name (Catalog read 6), the name of the
// row type that a CREATE TABLE or a CREATE VIEW creates. An error Postgres raises for the read
// counts as yes, and so does every name without a catalog: the reads are off already, and the
// answer changes nothing.
func (c *classifier) catalogTypeName(name string) (bool, error) {
	if c.catalog == nil {
		return true, nil
	}
	var held bool
	found, err := c.read(c.catalog, catalogTypeNameQuery, name, &held)
	return held || !found, err
}

// catalogOrCastFunction says whether a function that a statement creates or replaces under name
// may change a function that the census reads (Catalog read 5): whether a function of its last
// part's name, in any schema, is of pg_catalog or is a function that a cast calls, which is more
// than the one function the name resolves to. A create of a new function with the name of a
// cast's function changes no cast, and the one read refuses it too, which only refuses more. An
// error Postgres raises for the read, and a name with no part, count as yes. So does every name
// without a catalog: the reads are off already, and the answer changes nothing.
func (c *classifier) catalogOrCastFunction(name pgx.Identifier) (bool, error) {
	if c.catalog == nil || len(name) == 0 {
		return true, nil
	}
	var shared bool
	found, err := c.read(c.catalog, catalogOrCastFunctionQuery, name[len(name)-1], &shared)
	return shared || !found, err
}
