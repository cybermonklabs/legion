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

// Placed is a statement as ReadPlaced reads it in its text, with its place: InBody says that a do
// body, or the body of a function or procedure the text defines, holds it, Function that the body
// is a function's or a procedure's, Template that an execute's format template gave it, and
// NameTemplate that the template holds a %I, which stands for a name. At is
// the byte offset, in the text ReadPlaced read, of the first token of the statement that runs it:
// the statement itself at top level, the PL/pgSQL statement itself, at its own nesting, in a do
// body written in a dollar quote (a label before a block or a loop is that statement's), and the
// statement of its execute for a template's statement; it is -1 in a function's or a procedure's
// body and in a do body written in a '…' or E'…' literal (statementReader.bodyOffset). ValueArgs
// says that each argument of a template's format call is a variable or a literal
// (valueArguments), Using that the template's execute has a using clause, and Handled that a
// PL/pgSQL block with an exception clause holds the statement, at any depth. NamedFunctions are the
// functions outside pg_catalog, and pg_catalog's that run a query or read a relation given to them,
// that the statement names in an expression PostgreSQL stores and runs again or runs inside the
// statement (stmt.namedFunctions), which CheckAdded asks a reviewer to read.
type Placed struct {
	Statement      Statement
	InBody         bool
	Function       bool
	Template       bool
	NameTemplate   bool
	At             int
	ValueArgs      bool
	Using          bool
	Handled        bool
	NamedFunctions []string
}

// ReadPlaced reads sql as ReadStatementsAndCalls does, each statement with its place.
func ReadPlaced(sql string) ([]Placed, []RelationName, error) {
	var r statementReader
	if err := r.readSQL(sql); err != nil {
		return nil, nil, err
	}
	return r.placed(0), r.calls, nil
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
			Handled: within(r.handled, i), NamedFunctions: r.named[i]}
	}
	return placed
}

// Reading is a migration's text as ReadPieces reads it: the checksum of its tokens (TokenChecksum)
// and each of its top-level statements.
type Reading struct {
	Checksum string
	Pieces   []Piece
}

// Piece is a top-level statement of a text as StatementTexts gives it and ReadPlaced reads it
// alone: its text, each statement it runs with its place, At counted in that text, and the names it
// calls, or why the reader cannot read it.
type Piece struct {
	Text   string
	Placed []Placed
	Calls  []RelationName
	Err    error
}

