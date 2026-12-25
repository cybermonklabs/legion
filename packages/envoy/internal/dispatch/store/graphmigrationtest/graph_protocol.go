package graphmigrationtest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	graphTxOpen          = "graph_tx_open"
	graphTxLockNodes     = "graph_tx_lock_nodes"
	graphTxAppendTuples  = "graph_tx_append_tuples"
	graphTxSeal          = "graph_tx_seal"
	graphTxClose         = "graph_tx_close"
	graphTxMigrationFile = "graph_tx_migration_file"
	graphCloseConstraint = "graph_transactions_close"
	migrationFileSetting = "dispatch.migration_file"
)

const graphRowBound = 1000

func selectedCall(s sqlStatement) (schema, name string, args []*pg_query.Node, ok bool) {
	if s.node != "SelectStmt" {
		return "", "", nil, false
	}
	selected := s.tree.GetSelectStmt()
	if !protocolSelectFields.admits(selected.ProtoReflect()) || len(selected.GetTargetList()) != 1 ||
		selected.GetLimitOption() != pg_query.LimitOption_LIMIT_OPTION_DEFAULT || selected.GetOp() != pg_query.SetOperation_SETOP_NONE {
		return "", "", nil, false
	}
	target := selected.GetTargetList()[0].GetResTarget()
	if !protocolTargetFields.admits(target.ProtoReflect()) {
		return "", "", nil, false
	}
	call := target.GetVal().GetFuncCall()
	if !protocolCallFields.admits(call.ProtoReflect()) || call.GetFuncformat() != pg_query.CoercionForm_COERCE_EXPLICIT_CALL {
		return "", "", nil, false
	}
	parts := names(call.GetFuncname())
	switch len(parts) {
	case 1:
		return "", parts[0], call.GetArgs(), true
	case 2:
		return parts[0], parts[1], call.GetArgs(), true
	}
	return "", "", nil, false
}

type protocolCall struct {
	function string
	args     []*pg_query.Node
}

func protocolCallOf(s sqlStatement) (protocolCall, bool) {
	schema, name, args, ok := selectedCall(s)
	if !ok || (schema != "" && schema != "public") {
		return protocolCall{}, false
	}
	switch name {
	case graphTxOpen, graphTxLockNodes, graphTxAppendTuples, graphTxSeal:
		return protocolCall{function: name, args: args}, true
	}
	return protocolCall{}, false
}

type protocolArgs struct {
	writer                                    map[string]any
	documents, modes, nodeKinds, nodeIDs      []string
	fromKinds, fromIDs, kinds, toKinds, toIDs []string
	asserted                                  []bool
}

func (c protocolCall) read() (protocolArgs, string) {
	var a protocolArgs
	texts := func(first int, into ...*[]string) string {
		for i, target := range into {
			values, ok := arrayLiteral(c.args[first+i], "text")
			if !ok {
				return fmt.Sprintf("gives argument %d otherwise than as a literal text[] with no null element ('{…}'::text[])", first+i+1)
			}
			*target = values
		}
		return ""
	}
	switch c.function {
	case graphTxOpen:
		if len(c.args) != 5 {
			return a, "takes five arguments"
		}
		writer, ok := writerLiteral(c.args[0])
		if !ok {
			return a, "gives its writer otherwise than as a JSON object literal"
		}
		a.writer = writer
		if why := texts(1, &a.documents, &a.modes, &a.nodeKinds, &a.nodeIDs); why != "" {
			return a, why
		}
		if len(a.documents) != len(a.modes) {
			return a, fmt.Sprintf("gives %d documents and %d modes, which must be of one length", len(a.documents), len(a.modes))
		}
		if len(a.nodeKinds) != len(a.nodeIDs) {
			return a, fmt.Sprintf("gives %d node kinds and %d node ids, which must be of one length", len(a.nodeKinds), len(a.nodeIDs))
		}
	case graphTxLockNodes:
		if len(c.args) != 2 {
			return a, "takes two arguments"
		}
		if why := texts(0, &a.nodeKinds, &a.nodeIDs); why != "" {
			return a, why
		}
		if len(a.nodeKinds) != len(a.nodeIDs) {
			return a, fmt.Sprintf("gives %d node kinds and %d node ids, which must be of one length", len(a.nodeKinds), len(a.nodeIDs))
		}
		if len(a.nodeKinds) == 0 {
			return a, "locks no node"
		}
	case graphTxAppendTuples:
		if len(c.args) != 6 {
			return a, "takes six arguments"
		}
		if why := texts(0, &a.fromKinds, &a.fromIDs, &a.kinds, &a.toKinds, &a.toIDs); why != "" {
			return a, why
		}
		flags, ok := arrayLiteral(c.args[5], "bool")
		if !ok {
			return a, "gives argument 6 otherwise than as a literal boolean[] with no null element ('{…}'::boolean[])"
		}
		for _, flag := range flags {
			value, ok := booleanInput(flag)
			if !ok {
				return a, fmt.Sprintf("gives the asserted flag %q, which is no boolean", flag)
			}
			a.asserted = append(a.asserted, value)
		}
		n := len(a.fromKinds)
		if len(a.fromIDs) != n || len(a.kinds) != n || len(a.toKinds) != n || len(a.toIDs) != n || len(a.asserted) != n {
			return a, "gives arrays of unequal lengths, which must be of one length"
		}
		if n == 0 {
			return a, "appends no row"
		}
	case graphTxSeal:
		if len(c.args) != 0 {
			return a, "takes no argument"
		}
	}
	return a, ""
}

