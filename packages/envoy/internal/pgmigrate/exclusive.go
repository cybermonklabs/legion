package pgmigrate

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// HeldRelations are the relations that the release a deployment replaces reads with so few gaps
// that every attempt of the runner's retry budget meets a holder with a chance of 1 % or more
// (CensusOptions.Held). A migration that takes ACCESS EXCLUSIVE on such a relation waits behind
// every read and holds off every read after it, so each attempt waits up to its lock_timeout and
// LockTimeoutRetryBudget only helps where the reads leave a gap. Census refuses every pending
// migration whose name is not in Exempt that takes ACCESS EXCLUSIVE on such a relation, or whose
// every such lock it cannot read, since that one can take it on any of them.
type HeldRelations struct {
	Relations []HeldRelation
	// Exempt is the names (Migration.Name) of the migrations the list does not hold to it:
	// migrations the caller knows to have applied wherever the list matters, through which a
	// database that is behind still catches up. Every other pending migration is held to the list
	// whatever its version, so a file added later with an old version is not exempted. Empty
	// holds every pending migration to the list.
	Exempt []string
	// Section names the documentation section that states the rule, the measurements of the list
	// and how to measure a relation again, which a refusal appends in parentheses when non-empty.
	// A list with no Section still refuses, without the reference.
	Section string
}

// HeldRelation is one relation of HeldRelations.
type HeldRelation struct {
	// Name is the relation's name as the census's search_path finds it (to_regclass).
	Name string
	// Measurement is what put the relation on the list, by its date, its method and its numbers,
	// which a refusal quotes.
	Measurement string
}

// lockWay is the form a refusal names in place of a statement that takes ACCESS EXCLUSIVE on a
// held relation (heldRefusal).
type lockWay int

const (
	// otherForm is any form of the change that takes no ACCESS EXCLUSIVE on the relation.
	otherForm lockWay = iota
	// ownTable is a table of its own for an added column, which the reads join where they need it.
	ownTable
	// renamedView is a view under a new name for a changed view, which the reads move to.
	renamedView
)

// exclusiveLock is one existing relation that a statement of a migration takes ACCESS EXCLUSIVE
// on, or on whose index or TOAST table it takes it (exclusiveReader).
type exclusiveLock struct {
	oid uint32
	// relation is the relation's name as regclass prints it.
	relation string
	// kind is the statement's kind, as a refusal names it: "alter table … add column".
	kind string
	// via says how the lock reaches the relation where the statement does not lock it under its own
	// name: "through its index asks_kind"; "" where it does.
	via string
	way lockWay
}

// exclusiveTarget is one existing relation a catalog read of exclusiveReader finds a lock falls
// on: its oid and its name as regclass prints it, and how the lock reaches it from the relation
// from, the one the statement names (exclusiveTarget.via).
type exclusiveTarget struct {
	oid      uint32
	relation string
	how      string
	from     string
}

// via words how a lock reaches the target, for a refusal (exclusiveLock.via).
func (t exclusiveTarget) via() string {
	switch t.how {
	case "index":
		return "through its index " + t.from
	case "indexes":
		return "through its indexes"
	case "toast":
		return "through its TOAST table " + t.from
	case "child":
		return "as a partition or child table of " + t.from
	case "key":
		return "through its foreign key with " + t.from
	case "default":
		return "as the default partition of " + t.from
	case "view":
		return "as a relation the view " + t.from + " reads"
	case "attached":
		return "as the partition it attaches to " + t.from
	case "detached":
		return "as the partition it detaches from " + t.from
	}
	return ""
}

// exclusiveReading is what exclusiveReader.read answers for one migration: the existing relations
// its statements take ACCESS EXCLUSIVE on, and unread, what of it the census cannot read those
// locks of, each in words that a refusal reads after "which relations" ("a do block").
type exclusiveReading struct {
	locks  []exclusiveLock
	unread []string
}

// exclusiveReader reads, from each pending migration's statements as Postgres's own parser reads
// them (parseStatements), in the order the runner applies them, the existing relations each
// statement takes ACCESS EXCLUSIVE on, as PostgreSQL 18 locks them. A read of a table waits behind
// an ACCESS EXCLUSIVE on any index of it, since the planner locks every index of a table it plans
// a read of (get_relation_info), and behind one on its TOAST table, which a read of a long value
// locks; so a lock on either is read as a lock on the table, and on PostgreSQL 18.7 a read of a
// table timed out behind an alter index … set tablespace of one of its indexes. A sequence and a
// composite type are left out: no read of a table locks them. The statements that take ACCESS
// EXCLUSIVE, each on the relations its item names:
//
//   - alter table, alter index, alter view, alter materialized view and alter foreign table, on the
//     relation and, without only, its partitions and child tables, unless every subcommand takes
//     a lighter lock (alterTableCmd.lighter). Besides: attach partition on the partition it
//     attaches and, for a table's partition, on the table's default partition; detach partition
//     on the partition it detaches, with concurrently too, which takes ACCESS EXCLUSIVE on the
//     partition in its second transaction, and without concurrently on the default partition;
//     drop constraint of a foreign key, and drop column of a column a foreign key holds, on the
//     table the key references; alter column … type on every table a foreign key over the column
//     connects, which Postgres drops and adds again;
//   - create or replace view, of a view that exists;
//   - a rename of a table, a view, a materialized view or a foreign table, of a column, of a
//     constraint, of a trigger, of a rule and of a policy, on the relation. A rename of an index
//     takes SHARE UPDATE EXCLUSIVE on it;
//   - drop table, drop view, drop materialized view and drop foreign table, on the relation and its
//     partitions, and drop table also on every table a foreign key of the dropped table references,
//     since dropping the key drops its triggers there; drop index without concurrently, on the
//     index's table; drop trigger, drop rule and drop policy, on their table;
//   - truncate, on each table and, without only, its partitions and child tables, and with cascade
//     on every table a foreign key reaches from them, as Postgres empties each;
//   - lock table in access exclusive mode, the mode a lock table without one takes, on each
//     relation, its partitions and child tables without only, and every relation a view among them
//     reads, as Postgres locks the relations of a view's query;
//   - create rule, create policy and alter policy, on their table;
//   - reindex of a table or an index without concurrently, on the indexes, so on the table;
//   - cluster, vacuum full and refresh materialized view without concurrently, on the relation;
//   - create table … partition of, on the partitioned table and on its default partition;
//   - alter … set schema of a relation, on the relation.
//
// Each of these was held to the locks PostgreSQL 18.7 takes in the census's tests
// (TestTheCensusReadsAccessExclusiveAsPostgresTakesIt), and so was each of these, which takes
// none: create index, with or without concurrently; drop index concurrently and reindex
// concurrently; create trigger, with or without or replace; create or replace function; add
// constraint … foreign key, validate constraint and the other subcommands alterTableCmd.lighter
// lists; a lock table in a lighter mode; a plain vacuum; comment; select … for update; and insert
// (where no statement calls a function outside pg_catalog or runs a function or trigger a pending
// migration created, replaced or enabled). The kinds in exclusiveFree take none either.
//
// A statement of any other kind, a do block, a call and a statement of an extension among them,
// runs code the census does not read or is of a kind it does not know, and so is a drop with
// cascade, whose reach beyond the foreign keys above the census does not read: each is one the
// census cannot read every lock of (exclusiveReading.unread), and so are a migration that does
// not parse and a drop table or a truncate … cascade of a table whose name needs quotes, whose
// foreign keys the census does not follow (plainName). The census also does not read the body of
// a function or a trigger, so it refuses as unread:
//
//   - any statement that evaluates an expression now and calls a function outside pg_catalog (or
//     one whose schema cannot be shown to resolve only to pg_catalog through the search_path,
//     failing closed): select, insert, update, delete, merge, create table … as (with data), an
//     index expression or predicate, an added column's default, generated expression or check, a
//     validated check constraint, or an alter column … type using expression;
//   - any statement that calls a function, or writes to a table in a way that fires a trigger,
//     that a pending migration (this one or an earlier pending one) created, replaced or enabled,
//     and, while a pending migration changes an inheritance or partition tree, a write that can
//     fire such a trigger as pendingInh says.
//
// A statement that only defines code and does not run it now (create function, create view, create
// trigger) stays admitted, and a write that fires an already-enabled trigger (whose function no
// pending migration replaced) stays admitted, because the serving release fires those same
// triggers on every write. Such an unread migration can take ACCESS EXCLUSIVE on any relation, so
// the census refuses it wherever the database holds a held relation (refuse).
//
// Names resolve in the census's transaction, which sees the catalog as it stands before any
// pending migration applies, so a relation an earlier pending migration creates is not found, and
// neither is one the database does not hold. A relation an earlier pending statement creates is
// left out by its name as that statement writes it (created), so that one it drops and creates
// again is not read as the one the catalog holds, and an index an earlier pending statement
// creates is read as a lock on that statement's table (indexes). The foreign keys followed are the
// ones Census follows (foreignKeys, addedForeignKeys), with each earlier statement's added to
// them.
type exclusiveReader struct {
	ctx context.Context
	// tx is the census's transaction; each catalog read runs in a savepoint of it (targets).
	tx pgx.Tx
	// section is HeldRelations.Section, appended to each refusal when non-empty.
	section string
	// created names each relation an earlier statement created, as the statement wrote it: a
	// create table or a create table … as without if not exists, and a create view or a create
	// materialized view without or replace.
	created []rangeVar
	// indexes maps the name of each index an earlier statement created to the table the statement
	// built it on, as the statement wrote it. A drop or an alter of the index that qualifies its
	// name with a schema finds it by its name alone.
	indexes map[string]rangeVar
	// onTable names each trigger, rule and policy an earlier statement created (tableObject), which
	// a later drop … if exists drops whether or not the catalog holds it.
	onTable []string
	// createdFunctions records each function a pending migration created or replaced.
	createdFunctions []createdFunction
	// pendingTriggers records each trigger a pending migration created, replaced or enabled, and
	// each existing enabled trigger whose function a pending migration replaced.
	pendingTriggers []pendingTrigger
	// pendingInh holds the name (keyName) of each relation whose inheritance or partition tree a
	// pending migration changes: one it creates as a partitioned table, a partition or an
	// inheritance child, one it names in partition of, inherits, attach partition or inherit, and
	// one it enables all or user triggers of with only (recordEnabledTrigger). pendingInhOIDs holds
	// the oid of each existing member of those relations' trees in the catalog the census reads.
	// The two hold every changed tree as one set: checkWrite refuses a write to a table of any
	// changed tree, of an event that a pending trigger on a table of any changed tree fires on,
	// where it cannot place the trigger in the written table's own family.
	pendingInh     map[string]bool
	pendingInhOIDs map[uint32]bool
	// pendingInhUnplaced reports that a pending migration changed an inheritance or partition tree
	// under a changed session setting, where markPendingInh reads no tree's members: checkWrite
	// then refuses every later write of an event that a pending trigger fires on, in a tree or not.
	pendingInhUnplaced bool
	// pendingChecks maps pendingCheckKey(table, name) of a named NOT VALID check constraint added
	// by a pending migration to its unread function call descriptions, if any, so a later VALIDATE
	// CONSTRAINT refuses it. An unnamed NOT VALID check with unread calls is refused where it is
	// added, because the census cannot know Postgres's generated name.
	pendingChecks map[string][]string
	// searchPathOff reports that a pending migration changed a non-timeout session setting or
	// called set_config, so unqualified function calls fail closed for it and later migrations.
	searchPathOff bool
	// localSearchPathOff reports that this migration ran SET/RESET LOCAL of a non-timeout setting,
	// so later unqualified function calls in this migration fail closed.
	localSearchPathOff bool
}

