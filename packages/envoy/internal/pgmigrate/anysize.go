package pgmigrate

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Placed is a statement as ReadPieces reads it in its piece, with its place: InBody says that a do
// body, or the body of a function or procedure the text defines, holds it, Function that the body
// is a function's or a procedure's, Template that an execute's format template gave it, and
// NameTemplate that the template holds a %I, which stands for a name. At is
// the byte offset, in the piece's text, of the first token of the statement that runs it:
// the statement itself at top level, the PL/pgSQL statement itself, at its own nesting, in a do
// body written in a dollar quote (a label before a block or a loop is that statement's), and the
// statement of its execute for a template's statement; it is -1 in a function's or a procedure's
// body and in a do body written in a '…' or E'…' literal (statementReader.bodyOffset). ValueArgs
// says that each argument of a template's format call is a variable or a literal
// (valueArguments), Using that the template's execute has a using clause, and Handled that a
// PL/pgSQL block with an exception clause holds the statement, at any depth.
type Placed struct {
	Statement    Statement
	InBody       bool
	Function     bool
	Template     bool
	NameTemplate bool
	At           int
	ValueArgs    bool
	Using        bool
	Handled      bool
}

// placed is each statement the reader read with its place, its At counted from offset.
func (r *statementReader) placed(offset int) []Placed {
	placed := make([]Placed, len(r.statements))
	for i, st := range r.statements {
		at := r.at[i]
		if at >= 0 {
			at -= offset
		}
		placed[i] = Placed{Statement: st, InBody: within(r.bodies, i), Function: within(r.functions, i), Template: r.templated(i),
			NameTemplate: within(r.nameTemplates, i), At: at, ValueArgs: within(r.valued, i), Using: within(r.usings, i),
			Handled: within(r.handled, i)}
	}
	return placed
}

// Reading is a migration's text as ReadPieces reads it: the checksum of its tokens (TokenChecksum)
// and each of its top-level statements.
type Reading struct {
	Checksum string
	Pieces   []Piece
}

// Piece is a top-level statement of a text as StatementTexts gives it, read alone: its text,
// sql[Start:End], each statement it runs with its place, At counted in that text, and the names it
// calls (ReadStatementsAndCalls), or why the reader cannot read it, a U&"…" name PostgreSQL's
// parser refuses among them.
type Piece struct {
	Text       string
	Start, End int
	Placed     []Placed
	Calls      []RelationName
	Err        error
}

// ReadPieces reads sql from one lexing of it: its TokenChecksum, and each piece StatementTexts
// splits, read as the reader reads that piece's text alone. A text the lexer refuses is an error.
func ReadPieces(sql string) (Reading, error) {
	tokens, err := lexedTokens(sql)
	if err != nil {
		return Reading{}, err
	}
	reading := Reading{Checksum: tokenChecksum(sql, tokens)}
	for from := 0; from < len(tokens); {
		to := statementEnd(sql, tokens, from)
		if to > from {
			start, end := tokens[from].start, tokens[to-1].end
			piece := Piece{Text: sql[start:end], Start: start, End: end}
			var r statementReader
			named, err := unicodeNames(sql, tokens[from:to])
			if err == nil {
				err = r.readTokens(sql, named)
			}
			if piece.Err = err; err == nil {
				piece.Placed, piece.Calls = r.placed(start), r.calls
			}
			reading.Pieces = append(reading.Pieces, piece)
		}
		from = to + 1
	}
	return reading, nil
}

// BodyDDL says whether p is DDL of a do body that a new entry of AdmittedTexts lifts (liftable)
// and whose table the runner can measure right before it (unmeasured): the one refusal such an
// entry lifts, after which the guard and Dispatch's added_migrations_test judge p as a top-level
// statement.
func BodyDDL(p Placed) bool {
	return liftable(p) && unmeasured(p) == ""
}

