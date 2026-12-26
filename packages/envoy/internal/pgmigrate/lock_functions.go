package pgmigrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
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
	f.owner = w.principal
	if len(node.GetFuncname()) == 1 {
		f.name = identifierName(pgx.Identifier{w.defaultSchema, names(node.GetFuncname())[0]})
	}
	f.schema = w.defaultSchema
	if parts, ok := relationIdentifier(f.name); ok && len(parts) > 1 {
		f.schema = parts[len(parts)-2]
	}
	f.parameters = functionParameters(node)
	types := make([]string, len(f.parameters))
	for i, parameter := range f.parameters {
		types[i] = identifierName(names(parameter.GetArgType().GetNames()))
		if len(parameter.GetArgType().GetArrayBounds()) != 0 {
			types[i] += "[]"
		}
	}
	signature := f.name + "(" + strings.Join(types, ",") + ")"
	var metadataErr error
	f, metadataErr = newExpressionScope(w, &StatementLock{}, &EffectiveLockTimeout{}).functionMetadata(f)
	if metadataErr != nil {
		return metadataErr
	}
	f.id = "local:" + signature
	if f.sqlBody = node.GetSqlBody(); f.sqlBody != nil {
		if err := w.bindRelations(f.sqlBody.ProtoReflect(), false); err != nil {
			return err
		}
	}
	if w.q != nil {
		var id *string
		if err := w.q.QueryRow(w.ctx, `select pg_catalog.to_regprocedure($1)::pg_catalog.oid::pg_catalog.text`, signature).Scan(&id); err != nil {
			return fmt.Errorf("resolve local function %s: %w", signature, err)
		}
		if id != nil {
			f.id = *id
			if err := w.q.QueryRow(w.ctx, `select proowner from pg_catalog.pg_proc where oid OPERATOR(pg_catalog.=) $1::pg_catalog.oid`, f.id).Scan(&f.owner); err != nil {
				return err
			}
			w.replacements[f.id] = f
		}
	}
	delete(w.droppedFunctions, f.id)
	delete(w.routineConfig, f.id)
	delete(w.routineSecurity, f.id)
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

type resolvedFunction struct {
	function  lockFunction
	positions []int
	targets   []uint32
	arguments []uint32
}

func argumentValue(node *pg_query.Node) *pg_query.Node {
	if named := node.GetNamedArgExpr(); named != nil {
		return named.GetArg()
	}
	return node
}

func settingArgument(node *pg_query.Node) *pg_query.Node {
	node = argumentValue(node)
	for cast := node.GetTypeCast(); cast != nil; cast = node.GetTypeCast() {
		target := cast.GetTypeName()
		name := names(target.GetNames())
		if len(name) == 2 && name[0] == "pg_catalog" {
			name = name[1:]
		}
		if len(name) != 1 || name[0] != "text" && name[0] != "varchar" || target.GetSetof() || target.GetPctType() ||
			len(target.GetTypmods()) != 0 || len(target.GetArrayBounds()) != 0 {
			return nil
		}
		node = cast.GetArg()
	}
	return node
}

func (s *expressionScope) functionMetadata(f lockFunction) (lockFunction, error) {
	if replacement, ok := s.walk.replacements[f.id]; ok {
		f = replacement
	}
	if f.metadata {
		return f, nil
	}
	if f.definition != "" {
		statements, ok := parseStatements(f.definition)
		if !ok || len(statements) != 1 || statements[0].tree.GetCreateFunctionStmt() == nil {
			return f, fmt.Errorf("unreadable function definition of %s", f.name)
		}
		node := statements[0].tree.GetCreateFunctionStmt()
		f.parameters = functionParameters(node)
		var err error
		f.result, err = s.namedType(node.GetReturnType())
		if err != nil {
			return f, err
		}
	}
	f.argTypes = make([]uint32, len(f.parameters))
	f.argNames = make([]string, len(f.parameters))
	f.argc, f.minimum = len(f.parameters), len(f.parameters)
	for i, parameter := range f.parameters {
		typeID, err := s.namedType(parameter.GetArgType())
		if err != nil {
			return f, err
		}
		f.argTypes[i], f.argNames[i] = typeID, parameter.GetName()
		if parameter.GetDefexpr() != nil {
			f.minimum--
		}
		if parameter.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_VARIADIC {
			f.variadic = true
			f.minimum--
			info, err := s.typeInfo(typeID)
			if err != nil {
				return f, err
			}
			f.variadicType = info.element
		}
	}
	f.metadata = true
	return f, nil
}