// createdFunction is a function created or replaced by a pending migration.
type createdFunction struct {
	schema string
	name   string
}

// triggerEvent bit positions match PostgreSQL's TRIGGER_TYPE_* constants in CreateTrigStmt.events
// and pg_trigger.tgtype.
const (
	triggerInsert   = 1 << 2
	triggerDelete   = 1 << 3
	triggerUpdate   = 1 << 4
	triggerTruncate = 1 << 5
	triggerAll      = triggerInsert | triggerDelete | triggerUpdate | triggerTruncate
)

// alterDomainDefault is PostgreSQL's AlterDomainStmt.subtype for SET/DROP DEFAULT, which stores a
// default without evaluating any expression now.
const alterDomainDefault = "T"

// pendingTrigger is a trigger that a pending migration created, replaced or enabled, or an
// existing enabled trigger whose function a pending migration replaced.
type pendingTrigger struct {
	oid     uint32
	keyName string
	display string
	events  int
	enabled bool
}

// refusal words the unread reason for a write that fires pt.
func (pt pendingTrigger) refusal() string {
	verb := "creates or replaces"
	if pt.enabled {
		verb = "enables"
	}
	return "a write that fires a trigger on " + pt.display + " that a pending migration " + verb + ", whose body the census does not read,"
}

// pendingCheckKey keys a named NOT VALID check constraint by its table's normalized name (keyName)
// and constraint name, so public.t and t match.
func pendingCheckKey(table rangeVar, name string) string {
	return table.keyName() + "\x00" + name
}

// markPendingInh records rel and every existing member of its pre-migration inheritance or
// partition family as part of a tree changed by a pending migration.
func (r *exclusiveReader) markPendingInh(rel rangeVar) error {
	if rel.Relname == "" {
		return nil
	}
	if r.pendingInh == nil {
		r.pendingInh = map[string]bool{}
	}
	r.pendingInh[rel.keyName()] = true
	if slices.Contains(r.created, rel) {
		return nil
	}
	if r.searchPathOff || r.localSearchPathOff {
		r.pendingInhUnplaced = true
		return nil
	}
	family, err := r.relationFamily(rel)
	if err != nil {
		return err
	}
	if len(family) == 0 {
		return nil
	}
	if r.pendingInhOIDs == nil {
		r.pendingInhOIDs = map[uint32]bool{}
	}
	for _, oid := range family {
		r.pendingInhOIDs[oid] = true
	}
	return nil
}

// relationFamily returns the OIDs of rel and every inheritance ancestor and descendant of it in
// the pre-migration catalog.
func (r *exclusiveReader) relationFamily(rel rangeVar) ([]uint32, error) {
	var family []uint32
	_, err := r.catalogRead(func(tx pgx.Tx) error {
		rows, err := tx.Query(r.ctx, relationFamilyQuery, rel.sanitized())
		if err != nil {
			return err
		}
		family, err = pgx.CollectRows(rows, pgx.RowTo[uint32])
		return err
	})
	return family, err
}

// tableObject names a trigger, a rule or a policy of kind (the parse tree's object type) on the
// relation v, as onTable holds it.
func tableObject(kind string, v rangeVar, name string) string {
	return kind + " " + name + " on " + v.sanitized()
}

// relationRef is a RangeVar node with its inh, false where the statement writes only before the
// name, so that Postgres leaves the relation's partitions and child tables out.
type relationRef struct {
	rangeVar
	Inh bool `json:"inh"`
}

// read answers the reading of one migration, given its statements, nil where it does not parse,
// and keys, the foreign keys the database holds by the time it applies. An error Postgres raises
// for a catalog read reads as no relation; any other error is returned.
func (r *exclusiveReader) read(statements []statement, keys []foreignKey) (exclusiveReading, error) {
	var reading exclusiveReading
	if statements == nil {
		reading.unread = append(reading.unread, "the migration, which does not parse in the census's Postgres 17 grammar,")
		return reading, nil
	}
	r.localSearchPathOff = false
	defer func() { r.localSearchPathOff = false }()
	keys = slices.Clone(keys)
	for _, s := range statements {
		locks, unread, err := r.statement(s, keys)
		if err != nil {
			return exclusiveReading{}, err
		}
		reading.locks = append(reading.locks, locks...)
		for _, u := range unread {
			if u != "" && !slices.Contains(reading.unread, u) {
				reading.unread = append(reading.unread, u)
			}
		}
		if s.names.setConfig {
			r.searchPathOff = true
		}
		keys = append(keys, addedForeignKeys(readMigration(s.text).code)...)
	}
	return reading, nil
}

// exclusiveFree are the statement kinds that take no ACCESS EXCLUSIVE on an existing relation and
// run no expression now, beside the ones statement reads itself (a query or a write, create
// function, set, alter domain, create table, create view, create table … as, create index, create
// trigger), each by the lock it takes: SHARE UPDATE EXCLUSIVE for comment and create statistics;
// and none of a relation for the rest, which write the catalog of a function, a type, a role, a
// setting, a sequence or an event trigger, grant a privilege, or send a notification.
var exclusiveFree = []string{
	"CommentStmt", "CreateStatsStmt",
	"AlterFunctionStmt", "GrantStmt", "GrantRoleStmt",
	"CreateSeqStmt", "AlterSeqStmt", "CreateEnumStmt", "AlterEnumStmt", "CompositeTypeStmt",
	"CreateRangeStmt", "CreateDomainStmt", "DefineStmt", "CreateCastStmt", "AlterOwnerStmt",
	"CreateRoleStmt", "AlterRoleStmt", "AlterRoleSetStmt", "AlterDefaultPrivilegesStmt",
	"CreateEventTrigStmt", "AlterEventTrigStmt", "NotifyStmt",
}

// singleUnread wraps a single optional unread reason into a slice.
func singleUnread(u string) []string {
	if u == "" {
		return nil
	}
	return []string{u}
}

// statement answers the locks of one statement and, where the census cannot read every lock it
// takes, what it is, in exclusiveReading.unread's words.
func (r *exclusiveReader) statement(s statement, keys []foreignKey) (locks []exclusiveLock, unread []string, err error) {
	switch s.node {
	case "SelectStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
		return r.dml(s.node, s.body)
	case "CreateFunctionStmt":
		u, err := r.recordFunction(s.body)
		return nil, singleUnread(u), err
	case "VariableSetStmt":
		r.recordVariableSet(s.body)
		return nil, nil, nil
	case "AlterDomainStmt":
		var alter struct {
			Subtype string `json:"subtype"`
		}
		if json.Unmarshal(s.body, &alter) != nil {
			return nil, []string{"an alter domain that the census cannot read"}, nil
		}
		if alter.Subtype != alterDomainDefault {
			u, err := r.checkCalls(s.body)
			return nil, u, err
		}
		return nil, nil, nil
	case "AlterTableStmt":
		return r.alterTable(s.body)
	case "ViewStmt":
		var view struct {
			View    rangeVar `json:"view"`
			Replace bool     `json:"replace"`
		}
		if json.Unmarshal(s.body, &view) != nil {
			return nil, []string{"a create view that the census cannot read"}, nil
		}
		if !view.Replace {
			r.created = append(r.created, view.View)
			return nil, nil, nil
		}
		locks, err = r.lock(view.View, "create or replace view", renamedView)
		return locks, nil, err
	case "CreateStmt":
		l, u, err := r.createTable(s.body)
		return l, singleUnread(u), err
	case "CreateTableAsStmt":
		var create struct {
			Into struct {
				Rel      rangeVar `json:"rel"`
				SkipData bool     `json:"skipData"`
			} `json:"into"`
			Query       json.RawMessage `json:"query"`
			IfNotExists bool            `json:"if_not_exists"`
		}
		if json.Unmarshal(s.body, &create) != nil {
			return nil, []string{"a create table … as that the census cannot read"}, nil
		}
		if !create.IfNotExists {
			r.created = append(r.created, create.Into.Rel)
		}
		if !create.Into.SkipData && create.Query != nil {
			return r.dml("SelectStmt", create.Query)
		}
		return nil, nil, nil
	case "CreateTrigStmt":
		// Postgres takes SHARE ROW EXCLUSIVE on the table of a create trigger, or replace or not.
		u, err := r.recordTrigger(s.body)
		return nil, singleUnread(u), err
	case "IndexStmt":
		var index struct {
			Idxname  string   `json:"idxname"`
			Relation rangeVar `json:"relation"`
		}
		if json.Unmarshal(s.body, &index) == nil && index.Idxname != "" {
			r.indexes[index.Idxname] = index.Relation
		}
		u, err := r.checkCalls(s.body)
		return nil, u, err
	case "RenameStmt":
		l, u, err := r.rename(s.body)
		return l, singleUnread(u), err
	case "DropStmt":
		return r.drop(s.body, keys)
	case "TruncateStmt":
		l, u, err := r.truncate(s.body, keys)
		return l, u, err
	case "LockStmt":
		l, u, err := r.lockTable(s.body)
		return l, singleUnread(u), err
	case "RuleStmt":
		r.createsOnTable(s.body, "OBJECT_RULE", "relation", "rulename")
		l, u, err := r.onRelation(s.body, "relation", "create rule")
		return l, singleUnread(u), err
	case "CreatePolicyStmt":
		r.createsOnTable(s.body, "OBJECT_POLICY", "table", "policy_name")
		l, u, err := r.onRelation(s.body, "table", "create policy")
		return l, singleUnread(u), err
	case "AlterPolicyStmt":
		l, u, err := r.onRelation(s.body, "table", "alter policy")
		return l, singleUnread(u), err
	case "ClusterStmt":
		l, u, err := r.onRelation(s.body, "relation", "cluster")
		return l, singleUnread(u), err
	case "RefreshMatViewStmt":
		var refresh struct {
			Concurrent bool `json:"concurrent"`
		}
		if json.Unmarshal(s.body, &refresh) != nil {
			return nil, []string{"a refresh materialized view that the census cannot read"}, nil
		}
		if refresh.Concurrent {
			return nil, nil, nil
		}
		l, u, err := r.onRelation(s.body, "relation", "refresh materialized view")
		return l, singleUnread(u), err
	case "ReindexStmt":
		l, u, err := r.reindex(s.body)
		return l, singleUnread(u), err
	case "VacuumStmt":
		l, u, err := r.vacuum(s.body)
		return l, singleUnread(u), err
	case "AlterObjectSchemaStmt":
		var move struct {
			ObjectType string      `json:"objectType"`
			Relation   relationRef `json:"relation"`
		}
		if json.Unmarshal(s.body, &move) != nil {
			return nil, []string{"an alter … set schema that the census cannot read"}, nil
		}
		prefix, relation := alterPrefixes[move.ObjectType]
		if !relation {
			return nil, nil, nil
		}
		locks, err = r.lock(move.Relation.rangeVar, prefix+" … set schema", otherForm)
		return locks, nil, err
	case "CreateSchemaStmt":
		var schema struct {
			Elements json.RawMessage `json:"schemaElts"`
		}
		if json.Unmarshal(s.body, &schema) != nil || schema.Elements != nil {
			return nil, []string{"a create schema with statements of its own"}, nil
		}
		return nil, nil, nil
	case "DoStmt":
		return nil, []string{"a do block"}, nil
	case "CallStmt":
		return nil, []string{"a call"}, nil
	case "CreateExtensionStmt", "AlterExtensionStmt", "AlterExtensionContentsStmt":
		return nil, []string{"a statement of an extension, which runs the extension's script,"}, nil
	}
	if slices.Contains(exclusiveFree, s.node) {
		return nil, nil, nil
	}
	return nil, []string{"a statement of a kind the census does not know (" + s.node + ")"}, nil
}