func (c protocolCall) rows(a protocolArgs) map[string]int {
	switch c.function {
	case graphTxOpen:
		rows := map[string]int{"graph_transactions": 1, "graph_node_heads": len(a.nodeIDs)}
		if len(a.documents) > 0 {
			rows["graph_document_gates"] = len(a.documents)
		}
		return rows
	case graphTxLockNodes:
		return map[string]int{"graph_node_heads": len(a.nodeIDs)}
	case graphTxAppendTuples:
		return map[string]int{"graph_tuples": len(a.fromKinds)}
	}
	return nil
}

func closeFiring(s sqlStatement) bool {
	if s.node != "ConstraintsSetStmt" {
		return false
	}
	set := s.tree.GetConstraintsSetStmt()
	if !closeFiringFields.admits(set.ProtoReflect()) || len(set.GetConstraints()) != 1 {
		return false
	}
	constraint := set.GetConstraints()[0].GetRangeVar()
	if !writtenTableFields.admits(constraint.ProtoReflect()) || constraint.GetCatalogname() != "" || constraint.GetAlias() != nil {
		return false
	}
	schema := constraint.GetSchemaname()
	return constraint.GetRelname() == graphCloseConstraint && (schema == "" || schema == "public")
}

func migrationFileMarker(s sqlStatement, file string) bool {
	setting, value, local, ok := setConfigConstants(s)
	return ok && setting == migrationFileSetting && value == file && local
}

func setConfigConstants(s sqlStatement) (setting, value string, local, ok bool) {
	schema, name, args, selected := selectedCall(s)
	if !selected || (schema != "" && schema != "pg_catalog") || strings.ToLower(name) != "set_config" || len(args) != 3 {
		return "", "", false, false
	}
	setting, settingOK := bareString(args[0])
	value, valueOK := bareString(args[1])
	local, localOK := booleanConstant(args[2])
	return strings.ToLower(setting), value, local, settingOK && valueOK && localOK
}

func booleanConstant(value *pg_query.Node) (bool, bool) {
	c := value.GetAConst()
	if !aConst(c) || c.GetBoolval() == nil {
		return false, false
	}
	return c.GetBoolval().GetBoolval(), true
}

func writerLiteral(node *pg_query.Node) (map[string]any, bool) {
	text, ok := bareString(node)
	if !ok {
		cast := node.GetTypeCast()
		if !keyCastFields.admits(cast.ProtoReflect()) || !typeNamed(cast.GetTypeName(), "jsonb", false) {
			return nil, false
		}
		if text, ok = bareString(cast.GetArg()); !ok {
			return nil, false
		}
	}
	var writer map[string]any
	if err := json.Unmarshal([]byte(text), &writer); err != nil || writer == nil {
		return nil, false
	}
	return writer, true
}

func arrayLiteral(node *pg_query.Node, element string) ([]string, bool) {
	cast := node.GetTypeCast()
	if !keyCastFields.admits(cast.ProtoReflect()) || !typeNamed(cast.GetTypeName(), element, true) {
		return nil, false
	}
	if array := cast.GetArg().GetAArrayExpr(); array != nil {
		if !constant(cast.GetArg()) {
			return nil, false
		}
		values := make([]string, 0, len(array.GetElements()))
		for _, item := range array.GetElements() {
			if element == "bool" {
				value, ok := booleanConstant(item)
				if !ok {
					return nil, false
				}
				values = append(values, strconv.FormatBool(value))
			} else {
				value, ok := bareString(item)
				if !ok {
					return nil, false
				}
				values = append(values, value)
			}
		}
		return values, true
	}
	text, ok := bareString(cast.GetArg())
	if !ok {
		return nil, false
	}
	return parseArrayLiteral(text)
}

