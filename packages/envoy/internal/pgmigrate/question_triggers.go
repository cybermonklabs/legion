package pgmigrate

import (
	"fmt"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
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
// and an empty text where it resolves to none or Postgres refuses the name. It resolves the name,
// so it reads only in the migration's catalog.
const relationKindQuery = `select coalesce((select c.relkind::text from pg_class c where c.oid = to_regclass($1)), '')`

// catalogCallQuery, Catalog read 12, reads of $1, the unqualified name of a function a statement
// calls with arguments, whether pg_catalog holds a function of the name, whether pg_catalog is the
// first schema of the census's search_path that is not a temporary one, and whether a routine
// outside pg_catalog has the name, in any schema, as functionQuery reads the last two. It resolves
// no name.
const catalogCallQuery = `select exists (select from pg_proc p where p.proname = $1 and p.pronamespace = 'pg_catalog'::regnamespace),
	coalesce((select s.nspname = 'pg_catalog' from unnest(current_schemas(true)) with ordinality s(nspname, ord)
		where not starts_with(s.nspname, 'pg_temp_') order by s.ord limit 1), false),
	exists (select from pg_proc o where o.proname = $1 and o.pronamespace <> 'pg_catalog'::regnamespace)`

// questionStatementsRule is what the proof's refusal of a statement of the migration says it is
// not, after the statement's place and kind (questionStatement).
const questionStatementsRule = "neither an insert of literal rows, an update that sets columns to literals, nor a set or a reset of lock_timeout or statement_timeout, the only statements the census admits beside the question triggers"

// questionTriggersUnfired says why the census cannot prove that none of unreviewed, the enabled
// triggers of table, graph_tuples (found by oid), that are not on reviewedTriggers, runs for a row
// the migration writes, in words that follow a colon; "" where it proves it. touching holds the
// indexes in w.statements of the statements that touch the table, as the census reads touches
// (CensusTables, over each statement's own text), each a bounded insert or a bounded update
// (boundedWrites). The proof holds only where:
//
//   - each of unreviewed is one of questionTupleTriggers, defined exactly as that map holds it, as
//     Catalog read 10 reads the definitions before any pending migration applies;
//   - kind and to_kind each compare by a deterministic collation, under which two strings are equal
//     only where their bytes are, as Go compares them: under a nondeterministic one, 'Copied_From'
//     can equal 'copied_from'. Postgres alters the type of no column a trigger's when clause reads,
//     so a column's collation can change only where the triggers were made again after it did;
//   - the census reads the catalog for the migration (classifier.catalog): it resolves the names
//     the migration writes and calls there, and an earlier pending migration that can change what
//     a name resolves to takes that catalog away;
//   - no earlier pending migration changes graph_tuples, a relation the migration names, or code
//     the migration's writes can run (questionEarlier);
//   - and every statement of the migration is one the proof reads whole (questionStatement).
//
// The census reads no function's body and no trigger's, so the proof admits no statement that can
// make a write it does not judge: one that names the table in a spelling the reader of touched
// tables misses, a function, a procedure, a trigger, a rule or a view that the migration or an
// earlier pending one makes or changes, a call of a routine outside pg_catalog, a DO block, a CALL,
// and a write into a relation other than an ordinary table, which a view's or a rule's code turns
// into a write the statement does not name. Code the catalog holds before the pending migrations
// apply, a trigger, a rule, a default or a policy of an ordinary table a statement writes, is code
// production runs already, and the census does not read it, as it reads it for no bounded-write
// admission.
func (w *writeReading) questionTriggersUnfired(table string, oid uint32, unreviewed []string, touching []int) (string, error) {
	var names, definitions []string
	var deterministic bool
	found, err := w.c.read(w.c.census, questionTuplesQuery, oid, &names, &definitions, &deterministic)
	if err != nil {
		return "", err
	}
	if !found {
		return "the census could not read the definitions of its triggers and the collations of kind and to_kind", nil
	}
	for _, trigger := range unreviewed {
		known, ok := questionTupleTriggers[trigger]
		if !ok {
			return trigger + " is not one of the triggers whose definitions the census holds a proof for", nil
		}
		var definition string
		if i := slices.Index(names, trigger); i >= 0 {
			definition = definitions[i]
		}
		if definition != known {
			return fmt.Sprintf("%s is defined as %s, not as 20261203165025_question_revisions_graph_tuples_triggers defines it", trigger, definition), nil
		}
	}
	if !deterministic {
		return "kind or to_kind compares by a nondeterministic collation", nil
	}
	if w.c.catalog == nil {
		return "an earlier pending migration can change what a name resolves to, so the census cannot resolve the names the migration writes and calls", nil
	}
	if len(w.earlier) > 0 {
		// The relations the migration names, but table, in order, so a refusal names the same one
		// on every census: no earlier pending migration may change them (questionEarlier).
		var named []string
		for i, s := range w.statements {
			if !s.namesOK {
				return fmt.Sprintf("statement %d of the migration names relations the census cannot read", i+1), nil
			}
			for _, relation := range s.names.relations {
				if relation.Relname != table && !slices.Contains(named, relation.Relname) {
					named = append(named, relation.Relname)
				}
			}
		}
		slices.Sort(named)
		for _, earlier := range w.earlier {
			if why, err := w.questionEarlier(earlier.Migration, table, named); err != nil || why != "" {
				return why, err
			}
		}
	}
	for i, s := range w.statements {
		if why, err := w.questionStatement(i+1, s, table, slices.Contains(touching, i)); err != nil || why != "" {
			return why, err
		}
	}
	return "", nil
}

// questionStatement says why statement n of the migration, s, counted from 1, is none the proof
// reads whole, in words that follow a colon; "" where it is one. touches says whether the census's
// reader of touched tables reads s as a touch of table, so that boundedWrites judged it a bounded
// insert or update of the table. The proof reads these whole:
//
//   - an insert into table that touches it, none of whose rows
//     graph_tuples_question_revisions_inserted runs for (questionRowsUnfired). An update of table
//     is not one: graph_tuples_question_revisions_changed runs for an update by the rows it meets,
//     whose old values the census does not read. No statement that does not touch table may name
//     it in its parse tree, in any schema or none, quoted or not (questionNames). The reader of
//     touched tables matches a name by its text, so a spelling it does not read as the table
//     (public . graph_tuples, public."graph_tuples") would leave a write of the table unjudged,
//     while the parse tree names the table however the statement spells it, in a WITH, a
//     subquery, a DROP or as the table a write writes. The proof compares names and resolves
//     none, so it refuses table in another schema too, which only refuses more;
//   - an insert into or an update of another table that writes literals (literalWrite);
//   - a SET or a RESET of lock_timeout or statement_timeout (timeoutSetting), which bounds how long
//     a statement waits or runs. A RESET ALL is not one: it resets every setting, search_path
//     among them.
//
// Each insert and update must also name only ordinary tables the catalog already holds, and call
// only functions of pg_catalog (questionReads).
func (w *writeReading) questionStatement(n int, s statement, table string, touches bool) (string, error) {
	if !s.namesOK {
		return fmt.Sprintf("statement %d of the migration names relations the census cannot read", n), nil
	}
	if spelling, ok := questionNames(s, table); ok && !touches {
		return fmt.Sprintf("statement %d of the migration names %s as %s, which the census's reader of touched tables does not read as a touch of the table, so the census judges nothing that statement does to the table", n, table, spelling), nil
	}
	switch {
	case s.node == "VariableSetStmt":
		if set := s.tree.GetVariableSetStmt(); set.GetKind() != pg_query.VariableSetKind_VAR_RESET_ALL && timeoutSetting(set.GetName()) {
			return "", nil
		}
	case s.node == "InsertStmt" && touches:
		// boundedWrites judged it a bounded insert of table.
		if why := questionRowsUnfired(s.tree.GetInsertStmt(), n); why != "" {
			return why, nil
		}
		return w.questionReads(fmt.Sprintf("statement %d of the migration", n), s, table)
	case s.node == "UpdateStmt" && touches:
		return fmt.Sprintf("statement %d of the migration, an update, is no insert", n), nil
	case s.node == "InsertStmt" || s.node == "UpdateStmt":
		target, why, err := w.literalWrite(s)
		if err != nil {
			return "", err
		}
		if why != "" {
			return fmt.Sprintf("statement %d of the migration writes %s with no write of literals the census admits beside the question triggers: %s", n, target, why), nil
		}
		return w.questionReads(fmt.Sprintf("statement %d of the migration", n), s, table)
	}
	return fmt.Sprintf("statement %d of the migration (%s) is %s", n, statementKind(s.node), questionStatementsRule), nil
}

// literalWrite reads s, an insert into or an update of a table other than graph_tuples, as a write
// of literals: an insert that is a bounded write of its table (boundedInsert), or an update with no
// WITH that sets whole columns to literals (literal), by any WHERE, FROM and RETURNING, since its
// table is none whose triggers the proof is about and those parts only read rows (questionReads
// judges what they name and call). It answers the table as the statement names it, and why s is
// no such write, in words that follow a colon, or "" where it is one.
func (w *writeReading) literalWrite(s statement) (target string, why string, err error) {
	if s.node == "InsertStmt" {
		insert := s.tree.GetInsertStmt()
		relation := insert.GetRelation()
		// The name boundedInsert's writtenRelation reads the table by.
		name := relation.GetRelname()
		if schema := relation.GetSchemaname(); schema != "" && schema != "public" {
			name = schema + "." + name
		}
		why, err = w.boundedInsert(insert, name)
		return rangeVarOf(relation).sanitized(), why, err
	}
	update := s.tree.GetUpdateStmt()
	target = rangeVarOf(update.GetRelation()).sanitized()
	switch {
	case !updateFields.admits(update.ProtoReflect()):
		return target, "an update the census cannot read is not one", nil
	case update.GetWithClause() != nil:
		return target, "an update with a WITH is not one", nil
	}
	for _, item := range update.GetTargetList() {
		set := item.GetResTarget()
		if !setColumnFields.admits(set.ProtoReflect()) {
			return target, "an update that sets part of a column (an array element or a field) is not one", nil
		}
		if why, err := w.literal(set.GetVal(), "an update that sets a column to"); err != nil || why != "" {
			return target, why, err
		}
	}
	return target, "", nil
}

// questionReads says why s, an insert or an update the proof reads whole by its form
// (questionStatement, questionEarlier), can run code the census does not read, in words that
// follow a colon and begin with at, which names the statement and its migration; "" where it
// cannot.
//
// Every relation its parse tree names, but table, must resolve in the migration's catalog to an
// ordinary table (relkind r, Catalog read 11): a write into a view runs the view's rules or its
// INSTEAD OF triggers, or writes the table under it, and a partitioned or a foreign table hands its
// rows on to a partition or to another server, none of which the census reads. The catalog is the
// one before the pending migrations apply, so a table only a pending migration creates resolves to
// none, and so does the name of a WITH's query, which only refuses more.
//
// Every function it calls, wherever the tree holds the call (a value, a WHERE, a FROM, a RETURNING
// or a conflict target), must be one of pg_catalog, whose body runs no code of a migration. A call
// of no argument is judged as a literal's is (admittedCall): a stable or immutable function of
// pg_catalog, whose name no routine outside pg_catalog has. Any other call must name pg_catalog
// (pg_catalog.f, which Postgres looks up in pg_catalog alone), or be an unqualified name that
// pg_catalog holds a function of, where pg_catalog is the first schema of the census's search_path
// and no routine outside pg_catalog has the name (Catalog read 12), so no function of another
// schema can take the call. The proof refuses a migration whose earlier pending migration creates
// a function or a procedure (questionEarlier), and a statement that creates one, so no routine a
// pending migration makes can take the call.
func (w *writeReading) questionReads(at string, s statement, table string) (string, error) {
	for _, relation := range s.names.relations {
		if relation.Relname == table {
			continue
		}
		var relkind string
		found, err := w.c.read(w.c.catalog, relationKindQuery, relation.sanitized(), &relkind)
		if err != nil {
			return "", err
		}
		if !found || relkind != "r" {
			return fmt.Sprintf("%s names %s, %s, where the census admits beside the question triggers only an ordinary table the database holds before the pending migrations apply", at, relation.sanitized(), relationKind(relkind)), nil
		}
	}
	_, m, _ := nodeOf(s.tree)
	var calls []*pg_query.FuncCall
	walk(m, func(msg protoreflect.Message) {
		if call, ok := msg.Interface().(*pg_query.FuncCall); ok {
			calls = append(calls, call)
		}
	})
	for _, call := range calls {
		name := names(call.GetFuncname())
		var ok bool
		var err error
		switch {
		case defaultCallFields.admits(call.ProtoReflect()):
			ok, err = w.c.admittedCall(name)
		case len(name) == 2 && name[0] == "pg_catalog":
			ok = true
		case len(name) == 1:
			var found, inCatalog, catalogFirst, shared bool
			found, err = w.c.read(w.c.catalog, catalogCallQuery, name[0], &inCatalog, &catalogFirst, &shared)
			ok = found && inCatalog && catalogFirst && !shared
		}
		if err != nil {
			return "", err
		}
		if !ok {
			return fmt.Sprintf("%s calls %s, which is no call of pg_catalog the census admits beside the question triggers: a function of pg_catalog whose name no routine outside pg_catalog has, and stable or immutable where it takes no argument", at, name.Sanitize()), nil
		}
	}
	return "", nil
}

// relationKind says what a relation of relkind is, as questionReads's refusal names it, in words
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
// the relations the migration names, but table, sorted. The census reads graph_tuples' triggers
// and columns, and resolves every name, in the catalog as it stands before any pending migration
// applies, and it reads no function's or trigger's body, nor a default, a check or a policy, so a
// statement of an earlier pending migration moves what the proof reads where it:
//
//   - names table in its parse tree, in any schema or none, quoted or not (questionNames), and is
//     no bounded insert into it (boundedInsert) none of whose rows
//     graph_tuples_question_revisions_inserted runs for (questionRowsUnfired), as the proof reads
//     an insert of the migration's own: a rename of kind and to_kind, which the when clauses read
//     by number, a foreign key ON UPDATE CASCADE, by which an update of the table it references
//     updates graph_tuples, and a view over the table, which a write into the view writes through;
//   - names a relation of named, in the same way, and is no insert into it or update of it that
//     writes literals (literalWrite): a default or a check of the relation, which a write of the
//     migration runs for each row, a policy of it, which an update runs for each row it meets, a
//     foreign key of another table that references it ON UPDATE CASCADE, by which an update of the
//     migration writes that table, and a create or a drop of it;
//   - names table or a relation of named in a write the two rules above admit, which names or
//     calls what a write of the migration may not (questionReads);
//   - or makes or changes code a write of the migration can run (codeChange): a view, a function,
//     a procedure, a trigger, a rule, an event trigger or a domain.
//
// A statement whose names the census cannot read, and a migration that does not parse, change it
// too. Census already admits no bounded write after an earlier pending DO block, CALL, event
// trigger or other statement off the keep-on list (takesLaterExemptions), CREATE POLICY and ALTER
// DOMAIN among them, and this reads each such statement the same way, since the proof holds only
// where it reads every one.
func (w *writeReading) questionEarlier(earlier Migration, table string, named []string) (string, error) {
	statements, ok := parseStatements(earlier.SQL)
	if !ok {
		return fmt.Sprintf("the earlier pending migration %s, which applies before %s, does not parse, so the census cannot read what it changes", earlier.Name, w.migration), nil
	}
	at := func(j int) string {
		return fmt.Sprintf("statement %d of the earlier pending migration %s, which applies before %s,", j+1, earlier.Name, w.migration)
	}
	for j, s := range statements {
		if !s.namesOK {
			return at(j) + " names relations the census cannot read", nil
		}
		relation := table
		spelling, ok := questionNames(s, table)
		for _, name := range named {
			if ok {
				break
			}
			relation = name
			spelling, ok = questionNames(s, name)
		}
		if !ok {
			if does := codeChange(s); does != "" {
				return fmt.Sprintf("%s %s, whose code a write of the migration can run while the census does not read it", at(j), does), nil
			}
			continue
		}
		var why string
		var err error
		switch {
		case relation == table && s.node == "InsertStmt":
			insert := s.tree.GetInsertStmt()
			if why, err = w.boundedInsert(insert, table); err == nil && why == "" {
				why = questionRowsUnfired(insert, j+1)
			}
		case relation != table && (s.node == "InsertStmt" || s.node == "UpdateStmt"):
			_, why, err = w.literalWrite(s)
		default:
			why = statementKind(s.node) + " is not one"
		}
		if err != nil {
			return "", err
		}
		if why != "" {
			only := "a bounded insert none of whose rows the question triggers run for"
			if relation != table {
				only = "an insert or an update that writes literals, since the migration names it too"
			}
			return fmt.Sprintf("%s names %s as %s, and an earlier pending migration may name it only in %s: %s", at(j), relation, spelling, only, why), nil
		}
		if why, err := w.questionReads(at(j), s, table); err != nil || why != "" {
			return why, err
		}
	}
	return "", nil
}

// codeObjects name, by the object type a statement gives them, the objects whose code a write can
// run while the census reads none of it: a view's query and rules, which a write into the view
// runs; a function's or a procedure's body, which a call, a trigger or a rule runs; a trigger and
// a rule, which a write of their table runs; an event trigger, which a statement runs; and a
// domain's checks and default, which a write of a column of the domain runs.
var codeObjects = map[pg_query.ObjectType]string{
	pg_query.ObjectType_OBJECT_VIEW:          "a view",
	pg_query.ObjectType_OBJECT_MATVIEW:       "a materialized view",
	pg_query.ObjectType_OBJECT_FUNCTION:      "a function",
	pg_query.ObjectType_OBJECT_PROCEDURE:     "a procedure",
	pg_query.ObjectType_OBJECT_ROUTINE:       "a routine",
	pg_query.ObjectType_OBJECT_TRIGGER:       "a trigger",
	pg_query.ObjectType_OBJECT_RULE:          "a rule",
	pg_query.ObjectType_OBJECT_EVENT_TRIGGER: "an event trigger",
	pg_query.ObjectType_OBJECT_DOMAIN:        "a domain",
}

// enabledCode names, by ALTER TABLE's subcommand, the object of codeObjects each one enables or
// disables: a trigger or a rule that was disabled runs once it is enabled, and one enabled for
// replication or always runs under a session_replication_role it skipped.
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

// codeChange says what statement s, of an earlier pending migration, makes or changes of the
// objects of codeObjects, in words that follow the statement; "" where it changes none. It reads
// each form by its parse node: a create or a replace of each but a domain, which no column takes
// but by a statement that names its table, a CREATE MATERIALIZED VIEW, an ALTER of a function, a
// procedure, a routine, an event trigger or a domain, an ALTER of a view (ALTER VIEW and ALTER
// MATERIALIZED VIEW parse as ALTER TABLE of their own object type), a rename of any of them or of a
// view's column, a move to another schema, a change of owner, a dependency on an extension, and an
// ALTER TABLE that enables or disables a trigger or a rule (enabledCode).
func codeChange(s statement) string {
	tree := s.tree
	switch s.node {
	case "ViewStmt":
		return "creates or replaces a view"
	case "CreateTableAsStmt":
		if tree.GetCreateTableAsStmt().GetObjtype() == pg_query.ObjectType_OBJECT_MATVIEW {
			return "creates a materialized view"
		}
	case "CreateFunctionStmt":
		if tree.GetCreateFunctionStmt().GetIsProcedure() {
			return "creates or replaces a procedure"
		}
		return "creates or replaces a function"
	case "CreateTrigStmt":
		return "creates or replaces a trigger"
	case "RuleStmt":
		return "creates or replaces a rule"
	case "CreateEventTrigStmt":
		return "creates an event trigger"
	case "AlterEventTrigStmt":
		return "alters an event trigger"
	case "AlterDomainStmt":
		return "alters a domain"
	case "AlterFunctionStmt":
		if object, ok := codeObjects[tree.GetAlterFunctionStmt().GetObjtype()]; ok {
			return "alters " + object
		}
		return "alters a routine"
	case "RenameStmt":
		rename := tree.GetRenameStmt()
		if object, ok := codeObjects[rename.GetRenameType()]; ok {
			return "renames " + object
		}
		if object, ok := codeObjects[rename.GetRelationType()]; ok {
			return "renames a column of " + object
		}
	case "AlterObjectSchemaStmt":
		if object, ok := codeObjects[tree.GetAlterObjectSchemaStmt().GetObjectType()]; ok {
			return "moves " + object + " to another schema"
		}
	case "AlterOwnerStmt":
		if object, ok := codeObjects[tree.GetAlterOwnerStmt().GetObjectType()]; ok {
			return "changes the owner of " + object
		}
	case "AlterObjectDependsStmt":
		if object, ok := codeObjects[tree.GetAlterObjectDependsStmt().GetObjectType()]; ok {
			return "makes " + object + " depend on an extension"
		}
	case "AlterTableStmt":
		alter := tree.GetAlterTableStmt()
		if object, ok := codeObjects[alter.GetObjtype()]; ok {
			return "alters " + object
		}
		for _, item := range alter.GetCmds() {
			if object, ok := enabledCode[item.GetAlterTableCmd().GetSubtype()]; ok {
				return "enables or disables " + object
			}
		}
	}
	return ""
}

// questionRowsUnfired says why the census cannot prove that graph_tuples_question_revisions_inserted
// runs for no row of insert, a bounded insert (boundedInsert) that is statement n of the
// migration, counted from 1, in words that follow a colon; "" where it proves it. The insert must
// name kind and to_kind in its column list, since a column the list leaves out takes its default,
// which the census does not read, and each row must give each of them as a bare string constant
// (bareString), read by the column list's place of the column, never by the place another
// migration gives it. A row whose kind is copied_from and whose to_kind is ask is one the trigger
// runs for.
func questionRowsUnfired(insert *pg_query.InsertStmt, n int) string {
	var columns []string
	for _, col := range insert.GetCols() {
		columns = append(columns, col.GetResTarget().GetName())
	}
	var places [len(questionColumns)]int
	for i, column := range questionColumns {
		if places[i] = slices.Index(columns, column.name); places[i] < 0 {
			return fmt.Sprintf("statement %d of the migration names no %s in its column list", n, column.name)
		}
	}
	for r, row := range insert.GetSelectStmt().GetSelectStmt().GetValuesLists() {
		values := row.GetList().GetItems()
		if len(values) != len(columns) {
			return fmt.Sprintf("row %d of statement %d gives %d values for the %d columns its column list names", r+1, n, len(values), len(columns))
		}
		runs := true
		for i, column := range questionColumns {
			value, ok := bareString(values[places[i]])
			if !ok {
				return fmt.Sprintf("row %d of statement %d gives %s as something other than a bare string constant", r+1, n, column.name)
			}
			runs = runs && value == column.value
		}
		if runs {
			return fmt.Sprintf("row %d of statement %d is a copied_from tuple to an ask, which graph_tuples_question_revisions_inserted runs for", r+1, n)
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
