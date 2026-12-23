package pgmigrate

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgparser "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// libpgQueryWalk is the tests' reading of a migration with libpg_query: the kind of each statement
// its parse tree names, in the reader's types, and the function each FuncCall of it calls. It reads
// the body of each do block and of each function of language plpgsql through go-pgquery's
// ParsePlPgSqlToJSON and the SQL of each execute template it can read, as ReadStatements reads
// them. Its own tables say which node is which kind and which relations a statement writes and
// reads; it shares with the reader only the lexer, with which it finds an assignment's target, and
// formatTemplate, which writes a template's placeholders and integers.
type libpgQueryWalk struct {
	statements []Statement
	// sqlBodies holds the index in statements of each CreateFunction whose body libpg_query holds
	// parsed (begin atomic), which has no as text to compare.
	sqlBodies map[int]bool
	// calls is the last name of each FuncCall, lower case, or the placeholder a name stands for.
	calls []string
	// placeholders maps each identifier an execute template's placeholder was replaced by to the
	// placeholder, while the walk reads that template.
	placeholders map[string]string
	replaced     int
	// datums is the PL/pgSQL function's datumTypes, while the walk reads its body.
	datums map[string][]string
	// parsed is the text libpg_query parsed, whose byte offsets its nodes' locations are (parsing).
	parsed string
}

// libpgQueryRead walks sql (libpgQueryWalk).
func libpgQueryRead(sql string) (*libpgQueryWalk, error) {
	w := &libpgQueryWalk{sqlBodies: map[int]bool{}}
	return w, w.sql(sql)
}

// libpgQueryStatements is the statements libpgQueryRead reads of sql.
func libpgQueryStatements(sql string) ([]Statement, error) {
	w, err := libpgQueryRead(sql)
	return w.statements, err
}

func (w *libpgQueryWalk) sql(text string) error {
	defer w.parsing(text)()
	tree, err := parseTree(text)
	if err != nil {
		return fmt.Errorf("libpg_query refuses the text whose first line is %q: %w", firstLine(text), err)
	}
	nodes, ok := statementsOf(text, tree)
	if !ok {
		return fmt.Errorf("libpg_query's statement locations do not fit the text whose first line is %q", firstLine(text))
	}
	for i, raw := range tree.GetStmts() {
		start, end := int(raw.GetStmtLocation()), len(text)
		if raw.GetStmtLen() > 0 {
			end = start + int(raw.GetStmtLen())
		}
		if err := w.statement(nodes[i], text[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// judgedKind is the template rule's list: a placeholder of a statement of any kind but these
// stands only where the reader keeps it as a name, or the statement is DynamicSQL.
func judgedKind(st Statement) bool {
	switch st.(type) {
	case DML, TableStatement, Truncate, NoTable, CreateType:
		return false
	}
	return true
}

// emit adds st to the statements. Inside a template a statement of a judged kind whose scope holds
// a placeholder that is none of allowed, the names its kind keeps, is DynamicSQL.
func (w *libpgQueryWalk) emit(st Statement, scope []protoreflect.Message, allowed ...string) {
	if w.placeholders != nil && judgedKind(st) {
		held := map[string]bool{}
		for _, m := range scope {
			placeholdersIn(m, w.placeholders, held)
		}
		for _, name := range allowed {
			delete(held, name)
		}
		if len(held) != 0 {
			st = DynamicSQL{}
		}
	}
	w.statements = append(w.statements, st)
}

// placeholdersIn adds to held each identifier of placeholders that a string of m is.
func placeholdersIn(m protoreflect.Message, placeholders map[string]string, held map[string]bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Message() != nil:
			for i := range v.List().Len() {
				placeholdersIn(v.List().Get(i).Message(), placeholders, held)
			}
		case fd.IsList() || fd.IsMap():
		case fd.Message() != nil:
			placeholdersIn(v.Message(), placeholders, held)
		case fd.Kind() == protoreflect.StringKind:
			if _, ok := placeholders[v.String()]; ok {
				held[v.String()] = true
			}
		}
		return true
	})
}

// visitMessages calls visit with m and each message under it, depth first.
func visitMessages(m protoreflect.Message, visit func(protoreflect.Message)) {
	visit(m)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Message() != nil:
			for i := range v.List().Len() {
				visitMessages(v.List().Get(i).Message(), visit)
			}
		case fd.IsList() || fd.IsMap():
		case fd.Message() != nil:
			visitMessages(v.Message(), visit)
		}
		return true
	})
}

// funcCalls adds the last name of each FuncCall of m that a caller writes as a call, in the order
// of their locations: the grammar's COERCE_SQL_SYNTAX calls and the escape helpers it adds for
// similar to and like are syntax, not calls.
func (w *libpgQueryWalk) funcCalls(m protoreflect.Message) []string {
	var found []*pg_query.FuncCall
	visitMessages(m, func(m protoreflect.Message) {
		if call, ok := m.Interface().(*pg_query.FuncCall); ok {
			found = append(found, call)
		}
	})
	slices.SortStableFunc(found, func(a, b *pg_query.FuncCall) int { return int(a.Location - b.Location) })
	var names []string
	for _, call := range found {
		name := strings.ToLower(call.Funcname[len(call.Funcname)-1].GetString_().GetSval())
		if call.Funcformat == pg_query.CoercionForm_COERCE_SQL_SYNTAX || name == "similar_to_escape" || name == "like_escape" {
			continue
		}
		for _, part := range call.Funcname {
			if kind, ok := w.placeholders[part.GetString_().GetSval()]; ok {
				name = kind
			}
		}
		names = append(names, name)
	}
	return names
}

// settingCalls adds, for each call of set_config in m whose first argument is a guarded setting's
// name or not one plain single-quoted string constant, the NoTable that refuses it, which
// sameReadings compares apart from the statements' order (unplaced). libpg_query gives an E'…', a
// dollar quote and joined constants the same value as a plain constant, so the constant is read as
// the parsed text writes it, at its location.
func (w *libpgQueryWalk) settingCalls(m protoreflect.Message) {
	visitMessages(m, func(m protoreflect.Message) {
		call, ok := m.Interface().(*pg_query.FuncCall)
		if !ok || call.Funcname[len(call.Funcname)-1].GetString_().GetSval() != "set_config" {
			return
		}
		setting := eitherSetting
		if len(call.Args) > 0 {
			if constant := call.Args[0].GetAConst(); constant.GetSval() != nil && int(constant.Location) < len(w.parsed) {
				if tokens, err := lexedTokens(w.parsed[constant.Location:]); err == nil && len(tokens) > 0 {
					if value, ok := plainStringValue(w.parsed[int(constant.Location)+tokens[0].start : int(constant.Location)+tokens[0].end]); ok {
						setting = strings.ToLower(value)
					}
				}
			}
		}
		if refusal := settingRefusal("a set_config", setting); refusal != "" {
			w.statements = append(w.statements, NoTable{refusal: refusal, unplaced: true})
		}
	})
}

// keywordSettings are the names PostgreSQL's grammar gives the settings a keyword form writes (set
// time zone, set names, set role, set session authorization, set xml option, set transaction, set
// session characteristics, set transaction snapshot), lower case, none of which a rule guards.
var keywordSettings = map[string]bool{
	"timezone": true, "client_encoding": true, "role": true, "session_authorization": true, "xmloption": true,
	"transaction": true, "session characteristics": true, "transaction snapshot": true,
}

// settingOf is the setting name, a set's, a reset's, an alter role's or database's or a function's
// set option's in text, changes, as the reader's refusal reads it: name where text writes it as one
// plain unquoted identifier, plpgsql.variable_conflict where text writes it as two, search_path
// where set schema writes it, a keyword form's name (keywordSettings), and eitherSetting for any
// other qualified name, a quoted one and one a template's placeholder stands for.
func (w *libpgQueryWalk) settingOf(text, name string) string {
	parts := strings.Split(name, ".")
	for _, part := range parts {
		if _, ok := w.placeholders[part]; ok {
			return eitherSetting
		}
	}
	tokens, _ := lexedTokens(text)
	written := func(words ...string) bool {
	next:
		for i := range tokens {
			for k, word := range words {
				if wordAt(text, tokens, i+2*k) != word || k > 0 && !punctAt(text, tokens, i+2*k-1, ".") {
					continue next
				}
			}
			return true
		}
		return false
	}
	lower := strings.ToLower(name)
	switch {
	case name == variableConflict && written("plpgsql", "variable_conflict"):
		return variableConflict
	case len(parts) > 1:
		return eitherSetting
	case name == lower && written(name):
		return name
	case name == "search_path" && written("schema"):
		return name
	case keywordSettings[lower]:
		return lower
	}
	return eitherSetting
}

