package pgmigrate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	pgparser "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type libpgQueryWalk struct {
	statements   []Statement
	sqlBodies    map[int]bool
	calls        []RelationName
	placeholders map[string]string
	replaced     int
	datums       map[string][]bool
	parameters   []bool
	parsed       string
	plControl    bool
	plNonControl bool
}

func libpgQueryRead(sql string) (*libpgQueryWalk, error) {
	w := &libpgQueryWalk{sqlBodies: map[int]bool{}}
	return w, w.sql(sql)
}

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

func judgedKind(st Statement) bool {
	switch st.(type) {
	case DML, TableStatement, Truncate, NoTable, CreateType:
		return false
	}
	return true
}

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

func (w *libpgQueryWalk) funcCalls(m protoreflect.Message) []RelationName {
	var found []*pg_query.FuncCall
	visitMessages(m, func(m protoreflect.Message) {
		if call, ok := m.Interface().(*pg_query.FuncCall); ok {
			found = append(found, call)
		}
	})
	slices.SortStableFunc(found, func(a, b *pg_query.FuncCall) int { return int(a.Location - b.Location) })
	var calls []RelationName
	for _, call := range found {
		name := call.Funcname[len(call.Funcname)-1].GetString_().GetSval()
		if call.Funcformat == pg_query.CoercionForm_COERCE_SQL_SYNTAX || name == "similar_to_escape" || name == "like_escape" {
			continue
		}
		calls = append(calls, w.name(stringParts(call.Funcname)...))
	}
	return calls
}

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
		refusal := settingRefusal("a set_config", setting)
		changesRole := setting == "role" || setting == "session_authorization"
		if refusal.why != "" || changesRole {
			w.statements = append(w.statements, NoTable{Head: "set_config", ChangesRole: changesRole, refusal: refusal})
		}
	})
}

var keywordSettings = map[string]bool{
	"timezone": true, "client_encoding": true, "role": true, "session_authorization": true, "xmloption": true,
	"transaction": true, "session characteristics": true, "transaction snapshot": true,
}