func functionPositions(f lockFunction, call functionCall) ([]int, bool) {
	if call.argc < f.minimum || call.argc > f.argc && !f.variadic {
		return nil, false
	}
	positions := make([]int, call.argc)
	supplied := make([]bool, f.argc)
	named := false
	for i := range positions {
		position := i
		if i < len(call.args) && call.args[i].GetNamedArgExpr() != nil {
			named = true
			position = slices.Index(f.argNames, call.args[i].GetNamedArgExpr().GetName())
			if position < 0 {
				return nil, false
			}
		} else if named {
			return nil, false
		}
		if position >= f.argc {
			if !f.variadic || f.argc == 0 {
				return nil, false
			}
			position = f.argc - 1
		}
		if supplied[position] && (named || !f.variadic || position != f.argc-1) {
			return nil, false
		}
		supplied[position], positions[i] = true, position
	}
	for i := range f.minimum {
		if !supplied[i] {
			return nil, false
		}
	}
	return positions, true
}

const anyArgumentCount = -1

func (s *expressionScope) functionCandidates(call functionCall) ([]lockFunction, error) {
	name := identifierName(call.name)
	var functions []lockFunction
	if s.walk.q != nil {
		key := fmt.Sprintf("%s/%d/%q", name, call.argc, s.walk.searchPath)
		catalog, cached := s.catalog.functions[key]
		if !cached {
			var schema *string
			if len(call.name) > 1 {
				schema = &call.name[len(call.name)-2]
			}
			rows, err := s.walk.q.Query(s.walk.ctx, `select p.oid::pg_catalog.text,p.oid::pg_catalog.regprocedure::pg_catalog.text,p.prokind::pg_catalog.text,l.lanname,
				case when p.prokind OPERATOR(pg_catalog.=) any(array['f','p']::pg_catalog."char"[]) and l.lanname OPERATOR(pg_catalog.=) any(array['sql','plpgsql']::pg_catalog.name[]) then pg_catalog.pg_get_functiondef(p.oid) else '' end,
				p.prosrc,coalesce(p.proconfig,'{}'::pg_catalog.text[]),n.nspname OPERATOR(pg_catalog.=) 'pg_catalog',p.proowner,p.prosecdef,
				p.proargtypes::pg_catalog.oid[],coalesce(array(select coalesce(p.proargnames[a.i],'') from pg_catalog.generate_series(1,coalesce(pg_catalog.array_length(p.proallargtypes,1),p.pronargs::pg_catalog.int4)) a(i)
					where p.proargmodes is null or p.proargmodes[a.i] OPERATOR(pg_catalog.=) any(array['i','b','v']::pg_catalog."char"[]) order by a.i),'{}'::pg_catalog.text[]),
				p.prorettype,p.provariadic,p.pronargs::pg_catalog.int4,(p.pronargs OPERATOR(pg_catalog.-) p.pronargdefaults OPERATOR(pg_catalog.-) case when p.provariadic OPERATOR(pg_catalog.<>) 0 then 1 else 0 end)::pg_catalog.int4,n.nspname::pg_catalog.text
				from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) p.pronamespace join pg_catalog.pg_language l on l.oid OPERATOR(pg_catalog.=) p.prolang
				where p.proname OPERATOR(pg_catalog.=) $1::pg_catalog.name and p.prokind OPERATOR(pg_catalog.=) any(array['f','p','a','w']::pg_catalog."char"[])
				and (($2::pg_catalog.text is null and n.nspname::pg_catalog.text OPERATOR(pg_catalog.=) any($4::pg_catalog.text[])) or n.nspname::pg_catalog.text OPERATOR(pg_catalog.=) $2)
				and ($3::pg_catalog.int4 OPERATOR(pg_catalog.<) 0 or $3 OPERATOR(pg_catalog.>=) (p.pronargs OPERATOR(pg_catalog.-) p.pronargdefaults OPERATOR(pg_catalog.-) case when p.provariadic OPERATOR(pg_catalog.<>) 0 then 1 else 0 end)
				and ($3 OPERATOR(pg_catalog.<=) p.pronargs or p.provariadic OPERATOR(pg_catalog.<>) 0)) order by p.oid`, call.name[len(call.name)-1], schema, call.argc, s.walk.searchPath)
			if err != nil {
				return nil, fmt.Errorf("resolve function %s: %w", name, err)
			}
			catalog, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (lockFunction, error) {
				var f lockFunction
				err := row.Scan(&f.id, &f.name, &f.kind, &f.language, &f.definition, &f.body, &f.config, &f.builtin, &f.owner, &f.definer,
					&f.argTypes, &f.argNames, &f.result, &f.variadicType, &f.argc, &f.minimum, &f.schema)
				f.metadata, f.variadic = true, f.variadicType != 0
				return f, err
			})
			if err != nil {
				return nil, err
			}
			s.catalog.functions[key] = catalog
		}
		functions = slices.Clone(catalog)
	}
	for key, local := range s.walk.functions {
		parts, ok := relationIdentifier(key)
		if !ok || parts[len(parts)-1] != call.name[len(call.name)-1] {
			continue
		}
		for _, f := range local {
			if len(call.name) > 1 && f.schema != call.name[len(call.name)-2] || len(call.name) == 1 && !slices.Contains(s.walk.searchPath, f.schema) {
				continue
			}
			functions = slices.DeleteFunc(functions, func(prior lockFunction) bool { return prior.id == f.id })
			functions = append(functions, f)
		}
	}
	effective := functions[:0]
	for _, f := range functions {
		if s.walk.droppedFunctions[f.id] {
			continue
		}
		var err error
		f, err = s.functionMetadata(f)
		if err != nil {
			return nil, err
		}
		if len(call.name) > 1 {
			effective = append(effective, f)
			continue
		}
		prior := slices.IndexFunc(effective, func(other lockFunction) bool {
			return slices.Equal(other.argTypes, f.argTypes)
		})
		if prior < 0 {
			effective = append(effective, f)
		} else if slices.Index(s.walk.searchPath, f.schema) < slices.Index(s.walk.searchPath, effective[prior].schema) {
			effective[prior] = f
		}
	}
	return effective, nil
}