// setRefusal is the refusal of s, a set or a reset whose text is text, as the reader's (stmt.setting).
func (w *libpgQueryWalk) setRefusal(s *pg_query.VariableSetStmt, text string) string {
	switch s.Kind {
	case pg_query.VariableSetKind_VAR_RESET_ALL:
		return settingRefusal("a reset all", eitherSetting)
	case pg_query.VariableSetKind_VAR_RESET:
		return settingRefusal("a reset", w.settingOf(text, s.Name))
	}
	how := "a set"
	tokens, _ := lexedTokens(text)
	switch after := wordAt(text, tokens, 2); {
	case s.IsLocal:
		how += " local"
	case wordAt(text, tokens, 1) == "session" && after != "authorization" && after != "characteristics":
		how += " session"
	}
	return settingRefusal(how, w.settingOf(text, s.Name))
}

// settingsChange is the refusal of s, an alter role's or database's set or reset whose text is
// text and whose words are how, as the reader's (stmt.settingsChange).
func (w *libpgQueryWalk) settingsChange(how string, s *pg_query.VariableSetStmt, text string) string {
	switch s.Kind {
	case pg_query.VariableSetKind_VAR_RESET_ALL:
		return settingRefusal(how+" … reset all", eitherSetting)
	case pg_query.VariableSetKind_VAR_RESET:
		return settingRefusal(how+" … reset", w.settingOf(text, s.Name))
	}
	return settingRefusal(how+" … set", w.settingOf(text, s.Name))
}

// functionSettings is the refusal of a function's or a procedure's own set options, options, whose
// text is text, as the reader's: the first of them that changes a guarded setting, a reset all
// left aside.
func (w *libpgQueryWalk) functionSettings(options []*pg_query.Node, text string) string {
	for _, node := range options {
		option := node.GetDefElem()
		set := option.GetArg().GetVariableSetStmt()
		if option.GetDefname() != "set" || set == nil || set.Kind == pg_query.VariableSetKind_VAR_RESET_ALL {
			continue
		}
		if refusal := functionSettingRefusal(w.settingOf(text, set.Name)); refusal != "" {
			return refusal
		}
	}
	return ""
}

// parsing makes text the text the walk's locations are read in until the returned func runs.
func (w *libpgQueryWalk) parsing(text string) func() {
	outer := w.parsed
	w.parsed = text
	return func() { w.parsed = outer }
}

func (w *libpgQueryWalk) name(parts ...string) RelationName {
	parts = slices.DeleteFunc(parts, func(p string) bool { return p == "" })
	for _, part := range parts {
		if kind, ok := w.placeholders[part]; ok {
			return RelationName{Placeholder: kind}
		}
	}
	if len(parts) == 0 {
		return RelationName{}
	}
	n := RelationName{Name: parts[len(parts)-1]}
	if len(parts) > 1 {
		n.Schema = parts[len(parts)-2]
	}
	if n.Schema == "public" {
		n.Schema = ""
	}
	return n
}

func (w *libpgQueryWalk) rangeVar(rv *pg_query.RangeVar) RelationName {
	return w.name(rv.GetSchemaname(), rv.GetRelname())
}

// temporary says whether rv names a temporary table: TEMP written, or a name in pg_temp.
func temporary(rv *pg_query.RangeVar) bool {
	return rv.GetRelpersistence() == "t" || rv.GetSchemaname() == "pg_temp"
}

func rangeVarParts(rv *pg_query.RangeVar) []string {
	return []string{rv.GetSchemaname(), rv.GetRelname()}
}

func stringParts(list []*pg_query.Node) []string {
	var parts []string
	for _, item := range list {
		parts = append(parts, item.GetString_().GetSval())
	}
	return parts
}

func (w *libpgQueryWalk) names(list []*pg_query.Node) RelationName {
	return w.name(stringParts(list)...)
}

// objectParts is the name parts of a drop's, a rename's or a comment's object node.
func objectParts(object *pg_query.Node) []string {
	switch o := object.GetNode().(type) {
	case *pg_query.Node_List:
		return stringParts(o.List.Items)
	case *pg_query.Node_TypeName:
		return stringParts(o.TypeName.Names)
	case *pg_query.Node_ObjectWithArgs:
		return stringParts(o.ObjectWithArgs.Objname)
	case *pg_query.Node_String_:
		return []string{o.String_.Sval}
	}
	return nil
}

// typeIdentity is a parameter's type as CreateFunction.Args writes it.
func typeIdentity(tn *pg_query.TypeName) string {
	parts := stringParts(tn.Names)
	if len(parts) == 2 && (parts[0] == "pg_catalog" || parts[0] == "public") {
		parts = parts[1:]
	}
	s := strings.Join(parts, ".")
	if tn.PctType {
		s += "%type"
	}
	if len(tn.ArrayBounds) != 0 {
		s += "[]"
	}
	return s
}

// lastTypeName is a column's type as AddedColumn.Type writes it, or with its modifier as
// AlterColumnType.Type writes it.
func lastTypeName(tn *pg_query.TypeName, modifier bool) string {
	s := tn.Names[len(tn.Names)-1].GetString_().GetSval()
	if modifier && len(tn.Typmods) != 0 {
		var mods []string
		for _, mod := range tn.Typmods {
			mods = append(mods, strconv.Itoa(int(mod.GetAConst().GetIval().GetIval())))
		}
		s += "(" + strings.Join(mods, ",") + ")"
	}
	if len(tn.ArrayBounds) != 0 {
		s += "[]"
	}
	return s
}