// createsOnTable records the trigger, the rule or the policy of kind that a create statement makes
// (onTable), its table in the node's field and its name in nameField.
func (r *exclusiveReader) createsOnTable(body json.RawMessage, kind, field, nameField string) {
	var fields map[string]json.RawMessage
	var table rangeVar
	var name string
	if json.Unmarshal(body, &fields) == nil && json.Unmarshal(fields[field], &table) == nil && json.Unmarshal(fields[nameField], &name) == nil {
		r.onTable = append(r.onTable, tableObject(kind, table, name))
	}
}

// dml checks a SelectStmt, InsertStmt, UpdateStmt, DeleteStmt or MergeStmt for function calls
// outside pg_catalog (or created/replaced by a pending migration) and writes that fire a trigger
// created, replaced or enabled by a pending migration.
func (r *exclusiveReader) dml(node string, body json.RawMessage) ([]exclusiveLock, []string, error) {
	calls, err := r.checkCalls(body)
	if err != nil {
		return nil, nil, err
	}
	writes, err := r.checkStatementWrites(node, body)
	if err != nil {
		return nil, nil, err
	}
	return nil, append(calls, writes...), nil
}

// recordVariableSet records whether a VariableSetStmt may change search_path or role, so
// unqualified function calls fail closed afterwards.
func (r *exclusiveReader) recordVariableSet(body json.RawMessage) {
	var set struct {
		Kind    string `json:"kind"`
		Name    string `json:"name"`
		IsLocal bool   `json:"is_local"`
	}
	if json.Unmarshal(body, &set) != nil || set.Kind == "VAR_RESET_ALL" {
		r.searchPathOff = true
		return
	}
	if timeoutSetting(set.Name) {
		return
	}
	if set.IsLocal {
		r.localSearchPathOff = true
	} else {
		r.searchPathOff = true
	}
}

// recordFunction records a function created or replaced by a pending migration, and also records
// any existing enabled trigger in the catalog whose function it replaces.
func (r *exclusiveReader) recordFunction(body json.RawMessage) (string, error) {
	var create struct {
		Funcname nameList `json:"funcname"`
	}
	if json.Unmarshal(body, &create) != nil {
		return "a create function that the census cannot read", nil
	}
	function, ok := create.Funcname.rangeVar()
	if !ok || function.Relname == "" {
		return "a create function that the census cannot read", nil
	}
	schema, name := function.Schemaname, function.Relname
	r.createdFunctions = append(r.createdFunctions, createdFunction{schema: schema, name: name})
	matchAnySchema := schema == "" && (r.searchPathOff || r.localSearchPathOff)
	var triggers []pendingTrigger
	_, err := r.catalogRead(func(tx pgx.Tx) error {
		rows, err := tx.Query(r.ctx, triggersOfFunctionQuery, name, schema, matchAnySchema)
		if err != nil {
			return err
		}
		triggers, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingTrigger, error) {
			var t pendingTrigger
			err := row.Scan(&t.oid, &t.display, &t.events)
			t.keyName = rangeVarOfRegclass(t.display).keyName()
			return t, err
		})
		return err
	})
	if err != nil {
		return "", err
	}
	r.pendingTriggers = append(r.pendingTriggers, triggers...)
	return "", nil
}

// recordTrigger records a trigger created or replaced by a pending migration, both for drop … if
// exists tracking (onTable) and for refusing writes that fire it (pendingTriggers).
func (r *exclusiveReader) recordTrigger(body json.RawMessage) (string, error) {
	r.createsOnTable(body, "OBJECT_TRIGGER", "relation", "trigname")
	var trig struct {
		Relation rangeVar `json:"relation"`
		Events   int      `json:"events"`
	}
	if json.Unmarshal(body, &trig) != nil || trig.Relation.Relname == "" {
		return "a create trigger that the census cannot read", nil
	}
	events := trig.Events & triggerAll
	if events == 0 {
		events = triggerAll
	}
	var oid uint32
	display := trig.Relation.keyName()
	if !slices.Contains(r.created, trig.Relation) {
		targets, err := r.targets(targetQuery, trig.Relation.sanitized(), false)
		if err != nil {
			return "", err
		}
		if len(targets) > 0 {
			oid, display = targets[0].oid, targets[0].relation
		}
	}
	r.pendingTriggers = append(r.pendingTriggers, pendingTrigger{
		oid:     oid,
		keyName: trig.Relation.keyName(),
		display: display,
		events:  events,
	})
	return "", nil
}

// recordEnabledTrigger records triggers enabled by alter table … enable trigger on table (and its
// partitions and child tables when inh is true), so a later write that fires one is refused. An
// enable of all or user triggers of the table alone is read as a change of its tree
// (markPendingInh): Postgres gives a partition a copy of each row trigger of its parent, disabled
// where the parent's is, as a pending migration creates or attaches it, and the catalog the census
// reads holds no such copy. Where the table is in a changed tree or a pending migration created
// it, the census cannot read which triggers the statement enables, and it records one that fires
// on every event.
func (r *exclusiveReader) recordEnabledTrigger(table rangeVar, inh bool, subtype, name string) error {
	if !inh && (subtype == "AT_EnableTrigAll" || subtype == "AT_EnableTrigUser") {
		if err := r.markPendingInh(table); err != nil {
			return err
		}
	}
	created := slices.Contains(r.created, table)
	searchOff := r.searchPathOff || r.localSearchPathOff
	named := subtype == "AT_EnableTrig" || subtype == "AT_EnableAlwaysTrig" || subtype == "AT_EnableReplicaTrig"
	var triggers []pendingTrigger
	var oid uint32
	display := table.keyName()
	if !created && !searchOff {
		_, err := r.catalogRead(func(tx pgx.Tx) error {
			rows, err := tx.Query(r.ctx, triggersOnTableQuery, table.sanitized(), inh, name)
			if err != nil {
				return err
			}
			triggers, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingTrigger, error) {
				var t pendingTrigger
				err := row.Scan(&t.oid, &t.display, &t.events)
				t.keyName = rangeVarOfRegclass(t.display).keyName()
				t.enabled = true
				return t, err
			})
			return err
		})
		if err != nil {
			return err
		}
		targets, err := r.targets(targetQuery, table.sanitized(), false)
		if err != nil {
			return err
		}
		if len(targets) > 0 {
			oid, display = targets[0].oid, targets[0].relation
		}
	}
	r.pendingTriggers = append(r.pendingTriggers, triggers...)
	inPendingInh := r.pendingInh[table.keyName()] || (oid != 0 && r.pendingInhOIDs[oid])
	needFallback := inPendingInh || created
	if !needFallback {
		if len(triggers) > 0 {
			return nil
		}
		if named && slices.Contains(r.onTable, tableObject("OBJECT_TRIGGER", table, name)) {
			return nil
		}
		needFallback = searchOff || named
	}
	if needFallback {
		r.pendingTriggers = append(r.pendingTriggers, pendingTrigger{
			oid:     oid,
			keyName: table.keyName(),
			display: display,
			events:  triggerAll,
			enabled: true,
		})
	}
	return nil
}

// checkAddConstraint checks an AT_AddConstraint subcommand's Constraint node for unread function
// calls. A named NOT VALID check constraint records its unread calls in pendingChecks until a
// later VALIDATE CONSTRAINT; an unnamed NOT VALID check with unread calls is refused immediately
// because the census cannot know Postgres's generated name.
func (r *exclusiveReader) checkAddConstraint(table rangeVar, def map[string]json.RawMessage) ([]string, error) {
	raw, ok := def["Constraint"]
	if !ok {
		return nil, nil
	}
	var constraint struct {
		Type           string `json:"contype"`
		Name           string `json:"conname"`
		SkipValidation bool   `json:"skip_validation"`
	}
	if json.Unmarshal(raw, &constraint) != nil {
		return []string{"an alter table … add constraint that the census cannot read"}, nil
	}
	u, err := r.checkCalls(raw)
	if err != nil {
		return nil, err
	}
	if !constraint.SkipValidation || constraint.Type != "CONSTR_CHECK" {
		return u, nil
	}
	if len(u) == 0 {
		return nil, nil
	}
	if constraint.Name == "" {
		return u, nil
	}
	if r.pendingChecks == nil {
		r.pendingChecks = map[string][]string{}
	}
	key := pendingCheckKey(table, constraint.Name)
	r.pendingChecks[key] = append(r.pendingChecks[key], u...)
	return nil, nil
}

// checkDefCalls checks every node in an AlterTableCmd's Def map for unread function calls.
func (r *exclusiveReader) checkDefCalls(def map[string]json.RawMessage) ([]string, error) {
	var unread []string
	for _, key := range slices.Sorted(maps.Keys(def)) {
		u, err := r.checkCalls(def[key])
		if err != nil {
			return nil, err
		}
		unread = append(unread, u...)
	}
	return unread, nil
}

// checkValidateConstraint checks whether validating the constraint named name on table evaluates a
// check constraint expression calling a function the census cannot read.
func (r *exclusiveReader) checkValidateConstraint(table rangeVar, name string) ([]string, error) {
	if u, ok := r.pendingChecks[pendingCheckKey(table, name)]; ok {
		return u, nil
	}
	if slices.Contains(r.created, table) {
		return nil, nil
	}
	var expr string
	found, err := r.catalogRead(func(tx pgx.Tx) error {
		return tx.QueryRow(r.ctx, checkConstraintExprQuery, table.sanitized(), name).Scan(&expr)
	})
	if err != nil || !found {
		return nil, err
	}
	stmts, ok := parseStatements("select " + expr)
	if !ok || len(stmts) != 1 {
		return []string{"a check constraint that the census cannot read"}, nil
	}
	return r.checkCalls(stmts[0].body)
}

// checkCalls walks a raw JSON parse subtree and returns an unread description for every FuncCall
// that does not resolve exclusively to pg_catalog functions or that calls a function created or
// replaced by a pending migration.
func (r *exclusiveReader) checkCalls(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var tree any
	if json.Unmarshal(raw, &tree) != nil {
		return []string{"a statement whose function calls the census cannot read"}, nil
	}
	var calls []pgx.Identifier
	var malformed bool
	collectFuncCalls(tree, &calls, &malformed)
	var unread []string
	if malformed {
		unread = append(unread, "a function call that the census cannot read")
	}
	for _, id := range calls {
		ok, err := r.admittedFunctionCall(id)
		if err != nil {
			return nil, err
		}
		if !ok {
			unread = append(unread, "a statement that calls the function "+strings.Join(id, ".")+", whose body the census does not read,")
		}
	}
	return unread, nil
}