func typeNamed(t *pg_query.TypeName, typ string, array bool) bool {
	if !typeNameFields.admits(t.ProtoReflect()) || len(t.GetTypmods()) > 0 {
		return false
	}
	bounds := t.GetArrayBounds()
	switch {
	case array && (len(bounds) != 1 || bounds[0].GetInteger().GetIval() != -1):
		return false
	case !array && len(bounds) != 0:
		return false
	}
	parts := names(t.GetNames())
	switch len(parts) {
	case 1:
		return parts[0] == typ
	case 2:
		return parts[0] == "pg_catalog" && parts[1] == typ
	}
	return false
}

func parseArrayLiteral(text string) ([]string, bool) {
	body, found := strings.CutPrefix(strings.TrimLeft(text, arraySpace), "{")
	if !found {
		return nil, false
	}
	body, found = strings.CutSuffix(strings.TrimRight(body, arraySpace), "}")
	if !found {
		return nil, false
	}
	elements := []string{}
	if strings.Trim(body, arraySpace) == "" {
		return elements, true
	}
	for i := 0; ; {
		for i < len(body) && strings.IndexByte(arraySpace, body[i]) >= 0 {
			i++
		}
		var element strings.Builder
		switch {
		case i == len(body):
			return nil, false
		case body[i] == '"':
			i++
			closed := false
			for i < len(body) && !closed {
				switch body[i] {
				case '\\':
					if i+1 == len(body) {
						return nil, false
					}
					element.WriteByte(body[i+1])
					i += 2
				case '"':
					closed = true
					i++
				default:
					element.WriteByte(body[i])
					i++
				}
			}
			if !closed {
				return nil, false
			}
			for i < len(body) && strings.IndexByte(arraySpace, body[i]) >= 0 {
				i++
			}
		default:
			escaped, trailing := false, 0
			for i < len(body) && body[i] != ',' {
				switch c := body[i]; c {
				case '{', '}', '"':
					return nil, false
				case '\\':
					if i+1 == len(body) {
						return nil, false
					}
					element.WriteByte(body[i+1])
					escaped, trailing = true, 0
					i += 2
				default:
					element.WriteByte(c)
					if strings.IndexByte(arraySpace, c) >= 0 {
						trailing++
					} else {
						trailing = 0
					}
					i++
				}
			}
			value := element.String()
			value = value[:len(value)-trailing]
			if value == "" || (!escaped && strings.EqualFold(value, "null")) {
				return nil, false
			}
			element.Reset()
			element.WriteString(value)
		}
		elements = append(elements, element.String())
		switch {
		case i == len(body):
			return elements, true
		case body[i] != ',':
			return nil, false
		}
		i++
	}
}

const arraySpace = " \t\n\r\v\f"

func booleanInput(text string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "true", "t", "yes", "y", "on", "1":
		return true, true
	case "false", "f", "no", "n", "off", "0":
		return false, true
	}
	return false, false
}

type sqlStatement struct {
	node string
	tree *pg_query.Node
	text string
}

func graphStatements(sql string) ([]sqlStatement, bool) {
	tree, err := pgmigrate.ParseTree(sql)
	if err != nil {
		return nil, false
	}
	nodes, ok := pgmigrate.StatementsOf(sql, tree)
	if !ok {
		return nil, false
	}
	statements := make([]sqlStatement, len(nodes))
	for i, node := range nodes {
		kind, _, ok := nodeOf(node)
		if !ok {
			return nil, false
		}
		raw := tree.GetStmts()[i]
		location, end := int(raw.GetStmtLocation()), len(sql)
		if raw.GetStmtLen() > 0 {
			end = location + int(raw.GetStmtLen())
		}
		statements[i] = sqlStatement{node: kind, tree: node, text: sql[location:end]}
	}
	return statements, true
}

func nodeOf(n *pg_query.Node) (kind string, m protoreflect.Message, ok bool) {
	if n == nil {
		return "", nil, false
	}
	rm := n.ProtoReflect()
	fd := rm.WhichOneof(rm.Descriptor().Oneofs().ByName("node"))
	if fd == nil {
		return "", nil, false
	}
	inner := rm.Get(fd).Message()
	return string(inner.Descriptor().Name()), inner, true
}