// statement reads one statement node, whose text is text.
func (w *libpgQueryWalk) statement(node *pg_query.Node, text string) error {
	w.calls = append(w.calls, w.funcCalls(node.ProtoReflect())...)
	defer w.settingCalls(node.ProtoReflect())
	whole := []protoreflect.Message{node.ProtoReflect()}
	switch n := node.GetNode().(type) {
	case *pg_query.Node_SelectStmt:
		if into := n.SelectStmt.GetIntoClause(); into != nil {
			w.emit(CreateTable{Table: w.rangeVar(into.Rel), Temporary: temporary(into.Rel)}, whole, rangeVarParts(into.Rel)...)
			break
		}
		w.emit(w.dml(node), whole)
	case *pg_query.Node_InsertStmt, *pg_query.Node_UpdateStmt, *pg_query.Node_DeleteStmt, *pg_query.Node_MergeStmt, *pg_query.Node_CallStmt:
		w.emit(w.dml(node), whole)
	case *pg_query.Node_CreateStmt:
		s := n.CreateStmt
		st := CreateTable{Table: w.rangeVar(s.Relation), Partitioned: s.Partspec != nil, IfNotExists: s.IfNotExists, Temporary: temporary(s.Relation)}
		for _, parent := range s.InhRelations {
			if s.Partbound != nil {
				st.PartitionOf = w.rangeVar(parent.GetRangeVar())
				continue
			}
			st.Inherits = append(st.Inherits, w.rangeVar(parent.GetRangeVar()))
		}
		w.emit(st, whole, rangeVarParts(s.Relation)...)
	case *pg_query.Node_CreateTableAsStmt:
		s := n.CreateTableAsStmt
		if s.Objtype == pg_query.ObjectType_OBJECT_MATVIEW {
			w.emit(Unclassified{}, whole)
			break
		}
		w.emit(CreateTable{Table: w.rangeVar(s.Into.Rel), IfNotExists: s.IfNotExists, Temporary: temporary(s.Into.Rel)}, whole, rangeVarParts(s.Into.Rel)...)
	case *pg_query.Node_ViewStmt:
		view := n.ViewStmt.View
		w.emit(NoTable{refusal: relationRefusal("creates", w.rangeVar(view), temporary(view))}, whole)
	case *pg_query.Node_IndexStmt:
		s := n.IndexStmt
		w.emit(IndexBuildStatement{
			Table: w.rangeVar(s.Relation), Index: w.name(s.Idxname),
			Unique: s.Unique, Concurrent: s.Concurrent, Only: !s.Relation.Inh,
		}, whole, append(rangeVarParts(s.Relation), s.Idxname)...)
	case *pg_query.Node_DropStmt:
		w.drop(n.DropStmt, whole)
	case *pg_query.Node_ReindexStmt:
		s := n.ReindexStmt
		switch s.Kind {
		case pg_query.ReindexObjectType_REINDEX_OBJECT_TABLE:
			w.emit(ReindexTable{Table: w.rangeVar(s.Relation)}, whole, rangeVarParts(s.Relation)...)
		case pg_query.ReindexObjectType_REINDEX_OBJECT_INDEX:
			w.emit(ReindexIndex{Index: w.rangeVar(s.Relation)}, whole, rangeVarParts(s.Relation)...)
		default:
			w.emit(Unclassified{}, whole)
		}
	case *pg_query.Node_ClusterStmt:
		s := n.ClusterStmt
		if s.Relation == nil {
			w.emit(Unclassified{}, whole)
			break
		}
		w.emit(ClusterTable{Table: w.rangeVar(s.Relation), Index: w.name(s.Indexname)}, whole, rangeVarParts(s.Relation)...)
	case *pg_query.Node_RenameStmt:
		w.rename(n.RenameStmt, whole)
	case *pg_query.Node_AlterObjectSchemaStmt:
		s := n.AlterObjectSchemaStmt
		switch s.ObjectType {
		case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_INDEX, pg_query.ObjectType_OBJECT_VIEW,
			pg_query.ObjectType_OBJECT_MATVIEW, pg_query.ObjectType_OBJECT_FOREIGN_TABLE, pg_query.ObjectType_OBJECT_SEQUENCE:
			from := w.rangeVar(s.Relation)
			w.emit(RenameRelation{Relation: from, To: w.movedTo(s.Newschema, from)}, whole)
		case pg_query.ObjectType_OBJECT_TYPE, pg_query.ObjectType_OBJECT_DOMAIN:
			from := w.name(objectParts(s.Object)...)
			w.emit(RenameType{From: from, To: w.movedTo(s.Newschema, from)}, whole)
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
			from := w.name(objectParts(s.Object)...)
			w.emit(RenameFunction{Function: from, To: w.movedTo(s.Newschema, from)}, whole)
		case pg_query.ObjectType_OBJECT_OPERATOR:
			w.emit(NoTable{refusal: functionObjectRefusal(altersOperator)}, whole)
		case pg_query.ObjectType_OBJECT_OPFAMILY:
			w.emit(NoTable{refusal: functionObjectRefusal(altersOperatorFamily)}, whole)
		case pg_query.ObjectType_OBJECT_EXTENSION:
			w.emit(NoTable{}, whole)
		default:
			w.emit(Unclassified{}, whole)
		}
	case *pg_query.Node_AlterOwnerStmt:
		s := n.AlterOwnerStmt
		switch s.ObjectType {
		case pg_query.ObjectType_OBJECT_DOMAIN:
			w.emit(AlterDomain{Domain: w.name(objectParts(s.Object)...)}, whole)
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
			w.emit(AlterFunction{Function: w.name(objectParts(s.Object)...)}, whole)
		case pg_query.ObjectType_OBJECT_OPERATOR:
			w.emit(NoTable{refusal: functionObjectRefusal(altersOperator)}, whole)
		case pg_query.ObjectType_OBJECT_OPFAMILY:
			w.emit(NoTable{refusal: functionObjectRefusal(altersOperatorFamily)}, whole)
		default:
			w.emit(NoTable{}, whole)
		}
	case *pg_query.Node_AlterTableStmt:
		w.alterTable(n.AlterTableStmt, whole)
	case *pg_query.Node_TruncateStmt:
		for _, rel := range n.TruncateStmt.Relations {
			w.emit(Truncate{Table: w.rangeVar(rel.GetRangeVar())}, whole)
		}
	case *pg_query.Node_AlterDomainStmt:
		w.emit(AlterDomain{Domain: w.names(n.AlterDomainStmt.TypeName)}, whole)
	case *pg_query.Node_CreateDomainStmt:
		w.emit(AlterDomain{Domain: w.names(n.CreateDomainStmt.Domainname)}, whole)
	case *pg_query.Node_AlterFunctionStmt:
		s := n.AlterFunctionStmt
		w.emit(AlterFunction{Function: w.names(s.Func.Objname), refusal: w.functionSettings(s.Actions, text)}, whole)
	case *pg_query.Node_CreateFunctionStmt:
		return w.createFunction(n.CreateFunctionStmt, text, whole)
	case *pg_query.Node_DoStmt:
		language, body, hasBody := "plpgsql", "", false
		for _, arg := range n.DoStmt.Args {
			option := arg.GetDefElem()
			switch option.Defname {
			case "as":
				body, hasBody = option.Arg.GetString_().GetSval(), true
			case "language":
				language = strings.ToLower(option.Arg.GetString_().GetSval())
			}
		}
		if !hasBody {
			w.emit(DynamicSQL{}, nil)
			return nil
		}
		return w.body(language, body, "create function pg_temp.ib_do() returns void language plpgsql as $ib_do$"+body+"$ib_do$")
	case *pg_query.Node_CreateTrigStmt:
		w.emit(TableStatement{Kind: TableCreateTrigger, Table: w.rangeVar(n.CreateTrigStmt.Relation)}, whole)
	case *pg_query.Node_CommentStmt:
		s := n.CommentStmt
		st := TableStatement{Kind: TableComment}
		parts := objectParts(s.Object)
		switch s.Objtype {
		case pg_query.ObjectType_OBJECT_TABLE:
			st.Table = w.name(parts...)
		case pg_query.ObjectType_OBJECT_COLUMN:
			st.Table, st.Column = w.name(parts[:len(parts)-1]...), parts[len(parts)-1]
		}
		w.emit(st, whole)
	case *pg_query.Node_GrantStmt:
		s := n.GrantStmt
		kind := TableGrant
		if !s.IsGrant {
			kind = TableRevoke
		}
		if s.Targtype != pg_query.GrantTargetType_ACL_TARGET_OBJECT || s.Objtype != pg_query.ObjectType_OBJECT_TABLE {
			w.emit(TableStatement{Kind: kind}, whole)
			break
		}
		for _, object := range s.Objects {
			w.emit(TableStatement{Kind: kind, Table: w.rangeVar(object.GetRangeVar())}, whole)
		}
	case *pg_query.Node_CreatePolicyStmt:
		w.emit(TableStatement{Kind: TablePolicy, Table: w.rangeVar(n.CreatePolicyStmt.Table)}, whole)
	case *pg_query.Node_AlterPolicyStmt:
		w.emit(TableStatement{Kind: TablePolicy, Table: w.rangeVar(n.AlterPolicyStmt.Table)}, whole)
	case *pg_query.Node_LockStmt:
		for _, rel := range n.LockStmt.Relations {
			w.emit(TableStatement{Kind: TableLock, Table: w.rangeVar(rel.GetRangeVar())}, whole)
		}
	case *pg_query.Node_VacuumStmt:
		s := n.VacuumStmt
		if s.IsVacuumcmd {
			w.emit(Unclassified{}, whole)
			break
		}
		if len(s.Rels) == 0 {
			w.emit(TableStatement{Kind: TableAnalyze}, whole)
		}
		for _, rel := range s.Rels {
			w.emit(TableStatement{Kind: TableAnalyze, Table: w.rangeVar(rel.GetVacuumRelation().Relation)}, whole)
		}
	case *pg_query.Node_CreateEnumStmt:
		w.emit(CreateType{Type: w.names(n.CreateEnumStmt.TypeName)}, whole)
	case *pg_query.Node_CompositeTypeStmt:
		w.emit(CreateType{Type: w.rangeVar(n.CompositeTypeStmt.Typevar)}, whole)
	case *pg_query.Node_CreateRangeStmt:
		if slices.ContainsFunc(n.CreateRangeStmt.Params, func(param *pg_query.Node) bool {
			name := param.GetDefElem().GetDefname()
			return name == "canonical" || name == "subtype_diff"
		}) {
			w.emit(NoTable{refusal: functionObjectRefusal(makesRangeType)}, whole)
			break
		}
		w.emit(CreateType{Type: w.names(n.CreateRangeStmt.TypeName)}, whole)
	case *pg_query.Node_DefineStmt:
		switch s := n.DefineStmt; {
		case s.Kind == pg_query.ObjectType_OBJECT_OPERATOR:
			w.emit(NoTable{refusal: functionObjectRefusal(makesOperator)}, whole)
		case s.Kind == pg_query.ObjectType_OBJECT_AGGREGATE:
			w.emit(NoTable{refusal: functionObjectRefusal(makesAggregate)}, whole)
		case s.Kind == pg_query.ObjectType_OBJECT_TYPE && len(s.Definition) != 0:
			w.emit(NoTable{refusal: functionObjectRefusal(makesBaseType)}, whole)
		default:
			w.emit(Unclassified{}, whole)
		}
	case *pg_query.Node_CreateCastStmt:
		w.emit(NoTable{refusal: functionObjectRefusal(makesCast)}, whole)
	case *pg_query.Node_CreateOpClassStmt:
		w.emit(NoTable{refusal: functionObjectRefusal(makesOperatorClass)}, whole)
	case *pg_query.Node_CreateOpFamilyStmt:
		w.emit(NoTable{refusal: functionObjectRefusal(makesOperatorFamily)}, whole)
	case *pg_query.Node_AlterOpFamilyStmt:
		w.emit(NoTable{refusal: functionObjectRefusal(altersOperatorFamily)}, whole)
	case *pg_query.Node_AlterOperatorStmt:
		w.emit(NoTable{refusal: functionObjectRefusal(altersOperator)}, whole)
	case *pg_query.Node_CreateSchemaStmt:
		s := n.CreateSchemaStmt
		if len(s.SchemaElts) != 0 {
			w.emit(Unclassified{}, whole)
			break
		}
		st := NoTable{}
		if s.Schemaname != "public" {
			st.refusal = schemaRefusal
		}
		w.emit(st, whole)
	case *pg_query.Node_CreateRoleStmt, *pg_query.Node_AlterRoleStmt, *pg_query.Node_GrantRoleStmt:
		w.emit(NoTable{role: true}, whole)
	case *pg_query.Node_AlterRoleSetStmt:
		w.emit(NoTable{role: true, refusal: w.settingsChange("an alter role", n.AlterRoleSetStmt.Setstmt, text)}, whole)
	case *pg_query.Node_AlterDatabaseSetStmt:
		w.emit(NoTable{refusal: w.settingsChange("an alter database", n.AlterDatabaseSetStmt.Setstmt, text)}, whole)
	case *pg_query.Node_VariableSetStmt:
		w.emit(NoTable{refusal: w.setRefusal(n.VariableSetStmt, text)}, whole)
	case *pg_query.Node_CreateSeqStmt:
		sequence := n.CreateSeqStmt.Sequence
		w.emit(NoTable{refusal: relationRefusal("creates", w.rangeVar(sequence), temporary(sequence))}, whole)
	case *pg_query.Node_AlterSeqStmt:
		w.emit(NoTable{refusal: relationRefusal("alters", w.rangeVar(n.AlterSeqStmt.Sequence), false)}, whole)
	case *pg_query.Node_CreateExtensionStmt, *pg_query.Node_AlterExtensionStmt, *pg_query.Node_AlterExtensionContentsStmt,
		*pg_query.Node_AlterEnumStmt, *pg_query.Node_ConstraintsSetStmt, *pg_query.Node_AlterDefaultPrivilegesStmt,
		*pg_query.Node_AlterDatabaseStmt, *pg_query.Node_AlterDatabaseRefreshCollStmt:
		w.emit(NoTable{}, whole)
	default:
		w.emit(Unclassified{}, whole)
	}
	return nil
}