func (s *expressionScope) resolveFunctions(call functionCall, typed, variadic bool) ([]resolvedFunction, error) {
	if len(call.name) == 0 {
		return nil, s.walk.fallback(s.entry, s.bound, "unresolved function name")
	}
	functions, err := s.functionCandidates(call)
	if err != nil {
		return nil, err
	}
	arguments := make([]uint32, call.argc)
	for i, node := range call.args {
		if !call.stored && (typed || argumentValue(node).GetColumnRef() == nil) {
			arguments[i], err = s.typeOf(argumentValue(node))
			if err != nil {
				return nil, err
			}
		}
	}
	var candidates, exact []resolvedFunction
	for _, f := range functions {
		positions, ok := functionPositions(f, call)
		if !ok {
			continue
		}
		candidate := resolvedFunction{function: f, positions: positions, arguments: arguments, targets: make([]uint32, len(arguments))}
		matches := true
		allExact := true
		for i, argument := range arguments {
			target := f.argTypes[positions[i]]
			if f.variadic && positions[i] == f.argc-1 && !variadic {
				target = f.variadicType
			}
			info, err := s.typeInfo(target)
			if err != nil {
				return nil, err
			}
			polymorphic := info.category == "P"
			if polymorphic && argument != 705 {
				target = argument
			}
			candidate.targets[i] = target
			allExact = allExact && !polymorphic && argument != 0 && argument != 705 && argument == target
			ok, err := s.implicitCastable(argument, target)
			if err != nil {
				return nil, err
			}
			if !ok {
				matches = false
				break
			}
		}
		if matches {
			candidates = append(candidates, candidate)
			if allExact {
				exact = append(exact, candidate)
			}
		}
	}
	if len(exact) != 0 {
		return exact, nil
	}
	if len(candidates) == 0 {
		return nil, s.walk.fallback(s.entry, s.bound, "unresolved function "+identifierName(call.name))
	}
	return s.preferredFunctions(candidates, arguments)
}