// liftable says whether p is DDL of a do body, written out or given by a format template in the
// plain shape whose relation and object names are literal, that AnySizeRefusal refuses for its
// place alone. A template that holds a %I is never lifted, wherever the %I stands: a name it gives
// can be the relation a foreign key references or the index a constraint takes, which the guard,
// CI and the later-migrations rule then could not read, so a %L or a %s stands only for a value. A
// function's or a procedure's body, which a trigger or a default can run at any later time, is
// never lifted.
func liftable(p Placed) bool {
	if !p.InBody || p.Function || dataStatement(p.Statement) {
		return false
	}
	if p.Template && (p.NameTemplate || placeholderName(p.Statement)) {
		return false
	}
	return AnySizeRefusal(Placed{Statement: p.Statement}) == ""
}

// unmeasured is why the runner cannot measure the table of p, a liftable statement, right before
// p runs and refuse the whole migration where it is above the bound, with the fix, or "". The
// runner writes its measure into the body's text right before the statement that runs p
// (Placed.At), so a branch or a loop runs it each time it runs p, and whatever the body ran before,
// the measure reads the table as p finds it.
func unmeasured(p Placed) string {
	switch {
	case p.At < 0:
		return "the runner writes its measure of the table into a body right before the statement only where the body is written in a dollar quote, since a '…' or E'…' literal's doubled quotes and escapes move each place in it: write the body in a dollar quote"
	case p.Handled:
		return "a block with an exception clause holds the statement, whose handler could catch the runner's refusal at its measure of the table and let the migration commit: move the statement out of the exception block"
	case p.Template && p.Using:
		return "the execute's using clause runs its expressions, which can call a function, between the runner's measure of the table and the statement: drop the using, and pass the template only variables and literals"
	case p.Template && !p.ValueArgs:
		return "an argument of the template's format call other than a variable or a literal can call a function, which runs between the runner's measure of the table and the statement: pass the template only variables and literals"
	}
	return ""
}

// placeholderName says whether a placeholder stands for a name st touches: a relation, an index,
// or an object of a kind.
func placeholderName(st Statement) bool {
	return slices.ContainsFunc(Touches(st), func(t Touch) bool { return t.Any })
}

// StatementTexts is each top-level statement of sql in order, split where the reader splits it
// (statementEnd), a begin atomic body kept inside its statement: each from its first token to its
// last, without its own semicolon, so a comment outside every statement is left out. Joined with
// ";\n" the texts run as sql runs. A text the lexer refuses is an error.
func StatementTexts(sql string) ([]string, error) {
	tokens, err := lexedTokens(sql)
	if err != nil {
		return nil, err
	}
	var texts []string
	for from := 0; from < len(tokens); {
		to := statementEnd(sql, tokens, from)
		if to > from {
			texts = append(texts, sql[tokens[from].start:tokens[to-1].end])
		}
		from = to + 1
	}
	return texts, nil
}

// The fixes of the forms refused at any size (store/README.md, "Migration guardrails").
const (
	fixTopLevel     = "move the statement to top level, where the guard judges it in order"
	fixPublic       = "use an object of public and names that need no path"
	fixCatalogName  = "define it under another name"
	fixBackslash    = "write the backslash in an E'…' literal, doubled, which reads alike whatever standard_conforming_strings says"
	fixUnclassified = "the reader classifies the statement first, with its test"
	fixDynamic      = "execute only a format template in the plain shape that holds a data statement, or move the statement to top level"
	fixEntry        = "; or, for DDL that depends on data or on the server, write it out, or as an execute with no using of a plain-shape template whose names are literal and whose format call passes only variables and literals, in a do body written in a dollar quote and outside any block with an exception clause, and add the migration's entry to the list of admitted texts (store.AdmittedAnySize) with its version, its text's checksum and a reason the review reads"
)