// dml is the DML node is, with what it writes and each of its inserts' on conflict (treeWrites).
func (w *libpgQueryWalk) dml(node *pg_query.Node) DML {
	t := &treeWrites{w: w}
	t.visit(node.ProtoReflect())
	slices.SortStableFunc(t.conflicts, func(a, b locatedConflict) int { return int(a.at - b.at) })
	var conflicts []Conflict
	for _, c := range t.conflicts {
		conflicts = append(conflicts, c.conflict)
	}
	return DML{Writes: t.writes(), Conflicts: conflicts}
}

// treeWrites is the relations a statement's tree writes, as DML.Writes says, and its inserts' on
// conflict, each with its location.
type treeWrites struct {
	w         *libpgQueryWalk
	written   []locatedName
	conflicts []locatedConflict
}

type locatedName struct {
	name RelationName
	at   int32
}

type locatedConflict struct {
	conflict Conflict
	at       int32
}

func (t *treeWrites) writes() []RelationName {
	slices.SortStableFunc(t.written, func(a, b locatedName) int { return int(a.at - b.at) })
	var names []RelationName
	for _, n := range t.written {
		names = append(names, n.name)
	}
	return names
}

// conflictTarget is the conflict target of the on conflict at at in the parsed text, as
// Conflict.Target writes it: from the token after conflict up to do, each placeholder's name
// written as the reader writes it (templatePlaceholder).
func (w *libpgQueryWalk) conflictTarget(at int) string {
	text := w.parsed[at:]
	tokens, err := lexedTokens(text)
	if err != nil {
		return ""
	}
	end := 2
	for end < len(tokens) && wordAt(text, tokens, end) != "do" {
		end++
	}
	if end <= 2 {
		return ""
	}
	var b strings.Builder
	last := tokens[2].start
	for _, token := range tokens[2:end] {
		b.WriteString(text[last:token.start])
		written := text[token.start:token.end]
		if kind, ok := w.placeholders[written]; ok && token.kind == sqlWord {
			written = templatePlaceholder(kind)
		}
		b.WriteString(written)
		last = token.end
	}
	return b.String()
}

// visit reads the target of each row write of m, a data-modifying with's included, and each
// insert's on conflict.
func (t *treeWrites) visit(m protoreflect.Message) {
	var target *pg_query.RangeVar
	switch n := m.Interface().(type) {
	case *pg_query.RangeVar, *pg_query.LockingClause, *pg_query.IntoClause:
		return
	case *pg_query.InsertStmt:
		target = n.Relation
		if c := n.OnConflictClause; c != nil {
			conflict := Conflict{Table: t.w.rangeVar(target), Target: t.w.conflictTarget(int(c.Location))}
			t.conflicts = append(t.conflicts, locatedConflict{conflict, c.Location})
		}
	case *pg_query.DeleteStmt:
		target = n.Relation
	case *pg_query.UpdateStmt:
		target = n.Relation
	case *pg_query.MergeStmt:
		target = n.Relation
	}
	if target != nil {
		t.written = append(t.written, locatedName{t.w.rangeVar(target), target.Location})
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Message() != nil:
			for i := range v.List().Len() {
				t.visit(v.List().Get(i).Message())
			}
		case fd.IsList() || fd.IsMap() || fd.Message() == nil:
		case v.Message().Interface() == target:
		default:
			t.visit(v.Message())
		}
		return true
	})
}

// movedTo is the name a set schema gives from: the new schema, the same name.
func (w *libpgQueryWalk) movedTo(schema string, from RelationName) RelationName {
	to := w.name(schema, from.Name)
	if from.Placeholder != "" {
		to = RelationName{Placeholder: from.Placeholder}
	}
	return to
}

// renamedTo is the name a rename to name gives from: from's schema, the new name.
func (w *libpgQueryWalk) renamedTo(from RelationName, name string) RelationName {
	if kind, ok := w.placeholders[name]; ok {
		return RelationName{Placeholder: kind}
	}
	if from.Placeholder != "" {
		return RelationName{Name: name}
	}
	return RelationName{Schema: from.Schema, Name: name}
}