// collectFuncCalls appends the identifier of every FuncCall node under tree, walking map keys in
// sorted order so refusals are deterministic.
func collectFuncCalls(tree any, calls *[]pgx.Identifier, malformed *bool) {
	switch node := tree.(type) {
	case map[string]any:
		if raw, ok := node["FuncCall"]; ok {
			fc, ok := raw.(map[string]any)
			if !ok {
				*malformed = true
			} else if id, ok := identifierOf(fc["funcname"]); ok {
				*calls = append(*calls, id)
			} else {
				*malformed = true
			}
		}
		for _, key := range slices.Sorted(maps.Keys(node)) {
			collectFuncCalls(node[key], calls, malformed)
		}
	case []any:
		for _, item := range node {
			collectFuncCalls(item, calls, malformed)
		}
	}
}

// identifierOf decodes a libpg_query List of String nodes from an unmarshaled JSON value.
func identifierOf(raw any) (pgx.Identifier, bool) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, false
	}
	id := make(pgx.Identifier, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		str, ok := m["String"].(map[string]any)
		if !ok {
			return nil, false
		}
		sval, ok := str["sval"].(string)
		if !ok || sval == "" {
			return nil, false
		}
		id[i] = sval
	}
	return id, true
}

// admittedFunctionCall reports whether a call to id resolves exclusively to pg_catalog functions
// and does not call any function created or replaced by a pending migration. Fails closed when it
// cannot tell.
func (r *exclusiveReader) admittedFunctionCall(id pgx.Identifier) (bool, error) {
	switch len(id) {
	case 3:
		if id[1] != "pg_catalog" {
			return false, nil
		}
		if r.pendingCreatedFunction("pg_catalog", id[2]) {
			return false, nil
		}
		return r.holds(qualifiedCatalogFunctionInDBQuery, id[0], id[2])
	case 2:
		if id[0] != "pg_catalog" {
			return false, nil
		}
		if r.pendingCreatedFunction("pg_catalog", id[1]) {
			return false, nil
		}
		return r.holds(qualifiedCatalogFunctionQuery, id[1])
	case 1:
		if r.searchPathOff || r.localSearchPathOff {
			return false, nil
		}
		if r.pendingCreatedFunction("", id[0]) {
			return false, nil
		}
		return r.holds(unqualifiedCatalogFunctionQuery, id[0])
	default:
		return false, nil
	}
}

// pendingCreatedFunction reports whether a pending migration created or replaced a function that
// a call to (schema, name) could resolve to.
func (r *exclusiveReader) pendingCreatedFunction(schema, name string) bool {
	for _, cf := range r.createdFunctions {
		if cf.name != name {
			continue
		}
		if schema == "" || cf.schema == "" || cf.schema == schema {
			return true
		}
	}
	return false
}

// writeTarget is one table write found in a DML statement or data-modifying CTE.
type writeTarget struct {
	relation rangeVar
	events   int
}

// checkStatementWrites checks the top-level DML statement and any data-modifying CTEs under it
// against r.pendingTriggers.
func (r *exclusiveReader) checkStatementWrites(node string, body json.RawMessage) ([]string, error) {
	if len(r.pendingTriggers) == 0 {
		return nil, nil
	}
	var tree any
	if json.Unmarshal(body, &tree) != nil {
		return []string{"a write that the census cannot read"}, nil
	}
	var targets []writeTarget
	var malformed bool
	if node != "SelectStmt" {
		if m, ok := tree.(map[string]any); ok {
			collectWriteNode(node, m, &targets, &malformed)
		} else {
			malformed = true
		}
	}
	collectNestedWrites(tree, &targets, &malformed)
	return r.checkWriteTargets(targets, malformed)
}

// checkWriteTargets checks each collected write target against r.pendingTriggers.
func (r *exclusiveReader) checkWriteTargets(targets []writeTarget, malformed bool) ([]string, error) {
	var unread []string
	if malformed {
		unread = append(unread, "a write that the census cannot read")
	}
	for _, target := range targets {
		u, err := r.checkWrite(target.relation, target.events)
		if err != nil {
			return nil, err
		}
		unread = append(unread, u...)
	}
	return unread, nil
}

// collectNestedWrites walks tree looking for nested InsertStmt, UpdateStmt, DeleteStmt or
// MergeStmt nodes (for instance inside WITH data-modifying CTEs).
func collectNestedWrites(tree any, targets *[]writeTarget, malformed *bool) {
	switch node := tree.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(node)) {
			switch key {
			case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
				if m, ok := node[key].(map[string]any); ok {
					collectWriteNode(key, m, targets, malformed)
				} else {
					*malformed = true
				}
			}
			collectNestedWrites(node[key], targets, malformed)
		}
	case []any:
		for _, item := range node {
			collectNestedWrites(item, targets, malformed)
		}
	}
}

// collectWriteNode extracts the target relation and trigger events of an InsertStmt, UpdateStmt,
// DeleteStmt or MergeStmt object.
func collectWriteNode(kind string, m map[string]any, targets *[]writeTarget, malformed *bool) {
	relMap, ok := m["relation"].(map[string]any)
	if !ok {
		*malformed = true
		return
	}
	relname, ok := relMap["relname"].(string)
	if !ok || relname == "" {
		*malformed = true
		return
	}
	schemaname, _ := relMap["schemaname"].(string)
	catalogname, _ := relMap["catalogname"].(string)
	rel := rangeVar{Catalogname: catalogname, Schemaname: schemaname, Relname: relname}
	var events int
	switch kind {
	case "InsertStmt":
		events = triggerInsert
		if conflict, ok := m["onConflictClause"].(map[string]any); ok {
			if action, _ := conflict["action"].(string); action != "ONCONFLICT_NOTHING" {
				events |= triggerUpdate
			}
		}
	case "UpdateStmt":
		events = triggerUpdate
	case "DeleteStmt":
		events = triggerDelete
	case "MergeStmt":
		events = triggerInsert | triggerUpdate | triggerDelete
	}
	*targets = append(*targets, writeTarget{relation: rel, events: events})
}

// checkWrite checks whether a write of events to rel can fire any trigger in r.pendingTriggers.
func (r *exclusiveReader) checkWrite(rel rangeVar, events int) ([]string, error) {
	if len(r.pendingTriggers) == 0 {
		return nil, nil
	}
	needFamily := slices.ContainsFunc(r.pendingTriggers, func(pt pendingTrigger) bool {
		return pt.events&events != 0 && (pt.oid != 0 || len(r.pendingInhOIDs) > 0)
	})
	var family []uint32
	if needFamily && !slices.Contains(r.created, rel) && !(r.searchPathOff || r.localSearchPathOff) {
		var err error
		family, err = r.relationFamily(rel)
		if err != nil {
			return nil, err
		}
	}
	keyName := rel.keyName()
	relInPendingInh := r.pendingInh[keyName] || slices.ContainsFunc(family, func(oid uint32) bool {
		return r.pendingInhOIDs[oid]
	})
	var unread []string
	for _, pt := range r.pendingTriggers {
		if pt.events&events == 0 {
			continue
		}
		ptInPendingInh := r.pendingInh[pt.keyName] || (pt.oid != 0 && r.pendingInhOIDs[pt.oid])
		switch {
		case r.searchPathOff || r.localSearchPathOff:
			unread = append(unread, pt.refusal())
		case pt.oid != 0 && slices.Contains(family, pt.oid):
			unread = append(unread, pt.refusal())
		case (pt.oid == 0 || len(family) == 0) && pt.keyName == keyName:
			unread = append(unread, pt.refusal())
		case r.pendingInhUnplaced || ptInPendingInh && relInPendingInh:
			unread = append(unread, "a write that can fire a trigger a pending migration creates, replaces or enables, while a pending migration changes an inheritance or partition tree whose new shape the census does not read,")
		}
	}
	return unread, nil
}

// alterPrefixes are the words a refusal names an alter statement by, by the object type the parser
// gives it; a type this map does not hold is no relation's.
var alterPrefixes = map[string]string{
	"OBJECT_TABLE":         "alter table",
	"OBJECT_VIEW":          "alter view",
	"OBJECT_MATVIEW":       "alter materialized view",
	"OBJECT_INDEX":         "alter index",
	"OBJECT_FOREIGN_TABLE": "alter foreign table",
	"OBJECT_SEQUENCE":      "alter sequence",
}

// alterTableCmd is one subcommand of an alter table (AlterTableCmd).
type alterTableCmd struct {
	Subtype  string                     `json:"subtype"`
	Name     string                     `json:"name"`
	Behavior string                     `json:"behavior"`
	Def      map[string]json.RawMessage `json:"def"`
}

// constraintType is the contype of an AT_AddConstraint subcommand's Constraint node, or "" where
// it cannot be read.
func (cmd alterTableCmd) constraintType() string {
	var constraint struct {
		Type string `json:"contype"`
	}
	if json.Unmarshal(cmd.Def["Constraint"], &constraint) != nil {
		return ""
	}
	return constraint.Type
}

// defElems is a list of DefElem option nodes in a parse tree.
type defElems []struct {
	DefElem struct {
		Defname string `json:"defname"`
		// Arg is the option's value, nil where the statement gives none. The parser gives an
		// Integer for a whole number, whose ival the tree leaves out where it is 0, and a String
		// for a word or a quoted string; any other node leaves both nil.
		Arg *struct {
			Integer *struct {
				Ival int64 `json:"ival"`
			} `json:"Integer"`
			String *struct {
				Sval string `json:"sval"`
			} `json:"String"`
		} `json:"arg"`
	} `json:"DefElem"`
}

// boolean reads the option of d named name as Postgres's defGetBoolean reads it: true where it has
// no value, an Integer 0 or 1 as false or true, and a String true, on, false or off, in any case,
// as that value. Postgres reads a statement's options in turn, each one of the name setting the
// value, so the last one gives it, and none is false. read is false where an option of the name
// holds any other value: Postgres refuses it, and the census, which cannot read it, takes the form
// that takes ACCESS EXCLUSIVE, so a value it cannot read never admits a statement.
func (d defElems) boolean(name string) (value, read bool) {
	for _, option := range d {
		if option.DefElem.Defname != name {
			continue
		}
		arg := option.DefElem.Arg
		switch {
		case arg == nil:
			value = true
		case arg.Integer != nil && (arg.Integer.Ival == 0 || arg.Integer.Ival == 1):
			value = arg.Integer.Ival == 1
		case arg.String != nil && (strings.EqualFold(arg.String.Sval, "true") || strings.EqualFold(arg.String.Sval, "on")):
			value = true
		case arg.String != nil && (strings.EqualFold(arg.String.Sval, "false") || strings.EqualFold(arg.String.Sval, "off")):
			value = false
		default:
			return false, false
		}
	}
	return value, true
}

// shareUpdateExclusiveOptions are the storage parameters that alter table … set (…) and reset (…)
// change under SHARE UPDATE EXCLUSIVE: reloptions.c gives each parameter its lock, and
// AlterTableGetRelOptionsLockLevel takes the strongest of a statement's, by the parameter's name
// alone, so a toast. one counts as the table's. On PostgreSQL 18.7 a set of each took no ACCESS
// EXCLUSIVE, where user_catalog_table, a view's security_barrier, security_invoker and
// check_option, BRIN's pages_per_range and autosummarize, GIN's fastupdate and
// gin_pending_list_limit and GiST's buffering each took it. A parameter this list does not name
// is read as ACCESS EXCLUSIVE.
var shareUpdateExclusiveOptions = []string{
	"fillfactor", "autovacuum_enabled", "autovacuum_vacuum_threshold", "autovacuum_vacuum_max_threshold",
	"autovacuum_vacuum_insert_threshold", "autovacuum_analyze_threshold", "autovacuum_vacuum_cost_limit",
	"autovacuum_freeze_min_age", "autovacuum_multixact_freeze_min_age", "autovacuum_freeze_max_age",
	"autovacuum_multixact_freeze_max_age", "autovacuum_freeze_table_age", "autovacuum_multixact_freeze_table_age",
	"log_autovacuum_min_duration", "toast_tuple_target", "parallel_workers", "autovacuum_vacuum_cost_delay",
	"autovacuum_vacuum_scale_factor", "autovacuum_vacuum_insert_scale_factor", "autovacuum_analyze_scale_factor",
	"vacuum_index_cleanup", "vacuum_truncate", "deduplicate_items",
}