// The reasons the reader does not read the SQL of a DynamicSQL (DynamicSQL.why); "" is any other
// execute, of an expression the reader does not read.
const (
	dynamicLiteral   = "an execute of a string literal, whose SQL PostgreSQL reads only when it runs, with the settings of that moment"
	dynamicTemplate  = "an execute of a format template other than in the plain shape, whose placeholders can add a subcommand, a statement or a comment"
	dynamicKeyword   = "an execute of a format template whose placeholder stands where the grammar takes a keyword, which format's %I writes unquoted"
	dynamicUnlexed   = "an execute of a format template whose SQL PostgreSQL's lexer refuses"
	dynamicLanguage  = "a body of a language the reader does not read"
	dynamicEscape    = "a body written in a literal whose escapes the reader does not decode (an E'…' holding a backslash, or a U&'…')"
	dynamicBackslash = "a body or an execute string in which a plain string holds a backslash right before a quote, which ends the string elsewhere once standard_conforming_strings is off"
)

// eitherSetting stands for a setting a statement's text does not name, or every setting, any of
// them one that no migration changes: search_path, which decides which relation, type or function
// a name resolves to; standard_conforming_strings, which decides how a body or an execute string
// reads; variableConflict; or one of scanSettings.
const eitherSetting = "a guarded setting"

// variableConflict is the setting under which a variable of a PL/pgSQL body stands for a column of
// the same name that a query of the body reads, where PostgreSQL's default refuses the name as
// ambiguous.
const variableConflict = "plpgsql.variable_conflict"

// measurePrefix begins the name of each alias and column of the measure the runner writes into a
// body right before a statement it judges by size, so that under PostgreSQL's default no variable
// of the body stands for one of them; the reader refuses each way to change that (variableConflict,
// measureRefusals).
const measurePrefix = "dispatch_measure"

// fixMeasure ends the refusal of what lets a variable of a body stand for a column of the runner's
// measure, which would then read the variable and refuse nothing.
const fixMeasure = ", so the runner's measure inside the body could read a variable of the body in place of its own column and refuse nothing on a large table: "

// variableConflictRefusal is the refusal of a PL/pgSQL body's #variable_conflict directive.
const variableConflictRefusal = "a #variable_conflict directive, under which a variable of the body stands for a column of the same name" + fixMeasure + "leave PL/pgSQL's default, which refuses such a name as ambiguous"

// measureNameRefusal is the refusal of a PL/pgSQL body that declares or assigns name, which bears
// the measure's prefix.
func measureNameRefusal(name string) string {
	return "a PL/pgSQL body that declares or assigns " + name + ", a name that bears the prefix of the measure's aliases and columns (" + measurePrefix + ")" + fixMeasure + "name the variable otherwise"
}

// scanSettings are the settings Dispatch's CI pins while it applies a change's statements, so that
// the difference of pg_stat_xact_user_tables across a statement shows each relation it reads: no
// partition pruned, no parallel worker whose reads the leader's counts leave out, and counts kept.
var scanSettings = wordSet(`enable_partition_pruning constraint_exclusion max_parallel_workers_per_gather
	debug_parallel_query track_counts`)

// settingRefusal is the refusal of how, a set, a reset, a set_config or an alter role's or
// database's, of setting, or "" where setting is guarded by neither name nor eitherSetting.
func settingRefusal(how, setting string) string {
	switch {
	case setting == "search_path":
		return how + " of search_path, which changes the relation, type or function a later name resolves to: " + fixPublic
	case setting == "standard_conforming_strings":
		return how + " of standard_conforming_strings, which changes how a later body or execute string reads: leave it on, and " + fixBackslash
	case scanSettings[setting]:
		return how + " of " + setting + ", which CI pins to read the relations each statement scans: leave it as the server sets it"
	case setting == variableConflict:
		return how + " of " + variableConflict + ", under which a variable of a PL/pgSQL body stands for a column of the same name" + fixMeasure + "leave it as the server sets it"
	case setting == eitherSetting:
		return how + " of a setting its text does not name as one plain name, or of every setting, among them search_path, standard_conforming_strings and the settings CI pins to read a statement's scans: name the setting in the text as one plain unquoted name (a set_config's as one plain single-quoted constant), and change none of them"
	}
	return ""
}

