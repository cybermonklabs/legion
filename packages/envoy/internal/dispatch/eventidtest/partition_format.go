package eventidtest

import (
	"encoding/json"
	"strings"
)

const partitionNamePlaceholder = "eventidtest_partition_name"

func disqualifyRecordLabels(raw json.RawMessage, records map[string]bool) {
	if list, ok := rawList(raw); ok {
		for _, value := range list {
			disqualifyRecordLabels(value, records)
		}
		return
	}
	fields, _ := objectFields(raw)
	if label := rawString(fields["label"]); label != "" {
		if _, exists := records[label]; exists {
			records[label] = false
		}
	}
	for _, value := range fields {
		disqualifyRecordLabels(value, records)
	}
}

func (w *sqlWalker) readPartitionLoop(raw json.RawMessage) error {
	fields, _ := objectFields(raw)
	record, _ := namedNode(fields["var"], "PLpgSQL_rec")
	recordFields, _ := objectFields(record)
	name := rawString(recordFields["refname"])
	outer := w.partitionRecords
	w.partitionRecords = nil
	defer func() { w.partitionRecords = outer }()
	if w.uniqueRecords[name] && partitionLoopKeepsRecord(fields["body"]) {
		expr, _ := namedNode(fields["query"], "PLpgSQL_expr")
		expression, _ := objectFields(expr)
		statements, err := parseStatements(rawString(expression["query"]))
		if isFatalParserError(err) {
			return err
		}
		if err == nil && len(statements) == 1 {
			columns := partitionQueryColumns(statements[0].stmt)
			if len(columns) > 0 {
				w.partitionRecords = map[string]map[string]bool{name: columns}
			}
		}
	}
	for field, value := range fields {
		if field != "var" {
			if err := w.walkPLValue(value); err != nil {
				return err
			}
		}
	}
	return nil
}

func partitionLoopKeepsRecord(raw json.RawMessage) bool {
	if list, ok := rawList(raw); ok {
		for _, value := range list {
			if !partitionLoopKeepsRecord(value) {
				return false
			}
		}
		return true
	}
	fields, ok := objectFields(raw)
	if !ok {
		return true
	}
	for kind, body := range fields {
		if strings.HasPrefix(kind, "PLpgSQL_stmt_") {
			switch kind {
			case "PLpgSQL_stmt_if":
			case "PLpgSQL_stmt_dynexecute":
				statement, _ := objectFields(body)
				for _, field := range []string{"into", "target"} {
					if value, present := statement[field]; present && string(value) != "false" && string(value) != "null" {
						return false
					}
				}
			default:
				return false
			}
		}
		if !partitionLoopKeepsRecord(body) {
			return false
		}
	}
	return true
}

func partitionQueryColumns(raw json.RawMessage) map[string]bool {
	body, ok := namedNode(raw, "SelectStmt")
	if !ok {
		return nil
	}
	fields, _ := objectFields(body)
	if rawString(fields["op"]) != "SETOP_NONE" || len(fields["withClause"]) > 0 || len(fields["intoClause"]) > 0 {
		return nil
	}
	var inherited map[string]bool
	from, _ := rawList(fields["fromClause"])
	if len(from) == 1 {
		if subquery, ok := namedNode(from[0], "RangeSubselect"); ok {
			subfields, _ := objectFields(subquery)
			alias, _ := objectFields(subfields["alias"])
			if len(alias["colnames"]) == 0 {
				inherited = partitionQueryColumns(subfields["subquery"])
			}
		}
	}
	targets, _ := rawList(fields["targetList"])
	if len(targets) == 1 && len(inherited) > 0 {
		target, _ := namedNode(targets[0], "ResTarget")
		targetFields, _ := objectFields(target)
		column, _ := namedNode(targetFields["val"], "ColumnRef")
		columnFields, _ := objectFields(column)
		parts, _ := rawList(columnFields["fields"])
		if len(parts) == 1 {
			if _, star := namedNode(parts[0], "A_Star"); star {
				return inherited
			}
		}
	}
	columns := map[string]bool{}
	for _, target := range targets {
		body, _ := namedNode(target, "ResTarget")
		fields, _ := objectFields(body)
		name := rawString(fields["name"])
		if name == "" {
			parts := columnNames(fields["val"])
			if len(parts) > 0 {
				name = parts[len(parts)-1]
			}
		}
		if name == "" {
			return nil
		}
		_, duplicate := columns[name]
		columns[name] = !duplicate && regclassExpression(fields["val"])
	}
	return columns
}

func columnNames(raw json.RawMessage) []string {
	body, ok := namedNode(raw, "ColumnRef")
	if !ok {
		return nil
	}
	fields, _ := objectFields(body)
	parts, _ := rawList(fields["fields"])
	names := make([]string, 0, len(parts))
	for _, part := range parts {
		name := rawStringValue(part)
		if name == "" {
			return nil
		}
		names = append(names, name)
	}
	return names
}