// lighter says whether the subcommand takes a lock lighter than ACCESS EXCLUSIVE on the relation
// the statement alters, as PostgreSQL 18's AlterTableGetLockLevel gives it: SHARE UPDATE
// EXCLUSIVE for set statistics, a column's set and reset (…), validate constraint, cluster on, set
// without cluster, attach partition, detach partition concurrently and its finalize, and a set or
// reset of storage parameters shareUpdateExclusiveOptions names; SHARE ROW EXCLUSIVE for enable
// and disable trigger, and for add constraint … foreign key, on both tables. Every other
// subcommand takes ACCESS EXCLUSIVE, the forms Postgres makes for itself as it runs another
// (AT_AddColumnToView, AT_ReAddConstraint and the like) and a subcommand a later grammar adds
// among them.
func (cmd alterTableCmd) lighter() bool {
	switch cmd.Subtype {
	case "AT_SetStatistics", "AT_SetOptions", "AT_ResetOptions", "AT_ValidateConstraint", "AT_ClusterOn", "AT_DropCluster",
		"AT_AttachPartition", "AT_DetachPartitionFinalize",
		"AT_EnableTrig", "AT_EnableAlwaysTrig", "AT_EnableReplicaTrig", "AT_EnableTrigAll", "AT_EnableTrigUser",
		"AT_DisableTrig", "AT_DisableTrigAll", "AT_DisableTrigUser":
		return true
	case "AT_AddConstraint":
		return cmd.constraintType() == "CONSTR_FOREIGN"
	case "AT_DetachPartition":
		var partition struct {
			Concurrent bool `json:"concurrent"`
		}
		return json.Unmarshal(cmd.Def["PartitionCmd"], &partition) == nil && partition.Concurrent
	case "AT_SetRelOptions", "AT_ResetRelOptions":
		var options struct {
			Items defElems `json:"items"`
		}
		if json.Unmarshal(cmd.Def["List"], &options) != nil || len(options.Items) == 0 {
			return false
		}
		for _, option := range options.Items {
			if !slices.Contains(shareUpdateExclusiveOptions, option.DefElem.Defname) {
				return false
			}
		}
		return true
	}
	return false
}

// alterTableWords are the words a refusal names a subcommand by; one this map does not hold is
// named by the parser's name for it.
var alterTableWords = map[string]string{
	"AT_AddColumn":                 "add column",
	"AT_ColumnDefault":             "alter column … set default",
	"AT_DropNotNull":               "alter column … drop not null",
	"AT_SetNotNull":                "alter column … set not null",
	"AT_SetExpression":             "alter column … set expression",
	"AT_DropExpression":            "alter column … drop expression",
	"AT_SetStorage":                "alter column … set storage",
	"AT_SetCompression":            "alter column … set compression",
	"AT_AlterColumnType":           "alter column … type",
	"AT_AlterColumnGenericOptions": "alter column … options",
	"AT_AddIdentity":               "alter column … add generated as identity",
	"AT_SetIdentity":               "alter column … set generated",
	"AT_DropIdentity":              "alter column … drop identity",
	"AT_DropColumn":                "drop column",
	"AT_AddConstraint":             "add constraint",
	"AT_AddIndexConstraint":        "add constraint … using index",
	"AT_AlterConstraint":           "alter constraint",
	"AT_DropConstraint":            "drop constraint",
	"AT_ChangeOwner":               "owner to",
	"AT_SetLogged":                 "set logged",
	"AT_SetUnLogged":               "set unlogged",
	"AT_SetAccessMethod":           "set access method",
	"AT_SetTableSpace":             "set tablespace",
	"AT_SetRelOptions":             "set (…)",
	"AT_ResetRelOptions":           "reset (…)",
	"AT_EnableRule":                "enable rule",
	"AT_EnableAlwaysRule":          "enable always rule",
	"AT_EnableReplicaRule":         "enable replica rule",
	"AT_DisableRule":               "disable rule",
	"AT_AddInherit":                "inherit",
	"AT_DropInherit":               "no inherit",
	"AT_AddOf":                     "of",
	"AT_DropOf":                    "not of",
	"AT_ReplicaIdentity":           "replica identity",
	"AT_EnableRowSecurity":         "enable row level security",
	"AT_DisableRowSecurity":        "disable row level security",
	"AT_ForceRowSecurity":          "force row level security",
	"AT_NoForceRowSecurity":        "no force row level security",
	"AT_GenericOptions":            "options (…)",
	"AT_AttachPartition":           "attach partition",
	"AT_DetachPartition":           "detach partition",
}

// constraintWords are the words a refusal adds to add constraint for the kind of constraint added.
var constraintWords = map[string]string{
	"CONSTR_CHECK":     "check",
	"CONSTR_PRIMARY":   "primary key",
	"CONSTR_UNIQUE":    "unique",
	"CONSTR_EXCLUSION": "exclude",
	"CONSTR_NOTNULL":   "not null",
}

// words names the subcommand for a refusal.
func (cmd alterTableCmd) words() string {
	words, ok := alterTableWords[cmd.Subtype]
	if !ok {
		return cmd.Subtype
	}
	switch cmd.Subtype {
	case "AT_ColumnDefault":
		if cmd.Def == nil {
			return "alter column … drop default"
		}
	case "AT_AddConstraint":
		if kind := constraintWords[cmd.constraintType()]; kind != "" {
			return words + " … " + kind
		}
	}
	return words
}

// alterTable answers the locks of an alter table, alter index, alter view, alter materialized view
// or alter foreign table (exclusiveReader says which).
func (r *exclusiveReader) alterTable(body json.RawMessage) ([]exclusiveLock, []string, error) {
	var alter struct {
		Relation relationRef `json:"relation"`
		Objtype  string      `json:"objtype"`
		Cmds     []struct {
			Command alterTableCmd `json:"AlterTableCmd"`
		} `json:"cmds"`
	}
	if json.Unmarshal(body, &alter) != nil {
		return nil, []string{"an alter table that the census cannot read"}, nil
	}
	prefix, relation := alterPrefixes[alter.Objtype]
	if !relation {
		return nil, nil, nil
	}
	table := alter.Relation.rangeVar
	var locks []exclusiveLock
	var unread []string
	var words []string
	addsColumns := true
	for _, item := range alter.Cmds {
		cmd := item.Command
		cmdWords := cmd.words()
		kind := prefix + " … " + cmdWords
		if !cmd.lighter() {
			words = append(words, cmdWords)
			addsColumns = addsColumns && cmd.Subtype == "AT_AddColumn"
		}
		cascade := cmd.Behavior == "DROP_CASCADE"
		if cascade {
			unread = append(unread, "an alter table … drop with cascade, whose reach the census does not read,")
		}
		var targets []exclusiveTarget
		var err error
		switch cmd.Subtype {
		case "AT_AddColumn", "AT_SetExpression":
			var u []string
			u, err = r.checkDefCalls(cmd.Def)
			if err != nil {
				return nil, nil, err
			}
			unread = append(unread, u...)
		case "AT_AddConstraint":
			var u []string
			u, err = r.checkAddConstraint(table, cmd.Def)
			if err != nil {
				return nil, nil, err
			}
			unread = append(unread, u...)
		case "AT_ValidateConstraint":
			var u []string
			u, err = r.checkValidateConstraint(table, cmd.Name)
			if err != nil {
				return nil, nil, err
			}
			unread = append(unread, u...)
		case "AT_EnableTrig", "AT_EnableAlwaysTrig", "AT_EnableReplicaTrig", "AT_EnableTrigAll", "AT_EnableTrigUser":
			err = r.recordEnabledTrigger(table, alter.Relation.Inh, cmd.Subtype, cmd.Name)
		case "AT_AddInherit":
			var parent rangeVar
			if json.Unmarshal(cmd.Def["RangeVar"], &parent) == nil {
				if err = r.markPendingInh(table); err != nil {
					return nil, nil, err
				}
				if err = r.markPendingInh(parent); err != nil {
					return nil, nil, err
				}
			}
		case "AT_AttachPartition", "AT_DetachPartition":
			var partition struct {
				Name       relationRef `json:"name"`
				Concurrent bool        `json:"concurrent"`
			}
			if json.Unmarshal(cmd.Def["PartitionCmd"], &partition) != nil {
				return nil, []string{"an alter table … partition that the census cannot read"}, nil
			}
			if partition.Concurrent {
				kind += " concurrently"
			}
			attach := cmd.Subtype == "AT_AttachPartition"
			if attach {
				if err = r.markPendingInh(table); err != nil {
					return nil, nil, err
				}
				if err = r.markPendingInh(partition.Name.rangeVar); err != nil {
					return nil, nil, err
				}
			}
			how := "detached"
			if attach {
				how = "attached"
			}
			if targets, err = r.named(partition.Name.rangeVar, attach); err != nil {
				return nil, nil, err
			}
			for i := range targets {
				if targets[i].how == "" {
					targets[i].how, targets[i].from = how, table.sanitized()
				}
			}
			if alter.Objtype == "OBJECT_TABLE" && !partition.Concurrent {
				defaults, err := r.targets(defaultPartitionQuery, table.sanitized())
				if err != nil {
					return nil, nil, err
				}
				targets = append(targets, defaults...)
			}
		case "AT_DropConstraint":
			targets, err = r.targets(keyPartnersQuery, table.sanitized(), cmd.Name, "", cascade)
		case "AT_DropColumn":
			targets, err = r.targets(keyPartnersQuery, table.sanitized(), "", cmd.Name, cascade)
		case "AT_AlterColumnType":
			var u []string
			u, err = r.checkDefCalls(cmd.Def)
			if err != nil {
				return nil, nil, err
			}
			unread = append(unread, u...)
			targets, err = r.targets(keyPartnersQuery, table.sanitized(), "", cmd.Name, true)
		}
		if err != nil {
			return nil, nil, err
		}
		locks = append(locks, locksOf(targets, kind, otherForm)...)
	}
	if len(words) == 0 {
		return locks, unread, nil
	}
	way := otherForm
	switch {
	case alter.Objtype == "OBJECT_TABLE" && addsColumns:
		way = ownTable
	case alter.Objtype == "OBJECT_VIEW":
		way = renamedView
	}
	targets, err := r.named(table, alter.Relation.Inh)
	if err != nil {
		return nil, nil, err
	}
	return append(locksOf(targets, prefix+" … "+strings.Join(words, ", "), way), locks...), unread, nil
}