func (w *libpgQueryWalk) drop(s *pg_query.DropStmt, whole []protoreflect.Message) {
	switch s.RemoveType {
	case pg_query.ObjectType_OBJECT_INDEX:
		st := IndexDropStatement{}
		var allowed []string
		for _, object := range s.Objects {
			parts := objectParts(object)
			st.Indexes = append(st.Indexes, w.name(parts...))
			allowed = append(allowed, parts...)
		}
		w.emit(st, whole, allowed...)
		return
	case pg_query.ObjectType_OBJECT_TRIGGER, pg_query.ObjectType_OBJECT_POLICY:
		kind := TableDropTrigger
		if s.RemoveType == pg_query.ObjectType_OBJECT_POLICY {
			kind = TablePolicy
		}
		for _, object := range s.Objects {
			parts := objectParts(object)
			w.emit(TableStatement{Kind: kind, Table: w.name(parts[:len(parts)-1]...)}, whole)
		}
		return
	case pg_query.ObjectType_OBJECT_DOMAIN:
		for _, object := range s.Objects {
			w.emit(AlterDomain{Domain: w.name(objectParts(object)...)}, whole)
		}
		return
	}
	kinds := map[pg_query.ObjectType]DropKind{
		pg_query.ObjectType_OBJECT_TABLE:         DropTable,
		pg_query.ObjectType_OBJECT_VIEW:          DropView,
		pg_query.ObjectType_OBJECT_MATVIEW:       DropMaterializedView,
		pg_query.ObjectType_OBJECT_FOREIGN_TABLE: DropForeignTable,
		pg_query.ObjectType_OBJECT_SEQUENCE:      DropSequence,
		pg_query.ObjectType_OBJECT_TYPE:          DropType,
		pg_query.ObjectType_OBJECT_FUNCTION:      DropFunction,
		pg_query.ObjectType_OBJECT_PROCEDURE:     DropProcedure,
		pg_query.ObjectType_OBJECT_ROUTINE:       DropRoutine,
		pg_query.ObjectType_OBJECT_AGGREGATE:     DropAggregate,
		pg_query.ObjectType_OBJECT_SCHEMA:        DropSchema,
		pg_query.ObjectType_OBJECT_EXTENSION:     DropExtension,
	}
	st := NoTable{DropKind: DropOther}
	if kind, ok := kinds[s.RemoveType]; ok {
		st.DropKind = kind
		for _, object := range s.Objects {
			st.Dropped = append(st.Dropped, w.name(objectParts(object)...))
		}
	}
	w.emit(st, whole)
}

func (w *libpgQueryWalk) rename(s *pg_query.RenameStmt, whole []protoreflect.Message) {
	switch s.RenameType {
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_INDEX, pg_query.ObjectType_OBJECT_VIEW,
		pg_query.ObjectType_OBJECT_MATVIEW, pg_query.ObjectType_OBJECT_FOREIGN_TABLE, pg_query.ObjectType_OBJECT_SEQUENCE:
		from := w.rangeVar(s.Relation)
		w.emit(RenameRelation{Relation: from, To: w.renamedTo(from, s.Newname)}, whole)
	case pg_query.ObjectType_OBJECT_COLUMN:
		w.emit(RenameColumn{Table: w.rangeVar(s.Relation), From: s.Subname, To: s.Newname}, whole)
	case pg_query.ObjectType_OBJECT_TABCONSTRAINT:
		w.emit(TableStatement{Kind: TableRename, Table: w.rangeVar(s.Relation), Constraint: s.Subname, RenamedTo: s.Newname}, whole)
	case pg_query.ObjectType_OBJECT_TRIGGER:
		w.emit(TableStatement{Kind: TableRename, Table: w.rangeVar(s.Relation)}, whole)
	case pg_query.ObjectType_OBJECT_POLICY:
		w.emit(TableStatement{Kind: TablePolicy, Table: w.rangeVar(s.Relation)}, whole)
	case pg_query.ObjectType_OBJECT_ATTRIBUTE:
		w.emit(AlterTypeAttribute{Type: w.rangeVar(s.Relation)}, whole)
	case pg_query.ObjectType_OBJECT_TYPE, pg_query.ObjectType_OBJECT_DOMAIN:
		from := w.name(objectParts(s.Object)...)
		w.emit(RenameType{From: from, To: w.renamedTo(from, s.Newname)}, whole)
	case pg_query.ObjectType_OBJECT_DOMCONSTRAINT:
		w.emit(AlterDomain{Domain: w.name(objectParts(s.Object)...)}, whole)
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
		from := w.name(objectParts(s.Object)...)
		w.emit(RenameFunction{Function: from, To: w.renamedTo(from, s.Newname)}, whole)
	case pg_query.ObjectType_OBJECT_SCHEMA:
		w.emit(RenameSchema{Schema: s.Subname, To: s.Newname}, whole)
	case pg_query.ObjectType_OBJECT_OPFAMILY:
		w.emit(NoTable{refusal: functionObjectRefusal(altersOperatorFamily)}, whole)
	default:
		w.emit(NoTable{}, whole)
	}
}

// alterTable reads an ALTER TABLE, INDEX, TYPE, VIEW or SEQUENCE. The table of AlterTableType to
// statement types below is the tests' statement of which subcommands build nothing.
func (w *libpgQueryWalk) alterTable(s *pg_query.AlterTableStmt, whole []protoreflect.Message) {
	table := w.rangeVar(s.Relation)
	tableParts := rangeVarParts(s.Relation)
	switch s.Objtype {
	case pg_query.ObjectType_OBJECT_INDEX:
		for _, cmd := range s.Cmds {
			switch cmd.GetAlterTableCmd().Subtype {
			case pg_query.AlterTableType_AT_SetRelOptions, pg_query.AlterTableType_AT_ResetRelOptions:
				continue
			}
			w.emit(AlterIndexOther{Index: table}, whole, tableParts...)
			return
		}
		w.emit(TableStatement{Kind: TableAlterIndexSet, Table: table}, whole)
		return
	case pg_query.ObjectType_OBJECT_TYPE:
		w.emit(AlterTypeAttribute{Type: table}, whole)
		return
	case pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_SEQUENCE:
		w.emit(NoTable{refusal: relationRefusal("alters", table, false)}, whole)
		return
	case pg_query.ObjectType_OBJECT_TABLE:
	default:
		w.emit(Unclassified{}, whole)
		return
	}
	for _, node := range s.Cmds {
		cmd := node.GetAlterTableCmd()
		scope := []protoreflect.Message{s.Relation.ProtoReflect(), node.ProtoReflect()}
		safe := func(column, constraint string, index RelationName) {
			w.emit(TableStatement{Kind: TableSafeAlter, Table: table, Column: column, Constraint: constraint, Index: index}, scope)
		}
		switch cmd.Subtype {
		case pg_query.AlterTableType_AT_AddColumn:
			w.emit(AddColumn{Table: table, Column: addedColumn(cmd.Def.GetColumnDef(), w)}, scope, tableParts...)
		case pg_query.AlterTableType_AT_AddConstraint:
			c := cmd.Def.GetConstraint()
			switch c.Contype {
			case pg_query.ConstrType_CONSTR_CHECK, pg_query.ConstrType_CONSTR_FOREIGN:
				safe("", c.Conname, RelationName{})
			case pg_query.ConstrType_CONSTR_UNIQUE, pg_query.ConstrType_CONSTR_PRIMARY:
				if c.Indexname != "" {
					safe("", c.Conname, w.name(c.Indexname))
					break
				}
				kind := ConstraintUnique
				if c.Contype == pg_query.ConstrType_CONSTR_PRIMARY {
					kind = ConstraintPrimaryKey
				}
				w.emit(AddIndexConstraint{Table: table, Kind: kind, Name: c.Conname}, scope, tableParts...)
			case pg_query.ConstrType_CONSTR_EXCLUSION:
				w.emit(AddIndexConstraint{Table: table, Kind: ConstraintExclusion, Name: c.Conname}, scope, tableParts...)
			default:
				w.emit(UnclassifiedAlter{Table: table}, scope, tableParts...)
			}
		case pg_query.AlterTableType_AT_DropConstraint:
			w.emit(DropConstraint{Table: table, Name: cmd.Name}, scope)
		case pg_query.AlterTableType_AT_DropColumn:
			w.emit(TableStatement{Kind: TableSafeAlter, Table: table, Column: cmd.Name, DropsColumn: true}, scope)
		case pg_query.AlterTableType_AT_ColumnDefault,
			pg_query.AlterTableType_AT_SetNotNull, pg_query.AlterTableType_AT_DropNotNull,
			pg_query.AlterTableType_AT_SetStatistics, pg_query.AlterTableType_AT_SetStorage,
			pg_query.AlterTableType_AT_SetCompression, pg_query.AlterTableType_AT_AddIdentity,
			pg_query.AlterTableType_AT_DropIdentity, pg_query.AlterTableType_AT_DropExpression:
			safe(cmd.Name, "", RelationName{})
		case pg_query.AlterTableType_AT_SetIdentity:
			// set generated and restart build nothing; a sequence option is not on the reader's list.
			options := true
			for _, item := range cmd.Def.GetList().GetItems() {
				if name := item.GetDefElem().GetDefname(); name != "generated" && name != "restart" {
					options = false
				}
			}
			if options {
				safe(cmd.Name, "", RelationName{})
				break
			}
			w.emit(UnclassifiedAlter{Table: table}, scope, tableParts...)
		case pg_query.AlterTableType_AT_ValidateConstraint:
			safe("", cmd.Name, RelationName{})
		case pg_query.AlterTableType_AT_SetRelOptions, pg_query.AlterTableType_AT_ResetRelOptions,
			pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig,
			pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_DisableTrig,
			pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll,
			pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser,
			pg_query.AlterTableType_AT_EnableRule, pg_query.AlterTableType_AT_EnableAlwaysRule,
			pg_query.AlterTableType_AT_EnableReplicaRule, pg_query.AlterTableType_AT_DisableRule,
			pg_query.AlterTableType_AT_EnableRowSecurity, pg_query.AlterTableType_AT_DisableRowSecurity,
			pg_query.AlterTableType_AT_ForceRowSecurity, pg_query.AlterTableType_AT_NoForceRowSecurity,
			pg_query.AlterTableType_AT_ChangeOwner:
			safe("", "", RelationName{})
		case pg_query.AlterTableType_AT_ReplicaIdentity:
			var index RelationName
			if identity := cmd.Def.GetReplicaIdentityStmt(); identity.GetIdentityType() == "i" {
				index = w.name(identity.GetName())
			}
			safe("", "", index)
		case pg_query.AlterTableType_AT_DetachPartition, pg_query.AlterTableType_AT_DetachPartitionFinalize:
			w.emit(TableStatement{Kind: TableSafeAlter, Table: table, Detached: w.rangeVar(cmd.Def.GetPartitionCmd().Name)}, scope)
		case pg_query.AlterTableType_AT_AlterColumnType:
			def := cmd.Def.GetColumnDef()
			st := AlterColumnType{Table: table, Column: cmd.Name, Type: lastTypeName(def.TypeName, true), Using: def.RawDefault != nil}
			if def.CollClause != nil {
				collation := stringParts(def.CollClause.Collname)
				st.Collate = collation[len(collation)-1]
			}
			w.emit(st, scope, tableParts...)
		case pg_query.AlterTableType_AT_SetExpression:
			w.emit(TableRewrite{Table: table, Kind: RewriteSetExpression}, scope, tableParts...)
		case pg_query.AlterTableType_AT_SetLogged, pg_query.AlterTableType_AT_SetUnLogged:
			w.emit(TableRewrite{Table: table, Kind: RewriteSetLogged}, scope, tableParts...)
		case pg_query.AlterTableType_AT_SetAccessMethod:
			w.emit(TableRewrite{Table: table, Kind: RewriteSetAccessMethod}, scope, tableParts...)
		case pg_query.AlterTableType_AT_AttachPartition:
			w.emit(AttachPartition{Table: table, Partition: w.rangeVar(cmd.Def.GetPartitionCmd().Name)}, scope, tableParts...)
		case pg_query.AlterTableType_AT_AddInherit:
			w.emit(UnclassifiedAlter{Table: table, Inherits: w.rangeVar(cmd.Def.GetRangeVar())}, scope, tableParts...)
		default:
			w.emit(UnclassifiedAlter{Table: table}, scope, tableParts...)
		}
	}
}