// ReadPieces reads sql from one lexing of it: its TokenChecksum, and each piece StatementTexts
// splits, read as ReadPlaced reads that piece's text. A text the lexer refuses is an error.
func ReadPieces(sql string) (Reading, error) {
	tokens, err := significantTokens(sql)
	if err != nil {
		return Reading{}, err
	}
	reading := Reading{Checksum: tokenChecksum(sql, tokens)}
	for from := 0; from < len(tokens); {
		to := statementEnd(sql, tokens, from)
		if to > from {
			start := tokens[from].start
			piece := Piece{Text: sql[start:tokens[to-1].end]}
			var r statementReader
			if piece.Err = r.readTokens(sql, tokens[from:to]); piece.Err == nil {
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
// entry lifts, after which the guard and CheckAdded judge p as a top-level statement.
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
	return slices.ContainsFunc(Touches(st), func(t Touch) bool {
		return t.Any || t.Relation.Placeholder != "" || t.Index.Placeholder != ""
	})
}

// StatementTexts is each top-level statement of sql in order, split where the reader splits it
// (statementEnd), a begin atomic body kept inside its statement: each from its first token to its
// last, without its own semicolon, so a comment outside every statement is left out. Joined with
// ";\n" the texts run as sql runs. A text the lexer refuses is an error.
func StatementTexts(sql string) ([]string, error) {
	tokens, err := significantTokens(sql)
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

// The fixes of "What the guard refuses at any size" (store/README.md, "Migration guardrails").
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
// reads; or one of scanSettings.
const eitherSetting = "a guarded setting"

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
// its build, where CheckAdded asks no reviewer to read it (Placed.NamedFunctions) and the guard's
// measure before the statement cannot see what it writes.
func functionObjectRefusal(what string) string {
	return "a statement that " + what + ", so a later statement runs that function without naming it, inside the statement and before its build: " + fixNamedCall
}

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
// function outside pg_catalog or among RunsQuery's, by a call, an operator or a cast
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

// RunsQuery says whether name is a pg_catalog function that runs a query or reads a relation given
// to it as a value (queryFunctions), whatever the catalog marks its volatility: one of them in a
// default can fill a table, as a function outside pg_catalog can.
func RunsQuery(name string) bool { return queryFunctions[name] }

// QueryFunctions is each of RunsQuery's functions, sorted, for a check that names them in SQL.
func QueryFunctions() []string { return slices.Sorted(maps.Keys(queryFunctions)) }

// queryFunctions are RunsQuery's functions. TestAnySizeQueryFunctionsAreTheTestServers holds each
// to the server.
var queryFunctions = wordSet(`
	query_to_xml query_to_xmlschema query_to_xml_and_xmlschema
	table_to_xml table_to_xmlschema table_to_xml_and_xmlschema
	cursor_to_xml cursor_to_xmlschema
	schema_to_xml schema_to_xmlschema schema_to_xml_and_xmlschema
	database_to_xml database_to_xmlschema database_to_xml_and_xmlschema
	ts_stat ts_rewrite`)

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
		return "a statement that " + how + " " + qualifiedName(n) + ", a temporary relation, which hides public's relation of its name from a later statement: " + fixPublic
	case n.Schema != "":
		return "a statement that " + how + " " + qualifiedName(n) + ", a relation outside public: " + fixPublic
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
		return "a statement that defines the " + what + " " + qualifiedName(n) + " outside public: " + fixPublic
	case catalogFunctionNames[n.Name] || catalogTypeNames[n.Name]:
		return "a statement that defines the " + what + " " + n.Name + " under the last name of a pg_catalog function or type: " + fixCatalogName
	}
	return ""
}

// AnySizeRefusal is why the guard and CheckAdded refuse p at any size, on any table, or "" where no
// rule of the list that needs no fact of a catalog meets it (store/README.md, "Migration
// guardrails"): a statement neither follows has no place in the run's order, or can hide which
// relation a later statement reaches. Each answer names the rule and its fix.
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
// allow-list, an index build and a create table, and the from lists of a query, whose Reads tell a
// table filled from another. Each other kind's head decides its form: PostgreSQL's grammar gives
// the tokens after it no form that builds an index or rewrites a table.
func ReadInPart(st Statement) string {
	switch s := st.(type) {
	case DML:
		return s.partial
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

// AdmittedText is a text that meets a rule of AnySizeRefusal and that the guard and CheckAdded
// admit: a landed one, as written, or DDL that depends on data or on the server and so needs a do
// body, whose pull request adds the entry beside its migration for the review to read, as a waiver
// is, and which lifts only the refusal of that body's DDL (BodyDDL).
type AdmittedText struct {
	// Version is the version the text is admitted under, or 0 for a text admitted under any.
	Version int
	// Checksum is the text's TokenChecksum, so an edit of a statement fails until its entry moves,
	// and an edit of a comment or of spacing between statements moves nothing.
	Checksum string
	// Reason says why the text needs a body and what each of its DDL statements changes, and that
	// it builds no index on a table above the guard's bound.
	Reason string
	// Landed says that the text landed before these rules, so the guard and CheckAdded admit it as
	// written and judge none of its statements.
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

// TokenChecksum is the sha256, in lower-case hex, of sql's tokens as the reader reads them, each
// with its length, so a comment or spacing outside a token changes nothing and any change of a
// token, a dollar-quoted body's text included, changes it. A text the lexer refuses is an error.
func TokenChecksum(sql string) (string, error) {
	tokens, err := significantTokens(sql)
	if err != nil {
		return "", err
	}
	return tokenChecksum(sql, tokens), nil
}

// tokenChecksum is TokenChecksum of sql, whose significant tokens are tokens.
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

// catalogRelationNames are the names of PostgreSQL 18's pg_catalog relations (pg_class), which an
// unqualified name of a relation names, since pg_catalog comes first on every path.
var catalogRelationNames = wordSet(`
	pg_aggregate pg_aggregate_fnoid_index pg_aios pg_am pg_am_name_index pg_am_oid_index
	pg_amop pg_amop_fam_strat_index pg_amop_oid_index pg_amop_opr_fam_index pg_amproc
	pg_amproc_fam_proc_index pg_amproc_oid_index pg_attrdef pg_attrdef_adrelid_adnum_index
	pg_attrdef_oid_index pg_attribute pg_attribute_relid_attnam_index
	pg_attribute_relid_attnum_index pg_auth_members pg_auth_members_grantor_index
	pg_auth_members_member_role_index pg_auth_members_oid_index pg_auth_members_role_member_index
	pg_authid pg_authid_oid_index pg_authid_rolname_index pg_available_extension_versions
	pg_available_extensions pg_backend_memory_contexts pg_cast pg_cast_oid_index
	pg_cast_source_target_index pg_class pg_class_oid_index pg_class_relname_nsp_index
	pg_class_tblspc_relfilenode_index pg_collation pg_collation_name_enc_nsp_index
	pg_collation_oid_index pg_config pg_constraint pg_constraint_conname_nsp_index
	pg_constraint_conparentid_index pg_constraint_conrelid_contypid_conname_index
	pg_constraint_contypid_index pg_constraint_oid_index pg_conversion
	pg_conversion_default_index pg_conversion_name_nsp_index pg_conversion_oid_index
	pg_cursors pg_database pg_database_datname_index pg_database_oid_index pg_db_role_setting
	pg_db_role_setting_databaseid_rol_index pg_default_acl pg_default_acl_oid_index
	pg_default_acl_role_nsp_obj_index pg_depend pg_depend_depender_index pg_depend_reference_index
	pg_description pg_description_o_c_o_index pg_enum pg_enum_oid_index pg_enum_typid_label_index
	pg_enum_typid_sortorder_index pg_event_trigger pg_event_trigger_evtname_index
	pg_event_trigger_oid_index pg_extension pg_extension_name_index pg_extension_oid_index
	pg_file_settings pg_foreign_data_wrapper pg_foreign_data_wrapper_name_index
	pg_foreign_data_wrapper_oid_index pg_foreign_server pg_foreign_server_name_index
	pg_foreign_server_oid_index pg_foreign_table pg_foreign_table_relid_index pg_group
	pg_hba_file_rules pg_ident_file_mappings pg_index pg_index_indexrelid_index
	pg_index_indrelid_index pg_indexes pg_inherits pg_inherits_parent_index
	pg_inherits_relid_seqno_index pg_init_privs pg_init_privs_o_c_o_index pg_language
	pg_language_name_index pg_language_oid_index pg_largeobject pg_largeobject_loid_pn_index
	pg_largeobject_metadata pg_largeobject_metadata_oid_index pg_locks pg_matviews pg_namespace
	pg_namespace_nspname_index pg_namespace_oid_index pg_opclass pg_opclass_am_name_nsp_index
	pg_opclass_oid_index pg_operator pg_operator_oid_index pg_operator_oprname_l_r_n_index
	pg_opfamily pg_opfamily_am_name_nsp_index pg_opfamily_oid_index pg_parameter_acl
	pg_parameter_acl_oid_index pg_parameter_acl_parname_index pg_partitioned_table
	pg_partitioned_table_partrelid_index pg_policies pg_policy pg_policy_oid_index
	pg_policy_polrelid_polname_index pg_prepared_statements pg_prepared_xacts pg_proc
	pg_proc_oid_index pg_proc_proname_args_nsp_index pg_publication pg_publication_namespace
	pg_publication_namespace_oid_index pg_publication_namespace_pnnspid_pnpubid_index
	pg_publication_oid_index pg_publication_pubname_index pg_publication_rel
	pg_publication_rel_oid_index pg_publication_rel_prpubid_index
	pg_publication_rel_prrelid_prpubid_index pg_publication_tables pg_range
	pg_range_rngmultitypid_index pg_range_rngtypid_index pg_replication_origin
	pg_replication_origin_roiident_index pg_replication_origin_roname_index
	pg_replication_origin_status pg_replication_slots pg_rewrite pg_rewrite_oid_index
	pg_rewrite_rel_rulename_index pg_roles pg_rules pg_seclabel pg_seclabel_object_index
	pg_seclabels pg_sequence pg_sequence_seqrelid_index pg_sequences pg_settings pg_shadow
	pg_shdepend pg_shdepend_depender_index pg_shdepend_reference_index pg_shdescription
	pg_shdescription_o_c_index pg_shmem_allocations pg_shmem_allocations_numa pg_shseclabel
	pg_shseclabel_object_index pg_stat_activity pg_stat_all_indexes pg_stat_all_tables
	pg_stat_archiver pg_stat_bgwriter pg_stat_checkpointer pg_stat_database
	pg_stat_database_conflicts pg_stat_gssapi pg_stat_io pg_stat_progress_analyze
	pg_stat_progress_basebackup pg_stat_progress_cluster pg_stat_progress_copy
	pg_stat_progress_create_index pg_stat_progress_vacuum pg_stat_recovery_prefetch
	pg_stat_replication pg_stat_replication_slots pg_stat_slru pg_stat_ssl pg_stat_subscription
	pg_stat_subscription_stats pg_stat_sys_indexes pg_stat_sys_tables pg_stat_user_functions
	pg_stat_user_indexes pg_stat_user_tables pg_stat_wal pg_stat_wal_receiver
	pg_stat_xact_all_tables pg_stat_xact_sys_tables pg_stat_xact_user_functions
	pg_stat_xact_user_tables pg_statio_all_indexes pg_statio_all_sequences pg_statio_all_tables
	pg_statio_sys_indexes pg_statio_sys_sequences pg_statio_sys_tables pg_statio_user_indexes
	pg_statio_user_sequences pg_statio_user_tables pg_statistic pg_statistic_ext
	pg_statistic_ext_data pg_statistic_ext_data_stxoid_inh_index pg_statistic_ext_name_index
	pg_statistic_ext_oid_index pg_statistic_ext_relid_index pg_statistic_relid_att_inh_index
	pg_stats pg_stats_ext pg_stats_ext_exprs pg_subscription pg_subscription_oid_index
	pg_subscription_rel pg_subscription_rel_srrelid_srsubid_index pg_subscription_subname_index
	pg_tables pg_tablespace pg_tablespace_oid_index pg_tablespace_spcname_index pg_timezone_abbrevs
	pg_timezone_names pg_transform pg_transform_oid_index pg_transform_type_lang_index pg_trigger
	pg_trigger_oid_index pg_trigger_tgconstraint_index pg_trigger_tgrelid_tgname_index
	pg_ts_config pg_ts_config_cfgname_index pg_ts_config_map pg_ts_config_map_index
	pg_ts_config_oid_index pg_ts_dict pg_ts_dict_dictname_index pg_ts_dict_oid_index pg_ts_parser
	pg_ts_parser_oid_index pg_ts_parser_prsname_index pg_ts_template pg_ts_template_oid_index
	pg_ts_template_tmplname_index pg_type pg_type_oid_index pg_type_typname_nsp_index pg_user
	pg_user_mapping pg_user_mapping_oid_index pg_user_mapping_user_server_index pg_user_mappings
	pg_views pg_wait_events`)

// catalogTypeNames are the names of PostgreSQL 18's pg_catalog types (pg_type), arrays and
// relations' row types among them.
var catalogTypeNames = wordSet(`
	_aclitem _bit _bool _box _bpchar _bytea _char _cid _cidr _circle _cstring _date _datemultirange
	_daterange _float4 _float8 _gtsvector _inet _int2 _int2vector _int4 _int4multirange _int4range
	_int8 _int8multirange _int8range _interval _json _jsonb _jsonpath _line _lseg _macaddr
	_macaddr8 _money _name _numeric _nummultirange _numrange _oid _oidvector _path _pg_aggregate
	_pg_aios _pg_am _pg_amop _pg_amproc _pg_attrdef _pg_attribute _pg_auth_members _pg_authid
	_pg_available_extension_versions _pg_available_extensions _pg_backend_memory_contexts
	_pg_cast _pg_class _pg_collation _pg_config _pg_constraint _pg_conversion _pg_cursors
	_pg_database _pg_db_role_setting _pg_default_acl _pg_depend _pg_description _pg_enum
	_pg_event_trigger _pg_extension _pg_file_settings _pg_foreign_data_wrapper _pg_foreign_server
	_pg_foreign_table _pg_group _pg_hba_file_rules _pg_ident_file_mappings _pg_index _pg_indexes
	_pg_inherits _pg_init_privs _pg_language _pg_largeobject _pg_largeobject_metadata
	_pg_locks _pg_lsn _pg_matviews _pg_namespace _pg_opclass _pg_operator _pg_opfamily
	_pg_parameter_acl _pg_partitioned_table _pg_policies _pg_policy _pg_prepared_statements
	_pg_prepared_xacts _pg_proc _pg_publication _pg_publication_namespace _pg_publication_rel
	_pg_publication_tables _pg_range _pg_replication_origin _pg_replication_origin_status
	_pg_replication_slots _pg_rewrite _pg_roles _pg_rules _pg_seclabel _pg_seclabels _pg_sequence
	_pg_sequences _pg_settings _pg_shadow _pg_shdepend _pg_shdescription _pg_shmem_allocations
	_pg_shmem_allocations_numa _pg_shseclabel _pg_snapshot _pg_stat_activity _pg_stat_all_indexes
	_pg_stat_all_tables _pg_stat_archiver _pg_stat_bgwriter _pg_stat_checkpointer
	_pg_stat_database _pg_stat_database_conflicts _pg_stat_gssapi _pg_stat_io
	_pg_stat_progress_analyze _pg_stat_progress_basebackup _pg_stat_progress_cluster
	_pg_stat_progress_copy _pg_stat_progress_create_index _pg_stat_progress_vacuum
	_pg_stat_recovery_prefetch _pg_stat_replication _pg_stat_replication_slots _pg_stat_slru
	_pg_stat_ssl _pg_stat_subscription _pg_stat_subscription_stats _pg_stat_sys_indexes
	_pg_stat_sys_tables _pg_stat_user_functions _pg_stat_user_indexes _pg_stat_user_tables
	_pg_stat_wal _pg_stat_wal_receiver _pg_stat_xact_all_tables _pg_stat_xact_sys_tables
	_pg_stat_xact_user_functions _pg_stat_xact_user_tables _pg_statio_all_indexes
	_pg_statio_all_sequences _pg_statio_all_tables _pg_statio_sys_indexes _pg_statio_sys_sequences
	_pg_statio_sys_tables _pg_statio_user_indexes _pg_statio_user_sequences _pg_statio_user_tables
	_pg_statistic _pg_statistic_ext _pg_statistic_ext_data _pg_stats _pg_stats_ext
	_pg_stats_ext_exprs _pg_subscription _pg_subscription_rel _pg_tables _pg_tablespace
	_pg_timezone_abbrevs _pg_timezone_names _pg_transform _pg_trigger _pg_ts_config
	_pg_ts_config_map _pg_ts_dict _pg_ts_parser _pg_ts_template _pg_type _pg_user _pg_user_mapping
	_pg_user_mappings _pg_views _pg_wait_events _point _polygon _record _refcursor _regclass
	_regcollation _regconfig _regdictionary _regnamespace _regoper _regoperator _regproc
	_regprocedure _regrole _regtype _text _tid _time _timestamp _timestamptz _timetz _tsmultirange
	_tsquery _tsrange _tstzmultirange _tstzrange _tsvector _txid_snapshot _uuid _varbit _varchar
	_xid _xid8 _xml aclitem any anyarray anycompatible anycompatiblearray anycompatiblemultirange
	anycompatiblenonarray anycompatiblerange anyelement anyenum anymultirange anynonarray
	anyrange bit bool box bpchar bytea char cid cidr circle cstring date datemultirange daterange
	event_trigger fdw_handler float4 float8 gtsvector index_am_handler inet int2 int2vector
	int4 int4multirange int4range int8 int8multirange int8range internal interval json jsonb
	jsonpath language_handler line lseg macaddr macaddr8 money name numeric nummultirange
	numrange oid oidvector path pg_aggregate pg_aios pg_am pg_amop pg_amproc pg_attrdef
	pg_attribute pg_auth_members pg_authid pg_available_extension_versions pg_available_extensions
	pg_backend_memory_contexts pg_brin_bloom_summary pg_brin_minmax_multi_summary pg_cast pg_class
	pg_collation pg_config pg_constraint pg_conversion pg_cursors pg_database pg_db_role_setting
	pg_ddl_command pg_default_acl pg_depend pg_dependencies pg_description pg_enum pg_event_trigger
	pg_extension pg_file_settings pg_foreign_data_wrapper pg_foreign_server pg_foreign_table
	pg_group pg_hba_file_rules pg_ident_file_mappings pg_index pg_indexes pg_inherits pg_init_privs
	pg_language pg_largeobject pg_largeobject_metadata pg_locks pg_lsn pg_matviews pg_mcv_list
	pg_namespace pg_ndistinct pg_node_tree pg_opclass pg_operator pg_opfamily pg_parameter_acl
	pg_partitioned_table pg_policies pg_policy pg_prepared_statements pg_prepared_xacts pg_proc
	pg_publication pg_publication_namespace pg_publication_rel pg_publication_tables pg_range
	pg_replication_origin pg_replication_origin_status pg_replication_slots pg_rewrite pg_roles
	pg_rules pg_seclabel pg_seclabels pg_sequence pg_sequences pg_settings pg_shadow pg_shdepend
	pg_shdescription pg_shmem_allocations pg_shmem_allocations_numa pg_shseclabel pg_snapshot
	pg_stat_activity pg_stat_all_indexes pg_stat_all_tables pg_stat_archiver pg_stat_bgwriter
	pg_stat_checkpointer pg_stat_database pg_stat_database_conflicts pg_stat_gssapi
	pg_stat_io pg_stat_progress_analyze pg_stat_progress_basebackup pg_stat_progress_cluster
	pg_stat_progress_copy pg_stat_progress_create_index pg_stat_progress_vacuum
	pg_stat_recovery_prefetch pg_stat_replication pg_stat_replication_slots pg_stat_slru
	pg_stat_ssl pg_stat_subscription pg_stat_subscription_stats pg_stat_sys_indexes
	pg_stat_sys_tables pg_stat_user_functions pg_stat_user_indexes pg_stat_user_tables
	pg_stat_wal pg_stat_wal_receiver pg_stat_xact_all_tables pg_stat_xact_sys_tables
	pg_stat_xact_user_functions pg_stat_xact_user_tables pg_statio_all_indexes
	pg_statio_all_sequences pg_statio_all_tables pg_statio_sys_indexes pg_statio_sys_sequences
	pg_statio_sys_tables pg_statio_user_indexes pg_statio_user_sequences pg_statio_user_tables
	pg_statistic pg_statistic_ext pg_statistic_ext_data pg_stats pg_stats_ext pg_stats_ext_exprs
	pg_subscription pg_subscription_rel pg_tables pg_tablespace pg_timezone_abbrevs
	pg_timezone_names pg_transform pg_trigger pg_ts_config pg_ts_config_map pg_ts_dict pg_ts_parser
	pg_ts_template pg_type pg_user pg_user_mapping pg_user_mappings pg_views pg_wait_events
	point polygon record refcursor regclass regcollation regconfig regdictionary regnamespace
	regoper regoperator regproc regprocedure regrole regtype table_am_handler text tid time
	timestamp timestamptz timetz trigger tsm_handler tsmultirange tsquery tsrange tstzmultirange
	tstzrange tsvector txid_snapshot unknown uuid varbit varchar void xid xid8 xml`)

// catalogOperatorNames are the names of PostgreSQL 18's pg_catalog operators (pg_operator).
var catalogOperatorNames = wordSet(`
	!! !~ !~* !~~ !~~* # ## #- #> #>> % & && &< &<| &> * *< *<= *<> *= *> *>= + - -> ->> -|- / < <-> <<
	<<= <<| <= <> <@ <^ = > >= >> >>= >^ ? ?# ?& ?- ?-| ?| ?|| @ @-@ @> @? @@ @@@ ^ ^@ | |&> |/ |>> ||
	||/ ~ ~* ~<=~ ~<~ ~= ~>=~ ~>~ ~~ ~~*`)

// catalogFunctionNames are the names of PostgreSQL 18's pg_catalog functions and procedures
// (pg_proc), aggregates and window functions among them.
var catalogFunctionNames = wordSet(`
	RI_FKey_cascade_del RI_FKey_cascade_upd RI_FKey_check_ins RI_FKey_check_upd
	RI_FKey_noaction_del RI_FKey_noaction_upd RI_FKey_restrict_del RI_FKey_restrict_upd
	RI_FKey_setdefault_del RI_FKey_setdefault_upd RI_FKey_setnull_del RI_FKey_setnull_upd
	abbrev abs aclcontains acldefault aclexplode aclinsert aclitemeq aclitemin aclitemout
	aclremove acos acosd acosh age amvalidate any_in any_out any_value any_value_transfn
	anyarray_in anyarray_out anyarray_recv anyarray_send anycompatible_in anycompatible_out
	anycompatiblearray_in anycompatiblearray_out anycompatiblearray_recv anycompatiblearray_send
	anycompatiblemultirange_in anycompatiblemultirange_out anycompatiblenonarray_in
	anycompatiblenonarray_out anycompatiblerange_in anycompatiblerange_out anyelement_in
	anyelement_out anyenum_in anyenum_out anymultirange_in anymultirange_out anynonarray_in
	anynonarray_out anyrange_in anyrange_out anytextcat area areajoinsel areasel
	array_agg array_agg_array_combine array_agg_array_deserialize array_agg_array_finalfn
	array_agg_array_serialize array_agg_array_transfn array_agg_combine array_agg_deserialize
	array_agg_finalfn array_agg_serialize array_agg_transfn array_append array_append_support
	array_cat array_dims array_eq array_fill array_ge array_gt array_in array_larger array_le
	array_length array_lower array_lt array_ndims array_ne array_out array_position
	array_positions array_prepend array_prepend_support array_recv array_remove
	array_replace array_reverse array_sample array_send array_shuffle array_smaller
	array_sort array_subscript_handler array_subscript_handler_support array_to_json
	array_to_string array_to_tsvector array_typanalyze array_unnest_support array_upper
	arraycontained arraycontains arraycontjoinsel arraycontsel arrayoverlap ascii asin
	asind asinh atan atan2 atan2d atand atanh avg bernoulli big5_to_euc_tw big5_to_mic
	big5_to_utf8 binary_upgrade_add_sub_rel_state binary_upgrade_create_empty_extension
	binary_upgrade_logical_slot_has_caught_up binary_upgrade_replorigin_advance
	binary_upgrade_set_missing_value binary_upgrade_set_next_array_pg_type_oid
	binary_upgrade_set_next_attribute_versions binary_upgrade_set_next_heap_pg_class_oid
	binary_upgrade_set_next_heap_relfilenode binary_upgrade_set_next_index_pg_class_oid
	binary_upgrade_set_next_index_relfilenode binary_upgrade_set_next_multirange_array_pg_type_oid
	binary_upgrade_set_next_multirange_pg_type_oid binary_upgrade_set_next_pg_authid_oid
	binary_upgrade_set_next_pg_enum_oid binary_upgrade_set_next_pg_tablespace_oid
	binary_upgrade_set_next_pg_type_oid binary_upgrade_set_next_toast_pg_class_oid
	binary_upgrade_set_next_toast_relfilenode binary_upgrade_set_record_init_privs bit
	bit_and bit_count bit_in bit_length bit_or bit_out bit_recv bit_send bit_xor bitand
	bitcat bitcmp biteq bitge bitgt bitle bitlt bitne bitnot bitor bitshiftleft bitshiftright
	bittypmodin bittypmodout bitxor bool bool_accum bool_accum_inv bool_alltrue bool_and
	bool_anytrue bool_or booland_statefunc booleq boolge boolgt boolin boolle boollt boolne
	boolor_statefunc boolout boolrecv boolsend bound_box box box_above box_above_eq box_add
	box_below box_below_eq box_center box_contain box_contain_pt box_contained box_distance
	box_div box_eq box_ge box_gt box_in box_intersect box_le box_left box_lt box_mul box_out
	box_overabove box_overbelow box_overlap box_overleft box_overright box_recv box_right box_same
	box_send box_sub bpchar bpchar_larger bpchar_pattern_ge bpchar_pattern_gt bpchar_pattern_le
	bpchar_pattern_lt bpchar_smaller bpchar_sortsupport bpcharcmp bpchareq bpcharge bpchargt
	bpchariclike bpcharicnlike bpcharicregexeq bpcharicregexne bpcharin bpcharle bpcharlike
	bpcharlt bpcharne bpcharnlike bpcharout bpcharrecv bpcharregexeq bpcharregexne bpcharsend
	bpchartypmodin bpchartypmodout brin_bloom_add_value brin_bloom_consistent brin_bloom_opcinfo
	brin_bloom_options brin_bloom_summary_in brin_bloom_summary_out brin_bloom_summary_recv
	brin_bloom_summary_send brin_bloom_union brin_desummarize_range brin_inclusion_add_value
	brin_inclusion_consistent brin_inclusion_opcinfo brin_inclusion_union brin_minmax_add_value
	brin_minmax_consistent brin_minmax_multi_add_value brin_minmax_multi_consistent
	brin_minmax_multi_distance_date brin_minmax_multi_distance_float4
	brin_minmax_multi_distance_float8 brin_minmax_multi_distance_inet
	brin_minmax_multi_distance_int2 brin_minmax_multi_distance_int4 brin_minmax_multi_distance_int8
	brin_minmax_multi_distance_interval brin_minmax_multi_distance_macaddr
	brin_minmax_multi_distance_macaddr8 brin_minmax_multi_distance_numeric
	brin_minmax_multi_distance_pg_lsn brin_minmax_multi_distance_tid
	brin_minmax_multi_distance_time brin_minmax_multi_distance_timestamp
	brin_minmax_multi_distance_timetz brin_minmax_multi_distance_uuid brin_minmax_multi_opcinfo
	brin_minmax_multi_options brin_minmax_multi_summary_in brin_minmax_multi_summary_out
	brin_minmax_multi_summary_recv brin_minmax_multi_summary_send brin_minmax_multi_union
	brin_minmax_opcinfo brin_minmax_union brin_summarize_new_values brin_summarize_range
	brinhandler broadcast btarraycmp btboolcmp btboolskipsupport btbpchar_pattern_cmp
	btbpchar_pattern_sortsupport btcharcmp btcharskipsupport btequalimage btfloat48cmp
	btfloat4cmp btfloat4sortsupport btfloat84cmp btfloat8cmp btfloat8sortsupport bthandler
	btint24cmp btint28cmp btint2cmp btint2skipsupport btint2sortsupport btint42cmp
	btint48cmp btint4cmp btint4skipsupport btint4sortsupport btint82cmp btint84cmp btint8cmp
	btint8skipsupport btint8sortsupport btnamecmp btnamesortsupport btnametextcmp btoidcmp
	btoidskipsupport btoidsortsupport btoidvectorcmp btrecordcmp btrecordimagecmp btrim
	bttext_pattern_cmp bttext_pattern_sortsupport bttextcmp bttextnamecmp bttextsortsupport
	bttidcmp btvarstrequalimage bytea bytea_larger bytea_smaller bytea_sortsupport
	bytea_string_agg_finalfn bytea_string_agg_transfn byteacat byteacmp byteaeq byteage byteagt
	byteain byteale bytealike bytealt byteane byteanlike byteaout bytearecv byteasend cardinality
	casefold cash_cmp cash_div_cash cash_div_flt4 cash_div_flt8 cash_div_int2 cash_div_int4
	cash_div_int8 cash_eq cash_ge cash_gt cash_in cash_le cash_lt cash_mi cash_mul_flt4
	cash_mul_flt8 cash_mul_int2 cash_mul_int4 cash_mul_int8 cash_ne cash_out cash_pl cash_recv
	cash_send cash_words cashlarger cashsmaller cbrt ceil ceiling center char char_length
	character_length chareq charge chargt charin charle charlt charne charout charrecv charsend
	chr cideq cidin cidout cidr cidr_in cidr_out cidr_recv cidr_send cidrecv cidsend circle
	circle_above circle_add_pt circle_below circle_center circle_contain circle_contain_pt
	circle_contained circle_distance circle_div_pt circle_eq circle_ge circle_gt circle_in
	circle_le circle_left circle_lt circle_mul_pt circle_ne circle_out circle_overabove
	circle_overbelow circle_overlap circle_overleft circle_overright circle_recv circle_right
	circle_same circle_send circle_sub_pt clock_timestamp close_ls close_lseg close_pb close_pl
	close_ps close_sb col_description concat concat_ws contjoinsel contsel convert convert_from
	convert_to corr cos cosd cosh cot cotd count covar_pop covar_samp crc32 crc32c cstring_in
	cstring_out cstring_recv cstring_send cume_dist cume_dist_final current_database current_query
	current_schema current_schemas current_setting current_user currtid2 currval cursor_to_xml
	cursor_to_xmlschema database_to_xml database_to_xml_and_xmlschema database_to_xmlschema date
	date_add date_bin date_cmp date_cmp_timestamp date_cmp_timestamptz date_eq date_eq_timestamp
	date_eq_timestamptz date_ge date_ge_timestamp date_ge_timestamptz date_gt date_gt_timestamp
	date_gt_timestamptz date_in date_larger date_le date_le_timestamp date_le_timestamptz
	date_lt date_lt_timestamp date_lt_timestamptz date_mi date_mi_interval date_mii date_ne
	date_ne_timestamp date_ne_timestamptz date_out date_part date_pl_interval date_pli
	date_recv date_send date_skipsupport date_smaller date_sortsupport date_subtract date_trunc
	datemultirange daterange daterange_canonical daterange_subdiff datetime_pl datetimetz_pl
	dcbrt decode degrees dense_rank dense_rank_final dexp diagonal diameter dispell_init
	dispell_lexize dist_bp dist_bs dist_cpoint dist_cpoly dist_lp dist_ls dist_pathp dist_pb
	dist_pc dist_pl dist_polyc dist_polyp dist_ppath dist_ppoly dist_ps dist_sb dist_sl dist_sp
	div dlog1 dlog10 domain_in domain_recv dpow dround dsimple_init dsimple_lexize dsnowball_init
	dsnowball_lexize dsqrt dsynonym_init dsynonym_lexize dtrunc elem_contained_by_multirange
	elem_contained_by_range elem_contained_by_range_support encode enum_cmp enum_eq enum_first
	enum_ge enum_gt enum_in enum_larger enum_last enum_le enum_lt enum_ne enum_out enum_range
	enum_recv enum_send enum_smaller eqjoinsel eqsel erf erfc euc_cn_to_mic euc_cn_to_utf8
	euc_jis_2004_to_shift_jis_2004 euc_jis_2004_to_utf8 euc_jp_to_mic euc_jp_to_sjis euc_jp_to_utf8
	euc_kr_to_mic euc_kr_to_utf8 euc_tw_to_big5 euc_tw_to_mic euc_tw_to_utf8 event_trigger_in
	event_trigger_out every exp extract factorial family fdw_handler_in fdw_handler_out
	first_value float4 float48div float48eq float48ge float48gt float48le float48lt float48mi
	float48mul float48ne float48pl float4_accum float4abs float4div float4eq float4ge
	float4gt float4in float4larger float4le float4lt float4mi float4mul float4ne float4out
	float4pl float4recv float4send float4smaller float4um float4up float8 float84div float84eq
	float84ge float84gt float84le float84lt float84mi float84mul float84ne float84pl float8_accum
	float8_avg float8_combine float8_corr float8_covar_pop float8_covar_samp float8_regr_accum
	float8_regr_avgx float8_regr_avgy float8_regr_combine float8_regr_intercept float8_regr_r2
	float8_regr_slope float8_regr_sxx float8_regr_sxy float8_regr_syy float8_stddev_pop
	float8_stddev_samp float8_var_pop float8_var_samp float8abs float8div float8eq float8ge
	float8gt float8in float8larger float8le float8lt float8mi float8mul float8ne float8out float8pl
	float8recv float8send float8smaller float8um float8up floor flt4_mul_cash flt8_mul_cash
	fmgr_c_validator fmgr_internal_validator fmgr_sql_validator format format_type gamma
	gb18030_to_utf8 gbk_to_utf8 gcd gen_random_uuid generate_series generate_series_int4_support
	generate_series_int8_support generate_series_numeric_support generate_series_timestamp_support
	generate_subscripts get_bit get_byte get_current_ts_config getdatabaseencoding getpgusername
	gin_clean_pending_list gin_cmp_prefix gin_cmp_tslexeme gin_compare_jsonb gin_consistent_jsonb
	gin_consistent_jsonb_path gin_extract_jsonb gin_extract_jsonb_path gin_extract_jsonb_query
	gin_extract_jsonb_query_path gin_extract_tsquery gin_extract_tsvector gin_triconsistent_jsonb
	gin_triconsistent_jsonb_path gin_tsquery_consistent gin_tsquery_triconsistent
	ginarrayconsistent ginarrayextract ginarraytriconsistent ginhandler ginqueryarrayextract
	gist_box_consistent gist_box_distance gist_box_penalty gist_box_picksplit
	gist_box_same gist_box_union gist_circle_compress gist_circle_consistent
	gist_circle_distance gist_point_compress gist_point_consistent gist_point_distance
	gist_point_fetch gist_point_sortsupport gist_poly_compress gist_poly_consistent
	gist_poly_distance gist_translate_cmptype_common gisthandler gtsquery_compress
	gtsquery_consistent gtsquery_penalty gtsquery_picksplit gtsquery_same gtsquery_union
	gtsvector_compress gtsvector_consistent gtsvector_decompress gtsvector_options
	gtsvector_penalty gtsvector_picksplit gtsvector_same gtsvector_union gtsvectorin
	gtsvectorout has_any_column_privilege has_column_privilege has_database_privilege
	has_foreign_data_wrapper_privilege has_function_privilege has_language_privilege
	has_largeobject_privilege has_parameter_privilege has_schema_privilege has_sequence_privilege
	has_server_privilege has_table_privilege has_tablespace_privilege has_type_privilege
	hash_aclitem hash_aclitem_extended hash_array hash_array_extended hash_multirange
	hash_multirange_extended hash_numeric hash_numeric_extended hash_range hash_range_extended
	hash_record hash_record_extended hashbool hashboolextended hashbpchar hashbpcharextended
	hashbytea hashbyteaextended hashchar hashcharextended hashcid hashcidextended hashdate
	hashdateextended hashenum hashenumextended hashfloat4 hashfloat4extended hashfloat8
	hashfloat8extended hashhandler hashinet hashinetextended hashint2 hashint2extended hashint4
	hashint4extended hashint8 hashint8extended hashmacaddr hashmacaddr8 hashmacaddr8extended
	hashmacaddrextended hashname hashnameextended hashoid hashoidextended hashoidvector
	hashoidvectorextended hashtext hashtextextended hashtid hashtidextended hashvarlena
	hashvarlenaextended hashxid hashxid8 hashxid8extended hashxidextended heap_tableam_handler
	height host hostmask iclikejoinsel iclikesel icnlikejoinsel icnlikesel icregexeqjoinsel
	icregexeqsel icregexnejoinsel icregexnesel icu_unicode_version in_range index_am_handler_in
	index_am_handler_out inet_client_addr inet_client_port inet_gist_compress inet_gist_consistent
	inet_gist_fetch inet_gist_penalty inet_gist_picksplit inet_gist_same inet_gist_union inet_in
	inet_merge inet_out inet_recv inet_same_family inet_send inet_server_addr inet_server_port
	inet_spg_choose inet_spg_config inet_spg_inner_consistent inet_spg_leaf_consistent
	inet_spg_picksplit inetand inetmi inetmi_int8 inetnot inetor inetpl initcap int2 int24div
	int24eq int24ge int24gt int24le int24lt int24mi int24mul int24ne int24pl int28div int28eq
	int28ge int28gt int28le int28lt int28mi int28mul int28ne int28pl int2_accum int2_accum_inv
	int2_avg_accum int2_avg_accum_inv int2_mul_cash int2_sum int2abs int2and int2div int2eq
	int2ge int2gt int2in int2int4_sum int2larger int2le int2lt int2mi int2mod int2mul int2ne
	int2not int2or int2out int2pl int2recv int2send int2shl int2shr int2smaller int2um int2up
	int2vectorin int2vectorout int2vectorrecv int2vectorsend int2xor int4 int42div int42eq int42ge
	int42gt int42le int42lt int42mi int42mul int42ne int42pl int48div int48eq int48ge int48gt
	int48le int48lt int48mi int48mul int48ne int48pl int4_accum int4_accum_inv int4_avg_accum
	int4_avg_accum_inv int4_avg_combine int4_mul_cash int4_sum int4abs int4and int4div int4eq
	int4ge int4gt int4in int4inc int4larger int4le int4lt int4mi int4mod int4mul int4multirange
	int4ne int4not int4or int4out int4pl int4range int4range_canonical int4range_subdiff
	int4recv int4send int4shl int4shr int4smaller int4um int4up int4xor int8 int82div int82eq
	int82ge int82gt int82le int82lt int82mi int82mul int82ne int82pl int84div int84eq int84ge
	int84gt int84le int84lt int84mi int84mul int84ne int84pl int8_accum int8_accum_inv int8_avg
	int8_avg_accum int8_avg_accum_inv int8_avg_combine int8_avg_deserialize int8_avg_serialize
	int8_mul_cash int8_sum int8abs int8and int8dec int8dec_any int8div int8eq int8ge int8gt
	int8in int8inc int8inc_any int8inc_float8_float8 int8inc_support int8larger int8le int8lt
	int8mi int8mod int8mul int8multirange int8ne int8not int8or int8out int8pl int8pl_inet
	int8range int8range_canonical int8range_subdiff int8recv int8send int8shl int8shr int8smaller
	int8um int8up int8xor integer_pl_date inter_lb inter_sb inter_sl internal_in internal_out
	interval interval_avg interval_avg_accum interval_avg_accum_inv interval_avg_combine
	interval_avg_deserialize interval_avg_serialize interval_cmp interval_div interval_eq
	interval_ge interval_gt interval_hash interval_hash_extended interval_in interval_larger
	interval_le interval_lt interval_mi interval_mul interval_ne interval_out interval_pl
	interval_pl_date interval_pl_time interval_pl_timestamp interval_pl_timestamptz
	interval_pl_timetz interval_recv interval_send interval_smaller interval_sum
	interval_support interval_um intervaltypmodin intervaltypmodout is_normalized isclosed
	isempty isfinite ishorizontal iso8859_1_to_utf8 iso8859_to_utf8 iso_to_koi8r iso_to_mic
	iso_to_win1251 iso_to_win866 isopen isparallel isperp isvertical johab_to_utf8 json_agg
	json_agg_finalfn json_agg_strict json_agg_strict_transfn json_agg_transfn json_array_element
	json_array_element_text json_array_elements json_array_elements_text json_array_length
	json_build_array json_build_object json_each json_each_text json_extract_path
	json_extract_path_text json_in json_object json_object_agg json_object_agg_finalfn
	json_object_agg_strict json_object_agg_strict_transfn json_object_agg_transfn
	json_object_agg_unique json_object_agg_unique_strict json_object_agg_unique_strict_transfn
	json_object_agg_unique_transfn json_object_field json_object_field_text json_object_keys
	json_out json_populate_record json_populate_recordset json_recv json_send json_strip_nulls
	json_to_record json_to_recordset json_to_tsvector json_typeof jsonb_agg jsonb_agg_finalfn
	jsonb_agg_strict jsonb_agg_strict_transfn jsonb_agg_transfn jsonb_array_element
	jsonb_array_element_text jsonb_array_elements jsonb_array_elements_text jsonb_array_length
	jsonb_build_array jsonb_build_object jsonb_cmp jsonb_concat jsonb_contained jsonb_contains
	jsonb_delete jsonb_delete_path jsonb_each jsonb_each_text jsonb_eq jsonb_exists
	jsonb_exists_all jsonb_exists_any jsonb_extract_path jsonb_extract_path_text
	jsonb_ge jsonb_gt jsonb_hash jsonb_hash_extended jsonb_in jsonb_insert jsonb_le
	jsonb_lt jsonb_ne jsonb_object jsonb_object_agg jsonb_object_agg_finalfn
	jsonb_object_agg_strict jsonb_object_agg_strict_transfn jsonb_object_agg_transfn
	jsonb_object_agg_unique jsonb_object_agg_unique_strict jsonb_object_agg_unique_strict_transfn
	jsonb_object_agg_unique_transfn jsonb_object_field jsonb_object_field_text jsonb_object_keys
	jsonb_out jsonb_path_exists jsonb_path_exists_opr jsonb_path_exists_tz jsonb_path_match
	jsonb_path_match_opr jsonb_path_match_tz jsonb_path_query jsonb_path_query_array
	jsonb_path_query_array_tz jsonb_path_query_first jsonb_path_query_first_tz jsonb_path_query_tz
	jsonb_populate_record jsonb_populate_record_valid jsonb_populate_recordset jsonb_pretty
	jsonb_recv jsonb_send jsonb_set jsonb_set_lax jsonb_strip_nulls jsonb_subscript_handler
	jsonb_to_record jsonb_to_recordset jsonb_to_tsvector jsonb_typeof jsonpath_in
	jsonpath_out jsonpath_recv jsonpath_send justify_days justify_hours justify_interval
	koi8r_to_iso koi8r_to_mic koi8r_to_utf8 koi8r_to_win1251 koi8r_to_win866 koi8u_to_utf8 lag
	language_handler_in language_handler_out last_value lastval latin1_to_mic latin2_to_mic
	latin2_to_win1250 latin3_to_mic latin4_to_mic lcm lead left length lgamma like like_escape
	likejoinsel likesel line line_distance line_eq line_horizontal line_in line_interpt
	line_intersect line_out line_parallel line_perp line_recv line_send line_vertical ln lo_close
	lo_creat lo_create lo_export lo_from_bytea lo_get lo_import lo_lseek lo_lseek64 lo_open
	lo_put lo_tell lo_tell64 lo_truncate lo_truncate64 lo_unlink log log10 loread lower lower_inc
	lower_inf lowrite lpad lseg lseg_center lseg_distance lseg_eq lseg_ge lseg_gt lseg_horizontal
	lseg_in lseg_interpt lseg_intersect lseg_le lseg_length lseg_lt lseg_ne lseg_out lseg_parallel
	lseg_perp lseg_recv lseg_send lseg_vertical ltrim macaddr macaddr8 macaddr8_and macaddr8_cmp
	macaddr8_eq macaddr8_ge macaddr8_gt macaddr8_in macaddr8_le macaddr8_lt macaddr8_ne
	macaddr8_not macaddr8_or macaddr8_out macaddr8_recv macaddr8_send macaddr8_set7bit macaddr_and
	macaddr_cmp macaddr_eq macaddr_ge macaddr_gt macaddr_in macaddr_le macaddr_lt macaddr_ne
	macaddr_not macaddr_or macaddr_out macaddr_recv macaddr_send macaddr_sortsupport make_date
	make_interval make_time make_timestamp make_timestamptz makeaclitem masklen matchingjoinsel
	matchingsel max md5 mic_to_big5 mic_to_euc_cn mic_to_euc_jp mic_to_euc_kr mic_to_euc_tw
	mic_to_iso mic_to_koi8r mic_to_latin1 mic_to_latin2 mic_to_latin3 mic_to_latin4 mic_to_sjis
	mic_to_win1250 mic_to_win1251 mic_to_win866 min min_scale mod mode mode_final money
	mul_d_interval multirange multirange_adjacent_multirange multirange_adjacent_range
	multirange_after_multirange multirange_after_range multirange_agg_finalfn
	multirange_agg_transfn multirange_before_multirange multirange_before_range multirange_cmp
	multirange_contained_by_multirange multirange_contained_by_range multirange_contains_elem
	multirange_contains_multirange multirange_contains_range multirange_eq multirange_ge
	multirange_gist_compress multirange_gist_consistent multirange_gt multirange_in
	multirange_intersect multirange_intersect_agg_transfn multirange_le multirange_lt
	multirange_minus multirange_ne multirange_out multirange_overlaps_multirange
	multirange_overlaps_range multirange_overleft_multirange multirange_overleft_range
	multirange_overright_multirange multirange_overright_range multirange_recv multirange_send
	multirange_typanalyze multirange_union multirangesel mxid_age name nameconcatoid nameeq
	nameeqtext namege namegetext namegt namegttext nameiclike nameicnlike nameicregexeq
	nameicregexne namein namele nameletext namelike namelt namelttext namene namenetext
	namenlike nameout namerecv nameregexeq nameregexne namesend neqjoinsel neqsel netmask
	network network_cmp network_eq network_ge network_gt network_larger network_le network_lt
	network_ne network_overlap network_smaller network_sortsupport network_sub network_subeq
	network_subset_support network_sup network_supeq networkjoinsel networksel nextval
	nlikejoinsel nlikesel normalize notlike now npoints nth_value ntile num_nonnulls num_nulls
	numeric numeric_abs numeric_accum numeric_accum_inv numeric_add numeric_avg numeric_avg_accum
	numeric_avg_combine numeric_avg_deserialize numeric_avg_serialize numeric_cmp numeric_combine
	numeric_deserialize numeric_div numeric_div_trunc numeric_eq numeric_exp numeric_ge
	numeric_gt numeric_in numeric_inc numeric_larger numeric_le numeric_ln numeric_log
	numeric_lt numeric_mod numeric_mul numeric_ne numeric_out numeric_pl_pg_lsn numeric_poly_avg
	numeric_poly_combine numeric_poly_deserialize numeric_poly_serialize numeric_poly_stddev_pop
	numeric_poly_stddev_samp numeric_poly_sum numeric_poly_var_pop numeric_poly_var_samp
	numeric_power numeric_recv numeric_send numeric_serialize numeric_smaller numeric_sortsupport
	numeric_sqrt numeric_stddev_pop numeric_stddev_samp numeric_sub numeric_sum numeric_support
	numeric_uminus numeric_uplus numeric_var_pop numeric_var_samp numerictypmodin numerictypmodout
	nummultirange numnode numrange numrange_subdiff obj_description octet_length oid
	oideq oidge oidgt oidin oidlarger oidle oidlt oidne oidout oidrecv oidsend oidsmaller
	oidvectoreq oidvectorge oidvectorgt oidvectorin oidvectorle oidvectorlt oidvectorne
	oidvectorout oidvectorrecv oidvectorsend oidvectortypes on_pb on_pl on_ppath on_ps on_sb
	on_sl ordered_set_transition ordered_set_transition_multi overlaps overlay parse_ident
	path path_add path_add_pt path_contain_pt path_distance path_div_pt path_in path_inter
	path_length path_mul_pt path_n_eq path_n_ge path_n_gt path_n_le path_n_lt path_npoints
	path_out path_recv path_send path_sub_pt pclose percent_rank percent_rank_final
	percentile_cont percentile_cont_float8_final percentile_cont_float8_multi_final
	percentile_cont_interval_final percentile_cont_interval_multi_final
	percentile_disc percentile_disc_final percentile_disc_multi_final
	pg_advisory_lock pg_advisory_lock_shared pg_advisory_unlock pg_advisory_unlock_all
	pg_advisory_unlock_shared pg_advisory_xact_lock pg_advisory_xact_lock_shared
	pg_available_extension_versions pg_available_extensions pg_available_wal_summaries
	pg_backend_pid pg_backup_start pg_backup_stop pg_basetype pg_blocking_pids pg_cancel_backend
	pg_char_to_encoding pg_clear_attribute_stats pg_clear_relation_stats pg_client_encoding
	pg_collation_actual_version pg_collation_for pg_collation_is_visible pg_column_compression
	pg_column_is_updatable pg_column_size pg_column_toast_chunk_id pg_conf_load_time
	pg_config pg_control_checkpoint pg_control_init pg_control_recovery pg_control_system
	pg_conversion_is_visible pg_copy_logical_replication_slot pg_copy_physical_replication_slot
	pg_create_logical_replication_slot pg_create_physical_replication_slot pg_create_restore_point
	pg_current_logfile pg_current_snapshot pg_current_wal_flush_lsn pg_current_wal_insert_lsn
	pg_current_wal_lsn pg_current_xact_id pg_current_xact_id_if_assigned pg_cursor
	pg_database_collation_actual_version pg_database_size pg_ddl_command_in pg_ddl_command_out
	pg_ddl_command_recv pg_ddl_command_send pg_dependencies_in pg_dependencies_out
	pg_dependencies_recv pg_dependencies_send pg_describe_object pg_drop_replication_slot
	pg_encoding_max_length pg_encoding_to_char pg_event_trigger_ddl_commands
	pg_event_trigger_dropped_objects pg_event_trigger_table_rewrite_oid
	pg_event_trigger_table_rewrite_reason pg_export_snapshot pg_extension_config_dump
	pg_extension_update_paths pg_filenode_relation pg_function_is_visible
	pg_get_acl pg_get_aios pg_get_backend_memory_contexts pg_get_catalog_foreign_keys
	pg_get_constraintdef pg_get_expr pg_get_function_arg_default pg_get_function_arguments
	pg_get_function_identity_arguments pg_get_function_result pg_get_function_sqlbody
	pg_get_functiondef pg_get_indexdef pg_get_keywords pg_get_loaded_modules
	pg_get_multixact_members pg_get_object_address pg_get_partition_constraintdef
	pg_get_partkeydef pg_get_publication_tables pg_get_replica_identity_index
	pg_get_replication_slots pg_get_ruledef pg_get_sequence_data pg_get_serial_sequence
	pg_get_shmem_allocations pg_get_shmem_allocations_numa pg_get_statisticsobjdef
	pg_get_statisticsobjdef_columns pg_get_statisticsobjdef_expressions pg_get_triggerdef
	pg_get_userbyid pg_get_viewdef pg_get_wait_events pg_get_wal_replay_pause_state
	pg_get_wal_resource_managers pg_get_wal_summarizer_state pg_has_role pg_hba_file_rules
	pg_ident_file_mappings pg_identify_object pg_identify_object_as_address
	pg_import_system_collations pg_index_column_has_property pg_index_has_property
	pg_indexam_has_property pg_indexam_progress_phasename pg_indexes_size pg_input_error_info
	pg_input_is_valid pg_is_in_recovery pg_is_other_temp_schema pg_is_wal_replay_paused
	pg_isolation_test_session_is_blocked pg_jit_available pg_last_committed_xact
	pg_last_wal_receive_lsn pg_last_wal_replay_lsn pg_last_xact_replay_timestamp
	pg_listening_channels pg_lock_status pg_log_backend_memory_contexts pg_log_standby_snapshot
	pg_logical_emit_message pg_logical_slot_get_binary_changes pg_logical_slot_get_changes
	pg_logical_slot_peek_binary_changes pg_logical_slot_peek_changes pg_ls_archive_statusdir
	pg_ls_dir pg_ls_logdir pg_ls_logicalmapdir pg_ls_logicalsnapdir pg_ls_replslotdir
	pg_ls_summariesdir pg_ls_tmpdir pg_ls_waldir pg_lsn pg_lsn_cmp pg_lsn_eq pg_lsn_ge pg_lsn_gt
	pg_lsn_hash pg_lsn_hash_extended pg_lsn_in pg_lsn_larger pg_lsn_le pg_lsn_lt pg_lsn_mi
	pg_lsn_mii pg_lsn_ne pg_lsn_out pg_lsn_pli pg_lsn_recv pg_lsn_send pg_lsn_smaller
	pg_mcv_list_in pg_mcv_list_items pg_mcv_list_out pg_mcv_list_recv pg_mcv_list_send
	pg_my_temp_schema pg_ndistinct_in pg_ndistinct_out pg_ndistinct_recv pg_ndistinct_send
	pg_nextoid pg_node_tree_in pg_node_tree_out pg_node_tree_recv pg_node_tree_send
	pg_notification_queue_usage pg_notify pg_numa_available pg_opclass_is_visible
	pg_operator_is_visible pg_opfamily_is_visible pg_options_to_table pg_partition_ancestors
	pg_partition_root pg_partition_tree pg_postmaster_start_time pg_prepared_statement
	pg_prepared_xact pg_promote pg_read_binary_file pg_read_file pg_relation_filenode
	pg_relation_filepath pg_relation_is_publishable pg_relation_is_updatable pg_relation_size
	pg_reload_conf pg_replication_origin_advance pg_replication_origin_create
	pg_replication_origin_drop pg_replication_origin_oid pg_replication_origin_progress
	pg_replication_origin_session_is_setup pg_replication_origin_session_progress
	pg_replication_origin_session_reset pg_replication_origin_session_setup
	pg_replication_origin_xact_reset pg_replication_origin_xact_setup
	pg_replication_slot_advance pg_restore_attribute_stats pg_restore_relation_stats
	pg_rotate_logfile pg_safe_snapshot_blocking_pids pg_sequence_last_value
	pg_sequence_parameters pg_settings_get_flags pg_show_all_file_settings pg_show_all_settings
	pg_show_replication_origin_status pg_size_bytes pg_size_pretty pg_sleep pg_sleep_for
	pg_sleep_until pg_snapshot_in pg_snapshot_out pg_snapshot_recv pg_snapshot_send
	pg_snapshot_xip pg_snapshot_xmax pg_snapshot_xmin pg_split_walfile_name pg_stat_clear_snapshot
	pg_stat_file pg_stat_force_next_flush pg_stat_get_activity pg_stat_get_analyze_count
	pg_stat_get_archiver pg_stat_get_autoanalyze_count pg_stat_get_autovacuum_count
	pg_stat_get_backend_activity pg_stat_get_backend_activity_start pg_stat_get_backend_client_addr
	pg_stat_get_backend_client_port pg_stat_get_backend_dbid pg_stat_get_backend_idset
	pg_stat_get_backend_io pg_stat_get_backend_pid pg_stat_get_backend_start
	pg_stat_get_backend_subxact pg_stat_get_backend_userid pg_stat_get_backend_wait_event
	pg_stat_get_backend_wait_event_type pg_stat_get_backend_wal pg_stat_get_backend_xact_start
	pg_stat_get_bgwriter_buf_written_clean pg_stat_get_bgwriter_maxwritten_clean
	pg_stat_get_bgwriter_stat_reset_time pg_stat_get_blocks_fetched
	pg_stat_get_blocks_hit pg_stat_get_buf_alloc pg_stat_get_checkpointer_buffers_written
	pg_stat_get_checkpointer_num_performed pg_stat_get_checkpointer_num_requested
	pg_stat_get_checkpointer_num_timed pg_stat_get_checkpointer_restartpoints_performed
	pg_stat_get_checkpointer_restartpoints_requested pg_stat_get_checkpointer_restartpoints_timed
	pg_stat_get_checkpointer_slru_written pg_stat_get_checkpointer_stat_reset_time
	pg_stat_get_checkpointer_sync_time pg_stat_get_checkpointer_write_time
	pg_stat_get_db_active_time pg_stat_get_db_blk_read_time pg_stat_get_db_blk_write_time
	pg_stat_get_db_blocks_fetched pg_stat_get_db_blocks_hit pg_stat_get_db_checksum_failures
	pg_stat_get_db_checksum_last_failure pg_stat_get_db_conflict_all
	pg_stat_get_db_conflict_bufferpin pg_stat_get_db_conflict_lock
	pg_stat_get_db_conflict_logicalslot pg_stat_get_db_conflict_snapshot
	pg_stat_get_db_conflict_startup_deadlock pg_stat_get_db_conflict_tablespace
	pg_stat_get_db_deadlocks pg_stat_get_db_idle_in_transaction_time pg_stat_get_db_numbackends
	pg_stat_get_db_parallel_workers_launched pg_stat_get_db_parallel_workers_to_launch
	pg_stat_get_db_session_time pg_stat_get_db_sessions pg_stat_get_db_sessions_abandoned
	pg_stat_get_db_sessions_fatal pg_stat_get_db_sessions_killed pg_stat_get_db_stat_reset_time
	pg_stat_get_db_temp_bytes pg_stat_get_db_temp_files pg_stat_get_db_tuples_deleted
	pg_stat_get_db_tuples_fetched pg_stat_get_db_tuples_inserted pg_stat_get_db_tuples_returned
	pg_stat_get_db_tuples_updated pg_stat_get_db_xact_commit pg_stat_get_db_xact_rollback
	pg_stat_get_dead_tuples pg_stat_get_function_calls pg_stat_get_function_self_time
	pg_stat_get_function_total_time pg_stat_get_ins_since_vacuum pg_stat_get_io
	pg_stat_get_last_analyze_time pg_stat_get_last_autoanalyze_time
	pg_stat_get_last_autovacuum_time pg_stat_get_last_vacuum_time pg_stat_get_lastscan
	pg_stat_get_live_tuples pg_stat_get_mod_since_analyze pg_stat_get_numscans
	pg_stat_get_progress_info pg_stat_get_recovery_prefetch pg_stat_get_replication_slot
	pg_stat_get_slru pg_stat_get_snapshot_timestamp pg_stat_get_subscription
	pg_stat_get_subscription_stats pg_stat_get_total_analyze_time
	pg_stat_get_total_autoanalyze_time pg_stat_get_total_autovacuum_time
	pg_stat_get_total_vacuum_time pg_stat_get_tuples_deleted pg_stat_get_tuples_fetched
	pg_stat_get_tuples_hot_updated pg_stat_get_tuples_inserted pg_stat_get_tuples_newpage_updated
	pg_stat_get_tuples_returned pg_stat_get_tuples_updated pg_stat_get_vacuum_count pg_stat_get_wal
	pg_stat_get_wal_receiver pg_stat_get_wal_senders pg_stat_get_xact_blocks_fetched
	pg_stat_get_xact_blocks_hit pg_stat_get_xact_function_calls pg_stat_get_xact_function_self_time
	pg_stat_get_xact_function_total_time pg_stat_get_xact_numscans pg_stat_get_xact_tuples_deleted
	pg_stat_get_xact_tuples_fetched pg_stat_get_xact_tuples_hot_updated
	pg_stat_get_xact_tuples_inserted pg_stat_get_xact_tuples_newpage_updated
	pg_stat_get_xact_tuples_returned pg_stat_get_xact_tuples_updated pg_stat_have_stats
	pg_stat_reset pg_stat_reset_backend_stats pg_stat_reset_replication_slot pg_stat_reset_shared
	pg_stat_reset_single_function_counters pg_stat_reset_single_table_counters
	pg_stat_reset_slru pg_stat_reset_subscription_stats pg_statistics_obj_is_visible
	pg_stop_making_pinned_objects pg_switch_wal pg_sync_replication_slots pg_table_is_visible
	pg_table_size pg_tablespace_databases pg_tablespace_location pg_tablespace_size
	pg_terminate_backend pg_timezone_abbrevs_abbrevs pg_timezone_abbrevs_zone pg_timezone_names
	pg_total_relation_size pg_trigger_depth pg_try_advisory_lock pg_try_advisory_lock_shared
	pg_try_advisory_xact_lock pg_try_advisory_xact_lock_shared pg_ts_config_is_visible
	pg_ts_dict_is_visible pg_ts_parser_is_visible pg_ts_template_is_visible pg_type_is_visible
	pg_typeof pg_visible_in_snapshot pg_wal_lsn_diff pg_wal_replay_pause pg_wal_replay_resume
	pg_wal_summary_contents pg_walfile_name pg_walfile_name_offset pg_xact_commit_timestamp
	pg_xact_commit_timestamp_origin pg_xact_status phraseto_tsquery pi plainto_tsquery
	plpgsql_call_handler plpgsql_inline_handler plpgsql_validator point point_above point_add
	point_below point_distance point_div point_eq point_horiz point_in point_left point_mul
	point_ne point_out point_recv point_right point_send point_sub point_vert poly_above
	poly_below poly_center poly_contain poly_contain_pt poly_contained poly_distance poly_in
	poly_left poly_npoints poly_out poly_overabove poly_overbelow poly_overlap poly_overleft
	poly_overright poly_recv poly_right poly_same poly_send polygon popen position positionjoinsel
	positionsel postgresql_fdw_validator pow power prefixjoinsel prefixsel prsd_end prsd_headline
	prsd_lextype prsd_nexttoken prsd_start pt_contained_circle pt_contained_poly query_to_xml
	query_to_xml_and_xmlschema query_to_xmlschema querytree quote_ident quote_literal
	quote_nullable radians radius random random_normal range_adjacent range_adjacent_multirange
	range_after range_after_multirange range_agg range_agg_finalfn range_agg_transfn range_before
	range_before_multirange range_cmp range_contained_by range_contained_by_multirange
	range_contains range_contains_elem range_contains_elem_support range_contains_multirange
	range_eq range_ge range_gist_consistent range_gist_penalty range_gist_picksplit
	range_gist_same range_gist_union range_gt range_in range_intersect range_intersect_agg
	range_intersect_agg_transfn range_le range_lt range_merge range_minus range_ne range_out
	range_overlaps range_overlaps_multirange range_overleft range_overleft_multirange
	range_overright range_overright_multirange range_recv range_send range_sortsupport
	range_typanalyze range_union rangesel rank rank_final raw_array_subscript_handler record_eq
	record_ge record_gt record_image_eq record_image_ge record_image_gt record_image_le
	record_image_lt record_image_ne record_in record_larger record_le record_lt record_ne
	record_out record_recv record_send record_smaller regclass regclassin regclassout
	regclassrecv regclasssend regcollationin regcollationout regcollationrecv regcollationsend
	regconfigin regconfigout regconfigrecv regconfigsend regdictionaryin regdictionaryout
	regdictionaryrecv regdictionarysend regexeqjoinsel regexeqsel regexnejoinsel regexnesel
	regexp_count regexp_instr regexp_like regexp_match regexp_matches regexp_replace
	regexp_split_to_array regexp_split_to_table regexp_substr regnamespacein regnamespaceout
	regnamespacerecv regnamespacesend regoperatorin regoperatorout regoperatorrecv regoperatorsend
	regoperin regoperout regoperrecv regopersend regprocedurein regprocedureout regprocedurerecv
	regproceduresend regprocin regprocout regprocrecv regprocsend regr_avgx regr_avgy regr_count
	regr_intercept regr_r2 regr_slope regr_sxx regr_sxy regr_syy regrolein regroleout regrolerecv
	regrolesend regtypein regtypeout regtyperecv regtypesend repeat replace reverse right round
	row_number row_security_active row_to_json rpad rtrim satisfies_hash_partition scalargejoinsel
	scalargesel scalargtjoinsel scalargtsel scalarlejoinsel scalarlesel scalarltjoinsel
	scalarltsel scale schema_to_xml schema_to_xml_and_xmlschema schema_to_xmlschema session_user
	set_bit set_byte set_config set_masklen setseed setval setweight sha224 sha256 sha384 sha512
	shell_in shell_out shift_jis_2004_to_euc_jis_2004 shift_jis_2004_to_utf8 shobj_description sign
	similar_escape similar_to_escape sin sind sinh sjis_to_euc_jp sjis_to_mic sjis_to_utf8 slope
	spg_bbox_quad_config spg_box_quad_choose spg_box_quad_config spg_box_quad_inner_consistent
	spg_box_quad_leaf_consistent spg_box_quad_picksplit spg_kd_choose spg_kd_config
	spg_kd_inner_consistent spg_kd_picksplit spg_poly_quad_compress spg_quad_choose spg_quad_config
	spg_quad_inner_consistent spg_quad_leaf_consistent spg_quad_picksplit spg_range_quad_choose
	spg_range_quad_config spg_range_quad_inner_consistent spg_range_quad_leaf_consistent
	spg_range_quad_picksplit spg_text_choose spg_text_config spg_text_inner_consistent
	spg_text_leaf_consistent spg_text_picksplit spghandler split_part sqrt starts_with
	statement_timestamp stddev stddev_pop stddev_samp string_agg string_agg_combine
	string_agg_deserialize string_agg_finalfn string_agg_serialize
	string_agg_transfn string_to_array string_to_table strip strpos substr substring sum
	suppress_redundant_updates_trigger system system_user table_am_handler_in table_am_handler_out
	table_to_xml table_to_xml_and_xmlschema table_to_xmlschema tan tand tanh text text_ge
	text_gt text_larger text_le text_lt text_pattern_ge text_pattern_gt text_pattern_le
	text_pattern_lt text_smaller text_starts_with_support textanycat textcat texteq
	texteqname textgename textgtname texticlike texticlike_support texticnlike texticregexeq
	texticregexeq_support texticregexne textin textlen textlename textlike textlike_support
	textltname textne textnename textnlike textout textrecv textregexeq textregexeq_support
	textregexne textsend thesaurus_init thesaurus_lexize tideq tidge tidgt tidin tidlarger
	tidle tidlt tidne tidout tidrecv tidsend tidsmaller time time_cmp time_eq time_ge
	time_gt time_hash time_hash_extended time_in time_larger time_le time_lt time_mi_interval
	time_mi_time time_ne time_out time_pl_interval time_recv time_send time_smaller time_support
	timedate_pl timeofday timestamp timestamp_cmp timestamp_cmp_date timestamp_cmp_timestamptz
	timestamp_eq timestamp_eq_date timestamp_eq_timestamptz timestamp_ge timestamp_ge_date
	timestamp_ge_timestamptz timestamp_gt timestamp_gt_date timestamp_gt_timestamptz timestamp_hash
	timestamp_hash_extended timestamp_in timestamp_larger timestamp_le timestamp_le_date
	timestamp_le_timestamptz timestamp_lt timestamp_lt_date timestamp_lt_timestamptz timestamp_mi
	timestamp_mi_interval timestamp_ne timestamp_ne_date timestamp_ne_timestamptz timestamp_out
	timestamp_pl_interval timestamp_recv timestamp_send timestamp_skipsupport timestamp_smaller
	timestamp_sortsupport timestamp_support timestamptypmodin timestamptypmodout timestamptz
	timestamptz_cmp timestamptz_cmp_date timestamptz_cmp_timestamp timestamptz_eq
	timestamptz_eq_date timestamptz_eq_timestamp timestamptz_ge timestamptz_ge_date
	timestamptz_ge_timestamp timestamptz_gt timestamptz_gt_date timestamptz_gt_timestamp
	timestamptz_hash timestamptz_hash_extended timestamptz_in timestamptz_larger timestamptz_le
	timestamptz_le_date timestamptz_le_timestamp timestamptz_lt timestamptz_lt_date
	timestamptz_lt_timestamp timestamptz_mi timestamptz_mi_interval timestamptz_ne
	timestamptz_ne_date timestamptz_ne_timestamp timestamptz_out timestamptz_pl_interval
	timestamptz_recv timestamptz_send timestamptz_smaller timestamptztypmodin timestamptztypmodout
	timetypmodin timetypmodout timetz timetz_cmp timetz_eq timetz_ge timetz_gt timetz_hash
	timetz_hash_extended timetz_in timetz_larger timetz_le timetz_lt timetz_mi_interval
	timetz_ne timetz_out timetz_pl_interval timetz_recv timetz_send timetz_smaller timetzdate_pl
	timetztypmodin timetztypmodout timezone to_ascii to_bin to_char to_date to_hex to_json to_jsonb
	to_number to_oct to_regclass to_regcollation to_regnamespace to_regoper to_regoperator
	to_regproc to_regprocedure to_regrole to_regtype to_regtypemod to_timestamp to_tsquery
	to_tsvector transaction_timestamp translate trigger_in trigger_out trim_array trim_scale
	trunc ts_debug ts_delete ts_filter ts_headline ts_lexize ts_match_qv ts_match_tq ts_match_tt
	ts_match_vq ts_parse ts_rank ts_rank_cd ts_rewrite ts_stat ts_token_type ts_typanalyze
	tsm_handler_in tsm_handler_out tsmatchjoinsel tsmatchsel tsmultirange tsq_mcontained
	tsq_mcontains tsquery_and tsquery_cmp tsquery_eq tsquery_ge tsquery_gt tsquery_le tsquery_lt
	tsquery_ne tsquery_not tsquery_or tsquery_phrase tsqueryin tsqueryout tsqueryrecv tsquerysend
	tsrange tsrange_subdiff tstzmultirange tstzrange tstzrange_subdiff tsvector_cmp tsvector_concat
	tsvector_eq tsvector_ge tsvector_gt tsvector_le tsvector_lt tsvector_ne tsvector_to_array
	tsvector_update_trigger tsvector_update_trigger_column tsvectorin tsvectorout tsvectorrecv
	tsvectorsend txid_current txid_current_if_assigned txid_current_snapshot txid_snapshot_in
	txid_snapshot_out txid_snapshot_recv txid_snapshot_send txid_snapshot_xip txid_snapshot_xmax
	txid_snapshot_xmin txid_status txid_visible_in_snapshot uhc_to_utf8 unicode_assigned
	unicode_version unique_key_recheck unistr unknownin unknownout unknownrecv unknownsend unnest
	upper upper_inc upper_inf utf8_to_big5 utf8_to_euc_cn utf8_to_euc_jis_2004 utf8_to_euc_jp
	utf8_to_euc_kr utf8_to_euc_tw utf8_to_gb18030 utf8_to_gbk utf8_to_iso8859 utf8_to_iso8859_1
	utf8_to_johab utf8_to_koi8r utf8_to_koi8u utf8_to_shift_jis_2004 utf8_to_sjis utf8_to_uhc
	utf8_to_win uuid_cmp uuid_eq uuid_extract_timestamp uuid_extract_version uuid_ge uuid_gt
	uuid_hash uuid_hash_extended uuid_in uuid_le uuid_lt uuid_ne uuid_out uuid_recv uuid_send
	uuid_skipsupport uuid_sortsupport uuidv4 uuidv7 var_pop var_samp varbit varbit_in varbit_out
	varbit_recv varbit_send varbit_support varbitcmp varbiteq varbitge varbitgt varbitle
	varbitlt varbitne varbittypmodin varbittypmodout varchar varchar_support varcharin varcharout
	varcharrecv varcharsend varchartypmodin varchartypmodout variance version void_in void_out
	void_recv void_send websearch_to_tsquery width width_bucket win1250_to_latin2 win1250_to_mic
	win1251_to_iso win1251_to_koi8r win1251_to_mic win1251_to_win866 win866_to_iso win866_to_koi8r
	win866_to_mic win866_to_win1251 win_to_utf8 window_cume_dist_support window_dense_rank_support
	window_ntile_support window_percent_rank_support window_rank_support window_row_number_support
	xid xid8_larger xid8_smaller xid8cmp xid8eq xid8ge xid8gt xid8in xid8le xid8lt xid8ne xid8out
	xid8recv xid8send xideq xideqint4 xidin xidneq xidneqint4 xidout xidrecv xidsend xml xml_in
	xml_is_well_formed xml_is_well_formed_content xml_is_well_formed_document xml_out xml_recv
	xml_send xmlagg xmlcomment xmlconcat2 xmlexists xmltext xmlvalidate xpath xpath_exists`)