func (w *libpgQueryWalk) settingOf(text, name string) string {
	parts := strings.Split(name, ".")
	for _, part := range parts {
		if _, ok := w.placeholders[part]; ok {
			return eitherSetting
		}
	}
	tokens, _ := lexedTokens(text)
	written := func(word string) bool {
		for i := range tokens {
			if wordAt(text, tokens, i) == word {
				return true
			}
		}
		return false
	}
	lower := strings.ToLower(name)
	switch {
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

func (w *libpgQueryWalk) setRefusal(s *pg_query.VariableSetStmt, text string) anySize {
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

func (w *libpgQueryWalk) settingsChange(how string, s *pg_query.VariableSetStmt, text string) anySize {
	switch s.Kind {
	case pg_query.VariableSetKind_VAR_RESET_ALL:
		return settingRefusal(how+" … reset all", eitherSetting)
	case pg_query.VariableSetKind_VAR_RESET:
		return settingRefusal(how+" … reset", w.settingOf(text, s.Name))
	}
	return settingRefusal(how+" … set", w.settingOf(text, s.Name))
}

func (w *libpgQueryWalk) functionSettings(options []*pg_query.Node, text string, requireDecodedSchema bool) anySize {
	for _, node := range options {
		option := node.GetDefElem()
		set := option.GetArg().GetVariableSetStmt()
		if option.GetDefname() != "set" || set == nil || set.Kind == pg_query.VariableSetKind_VAR_RESET_ALL {
			continue
		}
		setting := w.settingOf(text, set.Name)
		if requireDecodedSchema && set.Name == "search_path" && option.GetLocation() >= 0 && int(option.GetLocation()) < len(w.parsed) {
			scanned, err := pgquery.Scan(w.parsed[option.GetLocation():])
			tokens := slices.DeleteFunc(scanned.GetTokens(), func(token *pg_query.ScanToken) bool {
				return token.GetToken() == pg_query.Token_SQL_COMMENT || token.GetToken() == pg_query.Token_C_COMMENT
			})
			if err != nil || len(tokens) >= 3 && tokens[0].GetToken() == pg_query.Token_SET && tokens[1].GetToken() == pg_query.Token_SCHEMA &&
				tokens[2].GetToken() == pg_query.Token_USCONST {
				setting = eitherSetting
			}
		}
		if refusal := functionSettingRefusal(setting); refusal.why != "" {
			return refusal
		}
	}
	return anySize{}
}

func (w *libpgQueryWalk) parsing(text string) func() {
	outer := w.parsed
	w.parsed = text
	return func() { w.parsed = outer }
}

func (w *libpgQueryWalk) name(parts ...string) RelationName {
	parts = slices.DeleteFunc(parts, func(p string) bool { return p == "" })
	var placeholder string
	for _, part := range parts {
		if kind, ok := w.placeholders[part]; ok {
			placeholder = kind
			break
		}
	}
	if len(parts) == 0 {
		return RelationName{}
	}
	n := RelationName{Placeholder: placeholder}
	if placeholder == "" {
		n.Name = parts[len(parts)-1]
	}
	if len(parts) > 1 {
		n.Schema = parts[len(parts)-2]
	}
	if kind, unknown := w.placeholders[n.Schema]; unknown {
		n.SchemaPlaceholder = kind
		n.Schema = ""
		if _, objectUnknown := w.placeholders[parts[len(parts)-1]]; !objectUnknown {
			n.Name = parts[len(parts)-1]
		}
	} else if n.Schema == "public" {
		n.Schema = ""
	}
	return n
}

func (w *libpgQueryWalk) rangeVar(rv *pg_query.RangeVar) RelationName {
	return w.name(rv.GetSchemaname(), rv.GetRelname())
}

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

var plainIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func typeIdentity(tn *pg_query.TypeName) string {
	parts := stringParts(tn.Names)
	if len(parts) == 2 && (parts[0] == "pg_catalog" || parts[0] == "public" && !postgresCatalogTypeNames[parts[1]]) {
		parts = parts[1:]
	}
	for i, part := range parts {
		if !plainIdentifier.MatchString(part) {
			parts[i] = `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
		}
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

func typeParts(tn *pg_query.TypeName) (schema, name string, dimensions int, modifiers []string) {
	names := tn.Names
	name = names[len(names)-1].GetString_().GetSval()
	if len(names) >= 2 {
		schema = names[len(names)-2].GetString_().GetSval()
	}
	for _, mod := range tn.Typmods {
		modifiers = append(modifiers, strconv.Itoa(int(mod.GetAConst().GetIval().GetIval())))
	}
	return schema, name, len(tn.ArrayBounds), modifiers
}

func (w *libpgQueryWalk) statement(node *pg_query.Node, text string) error {
	w.calls = append(w.calls, w.funcCalls(node.ProtoReflect())...)
	defer w.settingCalls(node.ProtoReflect())
	whole := []protoreflect.Message{node.ProtoReflect()}
	switch n := node.GetNode().(type) {
	case *pg_query.Node_SelectStmt:
		leftmost := n.SelectStmt
		for leftmost.GetLarg() != nil {
			leftmost = leftmost.GetLarg()
		}
		if into := leftmost.GetIntoClause(); into != nil {
			if d := w.dml(node); len(d.Writes) != 0 {
				w.emit(d, whole)
			}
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
		st.References = w.referenceTargets(node.ProtoReflect())
		w.emit(st, whole, rangeVarParts(s.Relation)...)
	case *pg_query.Node_CreateTableAsStmt:
		s := n.CreateTableAsStmt
		if s.Objtype == pg_query.ObjectType_OBJECT_MATVIEW {
			w.emit(Unclassified{}, whole)
			break
		}
		if d := w.dml(s.Query); len(d.Writes) != 0 {
			w.emit(d, whole)
		}
		w.emit(CreateTable{Table: w.rangeVar(s.Into.Rel), IfNotExists: s.IfNotExists, Temporary: temporary(s.Into.Rel)}, whole, rangeVarParts(s.Into.Rel)...)
	case *pg_query.Node_ViewStmt:
		view := n.ViewStmt.View
		w.emit(NoTable{Created: w.rangeVar(view), refusal: relationRefusal("creates", w.rangeVar(view), temporary(view))}, whole)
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
			w.emit(AlterDomain{Domain: w.name(objectParts(s.Object)...), movesNoName: true}, whole)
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
			w.emit(Truncate{Table: w.rangeVar(rel.GetRangeVar()), Only: !rel.GetRangeVar().Inh, Cascade: n.TruncateStmt.Behavior == pg_query.DropBehavior_DROP_CASCADE}, whole)
		}
	case *pg_query.Node_AlterDomainStmt:
		w.emit(AlterDomain{Domain: w.names(n.AlterDomainStmt.TypeName), movesNoName: true}, whole)
	case *pg_query.Node_CreateDomainStmt:
		w.emit(AlterDomain{Domain: w.names(n.CreateDomainStmt.Domainname)}, whole)
	case *pg_query.Node_AlterFunctionStmt:
		s := n.AlterFunctionStmt
		w.emit(AlterFunction{Function: w.names(s.Func.Objname), refusal: w.functionSettings(s.Actions, text, true)}, whole)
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
		outerControl, outerNonControl, outerParameters := w.plControl, w.plNonControl, w.parameters
		w.plControl, w.plNonControl, w.parameters = false, false, nil
		err := w.body(language, body, "create function pg_temp.ib_do() returns void language plpgsql as $ib_do$"+body+"$ib_do$")
		controlOnly := w.plControl && !w.plNonControl
		w.plControl, w.plNonControl, w.parameters = outerControl, outerNonControl, outerParameters
		if err != nil {
			return err
		}
		if controlOnly {
			w.emit(DML{}, whole)
		}
		return nil
	case *pg_query.Node_CreateTrigStmt:
		w.emit(TableStatement{Kind: TableCreateTrigger, Table: w.rangeVar(n.CreateTrigStmt.Relation)}, whole)
	case *pg_query.Node_CommentStmt:
		s := n.CommentStmt
		st := TableStatement{Kind: TableComment}
		parts := objectParts(s.Object)
		st.CommentTarget = map[pg_query.ObjectType]string{
			pg_query.ObjectType_OBJECT_ROLE: "role", pg_query.ObjectType_OBJECT_DATABASE: "database",
			pg_query.ObjectType_OBJECT_TABLESPACE: "tablespace", pg_query.ObjectType_OBJECT_TABLE: "table",
			pg_query.ObjectType_OBJECT_COLUMN: "column", pg_query.ObjectType_OBJECT_INDEX: "index",
			pg_query.ObjectType_OBJECT_SEQUENCE: "sequence", pg_query.ObjectType_OBJECT_VIEW: "view",
			pg_query.ObjectType_OBJECT_MATVIEW: "materialized view", pg_query.ObjectType_OBJECT_FUNCTION: "function",
			pg_query.ObjectType_OBJECT_PROCEDURE: "procedure", pg_query.ObjectType_OBJECT_ROUTINE: "routine",
			pg_query.ObjectType_OBJECT_TYPE: "type", pg_query.ObjectType_OBJECT_DOMAIN: "domain",
			pg_query.ObjectType_OBJECT_SCHEMA: "schema", pg_query.ObjectType_OBJECT_EXTENSION: "extension",
			pg_query.ObjectType_OBJECT_PUBLICATION: "publication",
		}[s.Objtype]
		switch s.Objtype {
		case pg_query.ObjectType_OBJECT_ROLE, pg_query.ObjectType_OBJECT_DATABASE, pg_query.ObjectType_OBJECT_TABLESPACE:
			st.CommentScope = CommentShared
		case pg_query.ObjectType_OBJECT_TABLE:
			st.Table = w.name(parts...)
			st.CommentScope = CommentLocal
		case pg_query.ObjectType_OBJECT_COLUMN:
			st.Table, st.Column = w.name(parts[:len(parts)-1]...), parts[len(parts)-1]
			st.CommentScope = CommentLocal
		case pg_query.ObjectType_OBJECT_INDEX, pg_query.ObjectType_OBJECT_SEQUENCE, pg_query.ObjectType_OBJECT_VIEW,
			pg_query.ObjectType_OBJECT_MATVIEW, pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE,
			pg_query.ObjectType_OBJECT_ROUTINE, pg_query.ObjectType_OBJECT_TYPE, pg_query.ObjectType_OBJECT_DOMAIN,
			pg_query.ObjectType_OBJECT_SCHEMA, pg_query.ObjectType_OBJECT_EXTENSION:
			st.CommentScope = CommentLocal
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
		w.emit(NoTable{ChangesRole: true, role: true}, whole)
	case *pg_query.Node_AlterRoleSetStmt:
		w.emit(NoTable{ChangesRole: true, role: true, refusal: w.settingsChange("an alter role", n.AlterRoleSetStmt.Setstmt, text)}, whole)
	case *pg_query.Node_AlterDatabaseSetStmt:
		w.emit(NoTable{refusal: w.settingsChange("an alter database", n.AlterDatabaseSetStmt.Setstmt, text)}, whole)
	case *pg_query.Node_VariableSetStmt:
		s := n.VariableSetStmt
		w.emit(NoTable{ChangesRole: s.Name == "role" || s.Name == "session_authorization" || s.Kind == pg_query.VariableSetKind_VAR_RESET_ALL, refusal: w.setRefusal(s, text)}, whole)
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

func (w *libpgQueryWalk) conflictTarget(at int) string {
	text := w.parsed[at:]
	tokens, err := lexedTokens(text)
	if err != nil {
		return ""
	}
	end := 2
	for depth := 0; end < len(tokens); end++ {
		switch {
		case punctAt(text, tokens, end, "("), punctAt(text, tokens, end, "["):
			depth++
		case punctAt(text, tokens, end, ")"), punctAt(text, tokens, end, "]"):
			depth--
		case depth == 0 && wordAt(text, tokens, end) == "do" && !punctAt(text, tokens, end-1, "."):
			goto done
		}
	}
done:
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

func (w *libpgQueryWalk) movedTo(schema string, from RelationName) RelationName {
	to := w.name(schema, from.Name)
	if from.Placeholder != "" {
		to = RelationName{Placeholder: from.Placeholder}
	}
	return to
}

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
		w.emit(TableStatement{Kind: TableRename, Table: w.rangeVar(s.Relation)}, whole)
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
		w.emit(AlterDomain{Domain: w.name(objectParts(s.Object)...), movesNoName: true}, whole)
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
		safe := func(column string, index RelationName) {
			w.emit(TableStatement{Kind: TableSafeAlter, Table: table, Column: column, Index: index, ChangesOwner: cmd.Subtype == pg_query.AlterTableType_AT_ChangeOwner, References: w.referenceTargets(node.ProtoReflect())}, scope)
		}
		switch cmd.Subtype {
		case pg_query.AlterTableType_AT_AddColumn:
			w.emit(AddColumn{Table: table, Column: addedColumn(cmd.Def.GetColumnDef(), w), References: w.referenceTargets(node.ProtoReflect())}, scope, tableParts...)
		case pg_query.AlterTableType_AT_AddConstraint:
			c := cmd.Def.GetConstraint()
			switch c.Contype {
			case pg_query.ConstrType_CONSTR_CHECK, pg_query.ConstrType_CONSTR_FOREIGN:
				safe("", RelationName{})
			case pg_query.ConstrType_CONSTR_UNIQUE, pg_query.ConstrType_CONSTR_PRIMARY:
				if c.Indexname != "" {
					safe("", w.name(c.Indexname))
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
			safe(cmd.Name, RelationName{})
		case pg_query.AlterTableType_AT_SetIdentity:
			options := true
			for _, item := range cmd.Def.GetList().GetItems() {
				if name := item.GetDefElem().GetDefname(); name != "generated" && name != "restart" {
					options = false
				}
			}
			if options {
				safe(cmd.Name, RelationName{})
				break
			}
			w.emit(UnclassifiedAlter{Table: table}, scope, tableParts...)
		case pg_query.AlterTableType_AT_ValidateConstraint:
			safe("", RelationName{})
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
			safe("", RelationName{})
		case pg_query.AlterTableType_AT_ReplicaIdentity:
			var index RelationName
			if identity := cmd.Def.GetReplicaIdentityStmt(); identity.GetIdentityType() == "i" {
				index = w.name(identity.GetName())
			}
			safe("", index)
		case pg_query.AlterTableType_AT_DetachPartition, pg_query.AlterTableType_AT_DetachPartitionFinalize:
			w.emit(TableStatement{Kind: TableSafeAlter, Table: table, Detached: w.rangeVar(cmd.Def.GetPartitionCmd().Name)}, scope)
		case pg_query.AlterTableType_AT_AlterColumnType:
			def := cmd.Def.GetColumnDef()
			schema, name, dimensions, modifiers := typeParts(def.TypeName)
			st := AlterColumnType{Table: table, Column: cmd.Name, Type: name, TypeSchema: schema,
				TypeArrayDimensions: dimensions, TypeModifiers: modifiers, Using: def.RawDefault != nil}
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

func (w *libpgQueryWalk) referenceTargets(message protoreflect.Message) []RelationName {
	var targets []*pg_query.RangeVar
	visitMessages(message, func(message protoreflect.Message) {
		if constraint, ok := message.Interface().(*pg_query.Constraint); ok && constraint.GetPktable() != nil {
			targets = append(targets, constraint.GetPktable())
		}
	})
	slices.SortStableFunc(targets, func(a, b *pg_query.RangeVar) int { return int(a.GetLocation() - b.GetLocation()) })
	var names []RelationName
	for _, target := range targets {
		names = append(names, w.rangeVar(target))
	}
	return names
}

func addedColumn(def *pg_query.ColumnDef, w *libpgQueryWalk) AddedColumn {
	schema, name, dimensions, modifiers := typeParts(def.TypeName)
	column := AddedColumn{Name: def.Colname, Type: name, TypeSchema: schema,
		TypeArrayDimensions: dimensions, TypeModifiers: modifiers, Catalog: schema == "pg_catalog"}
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
	f := CreateFunction{Name: w.names(s.Funcname), refusal: w.functionSettings(s.Options, text, false)}
	var args []string
	for _, node := range s.Parameters {
		p := node.GetFunctionParameter()
		switch p.Mode {
		case pg_query.FunctionParameterMode_FUNC_PARAM_IN, pg_query.FunctionParameterMode_FUNC_PARAM_INOUT,
			pg_query.FunctionParameterMode_FUNC_PARAM_VARIADIC, pg_query.FunctionParameterMode_FUNC_PARAM_DEFAULT:
			args = append(args, typeIdentity(p.ArgType))
			f.copiesType = f.copiesType || p.ArgType.PctType
			if names := p.ArgType.Names; len(names) > 0 {
				f.underscoreArg = f.underscoreArg || strings.HasPrefix(names[len(names)-1].GetString_().GetSval(), "_")
			}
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
	if body := s.SqlBody; body != nil {
		if body.GetReturnStmt() != nil {
			w.emit(w.dml(body), nil)
			return nil
		}
		for _, list := range body.GetList().GetItems() {
			for _, stmt := range list.GetList().GetItems() {
				if err := w.statement(stmt, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if !hasBody {
		return nil
	}
	if f.Language == "plpgsql" {
		outer := w.parameters
		w.parameters = nil
		for _, node := range s.Parameters {
			w.parameters = append(w.parameters, systemIntegerType(node.GetFunctionParameter().GetArgType(), w.parsed))
		}
		err := w.body(f.Language, f.Body, text)
		w.parameters = outer
		return err
	}
	return w.body(f.Language, f.Body, "")
}

func (w *libpgQueryWalk) body(language, body, plpgsqlText string) error {
	switch language {
	case "plpgsql":
		return w.plpgsql(plpgsqlText)
	case "sql":
		return w.sql(body)
	}
	w.emit(DynamicSQL{}, nil)
	return nil
}

var rowtypeAsRecord = regexp.MustCompile(`(?i)[A-Za-z0-9_."$]+\s*%\s*rowtype`)

func (w *libpgQueryWalk) plpgsql(text string) error {
	out, err := pgparser.ParsePlPgSqlToJSON(rowtypeAsRecord.ReplaceAllString(text, "record"))
	if err != nil {
		return fmt.Errorf("libpg_query's PL/pgSQL compile refuses the function whose first line is %q: %w", firstLine(text), err)
	}
	var functions []map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &functions); err != nil {
		return fmt.Errorf("read libpg_query's PL/pgSQL tree: %w", err)
	}
	for _, function := range functions {
		f := function["PLpgSQL_function"]
		outer := w.datums
		w.datums = w.datumIntegers(f["datums"])
		err := w.plExpressionsIn(f["datums"])
		if err == nil {
			err = w.plStatement(f["action"])
		}
		w.datums = outer
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *libpgQueryWalk) datumIntegers(v any) map[string][]bool {
	integers := map[string][]bool{}
	list, _ := v.([]any)
	for i, item := range list {
		datum, _ := item.(map[string]any)
		for _, value := range datum {
			d, _ := value.(map[string]any)
			refname, ok := d["refname"].(string)
			if !ok {
				continue
			}
			integer := false
			if i < len(w.parameters) {
				integer = w.parameters[i]
			} else {
				datatype, _ := d["datatype"].(map[string]any)
				typ, _ := datatype["PLpgSQL_type"].(map[string]any)
				typname, _ := typ["typname"].(string)
				integer = declaredSystemInteger(typname)
			}
			integers[refname] = append(integers[refname], integer)
		}
	}
	return integers
}

func declaredSystemInteger(typname string) bool {
	text := "select null::" + typname
	tree, err := parseTree(text)
	if err != nil || len(tree.GetStmts()) != 1 {
		return false
	}
	targets := tree.GetStmts()[0].GetStmt().GetSelectStmt().GetTargetList()
	if len(targets) != 1 {
		return false
	}
	cast := targets[0].GetResTarget().GetVal().GetTypeCast()
	return cast != nil && systemIntegerType(cast.GetTypeName(), text)
}

var systemIntegerKeywords = map[pg_query.Token]bool{
	pg_query.Token_SMALLINT: true, pg_query.Token_INT_P: true, pg_query.Token_INTEGER: true, pg_query.Token_BIGINT: true,
}

func systemIntegerType(tn *pg_query.TypeName, text string) bool {
	parts := stringParts(tn.GetNames())
	if tn.GetPctType() || tn.GetSetof() || len(tn.GetArrayBounds()) != 0 || len(tn.GetTypmods()) != 0 || len(parts) != 2 ||
		parts[0] != "pg_catalog" || parts[1] != "int2" && parts[1] != "int4" && parts[1] != "int8" {
		return false
	}
	at := int(tn.GetLocation())
	if at < 0 || at >= len(text) {
		return false
	}
	word := text[at:]
	if end := strings.IndexFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' }); end >= 0 {
		word = word[:end]
	}
	scanned, err := pgquery.Scan(word)
	return err == nil && len(scanned.GetTokens()) == 1 && systemIntegerKeywords[scanned.GetTokens()[0].GetToken()]
}

func (w *libpgQueryWalk) integerVariable(argument *pg_query.Node) bool {
	fields := argument.GetColumnRef().GetFields()
	if len(fields) != 1 || fields[0].GetString_() == nil {
		return false
	}
	integers := w.datums[fields[0].GetString_().GetSval()]
	return len(integers) == 1 && integers[0]
}

var postgresCatalogTypeNames = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range strings.Fields(`
		aclitem any anyarray anycompatible anycompatiblearray anycompatiblemultirange anycompatiblenonarray
		anycompatiblerange anyelement anyenum anymultirange anynonarray anyrange bit bool box bpchar bytea char cid
		cidr circle cstring date datemultirange daterange event_trigger fdw_handler float4 float8 gtsvector
		index_am_handler inet int2 int2vector int4 int4multirange int4range int8 int8multirange int8range internal
		interval json jsonb jsonpath language_handler line lseg macaddr macaddr8 money name numeric nummultirange
		numrange oid oidvector path pg_attribute pg_brin_bloom_summary pg_brin_minmax_multi_summary pg_class
		pg_ddl_command pg_dependencies pg_lsn pg_mcv_list pg_ndistinct pg_node_tree pg_proc pg_snapshot pg_type point
		polygon record refcursor regclass regcollation regconfig regdictionary regnamespace regoper regoperator regproc
		regprocedure regrole regtype table_am_handler text tid time timestamp timestamptz timetz trigger tsm_handler
		tsmultirange tsquery tsrange tstzmultirange tstzrange tsvector txid_snapshot unknown uuid varbit varchar void
		xid xid8 xml
		_record _aclitem _bit _bool _box _bpchar _bytea _char _cid _cidr _circle _cstring _date _datemultirange
		_daterange _float4 _float8 _gtsvector _inet _int2 _int2vector _int4 _int4multirange _int4range _int8
		_int8multirange _int8range _interval _json _jsonb _jsonpath _line _lseg _macaddr _macaddr8 _money _name
		_numeric _nummultirange _numrange _oid _oidvector _path _pg_lsn _pg_snapshot _point _polygon _refcursor
		_regclass _regcollation _regconfig _regdictionary _regnamespace _regoper _regoperator _regproc _regprocedure
		_regrole _regtype _text _tid _time _timestamp _timestamptz _timetz _tsmultirange _tsquery _tsrange
		_tstzmultirange _tstzrange _tsvector _txid_snapshot _uuid _varbit _varchar _xid _xid8 _xml`) {
		names[name] = true
	}
	for _, relation := range strings.Fields(`
		pg_aggregate pg_am pg_amop pg_amproc pg_attrdef pg_attribute pg_auth_members pg_authid pg_cast pg_class
		pg_collation pg_constraint pg_conversion pg_database pg_db_role_setting pg_default_acl pg_depend
		pg_description pg_enum pg_event_trigger pg_extension pg_foreign_data_wrapper pg_foreign_server
		pg_foreign_table pg_index pg_inherits pg_init_privs pg_language pg_largeobject pg_largeobject_metadata
		pg_namespace pg_opclass pg_operator pg_opfamily pg_parameter_acl pg_partitioned_table pg_policy pg_proc
		pg_publication pg_publication_namespace pg_publication_rel pg_range pg_replication_origin pg_rewrite
		pg_seclabel pg_sequence pg_shdepend pg_shdescription pg_shseclabel pg_statistic pg_statistic_ext
		pg_statistic_ext_data pg_subscription pg_subscription_rel pg_tablespace pg_transform pg_trigger pg_ts_config
		pg_ts_config_map pg_ts_dict pg_ts_parser pg_ts_template pg_type pg_user_mapping
		pg_aios pg_available_extension_versions pg_available_extensions pg_backend_memory_contexts pg_config
		pg_cursors pg_file_settings pg_group pg_hba_file_rules pg_ident_file_mappings pg_indexes pg_locks pg_matviews
		pg_policies pg_prepared_statements pg_prepared_xacts pg_publication_tables pg_replication_origin_status
		pg_replication_slots pg_roles pg_rules pg_seclabels pg_sequences pg_settings pg_shadow pg_shmem_allocations
		pg_shmem_allocations_numa pg_stat_activity pg_stat_all_indexes pg_stat_all_tables pg_stat_archiver
		pg_stat_bgwriter pg_stat_checkpointer pg_stat_database pg_stat_database_conflicts pg_stat_gssapi pg_stat_io
		pg_stat_progress_analyze pg_stat_progress_basebackup pg_stat_progress_cluster pg_stat_progress_copy
		pg_stat_progress_create_index pg_stat_progress_vacuum pg_stat_recovery_prefetch pg_stat_replication
		pg_stat_replication_slots pg_stat_slru pg_stat_ssl pg_stat_subscription pg_stat_subscription_stats
		pg_stat_sys_indexes pg_stat_sys_tables pg_stat_user_functions pg_stat_user_indexes pg_stat_user_tables
		pg_stat_wal pg_stat_wal_receiver pg_stat_xact_all_tables pg_stat_xact_sys_tables pg_stat_xact_user_functions
		pg_stat_xact_user_tables pg_statio_all_indexes pg_statio_all_sequences pg_statio_all_tables
		pg_statio_sys_indexes pg_statio_sys_sequences pg_statio_sys_tables pg_statio_user_indexes
		pg_statio_user_sequences pg_statio_user_tables pg_stats pg_stats_ext pg_stats_ext_exprs pg_tables
		pg_timezone_abbrevs pg_timezone_names pg_user pg_user_mappings pg_views pg_wait_events`) {
		names[relation], names["_"+relation] = true, true
	}
	return names
}()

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
		switch kind {
		case "PLpgSQL_stmt_block", "PLpgSQL_stmt_assign", "PLpgSQL_stmt_if", "PLpgSQL_stmt_case",
			"PLpgSQL_stmt_loop", "PLpgSQL_stmt_while", "PLpgSQL_stmt_fori", "PLpgSQL_stmt_forc",
			"PLpgSQL_stmt_foreach_a", "PLpgSQL_stmt_exit", "PLpgSQL_stmt_return", "PLpgSQL_stmt_return_next",
			"PLpgSQL_stmt_fetch", "PLpgSQL_stmt_raise", "PLpgSQL_stmt_assert", "PLpgSQL_stmt_getdiag",
			"PLpgSQL_stmt_close", "PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback":
			w.plControl = true
		case "PLpgSQL_stmt_open":
			w.plControl = true
			w.plNonControl = w.plNonControl || plField(b, "query") != nil || plField(b, "dynquery") != nil
		default:
			w.plNonControl = true
		}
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

func (w *libpgQueryWalk) template(format string, integer func(argument int) bool) error {
	added := map[string]string{}
	text, _, ok := renderTemplate(format, func(placeholder string) string {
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

func comparableReading(st Statement, refusals bool) Statement {
	switch s := st.(type) {
	case NoTable:
		s.Head = ""
		if !refusals {
			s.refusal = anySize{}
		}
		return s
	case Unclassified:
		s.Head = ""
		return s
	case UnclassifiedAlter:
		s.Words = ""
		return s
	case DML:
		s.refusal = anySize{}
		return s
	case DynamicSQL:
		s.why = ""
		return s
	case CreateFunction:
		s.parameters, s.trigger = "", false
		if !refusals {
			s.refusal = anySize{}
		}
		return s
	case AlterFunction:
		if !refusals {
			s.refusal = anySize{}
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

func mandatoryPartialReading(st Statement) Statement {
	switch s := st.(type) {
	case AddColumn:
		s.Column = AddedColumn{Name: s.Column.Name}
		return s
	case AlterColumnType:
		return AlterColumnType{Table: s.Table, Column: s.Column}
	}
	return st
}

func sameReadings(got, want []Statement, sqlBodies map[int]bool, refusals bool) error {
	type indexed struct {
		st Statement
		at int
	}
	split := func(statements []Statement) (rest []indexed, unplaced []string) {
		for i, st := range statements {
			if n, ok := st.(NoTable); ok && n.Head == "set_config" {
				setting := comparableReading(n, refusals).(NoTable)
				unplaced = append(unplaced, fmt.Sprintf("%t: %s: %s", setting.ChangesRole, setting.refusal.why, setting.refusal.fix))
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
			g, l = mandatoryPartialReading(g), mandatoryPartialReading(l)
		}
		if !reflect.DeepEqual(g, l) {
			return fmt.Errorf("statement %d: the reader reads %#v, libpg_query %#v (the reader's %d statements: %#v; libpg_query's %d: %#v)", i+1, g, l, len(got), got, len(want), want)
		}
	}
	return nil
}
