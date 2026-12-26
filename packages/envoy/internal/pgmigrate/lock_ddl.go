package pgmigrate

import (
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func (w *relationWalk) rememberExpressionDDL(s statement, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if node := s.tree.GetCreateCastStmt(); node != nil {
		return w.rememberCast(node)
	}
	if node := s.tree.GetDefineStmt(); node != nil && node.GetKind() == pg_query.ObjectType_OBJECT_OPERATOR {
		return w.rememberOperator(node, entry, bound)
	}
	if node := s.tree.GetAlterFunctionStmt(); node != nil {
		return w.rememberRoutineOptions(node, s.text, entry, bound)
	}
	if node := s.tree.GetDropStmt(); node != nil {
		return w.rememberDroppedObjects(node)
	}
	return nil
}

func (w *relationWalk) routineBySignature(object *pg_query.ObjectWithArgs) (lockFunction, bool, error) {
	parts := names(object.GetObjname())
	name, local := identifierName(parts), identifierName(parts)
	if len(parts) == 1 {
		local = identifierName(pgx.Identifier{w.defaultSchema, parts[0]})
	}
	types := make([]string, len(object.GetObjargs()))
	for i, node := range object.GetObjargs() {
		types[i] = identifierName(names(node.GetTypeName().GetNames()))
		if len(node.GetTypeName().GetArrayBounds()) != 0 {
			types[i] += "[]"
		}
	}
	signature := "(" + strings.Join(types, ",") + ")"
	if functions := w.functions[local]; object.GetArgsUnspecified() && len(functions) == 1 {
		return functions[0], true, nil
	}
	for _, f := range w.functions[local] {
		if f.id == "local:"+local+signature {
			return f, true, nil
		}
	}
	if w.q == nil {
		return lockFunction{}, false, nil
	}
	query := `select oid::pg_catalog.text,coalesce(proconfig,'{}'::pg_catalog.text[]) from pg_catalog.pg_proc where oid OPERATOR(pg_catalog.=) pg_catalog.to_regprocedure($1)::pg_catalog.oid`
	target := name + signature
	if object.GetArgsUnspecified() {
		query = `select oid::pg_catalog.text,coalesce(proconfig,'{}'::pg_catalog.text[]) from pg_catalog.pg_proc where oid OPERATOR(pg_catalog.=) pg_catalog.to_regproc($1)::pg_catalog.oid`
		target = name
	}
	f := lockFunction{name: name}
	err := w.q.QueryRow(w.ctx, query, target).Scan(&f.id, &f.config)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockFunction{}, false, nil
	}
	if err != nil {
		return lockFunction{}, false, err
	}
	if replacement, ok := w.replacements[f.id]; ok {
		return replacement, true, nil
	}
	return f, true, nil
}

func (w *relationWalk) rememberCast(node *pg_query.CreateCastStmt) error {
	source, err := w.columnTypeID(node.GetSourcetype())
	if err != nil {
		return err
	}
	target, err := w.columnTypeID(node.GetTargettype())
	if err != nil {
		return err
	}
	cast := expressionCast{method: "b"}
	if node.GetInout() {
		cast.method = "i"
	} else if node.GetFunc() != nil {
		f, found, err := w.routineBySignature(node.GetFunc())
		if err != nil {
			return err
		}
		if !found || source == 0 || target == 0 {
			w.unresolvedCasts = true
			return nil
		}
		cast.id, cast.method = f.id, "f"
	}
	contexts := []byte{'e'}
	switch node.GetContext() {
	case pg_query.CoercionContext_COERCION_IMPLICIT:
		contexts = []byte{'e', 'a', 'i'}
	case pg_query.CoercionContext_COERCION_ASSIGNMENT:
		contexts = []byte{'e', 'a'}
	}
	for _, context := range contexts {
		w.casts[expressionCastKey{source: source, target: target, context: context}] = []expressionCast{cast}
	}
	return nil
}