// addedColumn reads def as AddedColumn does. The tree writes a keyword type pg_catalog-qualified,
// as a type written so, which is what AddedColumn.Catalog says.
func addedColumn(def *pg_query.ColumnDef, w *libpgQueryWalk) AddedColumn {
	names := def.TypeName.Names
	column := AddedColumn{Name: def.Colname, Type: lastTypeName(def.TypeName, false),
		Catalog: len(names) >= 2 && names[len(names)-2].GetString_().GetSval() == "pg_catalog"}
	for _, node := range def.Constraints {
		c := node.GetConstraint()
		switch c.Contype {
		case pg_query.ConstrType_CONSTR_UNIQUE:
			column.Unique = true
		case pg_query.ConstrType_CONSTR_PRIMARY:
			column.PrimaryKey = true
		case pg_query.ConstrType_CONSTR_GENERATED:
			column.StoredGenerated = true
		case pg_query.ConstrType_CONSTR_IDENTITY:
			column.Identity = true
		case pg_query.ConstrType_CONSTR_DEFAULT:
			column.DefaultCalls = append(column.DefaultCalls, w.funcCalls(c.RawExpr.ProtoReflect())...)
		}
	}
	return column
}

func (w *libpgQueryWalk) createFunction(s *pg_query.CreateFunctionStmt, text string, whole []protoreflect.Message) error {
	f := CreateFunction{Name: w.names(s.Funcname), refusal: w.functionSettings(s.Options, text)}
	var args []string
	for _, node := range s.Parameters {
		p := node.GetFunctionParameter()
		switch p.Mode {
		case pg_query.FunctionParameterMode_FUNC_PARAM_IN, pg_query.FunctionParameterMode_FUNC_PARAM_INOUT,
			pg_query.FunctionParameterMode_FUNC_PARAM_VARIADIC, pg_query.FunctionParameterMode_FUNC_PARAM_DEFAULT:
			args = append(args, typeIdentity(p.ArgType))
		}
	}
	f.Args = strings.Join(args, ", ")
	hasBody := false
	for _, node := range s.Options {
		option := node.GetDefElem()
		switch option.Defname {
		case "language":
			f.Language = strings.ToLower(option.Arg.GetString_().GetSval())
		case "as":
			f.Body, hasBody = option.Arg.GetList().Items[0].GetString_().GetSval(), true
		}
	}
	if s.SqlBody != nil {
		if f.Language == "" {
			f.Language = "sql"
		}
		w.sqlBodies[len(w.statements)] = true
	}
	w.emit(f, whole)
	if !hasBody {
		return nil
	}
	if f.Language == "plpgsql" {
		return w.body(f.Language, f.Body, text)
	}
	return w.body(f.Language, f.Body, "")
}

// body reads a do block's or a function's body of language: plpgsqlText is the body as a
// function's text, for go-pgquery's compile. A body of another language is DynamicSQL.
func (w *libpgQueryWalk) body(language, body, plpgsqlText string) error {
	switch language {
	case "plpgsql":
		return w.plpgsql(plpgsqlText, body)
	case "sql":
		return w.sql(body)
	}
	w.emit(DynamicSQL{}, nil)
	return nil
}

// rowtypeAsRecord finds a %rowtype declaration's type, which go-pgquery's PL/pgSQL compile stubs
// (plpgsql_parse_cwordrowtype), so that a field assignment to such a variable is refused.
var rowtypeAsRecord = regexp.MustCompile(`(?i)[A-Za-z0-9_."$]+\s*%\s*rowtype`)

// plpgsql reads the PL/pgSQL function text, whose body is body: its statements, then the NoTable
// that refuses a #variable_conflict directive body opens with, which the tree does not hold, and
// one for each variable of the measure's prefix it declares, a datum with a line of its own, as
// the reader gives them after the body's statements (unplaced).
func (w *libpgQueryWalk) plpgsql(text, body string) error {
	out, err := pgparser.ParsePlPgSqlToJSON(rowtypeAsRecord.ReplaceAllString(text, "record"))
	if err != nil {
		return fmt.Errorf("libpg_query's PL/pgSQL compile refuses the function whose first line is %q: %w", firstLine(text), err)
	}
	var functions []map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &functions); err != nil {
		return fmt.Errorf("read libpg_query's PL/pgSQL tree: %w", err)
	}
	measured := map[string]bool{}
	for _, function := range functions {
		f := function["PLpgSQL_function"]
		outer := w.datums
		w.datums = datumTypes(f["datums"])
		err := w.plExpressionsIn(f["datums"])
		if err == nil {
			err = w.plStatement(f["action"])
		}
		w.datums = outer
		if err != nil {
			return err
		}
		list, _ := f["datums"].([]any)
		for _, item := range list {
			datum, _ := item.(map[string]any)
			for _, value := range datum {
				d, _ := value.(map[string]any)
				refname, _ := d["refname"].(string)
				if line, _ := d["lineno"].(float64); line > 0 && strings.HasPrefix(refname, measurePrefix) {
					measured[refname] = true
				}
			}
		}
	}
	tokens, _ := lexedTokens(body)
	for i := 0; i+2 < len(tokens) && punctAt(body, tokens, i, "#"); i += 3 {
		if wordAt(body, tokens, i+1) == "variable_conflict" {
			w.statements = append(w.statements, NoTable{refusal: variableConflictRefusal, unplaced: true})
			break
		}
	}
	for _, name := range slices.Sorted(maps.Keys(measured)) {
		w.statements = append(w.statements, NoTable{refusal: measureNameRefusal(name), unplaced: true})
	}
	return nil
}