// functionSettingRefusal is the refusal of a function's or procedure's own set option of setting,
// or "": its own search_path changes no name the migration resolves.
func functionSettingRefusal(setting string) string {
	if setting == "search_path" {
		return ""
	}
	return settingRefusal("a function's own set option", setting)
}

const (
	schemaRefusal   = "a create schema, which makes a schema outside public: " + fixPublic
	conflictRefusal = "an execute template of a data statement whose on conflict table, conflict target or constraint is a placeholder, by which a later migration's reliance on a marked build's key is judged: write them in the template's text, or " + fixTopLevel
)

// fixNamedCall is the fix of a statement that makes or changes an object through which a later
// statement runs a function it does not name (functionObjectRefusal).
const fixNamedCall = "call the function by its name in the statement that needs it, and use pg_catalog's operators, operator classes and families, casts, aggregates and types"

// functionObjectRefusal is the refusal of a statement that, as what says, makes or changes an
// operator, an operator class or family, a cast, an aggregate or a type that names a function.
// A later statement then runs that function without naming it, inside the statement and before
// its build, where neither a reviewer of the statement nor the guard's measure before the
// statement sees what it writes.
func functionObjectRefusal(what string) string {
	return "a statement that " + what + ", so a later statement runs that function without naming it, inside the statement and before its build: " + fixNamedCall
}

// What each statement of functionObjectRefusal does.
const (
	makesBaseType        = "creates a base type, whose input and output functions run wherever a value of it is read or written"
	makesRangeType       = "creates a range type whose canonical or subtype_diff function runs wherever a value of it is built or an index of it compares two"
	makesOperatorClass   = "creates an operator class, whose operators and support functions an index of it runs"
	makesOperatorFamily  = "creates an operator family, whose operators and support functions an index runs"
	makesOperator        = "creates an operator, which runs its function wherever an expression applies it"
	makesCast            = "creates a cast, which runs its function wherever a value is converted"
	makesAggregate       = "creates an aggregate, which runs its state and final functions wherever a query applies it"
	altersOperatorFamily = "alters an operator family, whose operators and support functions an index runs"
	altersOperator       = "alters an operator, which runs its function wherever an expression applies it"
)

// FunctionObject says whether st makes or changes an operator, an operator class or family, a
// cast, an aggregate or a type that names a function (functionObjectRefusal).
func FunctionObject(st Statement) bool {
	s, ok := st.(NoTable)
	return ok && strings.HasSuffix(s.refusal, ": "+fixNamedCall)
}

// fixDomainCalls is the fix of a domain whose check or default applies a function outside
// pg_catalog or one that runs a query (domainRefusal).
const fixDomainCalls = "check and default the domain with pg_catalog functions that run no query, pg_catalog's operators and casts to pg_catalog's types, and move what another function does to a statement of the migration"

// domainRefusal is the refusal of a domain whose check or default applies each of applied, a
// function outside pg_catalog or one of QueryFunctions, by a call, an operator or a cast
// (stmt.appliedFunctions), or "" for none: PostgreSQL runs a domain's check and default wherever
// it converts a value to the domain, inside a statement and before its build.
func domainRefusal(applied []string) string {
	if len(applied) == 0 {
		return ""
	}
	return "a domain whose check or default " + applied[0] + ", which PostgreSQL runs wherever it converts a value to the domain, inside a statement and before its build: " + fixDomainCalls
}

// CallingDomain says whether st, a create, alter or drop domain of public, gives its domain a check
// or a default that applies a function outside pg_catalog or one that runs a query
// (domainRefusal).
func CallingDomain(st Statement) bool {
	s, ok := st.(AlterDomain)
	return ok && s.refusal != "" && textRefusal(s) == s.refusal
}

