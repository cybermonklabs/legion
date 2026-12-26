package storesites

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func (e *ssaExecution) context(function string, arguments, bindings []executionValue, state executionState, deferred bool, application string, repeated bool) *executionContext {
	fn := e.functions[function]
	if fn == nil {
		return nil
	}
	footprint := executionFootprint(append(slices.Clone(arguments), bindings...), state.Memory)
	arguments = slices.Clone(arguments)
	bindings = slices.Clone(bindings)
	for i := range arguments {
		arguments[i] = executionContextValue(arguments[i], 0)
	}
	for i := range bindings {
		bindings[i] = executionContextValue(bindings[i], 0)
	}
	input := map[string]executionValue{}
	async := map[string]bool{}
	for cell, value := range state.Memory {
		if footprint[cell] {
			input[cell] = value
			if state.Async[cell] {
				async[cell] = true
			}
		}
	}
	key := executionKey(struct {
		Function, Application string
		Repeated              bool
		Arguments, Bindings   []executionValue
		Memory                map[string]executionValue
		Async                 map[string]bool
		Observation           *executionObservation
		Adoption              *register.Invocation
		Panic, Deferred       bool
	}{function, application, repeated, arguments, bindings, input, async, state.Observation, state.Adoption, state.Panicking, deferred})
	if known := e.contexts[key]; known != nil {
		return known
	}
	count := 0
	for _, context := range e.order {
		if context.Function.ID == function {
			count++
		}
	}
	if count >= 64 {
		return nil
	}
	context := &executionContext{Key: key, Function: fn, Arguments: arguments, Bindings: bindings, Memory: input, Async: async, Observation: state.Observation, Adoption: state.Adoption, Panicking: state.Panicking, Deferred: deferred, Repeated: repeated, Slot: len(e.order)}
	context.Identity = fmt.Sprintf("%s:%d", e.finder.pass.Pkg.Path(), context.Slot)
	e.contexts[key] = context
	e.order = append(e.order, context)
	return context
}

func (e *ssaExecution) root(function *executionFunction) {
	var arguments []executionValue
	for _, parameter := range function.Parameters {
		value := executionUnknown(parameter.Kind)
		value.Symbol = function.ID + ":parameter:" + strconv.Itoa(parameter.Index)
		if parameter.Kind == "bool" {
			value.Boolean = executionParameterBoolean(function, parameter)
		}
		arguments = append(arguments, value)
	}
	context := e.context(function.ID, arguments, nil, executionState{}, false, "", false)
	if context != nil {
		context.Root = true
		e.roots = append(e.roots, context)
	}
}