// datumTypes is the type name of each datum of a PL/pgSQL function by its refname, empty for a
// datum that has none (a record). The tree holds no block's scope: a name that two blocks, or a
// block and a for loop, declare has a datum of each.
func datumTypes(v any) map[string][]string {
	types := map[string][]string{}
	list, _ := v.([]any)
	for _, item := range list {
		datum, _ := item.(map[string]any)
		for _, value := range datum {
			d, _ := value.(map[string]any)
			refname, ok := d["refname"].(string)
			if !ok {
				continue
			}
			datatype, _ := d["datatype"].(map[string]any)
			typ, _ := datatype["PLpgSQL_type"].(map[string]any)
			typname, _ := typ["typname"].(string)
			types[refname] = append(types[refname], typname)
		}
	}
	return types
}

// integerTypeNames are the keyword types, trimmed and lower case, the walk reads a datum as an
// integer by: the tree writes a declaration's type as written (a parameter's and a for loop's as
// pg_catalog's), so int[], integer array, int4 and pg_catalog.int4 are none of them.
var integerTypeNames = map[string]bool{"smallint": true, "integer": true, "int": true, "bigint": true}

// integerVariable says whether argument, one of format's, is one name that exactly one datum of
// the function has, of an integer type.
func (w *libpgQueryWalk) integerVariable(argument *pg_query.Node) bool {
	fields := argument.GetColumnRef().GetFields()
	if len(fields) != 1 || fields[0].GetString_() == nil {
		return false
	}
	types := w.datums[fields[0].GetString_().GetSval()]
	return len(types) == 1 && integerTypeNames[strings.ToLower(strings.TrimSpace(types[0]))]
}