// QueryFunctions is each pg_catalog function, sorted, that runs a query or reads the rows of a
// relation given to it as a value, whatever the catalog marks its volatility: one of them in a
// default can fill a table, as a function outside pg_catalog can. They are the functions of
// PostgreSQL 18's pg_proc in pg_catalog that run a query given as text or a cursor (the
// *_to_xml and *_to_xmlschema forms of a query, a cursor, a schema and the database, ts_stat and
// ts_rewrite's query form), and those that read a relation given as a regclass or a name (the
// table_to_xml forms, currtid2, the brin and gin index maintenance functions, pg_nextoid, and the
// reads of a sequence's row other than nextval, currval and setval, which write only their
// sequence and every check leaves aside).
func QueryFunctions() []string { return slices.Sorted(maps.Keys(queryFunctions)) }

// queryFunctions are QueryFunctions' names. TestAnySizeQueryFunctionsAreTheTestServers holds each
// to the server.
var queryFunctions = wordSet(`
	query_to_xml query_to_xmlschema query_to_xml_and_xmlschema
	table_to_xml table_to_xmlschema table_to_xml_and_xmlschema
	cursor_to_xml cursor_to_xmlschema
	schema_to_xml schema_to_xmlschema schema_to_xml_and_xmlschema
	database_to_xml database_to_xmlschema database_to_xml_and_xmlschema
	ts_stat ts_rewrite
	currtid2 brin_summarize_new_values brin_summarize_range brin_desummarize_range gin_clean_pending_list
	pg_nextoid pg_sequence_last_value pg_get_sequence_data`)

// temporarySchema says whether schema is a session's temporary schema: pg_temp, or pg_temp_n.
func temporarySchema(schema string) bool { return strings.HasPrefix(schema, "pg_temp") }

// relationRefusal is the refusal of a statement that how (creates, alters, drops, renames,
// indexes, writes or locks) the relation n, temporary where temporary, or "": n is a temporary
// relation, of another schema than public, or pg_catalog's, whose relation an unqualified name
// of a pg_catalog relation (pg_class, pg_settings, …) names. A name a placeholder stands for is
// judged by the guard's rules of placeholders.
func relationRefusal(how string, n RelationName, temporary bool) string {
	switch {
	case n.Placeholder != "" || n.Name == "":
		return ""
	case temporary || temporarySchema(n.Schema):
		return "a statement that " + how + " " + n.String() + ", a temporary relation, which hides public's relation of its name from a later statement: " + fixPublic
	case n.Schema != "":
		return "a statement that " + how + " " + n.String() + ", a relation outside public: " + fixPublic
	case catalogRelationNames[n.Name]:
		return "a statement that " + how + " " + n.Name + ", which names pg_catalog's relation: " + fixPublic
	}
	return ""
}

// definitionRefusal is the refusal of a statement that defines the function, procedure, type or
// domain n, what saying which, or "": n is of another schema than public, or under the last name
// of a pg_catalog function or type, which PostgreSQL may take in its place, since it resolves a
// function to the best match across the schemas on the path, whatever their order.
func definitionRefusal(what string, n RelationName) string {
	switch {
	case n.Placeholder != "" || n.Name == "":
		return ""
	case n.Schema != "":
		return "a statement that defines the " + what + " " + n.String() + " outside public: " + fixPublic
	case catalogFunctionNames[n.Name] || catalogTypeNames[n.Name]:
		return "a statement that defines the " + what + " " + n.Name + " under the last name of a pg_catalog function or type: " + fixCatalogName
	}
	return ""
}