func walk(m protoreflect.Message, visit func(protoreflect.Message)) {
	if m == nil || !m.IsValid() {
		return
	}
	visit(m)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() != protoreflect.MessageKind:
		case fd.IsList():
			list := v.List()
			for i := range list.Len() {
				walk(list.Get(i).Message(), visit)
			}
		default:
			walk(v.Message(), visit)
		}
		return true
	})
}

func names(parts []*pg_query.Node) []string {
	out := make([]string, len(parts))
	for i, part := range parts {
		out[i] = part.GetString_().GetSval()
	}
	return out
}

type fieldList struct {
	kind   string
	fields []string
}

func (l *fieldList) admits(m protoreflect.Message) bool {
	if m == nil || !m.IsValid() {
		return false
	}
	if string(m.Descriptor().Name()) != l.kind {
		return false
	}
	if len(m.GetUnknown()) > 0 {
		return false
	}
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		if fd := fields.Get(i); m.Has(fd) && !slices.Contains(l.fields, fd.JSONName()) {
			return false
		}
	}
	return true
}

var (
	constantFields        = &fieldList{kind: "A_Const", fields: []string{"ival", "fval", "sval", "bsval", "boolval", "isnull", "location"}}
	typeNameFields        = &fieldList{kind: "TypeName", fields: []string{"names", "typemod", "typmods", "arrayBounds", "location"}}
	writtenTableFields    = &fieldList{kind: "RangeVar", fields: []string{"catalogname", "schemaname", "relname", "inh", "relpersistence", "alias", "location"}}
	insertFields          = &fieldList{kind: "InsertStmt", fields: []string{"relation", "cols", "selectStmt", "onConflictClause", "override", "returningList", "withClause"}}
	conflictClauseFields  = &fieldList{kind: "OnConflictClause", fields: []string{"action", "location"}}
	valuesQueryFields     = &fieldList{kind: "SelectStmt", fields: []string{"valuesLists", "limitOption", "op"}}
	listItemsFields       = &fieldList{kind: "List", fields: []string{"items"}}
	updateFields          = &fieldList{kind: "UpdateStmt", fields: []string{"relation", "targetList", "whereClause", "fromClause", "returningList", "withClause"}}
	setColumnFields       = &fieldList{kind: "ResTarget", fields: []string{"name", "val", "location"}}
	keyConjunctionFields  = &fieldList{kind: "BoolExpr", fields: []string{"boolop", "args", "location"}}
	keyComparisonFields   = &fieldList{kind: "A_Expr", fields: []string{"kind", "name", "lexpr", "rexpr", "location"}}
	keyRowFields          = &fieldList{kind: "RowExpr", fields: []string{"args", "row_format", "location"}}
	columnReferenceFields = &fieldList{kind: "ColumnRef", fields: []string{"fields", "location"}}
	keyCastFields         = &fieldList{kind: "TypeCast", fields: []string{"arg", "typeName", "location"}}
	addedColumnFields     = &fieldList{kind: "ColumnDef", fields: []string{"colname", "typeName", "compression", "is_local", "storage", "storage_name", "collClause", "constraints", "location"}}
	addedConstraintFields = &fieldList{kind: "Constraint", fields: []string{"contype", "conname", "raw_expr", "location"}}
	protocolSelectFields  = &fieldList{kind: "SelectStmt", fields: []string{"targetList", "limitOption", "op"}}
	protocolTargetFields  = &fieldList{kind: "ResTarget", fields: []string{"val", "location"}}
	protocolCallFields    = &fieldList{kind: "FuncCall", fields: []string{"funcname", "args", "funcformat", "location"}}
	closeFiringFields     = &fieldList{kind: "ConstraintsSetStmt", fields: []string{"constraints"}}
)

func constant(expr *pg_query.Node) bool {
	switch node := expr.GetNode().(type) {
	case *pg_query.Node_AConst:
		return aConst(node.AConst)
	case *pg_query.Node_AArrayExpr:
		for _, element := range node.AArrayExpr.GetElements() {
			if !aConst(element.GetAConst()) {
				return false
			}
		}
		return true
	}
	return false
}

func aConst(c *pg_query.A_Const) bool {
	return constantFields.admits(c.ProtoReflect())
}

func bareString(value *pg_query.Node) (string, bool) {
	c := value.GetAConst()
	if !aConst(c) || c.GetSval() == nil {
		return "", false
	}
	return c.GetSval().GetSval(), true
}