// plExpressionsIn reads the calls of each PL/pgSQL expression of v, a declaration's default or a
// cursor's query among them.
func (w *libpgQueryWalk) plExpressionsIn(v any) error {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if err := w.plExpressionsIn(item); err != nil {
				return err
			}
		}
	case map[string]any:
		if expr, ok := v["PLpgSQL_expr"]; ok {
			return w.plExpr(expr)
		}
		for _, item := range v {
			if err := w.plExpressionsIn(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *libpgQueryWalk) plStatements(v any) error {
	list, _ := v.([]any)
	for _, item := range list {
		if err := w.plStatement(item); err != nil {
			return err
		}
	}
	return nil
}

// plField is the PLpgSQL_expr of field of b, or nil.
func plField(b map[string]any, field string) any {
	node, _ := b[field].(map[string]any)
	if node == nil {
		return nil
	}
	return node["PLpgSQL_expr"]
}

func (w *libpgQueryWalk) plStatement(v any) error {
	node, _ := v.(map[string]any)
	for kind, value := range node {
		b, _ := value.(map[string]any)
		return w.plNode(kind, b)
	}
	return nil
}

func (w *libpgQueryWalk) plExprs(b map[string]any, fields ...string) error {
	for _, field := range fields {
		if err := w.plExpr(plField(b, field)); err != nil {
			return err
		}
	}
	return nil
}

func (w *libpgQueryWalk) plParams(b map[string]any, field string) error {
	return w.plExpressionsIn(b[field])
}

func (w *libpgQueryWalk) plNode(kind string, b map[string]any) error {
	switch kind {
	case "PLpgSQL_stmt_block":
		if err := w.plStatements(b["body"]); err != nil {
			return err
		}
		exceptions, _ := b["exceptions"].(map[string]any)
		block, _ := exceptions["PLpgSQL_exception_block"].(map[string]any)
		list, _ := block["exc_list"].([]any)
		for _, item := range list {
			exception, _ := item.(map[string]any)["PLpgSQL_exception"].(map[string]any)
			if err := w.plStatements(exception["action"]); err != nil {
				return err
			}
		}
	case "PLpgSQL_stmt_assign":
		return w.plExprs(b, "expr")
	case "PLpgSQL_stmt_if":
		if err := w.plExprs(b, "cond"); err != nil {
			return err
		}
		if err := w.plStatements(b["then_body"]); err != nil {
			return err
		}
		list, _ := b["elsif_list"].([]any)
		for _, item := range list {
			elsif, _ := item.(map[string]any)["PLpgSQL_if_elsif"].(map[string]any)
			if err := w.plExprs(elsif, "cond"); err != nil {
				return err
			}
			if err := w.plStatements(elsif["stmts"]); err != nil {
				return err
			}
		}
		return w.plStatements(b["else_body"])
	case "PLpgSQL_stmt_case":
		if err := w.plExprs(b, "t_expr"); err != nil {
			return err
		}
		list, _ := b["case_when_list"].([]any)
		for _, item := range list {
			when, _ := item.(map[string]any)["PLpgSQL_case_when"].(map[string]any)
			if err := w.plExprs(when, "expr"); err != nil {
				return err
			}
			if err := w.plStatements(when["stmts"]); err != nil {
				return err
			}
		}
		return w.plStatements(b["else_stmts"])
	case "PLpgSQL_stmt_loop":
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_while":
		if err := w.plExprs(b, "cond"); err != nil {
			return err
		}
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_fori":
		if err := w.plExprs(b, "lower", "upper", "step"); err != nil {
			return err
		}
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_fors":
		if err := w.plQuery(plField(b, "query")); err != nil {
			return err
		}
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_forc":
		if err := w.plExprs(b, "argquery"); err != nil {
			return err
		}
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_foreach_a":
		if err := w.plExprs(b, "expr"); err != nil {
			return err
		}
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_dynfors":
		if err := w.plDynamic(plField(b, "query")); err != nil {
			return err
		}
		if err := w.plParams(b, "params"); err != nil {
			return err
		}
		return w.plStatements(b["body"])
	case "PLpgSQL_stmt_exit", "PLpgSQL_stmt_return", "PLpgSQL_stmt_return_next", "PLpgSQL_stmt_fetch":
		return w.plExprs(b, "cond", "expr")
	case "PLpgSQL_stmt_return_query", "PLpgSQL_stmt_open":
		if err := w.plExprs(b, "argquery"); err != nil {
			return err
		}
		if query := plField(b, "query"); query != nil {
			if err := w.plQuery(query); err != nil {
				return err
			}
		}
		if query := plField(b, "dynquery"); query != nil {
			if err := w.plDynamic(query); err != nil {
				return err
			}
		}
		return w.plParams(b, "params")
	case "PLpgSQL_stmt_raise":
		if err := w.plParams(b, "params"); err != nil {
			return err
		}
		return w.plParams(b, "options")
	case "PLpgSQL_stmt_assert":
		return w.plExprs(b, "cond", "message")
	case "PLpgSQL_stmt_execsql", "PLpgSQL_stmt_call":
		field := "sqlstmt"
		if kind == "PLpgSQL_stmt_call" {
			field = "expr"
		}
		query, _ := plField(b, field).(map[string]any)["query"].(string)
		return w.sql(query)
	case "PLpgSQL_stmt_perform":
		return w.plQuery(plField(b, "expr"))
	case "PLpgSQL_stmt_dynexecute":
		if err := w.plDynamic(plField(b, "query")); err != nil {
			return err
		}
		return w.plParams(b, "params")
	case "PLpgSQL_stmt_getdiag", "PLpgSQL_stmt_close", "PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback":
	default:
		return fmt.Errorf("the walk has no row for PL/pgSQL's %s", kind)
	}
	return nil
}

// plExpr reads the calls of a PL/pgSQL expression, parsed as select <expr>, an assignment's target
// left out.
func (w *libpgQueryWalk) plExpr(v any) error {
	e, _ := v.(map[string]any)
	if e == nil {
		return nil
	}
	query, _ := e["query"].(string)
	mode, _ := e["parseMode"].(float64)
	switch mode {
	case 0:
	case 1:
		return nil
	case 2:
		query = "select " + query
	default:
		query = "select " + withoutAssignmentTarget(query)
	}
	return w.callsOf(query)
}

// withoutAssignmentTarget is a PL/pgSQL assignment's text from after its := or =.
func withoutAssignmentTarget(query string) string {
	depth, after := 0, -1
	scanSQL(query, func(token sqlToken) error {
		if after >= 0 || token.kind != sqlOther {
			return nil
		}
		switch text := query[token.start:token.end]; text {
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		case ":=", "=":
			if depth == 0 {
				after = token.end
			}
		}
		return nil
	})
	return query[after:]
}

// callsOf adds the calls of query, which adds no statement.
func (w *libpgQueryWalk) callsOf(query string) error {
	defer w.parsing(query)()
	tree, err := parseTree(query)
	if err != nil {
		return fmt.Errorf("libpg_query refuses the PL/pgSQL expression %q: %w", query, err)
	}
	for _, raw := range tree.GetStmts() {
		w.calls = append(w.calls, w.funcCalls(raw.GetStmt().ProtoReflect())...)
		w.settingCalls(raw.GetStmt().ProtoReflect())
	}
	return nil
}

// plQuery reads a static query of a perform, a for loop, a return query or an open: DML, with what
// it writes and reads.
func (w *libpgQueryWalk) plQuery(v any) error {
	e, _ := v.(map[string]any)
	query, _ := e["query"].(string)
	defer w.parsing(query)()
	tree, err := parseTree(query)
	if err != nil {
		return fmt.Errorf("libpg_query refuses the PL/pgSQL query %q: %w", query, err)
	}
	for _, raw := range tree.GetStmts() {
		w.calls = append(w.calls, w.funcCalls(raw.GetStmt().ProtoReflect())...)
		w.settingCalls(raw.GetStmt().ProtoReflect())
		w.emit(w.dml(raw.GetStmt()), nil)
	}
	return nil
}

// plDynamic reads an execute's SQL: format of a string constant as a template, anything else, a
// string constant among it, as DynamicSQL.
func (w *libpgQueryWalk) plDynamic(v any) error {
	e, _ := v.(map[string]any)
	query, _ := e["query"].(string)
	defer w.parsing("select " + query)()
	tree, err := parseTree("select " + query)
	if err != nil {
		return fmt.Errorf("libpg_query refuses the execute expression %q: %w", query, err)
	}
	w.calls = append(w.calls, w.funcCalls(tree.GetStmts()[0].GetStmt().ProtoReflect())...)
	w.settingCalls(tree.GetStmts()[0].GetStmt().ProtoReflect())
	target := tree.GetStmts()[0].GetStmt().GetSelectStmt().GetTargetList()
	if len(target) != 1 {
		w.emit(DynamicSQL{}, nil)
		return nil
	}
	if call := target[0].GetResTarget().GetVal().GetFuncCall(); call != nil && len(call.Funcname) == 1 &&
		call.Funcname[0].GetString_().GetSval() == "format" && len(call.Args) != 0 {
		if sval := call.Args[0].GetAConst().GetSval(); sval != nil {
			return w.template(sval.Sval, func(k int) bool { return k+1 < len(call.Args) && w.integerVariable(call.Args[k+1]) })
		}
	}
	w.emit(DynamicSQL{}, nil)
	return nil
}

// template reads format's literal template; integer says whether format's argument after the
// template at an index is an integer variable.
func (w *libpgQueryWalk) template(format string, integer func(argument int) bool) error {
	added := map[string]string{}
	text, ok := formatTemplate(format, func(placeholder string) string {
		w.replaced++
		name := fmt.Sprintf("ib_ph_%d", w.replaced)
		added[name] = placeholder
		return name
	}, integer)
	if !ok {
		w.emit(DynamicSQL{}, nil)
		return nil
	}
	if _, err := parseTree(text); err != nil {
		w.emit(DynamicSQL{}, nil)
		return nil
	}
	outer := w.placeholders
	w.placeholders = map[string]string{}
	for name, placeholder := range outer {
		w.placeholders[name] = placeholder
	}
	for name, placeholder := range added {
		w.placeholders[name] = placeholder
	}
	err := w.sql(text)
	w.placeholders = outer
	return err
}

// comparableReading is st as the comparison with libpg_query reads it: the words the reader takes
// from the text (NoTable.Head, Unclassified.Head, UnclassifiedAlter.Words, IndexBuildStatement's
// Definition and Names), a data statement's refusal, the reasons it read a statement in part
// (partial) and why it reads no SQL (DynamicSQL.why) left out, which AnySizeRefusal's, ReadInPart's
// and the reader's own rows hold. Where refusals is false, the refusals of a NoTable, a
// CreateFunction and an AlterFunction are left out too.
func comparableReading(st Statement, refusals bool) Statement {
	switch s := st.(type) {
	case NoTable:
		s.Head = ""
		if !refusals {
			s.refusal = ""
		}
		return s
	case Unclassified:
		s.Head = ""
		return s
	case UnclassifiedAlter:
		s.Words = ""
		return s
	case DML:
		s.refusal = ""
		return s
	case DynamicSQL:
		s.why = ""
		return s
	case CreateFunction:
		if !refusals {
			s.refusal = ""
		}
		return s
	case AlterFunction:
		if !refusals {
			s.refusal = ""
		}
		return s
	case TableStatement:
		s.partial = ""
		return s
	case AddColumn:
		s.partial = ""
		return s
	case AlterColumnType:
		s.partial = ""
		return s
	case AttachPartition:
		s.partial = ""
		return s
	case IndexBuildStatement:
		s.partial, s.Definition, s.Names = "", "", nil
		return s
	case CreateTable:
		s.partial = ""
		return s
	}
	return st
}

// sameReadings says where got, the reader's statements, and want, libpg_query's, differ; the Body
// of a CreateFunction whose body libpg_query holds parsed (sqlBodies) is taken from got. A
// statement the reader read only in part (ReadInPart) agrees with one of its kind. The statements
// the reader gives after its text's statements (NoTable.unplaced: a set_config call's, a
// #variable_conflict directive's, a variable of the measure's prefix's) agree as a set of refusals,
// wherever each reading places them, or in number where refusals is false (comparableReading).
func sameReadings(got, want []Statement, sqlBodies map[int]bool, refusals bool) error {
	type indexed struct {
		st Statement
		at int
	}
	split := func(statements []Statement) (rest []indexed, unplaced []string) {
		for i, st := range statements {
			if n, ok := st.(NoTable); ok && n.unplaced {
				unplaced = append(unplaced, comparableReading(n, refusals).(NoTable).refusal)
				continue
			}
			rest = append(rest, indexed{st, i})
		}
		slices.Sort(unplaced)
		return rest, unplaced
	}
	gotRest, gotUnplaced := split(got)
	wantRest, wantUnplaced := split(want)
	if !slices.Equal(gotUnplaced, wantUnplaced) {
		return fmt.Errorf("the reader gives after its text's statements %q, libpg_query %q (the reader's statements: %#v; libpg_query's: %#v)", gotUnplaced, wantUnplaced, got, want)
	}
	for i := range max(len(gotRest), len(wantRest)) {
		var g, l Statement
		partial := false
		if i < len(gotRest) {
			g, partial = comparableReading(gotRest[i].st, refusals), ReadInPart(gotRest[i].st) != ""
		}
		if i < len(wantRest) {
			l = comparableReading(wantRest[i].st, refusals)
			if f, ok := l.(CreateFunction); ok && sqlBodies[wantRest[i].at] {
				if gf, ok := g.(CreateFunction); ok {
					f.Body = gf.Body
					l = f
				}
			}
		}
		if partial && reflect.TypeOf(g) == reflect.TypeOf(l) {
			continue
		}
		if !reflect.DeepEqual(g, l) {
			return fmt.Errorf("statement %d: the reader reads %#v, libpg_query %#v (the reader's %d statements: %#v; libpg_query's %d: %#v)", i+1, g, l, len(got), got, len(want), want)
		}
	}
	return nil
}