// AnySizeRefusal is why the guard refuses p at any size, on any table, so CI's database refuses it
// too, or "" where no rule of the list that needs no fact of a catalog meets it (store/README.md,
// "Migration guardrails"): a statement neither follows has no place in the run's order, or can hide
// which relation a later statement reaches. Each answer names the rule and its fix.
func AnySizeRefusal(p Placed) string {
	switch s := p.Statement.(type) {
	case Unclassified:
		return "a statement the reader does not classify (" + s.Head + "): " + fixUnclassified
	case DynamicSQL:
		switch s.why {
		case "":
			return "an execute of an expression other than a format template, whose SQL the reader cannot read: " + fixDynamic
		case dynamicBackslash:
			return s.why + ": " + fixBackslash
		case dynamicLanguage, dynamicEscape:
			return s.why + ": write the body in plpgsql or sql, in a dollar quote or a plain literal"
		}
		return s.why + ": " + fixDynamic
	case PlaceholderConstraint:
		return "an execute template's placeholder for a whole constraint, which may build an index or none: " + fixTopLevel
	case AlterTypeAttribute:
		return "a change of a composite type's attribute, which the guard does not follow: define a new type"
	case RenameFunction:
		return "a rename or schema move of a function or procedure, which the guard does not follow: define a new one under the new name, and drop the old one in a later migration"
	case RenameSchema:
		return "a rename of a schema, which the guard does not follow: no route, since Dispatch keeps its relations in public and no migration renames a schema (store/README.md)"
	}
	if refusal := textRefusal(p.Statement); refusal != "" {
		return refusal
	}
	if (!p.InBody && !p.Template) || dataStatement(p.Statement) {
		return ""
	}
	fix := fixTopLevel
	if !p.Function {
		fix += fixEntry
	}
	if why := unmeasured(p); why != "" && liftable(p) {
		fix = why + "; or " + fix
	}
	if p.Template {
		return "an execute of a statement other than a data statement, since dynamic SQL inside a body is a statement of that body: " + fix
	}
	return "a statement other than a data statement in a do body or a function's or procedure's body, where a branch, a loop, an exception block or an early return decides whether it runs, and a trigger, a default or a check can call the function at any later time: " + fix
}

// textRefusal is the rule of AnySizeRefusal st's own text meets, whatever its place, or "": a
// guarded setting, a temporary relation or one outside public, a definition outside public or
// under a pg_catalog name, a domain that applies a function outside pg_catalog, an object through
// which a later statement runs a function it does not name, and an execute template's on
// conflict placeholder.
func textRefusal(st Statement) string {
	relations := func(how string, names ...RelationName) string {
		for _, n := range names {
			if refusal := relationRefusal(how, n, false); refusal != "" {
				return refusal
			}
		}
		return ""
	}
	switch s := st.(type) {
	case NoTable:
		if s.refusal != "" {
			return s.refusal
		}
		switch s.DropKind {
		case DropTable, DropView, DropMaterializedView, DropForeignTable, DropSequence:
			return relations("drops", s.Dropped...)
		case DropSchema:
			return "a drop schema, which drops the relations of a schema outside public: " + fixPublic
		}
	case DML:
		return cmp.Or(s.refusal, relations("writes", s.Writes...))
	case CreateTable:
		return cmp.Or(relationRefusal("creates", s.Table, s.Temporary), relations("alters", s.PartitionOf), relations("alters", s.Inherits...))
	case CreateFunction:
		return cmp.Or(s.refusal, definitionRefusal("function or procedure", s.Name))
	case AlterFunction:
		return s.refusal
	case CreateType:
		return definitionRefusal("type", s.Type)
	case AlterDomain:
		return cmp.Or(definitionRefusal("domain", s.Domain), s.refusal)
	case RenameType:
		return cmp.Or(definitionRefusal("type or domain", s.From), definitionRefusal("type or domain", s.To))
	case RenameRelation:
		return relations("renames", s.Relation, s.To)
	case RenameColumn:
		return relations("alters", s.Table)
	case DropConstraint:
		return relations("alters", s.Table)
	case TableStatement:
		switch s.Kind {
		case TableLock:
			return relations("locks", s.Table)
		case TableCreateTrigger, TableDropTrigger, TableRename, TablePolicy, TableAlterIndexSet, TableSafeAlter:
			return relations("alters", s.Table, s.Detached)
		}
	case Truncate:
		return relations("writes", s.Table)
	case IndexBuildStatement:
		return relations("indexes", s.Table)
	case IndexDropStatement:
		return relations("drops", s.Indexes...)
	case ReindexTable:
		return relations("indexes", s.Table)
	case ReindexIndex:
		return relations("indexes", s.Index)
	case ClusterTable:
		return relations("indexes", s.Table)
	case AddIndexConstraint:
		return relations("indexes", s.Table)
	case AddColumn:
		return relations("alters", s.Table)
	case AlterColumnType:
		return relations("alters", s.Table)
	case TableRewrite:
		return relations("alters", s.Table)
	case UnclassifiedAlter:
		return relations("alters", s.Table, s.Inherits)
	case AttachPartition:
		return relations("alters", s.Table, s.Partition)
	case AlterIndexOther:
		return relations("alters", s.Index)
	}
	return ""
}