func regclassExpression(raw json.RawMessage) bool {
	body, ok := namedNode(raw, "TypeCast")
	if !ok {
		return false
	}
	fields, _ := objectFields(body)
	typename, _ := objectFields(fields["typeName"])
	return (functionIs(typename["names"], "regclass") || functionIs(typename["names"], "pg_catalog", "regclass")) &&
		len(typename["arrayBounds"]) == 0 && len(typename["typmods"]) == 0 && string(typename["setof"]) != "true"
}

func (w *sqlWalker) partitionName(raw json.RawMessage) bool {
	if regclassExpression(raw) {
		return true
	}
	if call, ok := namedNode(raw, "FuncCall"); ok {
		fields, _ := objectFields(call)
		args, _ := rawList(fields["args"])
		if functionIs(fields["funcname"], "pg_catalog", "quote_ident") && len(args) == 1 {
			for field := range fields {
				switch field {
				case "funcname", "args", "funcformat", "location":
				default:
					return false
				}
			}
			return true
		}
	}
	parts := columnNames(raw)
	return len(parts) == 2 && w.partitionRecords[parts[0]][parts[1]]
}

func (w *sqlWalker) formatOfPartitionDDL(value json.RawMessage) (string, bool, error) {
	template, args, ok := formatCall(value)
	if !ok || strings.Contains(template, partitionNamePlaceholder) {
		return "", false, nil
	}
	names := 0
	unknownLiterals := 0
	statement, count, ok := formatTemplate(template, func(index int, specifier byte) (string, bool) {
		if index >= len(args) {
			return "", false
		}
		switch specifier {
		case 's':
			if !w.partitionName(args[index]) {
				return "", false
			}
			names++
			return `"` + partitionNamePlaceholder + `"`, true
		case 'L':
			if literal, ok := plainStringConstant(args[index]); ok {
				if strings.Contains(literal, `\`) {
					return "", false
				}
				return "'" + strings.ReplaceAll(literal, "'", "''") + "'", true
			}
			unknownLiterals++
			return "'eventidtest literal value'", true
		default:
			return "", false
		}
	})
	if !ok || count != len(args) {
		return "", false, nil
	}
	statements, err := parseStatements(statement)
	if isFatalParserError(err) {
		return "", false, err
	}
	if err != nil || len(statements) != 1 || !partitionDDLStatement(statements[0].stmt, names) ||
		(unknownLiterals > 0 && nodeKind(statements[0].stmt) != "CommentStmt") {
		return "", false, nil
	}
	return statement, true, nil
}

func partitionDDLStatement(raw json.RawMessage, names int) bool {
	var relation json.RawMessage
	switch nodeKind(raw) {
	case "AlterTableStmt":
		body, _ := namedNode(raw, "AlterTableStmt")
		fields, _ := objectFields(body)
		commands, _ := rawList(fields["cmds"])
		if rawString(fields["objtype"]) != "OBJECT_TABLE" || len(commands) != 1 {
			return false
		}
		command, _ := namedNode(commands[0], "AlterTableCmd")
		commandFields, _ := objectFields(command)
		if rawString(commandFields["subtype"]) != "AT_EnableRowSecurity" {
			return false
		}
		relation = fields["relation"]
	case "CreatePolicyStmt":
		body, _ := namedNode(raw, "CreatePolicyStmt")
		fields, _ := objectFields(body)
		relation = fields["table"]
	case "GrantStmt":
		body, _ := namedNode(raw, "GrantStmt")
		fields, _ := objectFields(body)
		objects, _ := rawList(fields["objects"])
		if rawString(fields["objtype"]) != "OBJECT_TABLE" || string(fields["is_grant"]) == "true" || len(objects) != 1 {
			return false
		}
		relation, _ = namedNode(objects[0], "RangeVar")
	case "CommentStmt":
		body, _ := namedNode(raw, "CommentStmt")
		fields, _ := objectFields(body)
		if rawString(fields["objtype"]) != "OBJECT_POLICY" {
			return false
		}
		object, _ := namedNode(fields["object"], "List")
		objectFields, _ := objectFields(object)
		parts, _ := rawList(objectFields["items"])
		owners := 0
		for _, part := range parts[:max(len(parts)-1, 0)] {
			if rawStringValue(part) == partitionNamePlaceholder {
				owners++
			}
		}
		return owners == names && strings.Count(string(raw), partitionNamePlaceholder) == names
	default:
		return false
	}
	fields, _ := objectFields(relation)
	owners := 0
	if rawString(fields["relname"]) == partitionNamePlaceholder {
		owners++
	}
	return owners == names && strings.Count(string(raw), partitionNamePlaceholder) == names
}
