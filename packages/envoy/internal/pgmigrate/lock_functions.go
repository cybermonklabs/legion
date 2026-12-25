package pgmigrate

import (
	"fmt"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func functionParameters(node *pg_query.CreateFunctionStmt) []*pg_query.FunctionParameter {
	var parameters []*pg_query.FunctionParameter
	for _, item := range node.GetParameters() {
		parameter := item.GetFunctionParameter()
		if parameter.GetMode() != pg_query.FunctionParameterMode_FUNC_PARAM_OUT && parameter.GetMode() != pg_query.FunctionParameterMode_FUNC_PARAM_TABLE {
			parameters = append(parameters, parameter)
		}
	}
	return parameters
}

func (w *relationWalk) rememberFunction(node *pg_query.CreateFunctionStmt, text string) error {
	f := lockFunctionFromStatement(node, text)
	f.parameters = functionParameters(node)
	f.argc, f.minimum = len(f.parameters), len(f.parameters)
	types := make([]string, len(f.parameters))
	for i, parameter := range f.parameters {
		if parameter.GetDefexpr() != nil {
			f.minimum--
		}
		if parameter.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_VARIADIC {
			f.variadic = true
			f.minimum--
		}
		types[i] = identifierName(names(parameter.GetArgType().GetNames()))
		if len(parameter.GetArgType().GetArrayBounds()) != 0 {
			types[i] += "[]"
		}
	}
	signature := f.name + "(" + strings.Join(types, ",") + ")"
	f.id = "local:" + signature
	if w.q != nil {
		var id *string
		if err := w.q.QueryRow(w.ctx, `select to_regprocedure($1)::oid::text`, signature).Scan(&id); err != nil {
			return fmt.Errorf("resolve local function %s: %w", signature, err)
		}
		if id != nil {
			f.id = *id
			w.replacements[f.id] = f
		}
	}
	list := w.functions[f.name]
	for i, prior := range list {
		if prior.id == f.id {
			list[i] = f
			w.functions[f.name] = list
			return nil
		}
	}
	w.functions[f.name] = append(list, f)
	return nil
}

func (w *relationWalk) functionArguments(f lockFunction, call functionCall, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if replacement, ok := w.replacements[f.id]; ok {
		f = replacement
	}
	parameters := f.parameters
	if parameters == nil && f.definition != "" {
		statements, ok := parseStatements(f.definition)
		if !ok || len(statements) != 1 {
			return w.fallback(entry, bound, "unreadable function arguments of "+f.name)
		}
		parameters = functionParameters(statements[0].tree.GetCreateFunctionStmt())
	}
	for i, parameter := range parameters {
		if i < call.argc || parameter.GetDefexpr() == nil {
			continue
		}
		if err := w.expression(parameter.GetDefexpr(), entry, bound, "default argument of "+f.name); err != nil {
			return err
		}
	}
	return nil
}

func localFunctionMatches(f lockFunction, call functionCall) bool {
	return call.argc >= f.minimum && (call.argc <= f.argc || f.variadic)
}

func (w *relationWalk) localFunctions(call functionCall) []lockFunction {
	return w.functions[identifierName(call.name)]
}