// createTable answers the locks of a create table: a partition's, on the partitioned table and its
// default partition; none of any other, which locks the tables its foreign keys reference SHARE ROW
// EXCLUSIVE, the tables it inherits from SHARE UPDATE EXCLUSIVE and the tables it is like ACCESS
// SHARE.
func (r *exclusiveReader) createTable(body json.RawMessage) ([]exclusiveLock, string, error) {
	var create struct {
		Relation     rangeVar          `json:"relation"`
		InhRelations []json.RawMessage `json:"inhRelations"`
		Partbound    json.RawMessage   `json:"partbound"`
		Partspec     json.RawMessage   `json:"partspec"`
		IfNotExists  bool              `json:"if_not_exists"`
	}
	if json.Unmarshal(body, &create) != nil {
		return nil, "a create table that the census cannot read", nil
	}
	if !create.IfNotExists {
		defer func() { r.created = append(r.created, create.Relation) }()
	}
	if create.Partspec != nil || create.Partbound != nil || len(create.InhRelations) > 0 {
		if err := r.markPendingInh(create.Relation); err != nil {
			return nil, "", err
		}
		for _, raw := range create.InhRelations {
			if parent, ok := relationOf(raw); ok {
				if err := r.markPendingInh(parent.rangeVar); err != nil {
					return nil, "", err
				}
			}
		}
	}
	if create.Partbound == nil || len(create.InhRelations) != 1 {
		return nil, "", nil
	}
	parent, ok := relationOf(create.InhRelations[0])
	if !ok {
		return nil, "a create table … partition of that the census cannot read", nil
	}
	const kind = "create table … partition of"
	locks, err := r.lock(parent.rangeVar, kind, otherForm)
	if err != nil {
		return nil, "", err
	}
	defaults, err := r.targets(defaultPartitionQuery, parent.sanitized())
	return append(locks, locksOf(defaults, kind, otherForm)...), "", err
}

// renameWords are the words a refusal names a rename by, by its rename type; a rename of a type
// this map does not hold locks no relation ACCESS EXCLUSIVE.
var renameWords = map[string]string{
	"OBJECT_TABLE":         "alter table … rename to",
	"OBJECT_VIEW":          "alter view … rename to",
	"OBJECT_MATVIEW":       "alter materialized view … rename to",
	"OBJECT_FOREIGN_TABLE": "alter foreign table … rename to",
	"OBJECT_INDEX":         "alter index … rename to",
	"OBJECT_COLUMN":        "rename column",
	"OBJECT_TABCONSTRAINT": "rename constraint",
	"OBJECT_TRIGGER":       "alter trigger … rename to",
	"OBJECT_RULE":          "alter rule … rename to",
	"OBJECT_POLICY":        "alter policy … rename to",
}

// rename answers the locks of a rename (exclusiveReader says which). A rename of a column, a
// constraint or a trigger is made on the partitions and child tables too. Postgres renames an
// index under SHARE UPDATE EXCLUSIVE whether alter index or alter table names it, unless alter
// index names a relation that is no index, which it renames under ACCESS EXCLUSIVE; alter table
// renames an index under ACCESS EXCLUSIVE.
func (r *exclusiveReader) rename(body json.RawMessage) ([]exclusiveLock, string, error) {
	var rename struct {
		renameStmt
		Relation relationRef `json:"relation"`
	}
	if json.Unmarshal(body, &rename) != nil {
		return nil, "a rename that the census cannot read", nil
	}
	kind, ok := renameWords[rename.RenameType]
	if !ok {
		return nil, "", nil
	}
	inh := false
	switch rename.RenameType {
	case "OBJECT_COLUMN", "OBJECT_TABCONSTRAINT", "OBJECT_TRIGGER":
		inh = rename.Relation.Inh
	}
	targets, err := r.named(rename.Relation.rangeVar, inh)
	if err != nil {
		return nil, "", err
	}
	if rename.RenameType == "OBJECT_INDEX" && slices.ContainsFunc(targets, func(t exclusiveTarget) bool { return t.how == "index" }) {
		return nil, "", nil
	}
	return locksOf(targets, kind, otherForm), "", nil
}

// dropWords are the words a refusal names a drop by, by its remove type; a drop of a type this map
// does not hold locks no relation ACCESS EXCLUSIVE.
var dropWords = map[string]string{
	"OBJECT_TABLE":         "drop table",
	"OBJECT_VIEW":          "drop view",
	"OBJECT_MATVIEW":       "drop materialized view",
	"OBJECT_FOREIGN_TABLE": "drop foreign table",
	"OBJECT_INDEX":         "drop index",
	"OBJECT_TRIGGER":       "drop trigger",
	"OBJECT_RULE":          "drop rule",
	"OBJECT_POLICY":        "drop policy",
}

// drop answers the locks of a drop (exclusiveReader says which). A drop with cascade can drop
// objects the statement does not name, and the census reads only the foreign keys it drops, so it
// is also a statement the census cannot read every lock of, and so is a drop of a table whose name
// needs quotes, whose foreign keys the census does not follow (plainName). A drop trigger, drop
// rule or drop policy if exists of one that is not on its table takes no lock of the table, as
// PostgreSQL 18.7 showed, so the census reads none where the catalog holds no such object and no
// earlier pending statement creates one (onTable): the idempotent drop before a create trigger is
// that form.
func (r *exclusiveReader) drop(body json.RawMessage, keys []foreignKey) ([]exclusiveLock, []string, error) {
	var drop struct {
		dropStmt
		Objects    []json.RawMessage `json:"objects"`
		MissingOK  bool              `json:"missing_ok"`
		Concurrent bool              `json:"concurrent"`
	}
	if json.Unmarshal(body, &drop) != nil {
		return nil, []string{"a drop that the census cannot read"}, nil
	}
	cascade := drop.Behavior == "DROP_CASCADE"
	var unread []string
	if cascade {
		unread = append(unread, "a drop with cascade, whose reach the census does not read,")
	}
	kind, ok := dropWords[drop.RemoveType]
	if !ok || drop.Concurrent {
		return nil, unread, nil
	}
	onTable := drop.RemoveType == "OBJECT_TRIGGER" || drop.RemoveType == "OBJECT_RULE" || drop.RemoveType == "OBJECT_POLICY"
	var locks []exclusiveLock
	for _, object := range drop.Objects {
		name, ok := nameListOf(object)
		var objectName string
		if onTable {
			// The object is the table's name and then the trigger's, the rule's or the policy's.
			ok = ok && len(name) > 1
			if ok {
				objectName = name[len(name)-1].String.Sval
				name = name[:len(name)-1]
			}
		}
		v, named := name.rangeVar()
		if !ok || !named {
			return nil, []string{"a drop that the census cannot read"}, nil
		}
		if onTable && drop.MissingOK && !slices.Contains(r.onTable, tableObject(drop.RemoveType, v, objectName)) {
			on, err := r.holds(onTableQuery, v.sanitized(), objectName, drop.RemoveType)
			if err != nil {
				return nil, nil, err
			}
			if !on {
				continue
			}
		}
		targets, err := r.named(v, true)
		if err != nil {
			return nil, nil, err
		}
		locks = append(locks, locksOf(targets, kind, otherForm)...)
		if drop.RemoveType != "OBJECT_TABLE" && drop.RemoveType != "OBJECT_FOREIGN_TABLE" {
			continue
		}
		plain, err := r.plainName(v)
		if err != nil {
			return nil, nil, err
		}
		if !plain {
			unread = append(unread, "a drop of a table whose name needs quotes, whose foreign keys the census does not follow,")
			continue
		}
		from := v.keyName()
		for _, key := range keys {
			partner := ""
			switch {
			case key.from == from && key.to != from:
				partner = key.to
			case cascade && key.to == from && key.from != from:
				partner = key.from
			default:
				continue
			}
			targets, err := r.targets(targetQuery, partner, false)
			if err != nil {
				return nil, nil, err
			}
			for i := range targets {
				targets[i].how, targets[i].from = "key", v.sanitized()
			}
			locks = append(locks, locksOf(targets, kind, otherForm)...)
		}
	}
	return locks, unread, nil
}

// truncate answers the locks of a truncate (exclusiveReader says which). A truncate … cascade of
// a table whose name needs quotes is one the census cannot read every lock of, since it does not
// follow that table's foreign keys (plainName).
func (r *exclusiveReader) truncate(body json.RawMessage, keys []foreignKey) ([]exclusiveLock, []string, error) {
	var truncate struct {
		Relations []json.RawMessage `json:"relations"`
		Behavior  string            `json:"behavior"`
	}
	if json.Unmarshal(body, &truncate) != nil {
		return nil, []string{"a truncate that the census cannot read"}, nil
	}
	cascade := truncate.Behavior == "DROP_CASCADE"
	var locks []exclusiveLock
	var unread []string
	emptied := map[string]rowWrite{}
	for _, raw := range truncate.Relations {
		relation, ok := relationOf(raw)
		if !ok {
			return nil, []string{"a truncate that the census cannot read"}, nil
		}
		u, err := r.checkWrite(relation.rangeVar, triggerTruncate)
		if err != nil {
			return nil, nil, err
		}
		unread = append(unread, u...)
		targets, err := r.named(relation.rangeVar, relation.Inh)
		if err != nil {
			return nil, nil, err
		}
		locks = append(locks, locksOf(targets, "truncate", otherForm)...)
		if !cascade {
			continue
		}
		plain, err := r.plainName(relation.rangeVar)
		if err != nil {
			return nil, nil, err
		}
		if !plain {
			unread = append(unread, "a truncate … cascade of a table whose name needs quotes, whose foreign keys the census does not follow,")
			continue
		}
		emptied[relation.keyName()] = truncatesRows
	}
	if !cascade {
		return locks, unread, nil
	}
	reached := reachedByForeignKeys(emptied, keys)
	for _, name := range slices.Sorted(maps.Keys(reached)) {
		through := reached[name]
		rel := rangeVarOfRegclass(name)
		u, err := r.checkWrite(rel, triggerTruncate)
		if err != nil {
			return nil, nil, err
		}
		unread = append(unread, u...)
		targets, err := r.targets(targetQuery, rel.sanitized(), true)
		if err != nil {
			return nil, nil, err
		}
		for i := range targets {
			if targets[i].how == "" {
				targets[i].how, targets[i].from = "key", through
			}
		}
		locks = append(locks, locksOf(targets, "truncate … cascade", otherForm)...)
	}
	return locks, unread, nil
}

// plainName says whether each part of v's name, its schema where it names one, is one Postgres
// writes without quotes (quote_ident), as keyName writes it. foreignKeys gives a key's tables as
// regclass::text, which quotes a name that needs it (upper case, a leading digit, a character
// other than a lower-case letter, a digit or _, or a keyword Postgres does not leave unreserved),
// so the census cannot match the keys of a table whose name is not plain to the name a statement
// gives it, and does not follow them. A name the read fails for reads as one that needs quotes.
func (r *exclusiveReader) plainName(v rangeVar) (bool, error) {
	return r.holds(plainNameQuery, v.Schemaname, v.Relname)
}

// plainNameQuery says whether $2, and $1 where it is not empty, are each the same as quote_ident
// writes them.
const plainNameQuery = `select quote_ident($2::text) = $2::text and ($1::text = '' or quote_ident($1::text) = $1::text)`

// accessExclusiveMode is a lock table's mode for ACCESS EXCLUSIVE, the parse tree's number for
// lockdefs.h's AccessExclusiveLock, which a lock table without a mode takes.
const accessExclusiveMode = 8