func (s *expressionScope) preferredFunctions(candidates []resolvedFunction, arguments []uint32) ([]resolvedFunction, error) {
	if len(candidates) < 2 || slices.Contains(arguments, uint32(0)) {
		return candidates, nil
	}
	filterScore := func(preferred bool) error {
		scores := make([]int, len(candidates))
		best := -1
		for i, candidate := range candidates {
			for j, argument := range arguments {
				if argument == 0 || argument == 705 {
					continue
				}
				info, err := s.typeInfo(argument)
				if err != nil {
					return err
				}
				if info.base != 0 {
					argument = info.base
				}
				target := candidate.targets[j]
				if argument == target {
					scores[i]++
				} else if preferred {
					targetInfo, err := s.typeInfo(target)
					if err != nil {
						return err
					}
					if targetInfo.preferred && targetInfo.category == info.category {
						scores[i]++
					}
				}
			}
			best = max(best, scores[i])
		}
		out := candidates[:0]
		for i, candidate := range candidates {
			if scores[i] == best {
				out = append(out, candidate)
			}
		}
		candidates = out
		return nil
	}
	if err := filterScore(false); err != nil {
		return nil, err
	}
	if len(candidates) > 1 {
		if err := filterScore(true); err != nil {
			return nil, err
		}
	}
	categories := make([]string, len(arguments))
	preferred := make([]bool, len(arguments))
	resolved := true
	for position, argument := range arguments {
		if argument != 705 {
			continue
		}
		category := ""
		for _, candidate := range candidates {
			info, err := s.typeInfo(candidate.targets[position])
			if err != nil {
				return nil, err
			}
			if info.category == "S" {
				category = "S"
				break
			}
			if category == "" {
				category = info.category
			} else if category != info.category {
				category = "?"
			}
		}
		categories[position] = category
		resolved = resolved && category != "" && category != "?"
		for _, candidate := range candidates {
			info, err := s.typeInfo(candidate.targets[position])
			if err != nil {
				return nil, err
			}
			preferred[position] = preferred[position] || info.category == category && info.preferred
		}
	}
	if resolved {
		out := candidates[:0]
		for _, candidate := range candidates {
			matches := true
			for position, argument := range arguments {
				if argument != 705 {
					continue
				}
				info, err := s.typeInfo(candidate.targets[position])
				if err != nil {
					return nil, err
				}
				matches = matches && info.category == categories[position] && (!preferred[position] || info.preferred)
			}
			if matches {
				out = append(out, candidate)
			}
		}
		if len(out) != 0 {
			candidates = out
		}
	}
	if len(candidates) > 1 && slices.Contains(arguments, uint32(705)) {
		return s.matchKnownArgumentType(candidates, arguments)
	}
	return candidates, nil
}

func (s *expressionScope) matchKnownArgumentType(candidates []resolvedFunction, arguments []uint32) ([]resolvedFunction, error) {
	var known uint32
	for _, argument := range arguments {
		if argument == 0 {
			return candidates, nil
		}
		if argument == 705 {
			continue
		}
		if known != 0 && known != argument {
			return candidates, nil
		}
		known = argument
	}
	if known == 0 {
		return candidates, nil
	}
	var matching []resolvedFunction
	for _, candidate := range candidates {
		matches := true
		for position, argument := range arguments {
			if argument != 705 {
				continue
			}
			ok, err := s.implicitCastable(known, candidate.targets[position])
			if err != nil {
				return nil, err
			}
			matches = matches && ok
		}
		if matches {
			matching = append(matching, candidate)
		}
	}
	if len(matching) == 1 {
		return matching, nil
	}
	return candidates, nil
}

func (s *expressionScope) functionEffects(call functionCall, candidates []resolvedFunction) error {
	for _, candidate := range candidates {
		f := candidate.function
		if call.stored {
			s.entry.Functions = append(s.entry.Functions, f.name)
		} else {
			for i, argument := range candidate.arguments {
				target := candidate.targets[i]
				if argument == 0 && len(candidates) == 1 && i < len(call.args) && argumentValue(call.args[i]).GetParamRef() != nil {
					s.catalog.parameters[argumentValue(call.args[i]).GetParamRef().GetNumber()] = target
					argument = target
				}
				if err := s.coerce(argument, target, 'i'); err != nil {
					return err
				}
			}
			if err := s.functionDefaults(candidate); err != nil {
				return err
			}
			if err := s.walk.function(f, s.entry, s.bound); err != nil {
				return err
			}
		}
		if err := s.walk.builtinCall(f, call, s.entry, s.bound); err != nil {
			return err
		}
	}
	return nil
}

func (s *expressionScope) functionDefaults(candidate resolvedFunction) error {
	visit := effectVisit{name: "defaults:" + candidate.function.id, inactive: s.walk.rowEffectsInactive, principal: s.walk.principal, timeoutCaught: s.walk.timeoutCaught}
	if s.walk.activeFunctions[visit] {
		return nil
	}
	s.walk.activeFunctions[visit] = true
	defer delete(s.walk.activeFunctions, visit)
	f := candidate.function
	if f.parameters == nil && f.definition != "" {
		statements, ok := parseStatements(f.definition)
		if !ok || len(statements) != 1 {
			return s.walk.fallback(s.entry, s.bound, "unreadable function arguments of "+f.name)
		}
		f.parameters = functionParameters(statements[0].tree.GetCreateFunctionStmt())
	}
	for i, parameter := range f.parameters {
		if slices.Contains(candidate.positions, i) || parameter.GetDefexpr() == nil {
			continue
		}
		if err := s.visit(parameter.GetDefexpr()); err != nil {
			return err
		}
		source, err := s.typeOf(parameter.GetDefexpr())
		if err != nil {
			return err
		}
		if err := s.coerce(source, f.argTypes[i], 'i'); err != nil {
			return err
		}
	}
	return nil
}