func (e *ssaExecution) solve() {
	if e.roots != nil {
		return
	}
	e.roots = []*executionContext{}
	for changed := true; changed; {
		changed = false
		for _, function := range e.functions {
			if function.Relevant {
				continue
			}
			for _, definition := range function.Definitions {
				if definition.Op == "function" {
					if callee := e.functions[definition.Text]; callee != nil && callee.Relevant {
						function.Relevant, changed = true, true
					}
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(e.functions)) {
		function := e.functions[id]
		if function.Relevant && !function.External && function.Native == "" && !function.Literal && !function.Transparent {
			e.root(function)
		}
	}
	for round := 0; ; round++ {
		changed := false
		before := len(e.order)
		effects := e.effectVersion
		for i := 0; i < len(e.order); i++ {
			context := e.order[i]
			if context.Widened || len(context.Events)+len(context.Exits) >= 256 {
				if !context.Widened {
					e.widen(context)
					changed = true
				}
				continue
			}
			exits, events, calls := e.evaluate(context)
			for _, exit := range exits {
				if !slices.ContainsFunc(context.Exits, func(known executionExit) bool { return executionEqual(known, exit) }) {
					context.Exits = append(context.Exits, exit)
					changed = true
				}
			}
			for _, event := range events {
				if !slices.ContainsFunc(context.Events, func(known executionEvent) bool { return executionEqual(known, event) }) {
					context.Events = append(context.Events, event)
					changed = true
				}
			}
			for _, call := range calls {
				if !slices.ContainsFunc(context.Calls, func(known register.Call) bool { return executionEqual(known, call) }) {
					context.Calls = append(context.Calls, call)
					changed = true
				}
			}
		}
		if effects != e.effectVersion && round < 128 {
			for _, context := range e.order {
				context.Exits, context.Events, context.Calls = nil, nil, nil
			}
			continue
		}
		if !changed && before == len(e.order) && effects == e.effectVersion {
			break
		}
		if round >= 128 {
			for _, context := range e.order {
				e.widen(context)
			}
			break
		}
	}
	for _, context := range e.roots {
		for _, event := range context.Events {
			e.project(event)
		}
		for _, call := range context.Calls {
			if call.At.Line > 0 && !slices.ContainsFunc(e.calls, func(known register.Call) bool { return executionEqual(known, call) }) {
				e.calls = append(e.calls, call)
			}
		}
	}
	slices.SortFunc(e.calls, func(a, b register.Call) int { return strings.Compare(executionKey(a), executionKey(b)) })
	for position, locations := range e.locations {
		slices.SortFunc(locations, func(a, b register.Location) int { return strings.Compare(executionKey(a), executionKey(b)) })
		e.locations[position] = locations
	}
}

func (e *ssaExecution) widen(context *executionContext) {
	context.Widened = true
	state := executionState{Memory: maps.Clone(context.Memory), Async: maps.Clone(context.Async), Observation: context.Observation, Adoption: context.Adoption, Panicking: context.Panicking}
	callable := executionValue{Kind: "func", Callable: &executionCallable{Function: context.Function.ID, Bindings: context.Bindings}}
	out, events, _ := e.opaque(context, callable, context.Arguments, executionCall{Results: context.Function.Results}, 0, state)
	for _, state := range out {
		exit := executionExit{Memory: state.Memory, Async: state.Async, Writes: state.Writes, Uncertain: true, Panicking: state.Panicking, Observation: state.Observation}
		for _, kind := range context.Function.Results {
			exit.Results = append(exit.Results, executionUnknown(kind))
		}
		context.Exits = append(context.Exits, exit)
	}
	context.Events = append(context.Events, events...)
	for i := range context.Events {
		context.Events[i].Uncertain = true
		context.Events[i].Guards = nil
	}
	for i := range context.Exits {
		context.Exits[i].Uncertain = true
		context.Exits[i].Guards = nil
	}
	context.Events = executionUnique(context.Events)
	context.Exits = executionUnique(context.Exits)
}

func (e *ssaExecution) project(event executionEvent) {
	at := event.At
	if len(event.Edges) > 0 {
		at = event.Edges[0].At
	}
	if at.Line == 0 {
		return
	}
	if e.contributions == nil {
		e.contributions = map[register.Source][]register.Location{}
	}
	for _, origin := range event.Origins {
		origin = executionOriginFunction(origin)
		binding, target := event.Binding, event.Target
		location := register.Location{Package: at.Package, Function: at.Function, Path: at.Path, Line: at.Line, EndLine: at.EndLine, Edges: event.Edges, Target: &target, Binding: &binding, Guards: event.Guards, Uncertain: event.Uncertain}
		if !slices.ContainsFunc(e.contributions[origin], func(known register.Location) bool { return executionEqual(known, location) }) {
			e.contributions[origin] = append(e.contributions[origin], location)
		}
		if position, ok := e.positions[origin]; ok && !slices.ContainsFunc(e.locations[position], func(known register.Location) bool { return executionEqual(known, location) }) {
			e.locations[position] = append(e.locations[position], location)
		}
	}
}

func executionDefinitions(function *executionFunction, state *executionState) {
	for _, definition := range function.Definitions {
		value := executionUnknown(definition.Kind)
		switch definition.Op {
		case "constant":
			value = executionValue{Kind: definition.Kind, Known: definition.Known, Number: definition.Number, Text: definition.Text, Nil: definition.Text == "nil"}
			value.Symbol = function.ID + ":constant:" + strconv.Itoa(definition.Value)
			if definition.Kind == "bool" {
				value.Boolean = register.Boolean{Known: true, Value: definition.Number != 0, Parameter: -1}
			}
		case "function":
			value = executionValue{Kind: "func", Callable: &executionCallable{Function: definition.Text}}
		case "builtin":
			value = executionValue{Kind: "builtin", Text: definition.Text, Known: true}
		case "global":
			cell := "global:" + definition.Text
			value = executionValue{Kind: "ptr", Address: []executionAddress{{Cell: cell}}}
			if _, ok := state.Memory[cell]; !ok {
				unknown := executionUnknown("other")
				unknown.Symbol = cell
				state.Memory[cell] = unknown
			}
		}
		value = executionInteger(value, definition.Bits, definition.Unsigned)
		state.Values[definition.Value] = value
	}
}

func executionJoinState(a, b executionState) executionState {
	out := executionCopy(a)
	out.Memory = executionJoinMemory(a.Memory, b.Memory)
	for id, value := range b.Values {
		if old, ok := out.Values[id]; ok {
			out.Values[id] = executionJoinValue(old, value)
		} else {
			out.Values[id] = executionHavoc(value)
		}
	}
	out.Guards = nil
	out.Uncertain = a.Uncertain || b.Uncertain
	for cell := range b.Async {
		out.Async[cell] = true
	}
	for cell := range b.Writes {
		executionWrite(&out, cell)
	}
	if !executionEqual(a.Deferred, b.Deferred) {
		out.Deferred = nil
		out.DeferredUnknown = true
		for key, value := range out.Memory {
			out.Memory[key] = executionHavoc(value)
			executionWrite(&out, key)
		}
	}
	if !executionEqual(a.Observation, b.Observation) {
		out.Observation = nil
	}
	return out
}

func (e *ssaExecution) evaluate(context *executionContext) ([]executionExit, []executionEvent, []register.Call) {
	function := context.Function
	if function.Identity {
		return []executionExit{{Memory: maps.Clone(context.Memory), Async: maps.Clone(context.Async), Observation: context.Observation, Panicking: context.Panicking}}, nil, nil
	}
	if function.External || function.Native != "" || len(function.Blocks) == 0 {
		return nil, nil, nil
	}
	state := executionState{Values: map[int]executionValue{}, Memory: maps.Clone(context.Memory), Async: maps.Clone(context.Async), Observation: context.Observation, Adoption: context.Adoption, Panicking: context.Panicking}
	if state.Memory == nil {
		state.Memory = map[string]executionValue{}
	}
	if state.Async == nil {
		state.Async = map[string]bool{}
	}
	executionDefinitions(function, &state)
	for i, parameter := range function.Parameters {
		if i < len(context.Arguments) {
			state.Values[parameter.Value] = context.Arguments[i]
		} else {
			state.Values[parameter.Value] = executionUnknown(parameter.Kind)
		}
	}
	for i, id := range function.Free {
		if i < len(context.Bindings) {
			state.Values[id] = context.Bindings[i]
		} else {
			state.Values[id] = executionUnknown("ptr")
		}
	}
	type pending struct {
		Block, Previous int
		State           executionState
	}
	queue := []pending{{0, -1, state}}
	before := make([][]executionState, len(function.Blocks))
	widened := map[int]executionState{}
	var exits []executionExit
	var events []executionEvent
	var calls []register.Call
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		block := function.Blocks[item.Block]
		item.State = executionCopy(item.State)
		phi := map[int]executionValue{}
		for _, op := range block.Instructions {
			if op.Op != "phi" {
				continue
			}
			index := slices.Index(block.Predecessors, item.Previous)
			if index >= 0 && index < len(op.Args) {
				phi[op.Value] = item.State.Values[op.Args[index]]
			} else {
				phi[op.Value] = executionUnknown(op.Kind)
			}
		}
		maps.Copy(item.State.Values, phi)
		if known, ok := widened[item.Block]; ok {
			joined := executionJoinState(known, item.State)
			if executionEqual(known, joined) {
				continue
			}
			widened[item.Block], item.State = joined, joined
		} else {
			if slices.ContainsFunc(before[item.Block], func(known executionState) bool { return executionEqual(known, item.State) }) {
				continue
			}
			if len(before[item.Block]) >= 64 {
				joined := item.State
				for _, known := range before[item.Block] {
					joined = executionJoinState(joined, known)
				}
				widened[item.Block], item.State = joined, joined
			} else {
				before[item.Block] = append(before[item.Block], item.State)
			}
		}
		states := []executionState{item.State}
		for opIndex, op := range block.Instructions {
			if op.Op == "phi" {
				continue
			}
			var next []executionState
			for _, current := range states {
				if op.Op == "rundefers" {
					for _, terminal := range block.Instructions[opIndex+1:] {
						if terminal.Op == "return" && terminal.Source.Origin.Line > 0 {
							source := terminal.Source
							current.Exit = register.Invocation{Package: source.Package, Function: source.Function, Path: source.Origin.Path, Line: source.Origin.Line, Column: source.Origin.Column, EndLine: source.Origin.Line}
							break
						}
					}
				}
				out, emitted, contexts := e.transfer(context, op, current)
				events = append(events, emitted...)
				calls = append(calls, contexts...)
				for _, result := range out {
					if result.Escaping || result.Resuming {
						if result.Resuming && function.Recover >= 0 {
							result.Resuming = false
							queue = append(queue, pending{function.Recover, -1, result})
						} else {
							exits = append(exits, executionExit{Memory: result.Memory, Guards: result.Guards, Async: result.Async, Writes: result.Writes, Uncertain: result.Uncertain, Panicking: true, Exceptional: true})
						}
						continue
					}
					switch op.Op {
					case "return":
						exit := executionExit{Memory: result.Memory, Guards: result.Guards, Async: result.Async, Writes: result.Writes, Uncertain: result.Uncertain, Panicking: result.Panicking, Recovered: result.Recovered, Observation: result.Observation}
						for _, id := range op.Args {
							exit.Results = append(exit.Results, result.Values[id])
						}
						exits = append(exits, exit)
					case "panic":
						if result.Recovered && function.Recover >= 0 {
							result.Panicking = false
							queue = append(queue, pending{function.Recover, -1, result})
						} else {
							exits = append(exits, executionExit{Memory: result.Memory, Guards: result.Guards, Async: result.Async, Writes: result.Writes, Uncertain: result.Uncertain, Panicking: true, Exceptional: true})
						}
					case "if":
						value := result.Values[op.Args[0]]
						for i, successor := range block.Successors {
							branch := executionCopy(result)
							var possible bool
							branch.Guards, possible = addGuard(branch.Guards, executionBoolean(value), i == 0)
							if known, ok := executionTest(value, result); ok && known != (i == 0) {
								possible = false
							}
							if possible {
								if successor <= item.Block {
									branch.Guards = executionLoopGuards(branch.Guards)
								}
								queue = append(queue, pending{successor, item.Block, branch})
							}
						}
					case "jump":
						for _, successor := range block.Successors {
							branch := result
							if successor <= item.Block {
								branch.Guards = executionLoopGuards(branch.Guards)
							}
							queue = append(queue, pending{successor, item.Block, branch})
						}
					default:
						next = append(next, result)
					}
				}
			}
			states = next
			if len(states) == 0 {
				break
			}
		}
	}
	return executionUnique(exits), executionUnique(events), executionUnique(calls)
}

func executionLoopGuards(guards []register.Guard) []register.Guard {
	return slices.DeleteFunc(slices.Clone(guards), func(guard register.Guard) bool {
		return guard.Boolean.Parameter < 0
	})
}

func executionUnique[T any](values []T) []T {
	var out []T
	seen := map[string]bool{}
	for _, value := range values {
		key := executionKey(value)
		if !seen[key] {
			seen[key] = true
			out = append(out, value)
		}
	}
	return out
}

func (e *ssaExecution) transfer(context *executionContext, op executionInstruction, state executionState) ([]executionState, []executionEvent, []register.Call) {
	state = executionCopy(state)
	args := make([]executionValue, len(op.Args))
	for i, id := range op.Args {
		args[i] = state.Values[id]
	}
	var exceptional []executionState
	var exceptionalEvents []executionEvent
	var exceptionalCalls []register.Call
	if op.Op == "unary" && op.Text == "*" && len(args) > 0 && !args[0].Nil && (args[0].Unknown || len(args[0].Address) == 0) {
		exceptional, exceptionalEvents, exceptionalCalls = e.exception(context, executionCopy(state))
	}
	if op.Op == "unary" && op.Text == "*" && len(args) > 0 && args[0].Nil {
		return e.exception(context, state)
	}
	if op.Op == "binary" && (op.Text == "/" || op.Text == "%") && len(args) > 1 && args[1].Known && args[1].Number == 0 {
		return e.exception(context, state)
	}
	if (op.Op == "index" || op.Op == "indexaddr") && len(args) > 1 {
		length := executionLength(state, args[0])
		if args[1].Known && length.Known && (args[1].Number < 0 || args[1].Number >= length.Number) {
			return e.exception(context, state)
		}
	}
	result := executionUnknown(op.Kind)
	switch op.Op {
	case "debug", "phi":
		return []executionState{state}, nil, nil
	case "origin":
		if len(args) > 0 && args[0].Callable != nil {
			value := args[0]
			callable := *value.Callable
			callable.Origin = executionOriginFunction(op.Source)
			value.Callable = &callable
			state.Values[op.Args[0]] = value
		}
		return []executionState{state}, nil, nil
	case "alloc", "makeslice", "makemap", "makechan":
		cell := fmt.Sprintf("%s@%d.%d", context.Function.ID, op.Value, context.Slot)
		kind := "ptr"
		switch op.Op {
		case "makeslice":
			kind = "slice"
		case "makemap":
			kind = "map"
		case "makechan":
			kind = "chan"
		}
		result = executionValue{Kind: kind, Address: []executionAddress{{Cell: cell, Shared: op.Repeated || context.Repeated}}}
		memory := executionZero(op.Text)
		if op.Op != "alloc" || op.Text == "array" || op.Text == "struct" {
			memory = executionValue{Kind: "aggregate", Default: true, Fields: map[string]executionValue{}}
		}
		length := op.Length
		if op.Op == "makeslice" && len(args) > 0 && args[0].Known {
			length = int(args[0].Number)
		}
		if memory.Fields != nil {
			memory.Fields["length"] = executionConstant("int", int64(length))
			if op.Op == "makeslice" && (len(args) == 0 || !args[0].Known) {
				memory.Fields["length"] = executionUnknown("int")
			}
		}
		if old, exists := state.Memory[cell]; exists {
			memory = executionJoinValue(old, memory)
		}
		state.Memory[cell] = memory
	case "closure":
		callable := &executionCallable{Function: op.Text, Bindings: args}
		if op.Known {
			callable.Origin = executionOriginFunction(op.Source)
		}
		result = executionValue{Kind: "func", Callable: callable}
	case "copy", "convert":
		if len(args) > 0 {
			result = args[0]
			result.Kind = op.Kind
		}
	case "interface":
		result = executionValue{Kind: "interface", Text: op.Text, Elements: []executionValue{args[0]}}
	case "assert":
		value, known := executionUnknown(op.Kind), executionUnknown("bool")
		if args[0].Kind == "interface" && len(args[0].Elements) > 0 {
			if op.Known {
				value = args[0]
				if slices.Contains(op.Types, value.Text) {
					known = executionConstant("bool", 1)
				}
			} else if args[0].Text == op.Text {
				value, known = args[0].Elements[0], executionConstant("bool", 1)
			} else if !args[0].Unknown {
				known = executionConstant("bool", 0)
			}
		}
		result = value
		if op.Index == 1 {
			result = executionValue{Kind: "tuple", Elements: []executionValue{value, known}}
		}
	case "store":
		e.recordWrites(op, args[0])
		executionStore(&state, args[0], args[1])
	case "fieldaddr":
		result = executionPath(args[0], "f"+strconv.Itoa(op.Index))
	case "indexaddr":
		result = executionIndexPath(args[0], args[1])
	case "field":
		result = executionField(args[0], "f"+strconv.Itoa(op.Index), op.Kind)
	case "index":
		if len(args[0].Address) > 0 {
			result = executionLoad(state, executionIndexPath(args[0], args[1]), op.Kind)
		} else {
			result = executionField(args[0], executionIndex(args[1]), op.Kind)
		}
	case "extract":
		if len(args[0].Elements) > op.Index {
			result = args[0].Elements[op.Index]
		}
	case "unary":
		switch op.Text {
		case "*":
			result = executionLoad(state, args[0], op.Kind)
		case "<-":
			if args[0].Nil {
				return nil, nil, nil
			}
			if op.Index == 1 {
				result = executionValue{Kind: "tuple", Elements: []executionValue{executionUnknown("other"), executionUnknown("bool")}}
			}
		default:
			result = executionUnary(op.Text, args[0])
		}
	case "binary":
		result = executionIntegerBinary(op.Text, args[0], args[1], op.Kind)
	case "slice":
		result = executionSliceView(state, args[0], args[1], args[2], op.Args[1] != 0, op.Args[2] != 0)
	case "mapstore":
		path := executionIndex(args[1])
		for _, address := range args[0].Address {
			old := state.Memory[address.Cell]
			length := executionField(old, "length", "int")
			if _, exists := old.Fields[path]; length.Known && !exists && path != "*" {
				executionStore(&state, executionPath(args[0], "length"), executionConstant("int", length.Number+1))
			} else if path == "*" {
				executionStore(&state, executionPath(args[0], "length"), executionUnknown("int"))
			}
		}
		executionStore(&state, executionPath(args[0], path), args[2])
	case "lookup":
		result = executionLoad(state, executionPath(args[0], executionIndex(args[1])), op.Kind)
		if op.Index == 1 {
			result = executionValue{Kind: "tuple", Elements: []executionValue{result, executionUnknown("bool")}}
		}
	case "range":
		result = executionValue{Kind: "iterator", Elements: []executionValue{args[0], executionConstant("int", 0)}}
	case "next":
		if len(args[0].Elements) == 2 {
			iterator := args[0]
			index, container := iterator.Elements[1], iterator.Elements[0]
			length := executionLength(state, container)
			if index.Known && length.Known {
				if index.Number >= length.Number {
					result = executionValue{Kind: "tuple", Elements: []executionValue{executionConstant("bool", 0), executionUnknown("int"), executionUnknown("other")}}
				} else {
					value := executionLoad(state, executionPath(container, executionIndex(index)), "other")
					result = executionValue{Kind: "tuple", Elements: []executionValue{executionConstant("bool", 1), index, value}}
				}
				iterator.Elements = slices.Clone(iterator.Elements)
				iterator.Elements[1] = executionConstant("int", index.Number+1)
				state.Values[op.Args[0]] = iterator
			}
		}
	case "select":
		var out []executionState
		for i := 0; i < len(args); i += 2 {
			if args[i].Nil {
				continue
			}
			branch := executionCopy(state)
			branch.Values[op.Value] = executionSelectValue(op.Text, int64(i/2))
			out = append(out, branch)
		}
		if op.Index == 0 {
			branch := executionCopy(state)
			branch.Values[op.Value] = executionSelectValue(op.Text, -1)
			out = append(out, branch)
		}
		return out, nil, nil
	case "send":
		if args[0].Nil {
			return nil, nil, nil
		}
	case "call", "go", "defer":
		callable := state.Values[op.Call.Value]
		arguments := make([]executionValue, len(op.Call.Arguments))
		for i, id := range op.Call.Arguments {
			arguments[i] = state.Values[id]
		}
		if op.Op == "defer" {
			state.Deferred = append(state.Deferred, executionDeferred{Callable: callable, Arguments: arguments, Call: *op.Call})
			return []executionState{state}, nil, nil
		}
		if op.Op == "go" {
			return e.asynchronous(context, callable, arguments, *op.Call, state)
		}
		return e.invoke(context, callable, arguments, *op.Call, op.Value, state, false)
	case "rundefers":
		return e.runDefers(context, state)
	case "panic":
		state.Panicking = true
		return e.runDefers(context, state)
	case "if", "jump", "return":
		return []executionState{state}, nil, nil
	default:
		for cell := range executionFootprint(args, state.Memory) {
			state.Memory[cell] = executionHavoc(state.Memory[cell])
			executionWrite(&state, cell)
		}
	}
	if result.Kind == "bool" && !result.Known && result.Boolean.Package == "" {
		result.Boolean = executionFreshBoolean(context, op)
	}
	if result.Kind == "string" && result.Symbol == "" {
		result.Symbol = fmt.Sprintf("%s:%d:value:%d", context.Function.ID, context.Slot, op.Value)
	}
	if result.Unknown && result.Symbol == "" {
		result.Symbol = fmt.Sprintf("%s:%d:value:%d", context.Function.ID, context.Slot, op.Value)
	}
	result = executionInteger(result, op.Bits, op.Unsigned)
	if op.Value != 0 {
		state.Values[op.Value] = result
	}
	return append(exceptional, state), exceptionalEvents, exceptionalCalls
}

func executionSelectValue(directions string, index int64) executionValue {
	elements := []executionValue{executionConstant("int", index), executionUnknown("bool")}
	for _, direction := range directions {
		if direction == 'r' {
			elements = append(elements, executionUnknown("other"))
		}
	}
	return executionValue{Kind: "tuple", Elements: elements}
}

func (e *ssaExecution) exception(context *executionContext, state executionState) ([]executionState, []executionEvent, []register.Call) {
	state.Panicking = true
	out, events, calls := e.runDefers(context, state)
	for i := range out {
		if out[i].Recovered {
			out[i].Panicking, out[i].Resuming = false, true
		} else {
			out[i].Escaping = true
		}
	}
	return out, events, calls
}

func (e *ssaExecution) invoke(context *executionContext, callable executionValue, arguments []executionValue, call executionCall, valueID int, state executionState, deferred bool) ([]executionState, []executionEvent, []register.Call) {
	if call.Raw {
		if len(arguments) > 2 {
			state.Observation = &executionObservation{At: call.At, Context: context.Identity, Subject: arguments[2]}
		}
		if valueID != 0 {
			state.Values[valueID] = executionResult(call.Results)
		}
		return []executionState{state}, nil, nil
	}
	if call.Builtin != "" || callable.Kind == "builtin" {
		return e.builtin(context, callable, arguments, call, valueID, state)
	}
	if callable.Nil {
		if call.Request {
			if valueID != 0 {
				state.Values[valueID] = executionResult(call.Results)
			}
			return []executionState{state}, nil, nil
		}
		return e.exception(context, state)
	}
	if callable.Callable == nil {
		return e.opaque(context, callable, arguments, call, valueID, state)
	}
	function := e.functions[callable.Callable.Function]
	if function == nil {
		return e.opaque(context, callable, arguments, call, valueID, state)
	}
	if function.Source.Package == "sync" && function.Source.Function == "(*WaitGroup).Go" && len(arguments) == 2 {
		callback := arguments[1]
		asyncCall := call
		asyncCall.Value, asyncCall.Arguments, asyncCall.Results = 0, nil, nil
		out, events, calls := e.asynchronous(context, callback, nil, asyncCall, state)
		if callback.Callable != nil {
			if body := e.functions[callback.Callable.Function]; body != nil {
				runtimeCall := register.Call{At: call.At, Package: "sync", Function: "(*WaitGroup).Go"}
				callbackCall := register.Call{At: register.Invocation{Package: "sync", Function: "(*WaitGroup).Go.1", Path: "waitgroup.go", Line: 258, Column: 3, EndLine: 258}, Package: body.Source.Package, Function: body.Source.Function, TargetOrigin: body.Source.Origin}
				calls = append(calls, runtimeCall, callbackCall)
			}
		}
		return out, events, calls
	}
	guards := slices.Clone(state.Guards)
	for i, parameter := range context.Function.Parameters {
		if i < len(context.Arguments) && parameter.Kind == "bool" && parameter.Index >= 0 && context.Arguments[i].Known {
			guards = append(guards, register.Guard{Boolean: executionParameterBoolean(context.Function, parameter), Value: context.Arguments[i].Number != 0})
		}
	}
	edge := register.Call{Context: context.Identity, At: call.At, Package: function.Source.Package, Function: function.Source.Function, TargetOrigin: function.Source.Origin, Implementations: call.Implementations, Guards: guards}
	for i, parameter := range function.Parameters {
		if i < len(arguments) && parameter.Kind == "bool" && parameter.Index >= 0 {
			edge.Arguments = append(edge.Arguments, register.BooleanArgument{Parameter: parameter.Index, Boolean: executionBoolean(arguments[i])})
		}
	}
	rawPublication := function.External && executionRawPublication(function.Source, state.Observation, arguments, state)
	if function.Native != "" || function.External && (call.Request || call.Helper) || rawPublication {
		origin := callable.Callable.Origin
		if origin.Package == "" {
			origin = executionOriginFunction(call.Origin)
		}
		event := executionEvent{Origins: []register.Source{origin}, Binding: origin, Target: function.Source, Edges: []register.Call{edge}, Guards: state.Guards, Uncertain: state.Uncertain || callable.Unknown}
		if call.Request {
			direct := executionOriginFunction(call.Origin)
			if !slices.Contains(event.Origins, direct) {
				event.Origins = append(event.Origins, direct)
			}
		}
		if context.Function.Transparent {
			event.Edges = nil
		}
		if rawPublication || (function.Native == "" && call.Request && state.Observation != nil && executionObservedSubject(state.Observation.Subject, arguments, state)) {
			at := state.Observation.At
			event.Binding = register.Source{Package: at.Package, Function: at.Function, Origin: register.Origin{Path: at.Path, Line: at.Line, Column: at.Column}}
			event.Target = register.Source{Package: recorder, Function: "Raw"}
			event.Edges = []register.Call{{Context: state.Observation.Context, At: at, Package: recorder, Function: "Raw", Guards: state.Guards}}
		}
		if valueID != 0 {
			state.Values[valueID] = executionResult(call.Results)
		}
		var calls []register.Call
		if edge.At.Line > 0 {
			calls = append(calls, edge)
		}
		if event.Target.Package == recorder && event.Target.Function == "Raw" {
			calls = append(calls, event.Edges...)
		}
		return []executionState{state}, []executionEvent{event}, calls
	}
	if function.External {
		if function.Source.Package == recorder {
			if function.Source.Function == "Spawn" && call.At.Line > 0 {
				at := call.At
				state.Adoption = &at
			}
			if valueID != 0 {
				state.Values[valueID] = executionResult(call.Results)
			}
			return []executionState{state}, nil, nil
		}
		out, events, calls := e.opaque(context, callable, arguments, call, valueID, state)
		if edge.At.Line > 0 {
			calls = append(calls, edge)
		}
		return out, events, calls
	}
	callee := e.context(function.ID, arguments, callable.Callable.Bindings, state, deferred, executionApplication(context, call), call.Repeated || context.Repeated)
	if callee == nil {
		return e.opaque(context, callable, arguments, call, valueID, state)
	}
	edge.TargetContext = callee.Identity
	var events []executionEvent
	var out []executionState
	if callee.Widened {
		out, events, _ = e.opaque(context, callable, arguments, call, valueID, state)
	}
	for _, event := range callee.Events {
		if callee.Widened {
			event.Guards = nil
			event.Uncertain = true
		}
		guards, ok := mergeBindingGuards(state.Guards, event.Guards)
		if !ok {
			continue
		}
		event.Guards = guards
		event.Uncertain = event.Uncertain || state.Uncertain
		if function.Transparent && callable.Callable.Origin.Package != "" && !(event.Target.Package == recorder && event.Target.Function == "Raw") {
			event.Binding = callable.Callable.Origin
			event.Origins = append(slices.Clone(event.Origins), event.Binding)
		}
		if !context.Function.Transparent && call.At.Line > 0 {
			if len(event.Edges) == 0 && event.Target.Package != "" && event.Target.Function != "" {
				direct := edge
				direct.Package, direct.Function, direct.TargetOrigin = event.Target.Package, event.Target.Function, event.Target.Origin
				direct.TargetContext = ""
				event.Edges = []register.Call{direct}
			} else if len(event.Edges) > 0 && event.Edges[len(event.Edges)-1].At.Package == function.Source.Package && event.Edges[len(event.Edges)-1].At.Function == function.Source.Function {
				event = executionAppendEdge(event, edge)
			}
			if call.Request || call.Helper {
				origin := executionOriginFunction(call.Origin)
				if origin.Package != "" && !slices.Contains(event.Origins, origin) {
					event.Origins = append(slices.Clone(event.Origins), origin)
				}
			}
		}
		events = append(events, event)
	}
	for _, exit := range callee.Exits {
		if callee.Widened {
			break
		}
		guards, ok := mergeBindingGuards(state.Guards, exit.Guards)
		if !ok {
			continue
		}
		next := executionCopy(state)
		next.Guards = guards
		maps.Copy(next.Memory, exit.Memory)
		next.Observation = exit.Observation
		maps.Copy(next.Async, exit.Async)
		for cell := range exit.Writes {
			executionWrite(&next, cell)
		}
		next.Uncertain = next.Uncertain || exit.Uncertain
		if exit.Exceptional {
			next.Panicking = true
			unwound, emitted, _ := e.runDefers(context, next)
			events = append(events, emitted...)
			for _, result := range unwound {
				if result.Recovered {
					result.Panicking, result.Resuming = false, true
				} else {
					result.Escaping = true
				}
				out = append(out, result)
			}
			continue
		}
		next.Panicking = exit.Panicking
		next.Recovered = next.Recovered || exit.Recovered
		if valueID != 0 {
			if len(exit.Results) == 1 {
				next.Values[valueID] = exit.Results[0]
			} else {
				next.Values[valueID] = executionValue{Kind: "tuple", Elements: exit.Results}
			}
		}
		out = append(out, next)
	}
	calls := slices.Clone(callee.Calls)
	if edge.At.Line > 0 && !context.Function.Transparent && !function.Transparent {
		calls = append(calls, edge)
	}
	return out, events, calls
}

func executionObservedSubject(subject executionValue, arguments []executionValue, state executionState) bool {
	var matches func(executionValue) bool
	seen := map[string]bool{}
	matches = func(value executionValue) bool {
		if subject.Symbol != "" && value.Symbol == subject.Symbol {
			return true
		}
		for _, child := range value.Elements {
			if matches(child) {
				return true
			}
		}
		for _, child := range value.Fields {
			if matches(child) {
				return true
			}
		}
		for _, address := range value.Address {
			key := address.Cell + "/" + address.Path
			if !seen[key] {
				seen[key] = true
				if matches(executionField(state.Memory[address.Cell], address.Path, "other")) {
					return true
				}
			}
		}
		return false
	}
	for _, argument := range arguments {
		if matches(argument) {
			return true
		}
	}
	return false
}

func executionRawPublication(target register.Source, observation *executionObservation, arguments []executionValue, state executionState) bool {
	if observation == nil || target.Package != "github.com/nats-io/nats.go" {
		return false
	}
	switch target.Function {
	case "(*Conn).PublishMsg", "(*Conn).RequestMsg":
		if len(arguments) > 1 {
			return executionObservedSubject(observation.Subject, []executionValue{executionLoad(state, executionPath(arguments[1], "f0"), "string")}, state)
		}
	case "(*Conn).RequestMsgWithContext":
		if len(arguments) > 2 {
			return executionObservedSubject(observation.Subject, []executionValue{executionLoad(state, executionPath(arguments[2], "f0"), "string")}, state)
		}
	case "(*Conn).PublishRequest", "(*Conn).Publish", "(*Conn).Request":
		if len(arguments) > 1 {
			return executionObservedSubject(observation.Subject, []executionValue{arguments[1]}, state)
		}
	case "(*Conn).RequestWithContext":
		if len(arguments) > 2 {
			return executionObservedSubject(observation.Subject, []executionValue{arguments[2]}, state)
		}
	}
	return false
}

func executionResult(kinds []string) executionValue {
	if len(kinds) == 1 {
		return executionUnknown(kinds[0])
	}
	out := executionValue{Kind: "tuple"}
	for _, kind := range kinds {
		out.Elements = append(out.Elements, executionUnknown(kind))
	}
	return out
}

func (e *ssaExecution) unknownEvents(values []executionValue, memory map[string]executionValue, call executionCall) ([]executionEvent, []register.Source, bool) {
	seenFunctions := map[string]bool{}
	seenCells := map[string]bool{}
	var events []executionEvent
	var origins []register.Source
	relevant := false
	var visitValue func(executionValue)
	var visitFunction func(string)
	addOrigin := func(origin register.Source, at register.Invocation) {
		if origin.Package == "" {
			return
		}
		relevant = true
		origins = append(origins, origin)
		if at.Line == 0 && origin.Origin.Line > 0 {
			at = register.Invocation{Package: origin.Package, Function: origin.Function, Path: origin.Origin.Path, Line: origin.Origin.Line, Column: origin.Origin.Column, EndLine: origin.Origin.Line}
		}
		if at.Line > 0 {
			events = append(events, executionEvent{Origins: []register.Source{origin}, Binding: origin, At: at, Uncertain: true})
		}
	}
	visitFunction = func(id string) {
		if seenFunctions[id] {
			return
		}
		seenFunctions[id] = true
		function := e.functions[id]
		if function == nil {
			relevant = true
			return
		}
		relevant = relevant || function.Relevant
		for _, definition := range function.Definitions {
			if definition.Op == "function" {
				visitFunction(definition.Text)
			}
		}
		for _, block := range function.Blocks {
			for _, op := range block.Instructions {
				if op.Call != nil && op.Call.Request {
					addOrigin(executionOriginFunction(op.Call.Origin), op.Call.At)
				}
				if op.Op == "origin" || op.Op == "closure" && op.Known {
					source := op.Source
					addOrigin(executionOriginFunction(source), register.Invocation{Package: source.Package, Function: source.Function, Path: source.Origin.Path, Line: source.Origin.Line, Column: source.Origin.Column, EndLine: source.Origin.Line})
				}
				if op.Op == "closure" {
					visitFunction(op.Text)
				}
			}
		}
	}
	visitValue = func(value executionValue) {
		for _, origin := range value.Origins {
			addOrigin(origin, call.At)
		}
		if value.Callable != nil {
			addOrigin(value.Callable.Origin, call.At)
			visitFunction(value.Callable.Function)
			for _, binding := range value.Callable.Bindings {
				visitValue(binding)
			}
		}
		for _, address := range append(slices.Clone(value.Address), value.Regions...) {
			if !seenCells[address.Cell] {
				seenCells[address.Cell] = true
				visitValue(memory[address.Cell])
			}
		}
		for _, child := range value.Elements {
			visitValue(child)
		}
		for _, key := range slices.Sorted(maps.Keys(value.Fields)) {
			visitValue(value.Fields[key])
		}
	}
	for _, value := range values {
		visitValue(value)
	}
	for _, cell := range slices.Sorted(maps.Keys(memory)) {
		if strings.HasPrefix(cell, "global:") {
			visitValue(memory[cell])
		}
	}
	if call.Request || call.Helper {
		addOrigin(executionOriginFunction(call.Origin), call.At)
	}
	return executionUnique(events), executionUnique(origins), relevant
}

func (e *ssaExecution) opaque(context *executionContext, callable executionValue, arguments []executionValue, call executionCall, valueID int, state executionState) ([]executionState, []executionEvent, []register.Call) {
	values := append([]executionValue{callable}, arguments...)
	footprint := executionFootprint(values, state.Memory)
	memory := map[string]executionValue{}
	for cell, value := range state.Memory {
		if footprint[cell] {
			memory[cell] = value
			state.Memory[cell] = executionHavoc(value)
			executionWrite(&state, cell)
		}
	}
	events, origins, _ := e.unknownEvents(values, memory, call)
	if valueID != 0 {
		value := executionResult(call.Results)
		value.Origins = origins
		value.Regions = executionValueRegions(executionValue{Elements: values})
		for i := range value.Elements {
			value.Elements[i].Origins = origins
		}
		value.Symbol = fmt.Sprintf("%s:%d:opaque:%d", context.Function.ID, context.Slot, valueID)
		state.Values[valueID] = value
	}
	return []executionState{state}, events, nil
}

func (e *ssaExecution) builtin(context *executionContext, callable executionValue, arguments []executionValue, call executionCall, valueID int, state executionState) ([]executionState, []executionEvent, []register.Call) {
	name := call.Builtin
	if name == "" {
		name = callable.Text
	}
	result := executionResult(call.Results)
	switch name {
	case "recover":
		result = executionValue{Kind: "interface", Known: true, Nil: !state.Panicking || !context.Deferred}
		if state.Panicking && context.Deferred {
			state.Recovered, state.Panicking = true, false
		}
	case "panic":
		state.Panicking = true
		return e.runDefers(context, state)
	case "len", "cap":
		if len(arguments) > 0 {
			value := arguments[0]
			if value.Nil {
				result = executionConstant("int", 0)
			} else if value.Kind == "string" && value.Known {
				result = executionConstant("int", int64(len(value.Text)))
			} else {
				result = executionLength(state, value)
			}
		}
	case "append":
		if len(arguments) > 0 {
			result = arguments[0]
			for _, arg := range arguments[1:] {
				executionStore(&state, executionPath(result, "*"), arg)
			}
		}
	case "copy":
		if len(arguments) > 1 {
			executionStore(&state, arguments[0], executionLoad(state, arguments[1], "aggregate"))
		}
	case "delete":
		if len(arguments) > 1 {
			executionStore(&state, executionPath(arguments[0], executionIndex(arguments[1])), executionZero("other"))
		}
	case "ssa:wrapnilchk":
		if len(arguments) > 0 {
			result = arguments[0]
		}
	case "close", "print", "println", "ssa:deferstack":
	}
	if valueID != 0 {
		state.Values[valueID] = result
	}
	return []executionState{state}, nil, nil
}

func (e *ssaExecution) runDefers(context *executionContext, state executionState) ([]executionState, []executionEvent, []register.Call) {
	deferred := slices.Clone(state.Deferred)
	state.Deferred = nil
	if state.DeferredUnknown {
		state.Uncertain = true
		for cell, value := range state.Memory {
			state.Memory[cell] = executionHavoc(value)
			executionWrite(&state, cell)
		}
	}
	states := []executionState{state}
	var events []executionEvent
	var calls []register.Call
	for i := len(deferred) - 1; i >= 0; i-- {
		var next []executionState
		for _, current := range states {
			item := deferred[i]
			call := item.Call
			if current.Exit.Line > 0 {
				call.At = current.Exit
			}
			out, emitted, contexts := e.invoke(context, item.Callable, item.Arguments, call, 0, current, true)
			next = append(next, out...)
			events = append(events, emitted...)
			calls = append(calls, contexts...)
		}
		states = next
	}
	return states, events, calls
}

func (e *ssaExecution) asynchronous(context *executionContext, callable executionValue, arguments []executionValue, call executionCall, state executionState) ([]executionState, []executionEvent, []register.Call) {
	inner := executionCopy(state)
	inner.Writes = map[string]bool{}
	for cell := range executionFootprint(append([]executionValue{callable}, arguments...), state.Memory) {
		if e.mutableCell(cell) {
			inner.Async[cell], state.Async[cell] = true, true
		}
	}
	application := call.Origin
	call.At = register.Invocation{}
	if state.Adoption != nil {
		call.At = *state.Adoption
	}
	call.Origin = application
	out, events, calls := e.invoke(context, callable, arguments, call, 0, inner, false)
	for _, child := range out {
		for cell := range child.Writes {
			if _, shared := state.Memory[cell]; shared {
				state.Async[cell] = true
				executionWrite(&state, cell)
			}
		}
	}
	return []executionState{state}, events, calls
}

func (e *ssaExecution) mutableCell(cell string) bool {
	return strings.HasPrefix(cell, "global:") || len(e.writers[cell]) > 1
}

func (e *ssaExecution) recordWrites(op executionInstruction, address executionValue) {
	if e.writers == nil {
		e.writers = map[string]map[string]bool{}
	}
	for _, target := range address.Address {
		if e.writers[target.Cell] == nil {
			e.writers[target.Cell] = map[string]bool{}
		}
		writer := executionID(op.Source)
		if !e.writers[target.Cell][writer] {
			e.writers[target.Cell][writer] = true
			if len(e.writers[target.Cell]) == 2 {
				e.effectVersion++
			}
		}
	}
}

func executionApplication(context *executionContext, call executionCall) string {
	return fmt.Sprintf("%d/%s", context.Slot, executionID(call.Origin))
}