// lockTable answers the locks of a lock table (exclusiveReader says which).
func (r *exclusiveReader) lockTable(body json.RawMessage) ([]exclusiveLock, string, error) {
	var lock struct {
		Relations []json.RawMessage `json:"relations"`
		Mode      int               `json:"mode"`
	}
	if json.Unmarshal(body, &lock) != nil {
		return nil, "a lock table that the census cannot read", nil
	}
	if lock.Mode != accessExclusiveMode {
		return nil, "", nil
	}
	var locks []exclusiveLock
	for _, raw := range lock.Relations {
		relation, ok := relationOf(raw)
		if !ok {
			return nil, "a lock table that the census cannot read", nil
		}
		if slices.Contains(r.created, relation.rangeVar) {
			continue
		}
		targets, err := r.targets(lockTargetsQuery, relation.sanitized(), relation.Inh)
		if err != nil {
			return nil, "", err
		}
		locks = append(locks, locksOf(targets, "lock table … in access exclusive mode", otherForm)...)
	}
	return locks, "", nil
}

// onRelation answers the locks of a statement that takes ACCESS EXCLUSIVE on the one relation its
// field names, of kind.
func (r *exclusiveReader) onRelation(body json.RawMessage, field, kind string) ([]exclusiveLock, string, error) {
	var fields map[string]json.RawMessage
	var relation rangeVar
	if json.Unmarshal(body, &fields) != nil || fields[field] != nil && json.Unmarshal(fields[field], &relation) != nil {
		return nil, "a " + kind + " that the census cannot read", nil
	}
	if fields[field] == nil {
		return nil, "a " + kind + " of every relation it has run on before", nil
	}
	locks, err := r.lock(relation, kind, otherForm)
	return locks, "", err
}

// reindex answers the locks of a reindex (exclusiveReader says which). A reindex of a schema, the
// system or a database, which Postgres refuses inside a transaction, reindexes every table of it.
// A concurrently option whose value the census cannot read (defElems.boolean) is read as false.
func (r *exclusiveReader) reindex(body json.RawMessage) ([]exclusiveLock, string, error) {
	var reindex struct {
		Kind     string   `json:"kind"`
		Relation rangeVar `json:"relation"`
		Params   defElems `json:"params"`
	}
	if json.Unmarshal(body, &reindex) != nil {
		return nil, "a reindex that the census cannot read", nil
	}
	if concurrent, read := reindex.Params.boolean("concurrently"); read && concurrent {
		return nil, "", nil
	}
	if reindex.Kind != "REINDEX_OBJECT_TABLE" && reindex.Kind != "REINDEX_OBJECT_INDEX" {
		return nil, "a reindex of a schema, the system or a database", nil
	}
	targets, err := r.named(reindex.Relation, false)
	if err != nil {
		return nil, "", err
	}
	if reindex.Kind == "REINDEX_OBJECT_TABLE" {
		for i := range targets {
			targets[i].how = "indexes"
		}
	}
	return locksOf(targets, "reindex", otherForm), "", nil
}

// vacuum answers the locks of a vacuum: full takes ACCESS EXCLUSIVE on each relation it names, and
// on every table without one, which Postgres refuses inside a transaction; any other vacuum, and
// an analyze, takes SHARE UPDATE EXCLUSIVE. A full option whose value the census cannot read
// (defElems.boolean) is read as true.
func (r *exclusiveReader) vacuum(body json.RawMessage) ([]exclusiveLock, string, error) {
	var vacuum struct {
		Options defElems `json:"options"`
		Rels    []struct {
			VacuumRelation struct {
				Relation relationRef `json:"relation"`
			} `json:"VacuumRelation"`
		} `json:"rels"`
		IsVacuum bool `json:"is_vacuumcmd"`
	}
	if json.Unmarshal(body, &vacuum) != nil {
		return nil, "a vacuum that the census cannot read", nil
	}
	if full, read := vacuum.Options.boolean("full"); !vacuum.IsVacuum || read && !full {
		return nil, "", nil
	}
	if len(vacuum.Rels) == 0 {
		return nil, "a vacuum full of every table", nil
	}
	var locks []exclusiveLock
	for _, rel := range vacuum.Rels {
		targets, err := r.named(rel.VacuumRelation.Relation.rangeVar, rel.VacuumRelation.Relation.Inh)
		if err != nil {
			return nil, "", err
		}
		locks = append(locks, locksOf(targets, "vacuum full", otherForm)...)
	}
	return locks, "", nil
}

// lock answers a lock of kind on the relation v names.
func (r *exclusiveReader) lock(v rangeVar, kind string, way lockWay) ([]exclusiveLock, error) {
	targets, err := r.named(v, false)
	return locksOf(targets, kind, way), err
}

// named reads the existing relations a lock on the relation v names falls on (targetQuery): none
// where an earlier statement created v, and the table of an earlier statement's index where it
// created an index of v's name.
func (r *exclusiveReader) named(v rangeVar, inh bool) ([]exclusiveTarget, error) {
	if slices.Contains(r.created, v) {
		return nil, nil
	}
	if table, ok := r.indexes[v.Relname]; ok {
		targets, err := r.named(table, inh)
		for i := range targets {
			if targets[i].how == "" {
				targets[i].how, targets[i].from = "index", v.sanitized()
			}
		}
		return targets, err
	}
	return r.targets(targetQuery, v.sanitized(), inh)
}

// locksOf answers a lock of kind on each target.
func locksOf(targets []exclusiveTarget, kind string, way lockWay) []exclusiveLock {
	locks := make([]exclusiveLock, 0, len(targets))
	for _, target := range targets {
		locks = append(locks, exclusiveLock{oid: target.oid, relation: target.relation, kind: kind, via: target.via(), way: way})
	}
	return locks
}

// targets runs one of the reader's catalog reads of relations (catalogRead) and answers its rows.
func (r *exclusiveReader) targets(query string, args ...any) ([]exclusiveTarget, error) {
	var found []exclusiveTarget
	_, err := r.catalogRead(func(tx pgx.Tx) error {
		rows, err := tx.Query(r.ctx, query, args...)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (exclusiveTarget, error) {
			var target exclusiveTarget
			err := row.Scan(&target.oid, &target.relation, &target.how, &target.from)
			return target, err
		})
		return err
	})
	return found, err
}

// holds runs one of the reader's catalog reads of a yes or no (catalogRead), which a read Postgres
// raises an error for answers no.
func (r *exclusiveReader) holds(query string, args ...any) (bool, error) {
	var yes bool
	found, err := r.catalogRead(func(tx pgx.Tx) error { return tx.QueryRow(r.ctx, query, args...).Scan(&yes) })
	return found && yes, err
}

// catalogRead runs read in a savepoint of the census's transaction (savepointRead). An error
// Postgres raises for it (to_regclass of a name of four parts) reads as nothing found, and the
// savepoint keeps the transaction usable; any other error is returned.
func (r *exclusiveReader) catalogRead(read func(pgx.Tx) error) (bool, error) {
	return savepointRead(r.ctx, r.tx, read)
}

// The reader's catalog reads. Each but onTableQuery answers, for each existing table, partitioned
// table, view, materialized view or foreign table a lock falls on, its oid, its name as regclass
// prints it, how the lock reaches it (exclusiveTarget.via) and from which relation.
const (
	// onTableQuery says whether the trigger, the rule or the policy (by $3, the parse tree's object
	// type) named $2 is on the relation named $1.
	onTableQuery = `select case $3::text
			when 'OBJECT_TRIGGER' then exists (select from pg_trigger where tgrelid = to_regclass($1) and tgname = $2)
			when 'OBJECT_RULE' then exists (select from pg_rewrite where ev_class = to_regclass($1) and rulename = $2)
			else exists (select from pg_policy where polrelid = to_regclass($1) and polname = $2)
		end`
	// targetQuery reads the relations a lock on the relation named $1 falls on: the relation; the
	// table of an index or of a TOAST table, whose reads wait behind that lock (exclusiveReader);
	// and where $2, the relation's partitions and child tables, to any depth.
	targetQuery = `with recursive named(oid) as (
			select to_regclass($1)::oid
		), target(oid, how, via) as (
			select coalesce(x.indrelid, o.oid, n.oid),
				case when x.indrelid is not null then 'index' when o.oid is not null then 'toast' else '' end,
				n.oid
			from named n left join pg_index x on x.indexrelid = n.oid left join pg_class o on o.reltoastrelid = n.oid
			where n.oid is not null
			union
			select i.inhrelid, 'child'::text, t.oid from target t join pg_inherits i on i.inhparent = t.oid where $2
		)
		select t.oid, t.oid::regclass::text, t.how, t.via::regclass::text
		from target t join pg_class c on c.oid = t.oid
		where c.relkind in ('r', 'p', 'v', 'm', 'f')`
	// keyPartnersQuery reads the other table of each foreign key that dropping or retyping
	// something of the table named $1 drops: the key named $2, and each key over its column named
	// $3; and where $4, the keys of other tables that reference that column or the index of the
	// constraint named $2, which Postgres drops with cascade and rebuilds when it retypes the
	// column. Postgres drops the key's triggers on its other table, under ACCESS EXCLUSIVE.
	keyPartnersQuery = `select distinct p.oid, p.oid::regclass::text, 'key'::text, t.oid::regclass::text
		from (select to_regclass($1)::oid) t(oid)
		join pg_constraint k on k.contype = 'f' and k.conrelid <> k.confrelid
		join pg_class p on p.oid = case when k.conrelid = t.oid then k.confrelid else k.conrelid end
		where p.relkind in ('r', 'p', 'v', 'm', 'f') and (
			k.conrelid = t.oid and (k.conname = $2
				or exists (select from pg_attribute a where a.attrelid = t.oid and a.attname = $3 and a.attnum = any(k.conkey)))
			or $4 and k.confrelid = t.oid and (
				exists (select from pg_attribute a where a.attrelid = t.oid and a.attname = $3 and a.attnum = any(k.confkey))
				or k.conindid in (select c.conindid from pg_constraint c where c.conrelid = t.oid and c.conname = $2)))`
	// defaultPartitionQuery reads the default partition of the partitioned table named $1, which a
	// partition attached, detached or created beside it locks, since its partition constraint
	// changes.
	defaultPartitionQuery = `select d.oid, d.oid::regclass::text, 'default'::text, p.partrelid::regclass::text
		from pg_partitioned_table p join pg_class d on d.oid = p.partdefid
		where p.partrelid = to_regclass($1)`
	// lockTargetsQuery reads the relations a lock table of the relation named $1 locks: the
	// relation; where $2, its partitions and child tables; and every relation a view among them
	// reads, as its rule's query tree (ev_action) holds each as ":relid <oid>" (catalogRelationQuery
	// reads them the same way), to any depth. An oid that names no relation (a range table entry of
	// a subquery holds :relid 0) reads as none.
	lockTargetsQuery = `with recursive locked(oid, how, via) as (
			select to_regclass($1)::oid, ''::text, to_regclass($1)::oid
			union
			select r.oid, r.how, l.oid from locked l cross join lateral (
				select i.inhrelid, 'child'::text from pg_inherits i where i.inhparent = l.oid and $2
				union all
				select m[1]::oid, 'view'::text from pg_rewrite w
					cross join lateral regexp_matches(w.ev_action::text, ':relid ([0-9]+)', 'g') m
				where w.ev_class = l.oid and w.rulename = '_RETURN'
			) r(oid, how)
		)
		select distinct on (l.oid) l.oid, l.oid::regclass::text, l.how, l.via::regclass::text
		from locked l join pg_class c on c.oid = l.oid
		where c.relkind in ('r', 'p', 'v', 'm', 'f')
		order by l.oid, l.how = '' desc`
	// qualifiedCatalogFunctionQuery reports whether pg_catalog holds a function named $1.
	qualifiedCatalogFunctionQuery = `select exists (
		select 1 from pg_proc p
		where p.pronamespace = 'pg_catalog'::regnamespace and p.proname = $1
	)`
	// qualifiedCatalogFunctionInDBQuery reports whether $1 is the current database and pg_catalog
	// holds a function named $2.
	qualifiedCatalogFunctionInDBQuery = `select current_database() = $1 and exists (
		select 1 from pg_proc p
		where p.pronamespace = 'pg_catalog'::regnamespace and p.proname = $2
	)`
	// unqualifiedCatalogFunctionQuery reports whether an unqualified call of $1 resolves only to
	// pg_catalog functions under the current search_path: pg_catalog is searched and holds $1, and
	// no other schema on current_schemas(true) holds a routine named $1.
	unqualifiedCatalogFunctionQuery = `select 'pg_catalog' = any(current_schemas(true))
		and exists (
			select 1 from pg_proc p
			where p.pronamespace = 'pg_catalog'::regnamespace and p.proname = $1
		)
		and not exists (
			select 1 from pg_proc p
			join pg_namespace n on n.oid = p.pronamespace
			where p.proname = $1
				and n.nspname <> 'pg_catalog'
				and n.nspname = any(current_schemas(true))
		)`
	// triggersOfFunctionQuery lists every existing enabled non-internal trigger whose function is
	// named $1 in schema $2 (or in any schema of current_schemas(true) when $2 is empty, or in any
	// schema when $3 is true).
	triggersOfFunctionQuery = `select distinct tg.tgrelid, tg.tgrelid::regclass::text, tg.tgtype::int
		from pg_trigger tg
		join pg_proc p on p.oid = tg.tgfoid
		join pg_namespace n on n.oid = p.pronamespace
		where not tg.tgisinternal
			and tg.tgenabled <> 'D'
			and p.proname = $1
			and (
				$3
				or ($2 <> '' and n.nspname = $2)
				or ($2 = '' and n.nspname = any(current_schemas(true)))
			)`
	// triggersOnTableQuery lists every existing non-internal trigger on the relation named $1 (and
	// its partitions and child tables when $2 is true), filtered to trigger name $3 when non-empty.
	triggersOnTableQuery = `with recursive rels(oid) as (
 			select to_regclass($1)::oid
 			union
 			select i.inhrelid from rels r join pg_inherits i on i.inhparent = r.oid where $2
 		)
 		select distinct tg.tgrelid, tg.tgrelid::regclass::text, tg.tgtype::int
 		from pg_trigger tg
 		join rels r on r.oid = tg.tgrelid
 		where not tg.tgisinternal
 			and ($3 = '' or tg.tgname = $3)`
	// relationFamilyQuery returns the OID of the relation named $1 together with all of its
	// inheritance ancestors and descendants, so a trigger on a partitioned table or on a partition
	// matches writes to either.
	relationFamilyQuery = `with recursive base(oid) as (
			select to_regclass($1)::oid
		), down(oid) as (
			select oid from base where oid is not null
			union
			select i.inhrelid from down d join pg_inherits i on i.inhparent = d.oid
		), up(oid) as (
			select oid from base where oid is not null
			union
			select i.inhparent from up u join pg_inherits i on i.inhrelid = u.oid
		)
		select oid from down union select oid from up`
	// checkConstraintExprQuery reads the SQL expression of the check constraint named $2 on the
	// relation named $1.
	checkConstraintExprQuery = `select pg_get_expr(k.conbin, k.conrelid)
		from pg_constraint k
		where k.conrelid = to_regclass($1) and k.conname = $2 and k.contype = 'c'`
)