// ReadInPart is why the reader read st only in part, a token of it placed in no part of its form,
// or "" where it consumed st whole. The guard admits on a table above its bound only a statement
// the reader consumed whole, so a column definition, a default or a constraint it read in part
// never reaches a large table. The reader reads whole, each token placed, an added column's
// definition, a column's type change, an attach partition, each alter table subcommand of the
// allow-list, an index build and a create table. Each other kind's head decides its form:
// PostgreSQL's grammar gives the tokens after it no form that builds an index or rewrites a table.
func ReadInPart(st Statement) string {
	switch s := st.(type) {
	case TableStatement:
		return s.partial
	case AddColumn:
		return s.partial
	case AlterColumnType:
		return s.partial
	case AttachPartition:
		return s.partial
	case IndexBuildStatement:
		return s.partial
	case CreateTable:
		return s.partial
	}
	return ""
}

// AdmittedText is a text that meets a rule of AnySizeRefusal and that the guard and the store's
// rule for added migrations admit: a landed one, as written, or DDL that depends on data or on the
// server and so needs a do body, whose pull request adds the entry beside its migration for the
// review to read, as a waiver is, and which lifts only the refusal of that body's DDL (BodyDDL).
type AdmittedText struct {
	// Version is the version the text is admitted under, or 0 for a text admitted under any.
	Version int
	// Checksum is the text's TokenChecksum, so an edit of a statement fails until its entry moves,
	// and an edit of a comment or of spacing between statements moves nothing.
	Checksum string
	// Reason says why the text needs a body and what each of its DDL statements changes, and that
	// it builds no index on a table above the guard's bound.
	Reason string
	// Landed says that the text landed before these rules, so the guard and the store's rule for
	// added migrations admit it as written and judge none of its statements.
	Landed bool
}

// AdmittedTexts is a list of admitted texts.
type AdmittedTexts []AdmittedText

// Entry is the entry of a that names m: one with the TokenChecksum of m's text and its version, or
// 0. A text the lexer refuses has none.
func (a AdmittedTexts) Entry(m Migration) (AdmittedText, bool) {
	checksum, err := TokenChecksum(m.SQL)
	if err != nil {
		return AdmittedText{}, false
	}
	return a.EntryOf(m.Version, checksum)
}

// EntryOf is the entry of a that names the text of version whose TokenChecksum is checksum.
func (a AdmittedTexts) EntryOf(version int, checksum string) (AdmittedText, bool) {
	for _, text := range a {
		if text.Checksum == checksum && (text.Version == 0 || text.Version == version) {
			return text, true
		}
	}
	return AdmittedText{}, false
}

// TokenChecksum is the sha256, in lower-case hex, of sql's tokens as PostgreSQL's lexer reads them
// (lexedTokens), each with its length, so a comment or spacing outside a token changes nothing and
// any change of a token, a dollar-quoted body's text included, changes it. A text the lexer
// refuses is an error.
func TokenChecksum(sql string) (string, error) {
	tokens, err := lexedTokens(sql)
	if err != nil {
		return "", err
	}
	return tokenChecksum(sql, tokens), nil
}

// tokenChecksum is TokenChecksum of sql, whose lexed tokens are tokens.
func tokenChecksum(sql string, tokens []sqlToken) string {
	sum := sha256.New()
	for _, token := range tokens {
		text := sql[token.start:token.end]
		sum.Write([]byte(strconv.Itoa(len(text)) + ":" + text))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// wordSet is the set of the space-separated words of words.
func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}