func (w *relationWalk) rememberOperator(node *pg_query.DefineStmt, entry *StatementLock, bound *EffectiveLockTimeout) error {
	name := names(node.GetDefnames())
	if len(name) == 1 {
		name = pgx.Identifier{w.defaultSchema, name[0]}
	}
	var operator expressionOperator
	var routine pgx.Identifier
	unresolved := false
	for _, item := range node.GetDefinition() {
		def := item.GetDefElem()
		operand := def.GetArg().GetTypeName()
		switch def.GetDefname() {
		case "leftarg", "rightarg":
			if operand == nil {
				continue
			}
			typeID, err := w.columnTypeID(operand)
			if err != nil {
				return err
			}
			unresolved = unresolved || typeID == 0
			if def.GetDefname() == "leftarg" {
				operator.left = typeID
			} else {
				operator.right = typeID
			}
		case "function", "procedure":
			routine = names(operand.GetNames())
		}
	}
	scope := newExpressionScope(w, entry, bound)
	if !unresolved && len(routine) != 0 {
		targets := []uint32{operator.left, operator.right}
		if operator.left == 0 {
			targets = targets[1:]
		}
		functions, err := scope.functionCandidates(functionCall{name: routine, argc: len(targets)})
		if err != nil {
			return err
		}
		for _, f := range functions {
			if slices.Equal(f.argTypes, targets) {
				operator.id, operator.result = f.id, f.result
				break
			}
		}
	}
	if operator.id == "" {
		w.unresolvedOperators[name[len(name)-1]] = true
		return nil
	}
	left, err := scope.typeInfo(operator.left)
	if err != nil {
		return err
	}
	right, err := scope.typeInfo(operator.right)
	if err != nil {
		return err
	}
	operator.leftCategory, operator.leftPreferred = left.category, left.preferred
	operator.rightCategory, operator.rightPreferred = right.category, right.preferred
	key := identifierName(name)
	w.operators[key] = append(w.operators[key], operator)
	return nil
}

func (w *relationWalk) rememberRoutineOptions(node *pg_query.AlterFunctionStmt, text string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if !slices.ContainsFunc(node.GetActions(), func(item *pg_query.Node) bool {
		return item.GetDefElem().GetDefname() == "security" || item.GetDefElem().GetArg().GetVariableSetStmt() != nil
	}) {
		return nil
	}
	f, found, err := w.routineBySignature(node.GetFunc())
	if err != nil {
		return err
	}
	if !found {
		return w.fallback(entry, bound, "unresolved routine "+identifierName(names(node.GetFunc().GetObjname())))
	}
	config, modeled := w.routineConfig[f.id]
	if !modeled {
		config = slices.Clone(f.config)
	}
	for _, item := range node.GetActions() {
		def := item.GetDefElem()
		if def.GetDefname() == "security" {
			w.routineSecurity[f.id] = def.GetArg().GetBoolean().GetBoolval()
			continue
		}
		setting := def.GetArg().GetVariableSetStmt()
		if setting == nil {
			continue
		}
		if setting.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL {
			config = nil
			continue
		}
		config = slices.DeleteFunc(config, func(value string) bool {
			name, _, _ := strings.Cut(value, "=")
			return strings.EqualFold(name, setting.GetName())
		})
		if setting.GetKind() == pg_query.VariableSetKind_VAR_SET_VALUE || setting.GetKind() == pg_query.VariableSetKind_VAR_SET_CURRENT {
			config = append(config, routineSetting(setting, text))
		}
	}
	w.routineConfig[f.id] = config
	return nil
}

func routineSetting(setting *pg_query.VariableSetStmt, text string) string {
	value := setting.GetName() + "="
	node := &pg_query.Node{Node: &pg_query.Node_VariableSetStmt{VariableSetStmt: setting}}
	if change, ok := timeoutChange(statement{tree: node, text: text}); ok && change.Known {
		value += change.Duration.String()
	}
	return value
}

func (w *relationWalk) rememberDroppedObjects(drop *pg_query.DropStmt) error {
	for _, object := range drop.GetObjects() {
		switch drop.GetRemoveType() {
		case pg_query.ObjectType_OBJECT_TABLE:
			parts := names(object.GetList().GetItems())
			name, err := w.qualifyName(identifierName(parts))
			if err != nil {
				return err
			}
			w.dropped[name] = true
			if relation := parts[len(parts)-1]; w.temporary[relation] == name {
				delete(w.temporary, relation)
			}
		case pg_query.ObjectType_OBJECT_CAST:
			types := object.GetList().GetItems()
			if len(types) != 2 {
				continue
			}
			source, err := w.columnTypeID(types[0].GetTypeName())
			if err != nil {
				return err
			}
			target, err := w.columnTypeID(types[1].GetTypeName())
			if err != nil {
				return err
			}
			for _, context := range []byte{'e', 'a', 'i'} {
				w.casts[expressionCastKey{source: source, target: target, context: context}] = nil
			}
		case pg_query.ObjectType_OBJECT_OPERATOR:
			target := object.GetObjectWithArgs()
			name := names(target.GetObjname())
			if len(name) == 1 {
				name = pgx.Identifier{w.defaultSchema, name[0]}
			}
			types := target.GetObjargs()
			if len(types) != 2 {
				continue
			}
			left, err := w.columnTypeID(types[0].GetTypeName())
			if err != nil {
				return err
			}
			right, err := w.columnTypeID(types[1].GetTypeName())
			if err != nil {
				return err
			}
			key := identifierName(name)
			w.operators[key] = append(w.operators[key], expressionOperator{left: left, right: right})
		}
	}
	return nil
}