// relationOf reads a RangeVar node, {"RangeVar":{…}}, as a field that can hold any node gives it.
func relationOf(raw json.RawMessage) (relationRef, bool) {
	kind, body, ok := nodeOf(raw)
	var relation relationRef
	return relation, ok && kind == "RangeVar" && json.Unmarshal(body, &relation) == nil
}

// nameListOf reads a List node of String nodes, as a drop names each object.
func nameListOf(raw json.RawMessage) (nameList, bool) {
	kind, body, ok := nodeOf(raw)
	var list struct {
		Items nameList `json:"items"`
	}
	return list.Items, ok && kind == "List" && json.Unmarshal(body, &list) == nil
}

// rangeVar reads a name of one to three parts as the rangeVar a RangeVar node gives it.
func (n nameList) rangeVar() (rangeVar, bool) {
	switch len(n) {
	case 1:
		return rangeVar{Relname: n[0].String.Sval}, true
	case 2:
		return rangeVar{Schemaname: n[0].String.Sval, Relname: n[1].String.Sval}, true
	case 3:
		return rangeVar{Catalogname: n[0].String.Sval, Schemaname: n[1].String.Sval, Relname: n[2].String.Sval}, true
	}
	return rangeVar{}, false
}

// keyName is the relation's name as foreignKeys and addedForeignKeys give a key's tables: lower
// case, without a public. qualifier.
func (v rangeVar) keyName() string {
	name := v.Relname
	if v.Schemaname != "" && v.Schemaname != "public" {
		name = v.Schemaname + "." + name
	}
	return strings.ToLower(name)
}

// rangeVarOfRegclass parses a PostgreSQL regclass::text value (schema.rel or rel, with any part
// double-quoted and internal quotes doubled) into a rangeVar whose parts preserve identifier case.
func rangeVarOfRegclass(s string) rangeVar {
	var parts []string
	var part strings.Builder
	inQuotes := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuotes {
			if c == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					part.WriteByte('"')
					i++
				} else {
					inQuotes = false
				}
			} else {
				part.WriteByte(c)
			}
			continue
		}
		switch c {
		case '"':
			inQuotes = true
		case '.':
			parts = append(parts, part.String())
			part.Reset()
		default:
			part.WriteByte(c)
		}
	}
	parts = append(parts, part.String())
	switch len(parts) {
	case 1:
		return rangeVar{Relname: parts[0]}
	case 2:
		return rangeVar{Schemaname: parts[0], Relname: parts[1]}
	case 3:
		return rangeVar{Catalogname: parts[0], Schemaname: parts[1], Relname: parts[2]}
	}
	return rangeVar{Relname: s}
}

// heldRelations reads the oid of each relation of the list that the database holds, as the
// census's transaction resolves its name; a relation the database does not hold is left out. Where
// two entries resolve to one relation, the last entry wins.
func heldRelations(ctx context.Context, tx pgx.Tx, relations []HeldRelation) (map[uint32]HeldRelation, error) {
	if len(relations) == 0 {
		return nil, nil
	}
	names := make([]string, len(relations))
	for i, relation := range relations {
		names[i] = relation.Name
	}
	rows, err := tx.Query(ctx, `
		select c.oid, t.ord
		from unnest($1::text[]) with ordinality as t(name, ord)
			join pg_class c on c.oid = to_regclass(t.name)
		order by t.ord`, names)
	if err != nil {
		return nil, fmt.Errorf("census: look for held relations: %w", err)
	}
	held := make(map[uint32]HeldRelation, len(relations))
	var oid uint32
	var ord int
	_, err = pgx.ForEachRow(rows, []any{&oid, &ord}, func() error {
		held[oid] = relations[ord-1]
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("census: look for held relations: %w", err)
	}
	return held, nil
}

// refuse refuses entry's migration for each held relation it takes ACCESS EXCLUSIVE on, once a
// relation, naming every kind of statement that takes it there. held is never empty: Census reads a
// migration here only where the database holds a relation of the list. Where the census cannot
// read every such lock of the migration (exclusiveReading.unread), it refuses the migration once
// more, naming what it cannot read and every held relation the database holds: a statement it
// cannot read can take ACCESS EXCLUSIVE on any relation, so the census cannot tell which of them
// the migration locks, and it fails closed.
func (r *exclusiveReader) refuse(entry *MigrationCensus, reading exclusiveReading, held map[uint32]HeldRelation) {
	type refusal struct {
		held     HeldRelation
		relation string
		takes    []string
		ways     []lockWay
	}
	var refusals []*refusal
	byOID := map[uint32]*refusal{}
	for _, lock := range reading.locks {
		relation, ok := held[lock.oid]
		if !ok {
			continue
		}
		found := byOID[lock.oid]
		if found == nil {
			found = &refusal{held: relation, relation: lock.relation}
			byOID[lock.oid] = found
			refusals = append(refusals, found)
		}
		takes := lock.kind
		if lock.via != "" {
			takes += " (" + lock.via + ")"
		}
		if !slices.Contains(found.takes, takes) {
			found.takes = append(found.takes, takes)
		}
		if !slices.Contains(found.ways, lock.way) {
			found.ways = append(found.ways, lock.way)
		}
	}
	for _, found := range refusals {
		way := otherForm
		if len(found.ways) == 1 {
			way = found.ways[0]
		}
		what := fmt.Sprintf("%s takes ACCESS EXCLUSIVE on %s, which the release that serves reads with so few gaps that every attempt of the runner's retry budget meets a holder with a chance of 1 %% or more", strings.Join(found.takes, " and "), found.relation)
		entry.Refusals = append(entry.Refusals, heldRefusal(what, found.relation, wayWords(way, found.relation), found.held, r.section))
	}
	if len(reading.unread) == 0 {
		return
	}
	names := make([]string, 0, len(held))
	for _, relation := range held {
		names = append(names, relation.Name)
	}
	slices.Sort(names)
	unread := fmt.Sprintf("the census cannot read which relations %s takes ACCESS EXCLUSIVE on, which can be any relation; the database holds %s, which the release that serves reads with so few gaps that every attempt of the runner's retry budget meets a holder with a chance of 1 %% or more, and the census cannot tell which of them the migration locks; write the change as statements the census reads instead (inline, not in a function, trigger or do block), and in place of a drop with cascade, drop each object that depends on it by its own name and then drop it without cascade",
		strings.Join(reading.unread, " and "), strings.Join(names, ", "))
	if r.section != "" {
		unread += " (the measurements of each relation: " + r.section + ")"
	}
	entry.Refusals = append(entry.Refusals, unread)
}

// wayWords is the form a refusal names in place of a statement that takes ACCESS EXCLUSIVE on the
// held relation.
func wayWords(way lockWay, relation string) string {
	switch way {
	case ownTable:
		return fmt.Sprintf("put the new column in a table of its own instead, keyed by the key of %s, and join it where a read needs the column", relation)
	case renamedView:
		return "create the changed view under a new name instead, and move the reads to it"
	}
	return fmt.Sprintf("write the change in a form that takes no ACCESS EXCLUSIVE on %s instead", relation)
}

// heldRefusal is a refusal of a migration that takes ACCESS EXCLUSIVE on a held relation: what it
// takes, the measurement that put the relation on the list, the form to write in its place, and
// when the relation comes off the list, naming section in parentheses when set.
func heldRefusal(what, relation, way string, held HeldRelation, section string) string {
	refusal := fmt.Sprintf("%s (%s); %s; %s comes off the census's list of such relations only in the pull request that makes its reads short, with the measurement run again",
		what, held.Measurement, way, relation)
	if section != "" {
		refusal += " (" + section + ")"
	}
	return refusal
}
