package pgmigrate

import (
	"fmt"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// unjudgedRoutes says why the proof that no unreviewed trigger of the table of oid runs, which
// every statement of the migration that touches the table passed (touching, nonFiringInsert
// against guards), does not hold for the migration as a whole, in words that follow the refusal
// of the table's unreviewed triggers and a semicolon; "" where it finds no such reason.
//
// The proof judges the statements that write the table. The census reads no function's,
// trigger's, default's or rule's body, so a statement that runs such code can write the table
// unjudged: a select that calls a function, or a write of another table whose trigger, default
// or check writes this one. So unjudgedRoutes refuses the migration where:
//
//   - an earlier pending migration names a relation that a statement of the migration names, the
//     table among them, but in a write the proof reads whole, or makes or changes code a write of
//     the migration can run (earlierRoute): the census reads the catalog as it stands before any
//     pending migration applies, so such a statement can give a relation the migration writes
//     code the census never reads, or route a write of the table through a view;
//   - or another statement of the migration is none the proof reads whole (wholeStatement).
//
// An earlier pending migration's statement that names none of those relations and makes no code
// is not refused, though its select of a function the catalog already holds, or its write of a
// table below the size limit whose value calls one, runs code the census does not read, since the
// census reads no function body.
// Code the catalog holds before the pending migrations apply, a trigger, a rule, a default or a
// policy of another ordinary table a bounded write writes, and an operator that an unqualified =
// resolves to, a cast function and a type input function outside pg_catalog, which a bounded
// write's values and key can run, is not read either, as for every bounded-write admission.
// Census has already voided every migration that holds, or follows one that holds, a statement
// off the keep-on list or a text that does not parse, and every migration that sets any setting
// but lock_timeout and statement_timeout (writeReading.voided), so a CALL, a DO block, a rule, a
// policy, an ALTER DOMAIN, an event trigger and a PREPARE never reach this proof.
func (w *writeReading) unjudgedRoutes(table string, oid uint32, touching []int, guards *installedGuards) (string, error) {
	if len(w.earlier) > 0 {
		// The relations that a statement of the migration names, by name, sorted and each once, so
		// a refusal names the same one on every census.
		var named []string
		for _, s := range w.statements {
			for _, relation := range s.names.relations {
				named = append(named, relation.Relname)
			}
		}
		slices.Sort(named)
		named = slices.Compact(named)
		for _, earlier := range w.earlier {
			if why, err := w.earlierRoute(earlier, table, oid, named, guards); err != nil || why != "" {
				return why, err
			}
		}
	}
	for i, s := range w.statements {
		if slices.Contains(touching, i) {
			continue
		}
		why, err := w.wholeStatement(s, w.writeTargets[i], oid, guards)
		if err != nil {
			return "", err
		}
		if why != "" {
			return fmt.Sprintf("statement %d of the migration %s", i+1, why), nil
		}
	}
	return "", nil
}

// wholeStatementsRule is what the refusal of a statement the proof does not read whole says it is
// not, after the statement's place and kind (wholeStatement).
const wholeStatementsRule = "neither an insert of literal rows, an update by its primary key that sets columns to literals, nor a set or a reset of lock_timeout or statement_timeout, the only statements the census admits beside a trigger it proves cannot run"

// wholeStatement says why s, a statement of the migration that does not touch the table of oid,
// whose write targets readWriteTargets read as targets, is none the proof reads whole, in words
// that follow the statement's place ("statement 2 of the migration "); "" where it is one. The
// proof reads these whole: a SET or a RESET of lock_timeout or statement_timeout
// (timeoutSetting), which bounds how long a statement waits or runs, and an insert or an update
// that is a write it reads whole (wholeWrite). Every other statement is refused, naming its kind.
func (w *writeReading) wholeStatement(s statement, targets statementWriteTargets, oid uint32, guards *installedGuards) (string, error) {
	switch s.node {
	case "VariableSetStmt":
		if timeoutSetting(s.tree.GetVariableSetStmt().GetName()) {
			return "", nil
		}
	case "InsertStmt", "UpdateStmt":
		return w.wholeWrite(s, targets, oid, guards)
	}
	return fmt.Sprintf("(%s) is %s", statementKindOf(s), wholeStatementsRule), nil
}

// wholeWrite says why s, an insert or an update whose write targets are targets, is no write the
// proof reads whole, in words that follow the statement's place; "" where it is one. The proof
// reads these whole:
//
//   - an insert into the table of oid that is a bounded insert of it (boundedInsert) and that the
//     proof shows runs none of its unreviewed triggers (nonFiringInsert). An update of it is not
//     one: a trigger of the update event runs for the rows it meets, whose values the census does
//     not read. Only a write of an earlier pending migration meets these, since boundedWrites
//     judges every statement of the migration that writes the table;
//   - a bounded write of another ordinary table that the census's snapshot holds, its one write
//     target (writeRelationOID): a bounded insert into it, or a bounded update of it by its
//     primary key (boundedUpdate), whose keys Catalog read 8 reads by that oid.
//
// A write into a view runs the view's rules or its INSTEAD OF triggers, or writes the table under
// it, and a partitioned or a foreign table hands its rows on to another relation, none of which
// the census reads. Even with a known identity, such a target is ineligible for this proof, as
// is a table only a pending migration creates.
// A bounded write names no relation but the one it writes, and its values and the key values of
// its WHERE clause are literals: no operator but the unqualified = or IN its WHERE clause compares
// each bare key column with (keyRows), no cast but of a constant to a type admittedType admits,
// which refuses a domain, and no call but of a function of pg_catalog with no argument
// (admittedCall). A bounded update sets no column of the key and no column a foreign key
// references, so it starts no ON UPDATE action of a foreign key, which would write a table the
// census does not judge.
func (w *writeReading) wholeWrite(s statement, targets statementWriteTargets, oid uint32, guards *installedGuards) (string, error) {
	name := rangeVarOf(writtenRangeVar(s)).sanitized()
	if targets.unread || targets.reason != writeTargetKnown || len(targets.oids) == 0 {
		return "writes " + name + ", and " + targets.unreadWhy(), nil
	}
	insert := s.tree.GetInsertStmt()
	target := targets.oids[0]
	var why string
	var err error
	switch {
	case target == oid && insert == nil:
		return "updates " + name + ", and an update is not an INSERT VALUES that can prove an unread trigger non-firing", nil
	case target == oid:
		why, err = w.boundedInsert(insert, targets, name, oid)
		if err == nil && why == "" {
			why, err = guards.nonFiringInsert(insert)
		}
		if err != nil || why == "" {
			return "", err
		}
		return fmt.Sprintf("inserts into %s, and %s", name, why), nil
	case insert != nil:
		why, err = w.boundedInsert(insert, targets, name, target)
	default:
		why, err = w.keyedUpdate(s.tree.GetUpdateStmt(), targets, name, target)
	}
	if err != nil || why == "" {
		return "", err
	}
	return fmt.Sprintf("writes %s, and %s", name, why), nil
}

// keyedUpdate says why update, whose one write target is target, an ordinary table other than the
// one judged, named name, is no bounded update of it, as boundedUpdate says with the facts Catalog
// read 8 reads by target (boundedTableOf), in words that follow "and"; "" where it is one.
func (w *writeReading) keyedUpdate(update *pg_query.UpdateStmt, targets statementWriteTargets, name string, target uint32) (string, error) {
	facts, found, err := w.boundedTableOf(target)
	switch {
	case err != nil:
		return "", err
	case !found:
		return "the census could not read its keys, rules and row-level security", nil
	}
	return w.boundedUpdate(update, targets, name, target, facts)
}

// earlierRoute says why earlier, a pending migration that applies before this one, can route a
// write of the table of oid around the proof, in words that follow the refusal's semicolon; ""
// where it finds no route below. named are the relations that a statement of the migration
// names, by name, sorted, the table among them. A statement of earlier moves what the proof reads
// where it:
//
//   - names a relation of named in its parse tree, in any schema or none, quoted or not
//     (namesOneOf), and is no write the proof reads whole (wholeWrite), as it reads a write of the
//     migration's own. For the table, that refuses a rename of a column a guard reads, a default
//     or a trigger given to the table, and a view over it, which a write into the view writes
//     through. For another relation of named, it refuses a default, a check or a trigger of the
//     relation, which a write of the migration runs for each row, a foreign key of another table
//     that references it ON UPDATE CASCADE, and a create or a drop of it;
//   - or makes or changes code a write of the migration can run (codeChange).
//
// A statement of earlier that does neither is not refused, though it can write the table through
// code the catalog already holds: a select of such a function, or a write of a table below the
// size limit whose value calls one, runs a body the census does not read.
//
// A table that a write of the migration reaches only through a foreign key the catalog holds is
// not in named: a bounded update sets no column a foreign key references, so no ON UPDATE action
// writes that table. Census voids every migration after one that does not parse before this proof
// runs, and a migration whose statements the proof cannot read is refused here all the same,
// since the proof holds only where it reads every statement.
func (w *writeReading) earlierRoute(earlier pendingMigration, table string, oid uint32, named []string, guards *installedGuards) (string, error) {
	if !earlier.parsed {
		return fmt.Sprintf("the earlier pending migration %s, which applies before %s, does not parse, so the census cannot read what it changes", earlier.migration.Name, w.migration), nil
	}
	// at names statement j of earlier, as a refusal does.
	at := func(j int) string {
		return fmt.Sprintf("statement %d of the earlier pending migration %s, which applies before %s,", j+1, earlier.migration.Name, w.migration)
	}
	for j, s := range earlier.statements {
		relation, spelling, ok := namesOneOf(s, named)
		switch {
		case !ok:
			if does := codeChange(s); does != "" {
				return fmt.Sprintf("%s %s, whose code a write of the migration can run while the census does not read it", at(j), does), nil
			}
		case s.node == "InsertStmt" || s.node == "UpdateStmt":
			why, err := w.earlierWholeWrite(s, table, oid, guards)
			if err != nil {
				return "", err
			}
			if why != "" {
				return at(j) + " " + why, nil
			}
		default:
			return fmt.Sprintf("%s names %s as %s, and an earlier pending migration may name it only in an insert or an update the proof reads whole: %s is not one", at(j), relation, spelling, statementKindOf(s)), nil
		}
	}
	return "", nil
}

// earlierWrite is an insert or an update of an earlier pending migration beside the table judged,
// by the statement's parse tree, which Census parses once for the whole call, and the judged
// table's name and oid, by which readInstalledGuards read the guards and reviewed entries that
// wholeWrite applies: the key under which writeReading.earlierWrites keeps wholeWrite's answer.
type earlierWrite struct {
	tree  *pg_query.Node
	table string
	oid   uint32
}

// earlierWholeWrite says why s, an insert or an update of an earlier pending migration, is no
// write the proof beside the unreviewed triggers of the table of oid reads whole, as wholeWrite
// says of the target writeTargetOf resolves, in words that follow the statement's place; "" where
// it is one. Every later pending migration that judges the table asks it of the same statements,
// so it keeps each answer in earlierWrites, which the whole Census call shares.
func (w *writeReading) earlierWholeWrite(s statement, table string, oid uint32, guards *installedGuards) (string, error) {
	key := earlierWrite{tree: s.tree, table: table, oid: oid}
	if why, judged := w.earlierWrites[key]; judged {
		return why, nil
	}
	targets, err := w.writeTargetOf(s)
	if err != nil {
		return "", err
	}
	why, err := w.wholeWrite(s, targets, oid, guards)
	if err != nil {
		return "", err
	}
	if w.earlierWrites == nil {
		w.earlierWrites = make(map[earlierWrite]string)
	}
	w.earlierWrites[key] = why
	return why, nil
}

// writeTargetOf resolves the relation that s, an insert or an update of an earlier pending
// migration, writes, in the census's snapshot (writeRelationOID), as readWriteTargets resolves the
// one a statement of the migration's own writes. The writes of a WITH, which readWriteTargets
// reads too, need not be resolved: boundedInsert and boundedUpdate refuse a WITH before the
// target counts.
func (w *writeReading) writeTargetOf(s statement) (statementWriteTargets, error) {
	reading, err := w.writeRelationOID(writtenRangeVar(s))
	if err != nil {
		return statementWriteTargets{}, err
	}
	if !reading.known {
		return statementWriteTargets{direct: true, unread: true, reason: reading.reason}, nil
	}
	return statementWriteTargets{oids: []uint32{reading.oid}, direct: true, reason: reading.reason}, nil
}

// writtenRangeVar is the relation that s, an insert or an update, writes, as its parse tree names
// it.
func writtenRangeVar(s statement) *pg_query.RangeVar {
	if insert := s.tree.GetInsertStmt(); insert != nil {
		return insert.GetRelation()
	}
	return s.tree.GetUpdateStmt().GetRelation()
}

// namesOneOf says how statement s names one of named, relation names of any schema or none,
// quoted or not, as its parse tree gives the name: as a RangeVar (treeNamesOf), or in a DROP,
// whose objects the tree holds as lists of strings, a DROP TRIGGER's or a DROP RULE's table among
// them, and no RangeVar. Any part of a dropped object's name that is one of named counts, the name
// of a schema among them, which only refuses more, and the spelling is the object's whole name.
// relation is the first of named, in its order, that s names.
func namesOneOf(s statement, named []string) (relation, spelling string, ok bool) {
	for _, name := range named {
		if i := slices.IndexFunc(s.names.relations, func(r rangeVar) bool { return r.Relname == name }); i >= 0 {
			return name, s.names.relations[i].sanitized(), true
		}
		if s.node != "DropStmt" {
			continue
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
			if dropped := names(parts); slices.Contains(dropped, name) {
				return name, dropped.Sanitize(), true
			}
		}
	}
	return "", "", false
}

// enabledCode names, by ALTER TABLE's subcommand, the object each one enables or disables, a
// trigger or a rule: a trigger or a rule that was disabled runs once it is enabled, and one
// enabled for replication or always runs under a session_replication_role it skipped.
var enabledCode = map[pg_query.AlterTableType]string{
	pg_query.AlterTableType_AT_EnableTrig:        "a trigger",
	pg_query.AlterTableType_AT_EnableAlwaysTrig:  "a trigger",
	pg_query.AlterTableType_AT_EnableReplicaTrig: "a trigger",
	pg_query.AlterTableType_AT_DisableTrig:       "a trigger",
	pg_query.AlterTableType_AT_EnableTrigAll:     "a trigger",
	pg_query.AlterTableType_AT_DisableTrigAll:    "a trigger",
	pg_query.AlterTableType_AT_EnableTrigUser:    "a trigger",
	pg_query.AlterTableType_AT_DisableTrigUser:   "a trigger",
	pg_query.AlterTableType_AT_EnableRule:        "a rule",
	pg_query.AlterTableType_AT_EnableAlwaysRule:  "a rule",
	pg_query.AlterTableType_AT_EnableReplicaRule: "a rule",
	pg_query.AlterTableType_AT_DisableRule:       "a rule",
}

// codeChange says what statement s, of an earlier pending migration, makes or changes of the code
// a write of the migration can run while the census reads none of it, in words that follow the
// statement; "" where it changes none: a create or a replace of a view, whose query and rules a
// write into the view runs, of a function or a procedure, whose body a call, a trigger, a default
// or a check runs, and of a trigger, which a write of its table runs; and an ALTER TABLE that
// enables or disables a trigger or a rule (enabledCode). The proof reads only statements of the
// keep-on list (unjudgedRoutes), so these are all the forms it meets: a rule, an event trigger, an
// ALTER of a view, a function, a procedure, a trigger or a domain, and a rename or a move of one
// of them, are off the list, and Census voids every migration after one.
func codeChange(s statement) string {
	switch s.node {
	case "ViewStmt":
		return "creates or replaces a view"
	case "CreateFunctionStmt":
		if s.tree.GetCreateFunctionStmt().GetIsProcedure() {
			return "creates or replaces a procedure"
		}
		return "creates or replaces a function"
	case "CreateTrigStmt":
		return "creates or replaces a trigger"
	case "AlterTableStmt":
		for _, item := range s.tree.GetAlterTableStmt().GetCmds() {
			if object, ok := enabledCode[item.GetAlterTableCmd().GetSubtype()]; ok {
				return "enables or disables " + object
			}
		}
	}
	return ""
}
