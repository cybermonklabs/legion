package capabilitycensus

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

type collectionArgumentBinding struct {
	function program.Ref
	call     *program.StorageCall
	parent   *collectionArgumentBinding
	key      string
}

type collectionArgumentResult struct {
	types    []string
	complete bool
}

type collectionArgumentKey struct {
	function    program.Ref
	site, index int
}

type collectionArgumentEvidence struct {
	collectionArgumentResult
	lines map[string]bool
}

type collectionArgumentWalk struct {
	code         *builtCode
	lines        map[string]bool
	active       map[string]bool
	memo         map[string]collectionArgumentResult
	dependencies map[program.Ref]bool
	left         int
	packs        []collectionRoot
	appends      map[program.Ref]map[int]bool
}

func collectionBoxedType(name string) bool { return name == "any" || name == "interface{}" }

func collectionPackType(name string) bool { return name == "[]any" || name == "[]interface{}" }

func collectionExactPath(a, b program.StoragePath) bool {
	a, b = collectionPath(a), collectionPath(b)
	return a.Root == b.Root && slices.Equal(a.Steps, b.Steps)
}

func collectionElementPath(path program.StoragePath) bool {
	return len(path.Steps) > 0 && path.Steps[len(path.Steps)-1].Kind == "element"
}

func collectionArgumentOpen(owner *program.CollectionEffect, argument program.StorageArgument) bool {
	if !argument.Complete && len(argument.Types) == 0 {
		return true
	}
	return slices.ContainsFunc(owner.Values, func(value program.StorageValue) bool {
		return !value.Complete && collectionBoxedType(value.Type) &&
			slices.ContainsFunc(argument.Paths, func(path program.StoragePath) bool { return receiverSamePath(value.Path, path) })
	})
}

func (walk *collectionWalk) collectionArgumentTypes(function program.Ref, site, index int, paths []program.StoragePath, lines map[string]bool, depth int) ([]string, bool) {
	key := collectionArgumentKey{function: function, site: site, index: index}
	held, ok := walk.arguments[key]
	if !ok {
		left := min(walk.left, 1<<14)
		arguments := &collectionArgumentWalk{code: walk.code, lines: map[string]bool{}, active: map[string]bool{},
			memo: map[string]collectionArgumentResult{}, dependencies: map[program.Ref]bool{}, left: left, appends: walk.argumentAppends}
		result := arguments.sources(function, paths, nil, depth)
		for _, path := range paths {
			arguments.pack(function, path, depth)
		}
		walk.left -= left - arguments.left
		walk.pending = append(walk.pending, arguments.packs...)
		slices.Sort(result.types)
		result.types = slices.Compact(result.types)
		result.complete = result.complete && len(result.types) > 0
		held = collectionArgumentEvidence{collectionArgumentResult: result, lines: arguments.lines}
		walk.arguments[key] = held
	}
	maps.Copy(lines, held.lines)
	return held.types, held.complete
}

func collectionArgumentProjection(names []string, steps []program.StorageStep) collectionArgumentResult {
	result := collectionArgumentResult{complete: len(names) > 0}
	for _, name := range names {
		for _, step := range steps {
			if step.Kind != "element" {
				result.complete = false
				break
			}
			switch name {
			case "[]string":
				name = "string"
			case "[]byte", "[]uint8", "string":
				name = "uint8"
			case "nil":
				name = ""
			default:
				result.complete = false
			}
		}
		if name != "" {
			result.types = append(result.types, name)
		}
	}
	return result
}

func (walk *collectionArgumentWalk) pin(function program.Ref) bool {
	if walk.dependencies[function] {
		return true
	}
	if walk.left <= 0 {
		return false
	}
	walk.left--
	walk.dependencies[function] = true
	effect := walk.code.collections.effects[function]
	if effect == nil || effect.Code == "" {
		return false
	}
	walk.lines["collection argument supplier "+collectionRef(function)+" "+effect.Code] = true
	complete := true
	for _, dependency := range effect.Dependencies {
		walk.lines["collection argument dependency "+collectionKey(dependency)] = true
		if walk.code.collections.effects[dependency.Declaration] != nil {
			complete = walk.pin(dependency.Declaration) && complete
		}
	}
	return complete
}

func (walk *collectionArgumentWalk) pack(function program.Ref, path program.StoragePath, depth int) {
	path = collectionPath(path)
	effect := walk.code.collections.effects[function]
	if effect == nil || !collectionElementPath(path) || slices.ContainsFunc(effect.Values, func(value program.StorageValue) bool {
		rest, applies := collectionRemainder(value.Path, path)
		return applies && len(rest) > 0 && value.Complete
	}) {
		return
	}
	path.Steps = path.Steps[:len(path.Steps)-1]
	walk.packs = append(walk.packs, collectionRoot{function: function, path: path, argument: true, depth: depth})
}

func (result *collectionArgumentResult) merge(child collectionArgumentResult) {
	result.types = append(result.types, child.types...)
	result.complete = result.complete && child.complete
}

func (walk *collectionArgumentWalk) sources(function program.Ref, paths []program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	result := collectionArgumentResult{complete: len(paths) > 0}
	for _, path := range paths {
		result.merge(walk.value(function, path, binding, depth+1))
	}
	return result
}

func (walk *collectionArgumentWalk) value(function program.Ref, path program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	path = collectionPath(path)
	context := ""
	if binding != nil {
		context = binding.key
	}
	key := collectionKey(struct {
		Function program.Ref
		Path     program.StoragePath
		Binding  string
	}{function, path, context})
	if held, ok := walk.memo[key]; ok {
		return held
	}
	if walk.active[key] || depth > 32 || walk.left <= 0 || len(path.Steps) > 16 {
		return collectionArgumentResult{}
	}
	walk.active[key] = true
	defer delete(walk.active, key)
	result := collectionArgumentResult{complete: true}
	found := walk.records(function, path, binding, depth, &result)
	if walk.captures(function, path, depth, map[string]bool{}, &result) {
		found = true
	}
	switch path.Root.Kind {
	case program.RootParameter, program.RootReceiver:
		if !found {
			result.merge(walk.parameter(function, path, binding, depth))
			found = true
		}
	case program.RootCapture:
		result.merge(walk.captured(function, path, depth))
		found = true
	case program.RootCallResult:
		result.merge(walk.selected(function, path, binding, depth))
		found = true
	}
	result.complete = result.complete && found
	slices.Sort(result.types)
	result.types = slices.Compact(result.types)
	walk.memo[key] = result
	return result
}

func (walk *collectionArgumentWalk) records(function program.Ref, path program.StoragePath, binding *collectionArgumentBinding, depth int, result *collectionArgumentResult) bool {
	effect := walk.code.collections.effects[function]
	if effect == nil || !effect.Complete || walk.left <= 0 || !walk.pin(function) {
		result.complete = false
		return true
	}
	walk.left--
	for _, unknown := range effect.Unknown {
		if unknown.Path.Root.Kind == program.RootUnknown || receiverPathsOverlap(unknown.Path, path) {
			result.complete = false
		}
	}
	found := false
	for _, value := range effect.Values {
		rest, applies := collectionRemainder(value.Path, path)
		if !applies {
			continue
		}
		found = true
		boxed, pack := collectionBoxedType(value.Type), collectionPackType(value.Type)
		if !value.Complete && value.Type != "" && !boxed && (!pack || len(rest) == 0 || rest[0].Kind != "element") {
			result.complete = false
			continue
		}
		origins := make([]program.StoragePath, 0, len(value.Sources))
		for _, source := range value.Sources {
			if origin, ok := collectionTransfer(value.Path, source, path); ok && collectionKey(origin) != collectionKey(path) {
				origins = append(origins, origin)
				if len(rest) == 0 {
					walk.pack(function, origin, depth)
				}
			}
		}
		selected := binding
		if walk.appended(effect, value.Path) {
			selected = nil
		}
		var child collectionArgumentResult
		switch {
		case value.Complete:
			child = collectionArgumentProjection(value.Types, rest)
			if len(rest) == 0 && len(value.Sources) > 0 && boxed && len(origins) > 0 {
				child.merge(walk.sources(function, origins, selected, depth))
			}
		case len(value.Types) > 0:
			child.types = value.Types
			if boxed && len(value.Sources) > 0 && len(origins) == 0 {
				child.complete = true
			}
			if len(origins) > 0 && boxed {
				child = collectionArgumentResult{types: slices.Clone(value.Types), complete: true}
				child.merge(walk.sources(function, origins, selected, depth))
			}
		case len(origins) == 0 && len(value.Sources) > 0 && len(rest) > 0 && pack:
			child.complete = true
		case len(value.Sources) > 0:
			child = walk.sources(function, origins, selected, depth)
		case value.Path.Root.Kind == program.RootParameter || value.Path.Root.Kind == program.RootReceiver:
			child = walk.parameter(function, path, binding, depth)
		}
		result.merge(child)
	}
	for _, action := range effect.Actions {
		switch action.Kind {
		case program.StorageEscape:
			if action.Reason == "address escape" && receiverPathsOverlap(action.From, path) {
				result.complete = false
			}
		case program.StorageWrite:
			if action.Reason == "builtin append" && receiverSamePath(action.From, path) {
				if walk.appends[function] == nil {
					walk.appends[function] = map[int]bool{}
				}
				walk.appends[function][action.Site] = true
			}
		case program.StorageRetain, program.StorageReturn:
			origin, applies := collectionTransfer(action.To, action.From, path)
			if !applies || collectionKey(origin) == collectionKey(path) || slices.ContainsFunc(effect.Values, func(value program.StorageValue) bool {
				return collectionExactPath(value.Path, action.To) &&
					slices.ContainsFunc(value.Sources, func(source program.StoragePath) bool { return collectionExactPath(source, action.From) })
			}) {
				continue
			}
			found = true
			if receiverSamePath(action.To, path) {
				walk.pack(function, origin, depth)
			}
			result.merge(walk.value(function, origin, binding, depth+1))
		}
	}
	return found
}

func (walk *collectionArgumentWalk) appended(effect *program.CollectionEffect, path program.StoragePath) bool {
	return slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageWrite && action.Reason == "builtin append" && collectionExactPath(action.From, path)
	})
}

func (walk *collectionArgumentWalk) captures(function program.Ref, path program.StoragePath, depth int, seen map[string]bool, result *collectionArgumentResult) bool {
	effect := walk.code.collections.effects[function]
	if effect == nil || depth > 32 {
		result.complete = false
		return false
	}
	found := false
	for _, value := range effect.CallbackValues {
		for _, capture := range value.Captures {
			bound, applies := collectionTransfer(capture.From, capture.To, path)
			if !applies || bound.Root.Kind != program.RootCapture {
				continue
			}
			key := collectionRef(value.Function) + "\x00" + collectionKey(bound)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !value.Complete || value.Function.Path == "" {
				result.complete = false
				continue
			}
			found = walk.records(value.Function, bound, nil, depth+1, result) || found
			found = walk.captures(value.Function, bound, depth+1, seen, result) || found
		}
	}
	return found
}

func (walk *collectionArgumentWalk) captured(function program.Ref, path program.StoragePath, depth int) collectionArgumentResult {
	result := collectionArgumentResult{complete: true}
	found := false
	for _, capture := range walk.code.collections.captures[function] {
		for _, binding := range capture.bindings {
			if origin, applies := collectionTransfer(binding.To, binding.From, path); applies {
				found = true
				result.merge(walk.value(capture.function, origin, nil, depth+1))
			}
		}
	}
	result.complete = result.complete && found
	return result
}

func (walk *collectionArgumentWalk) selected(function program.Ref, path program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	result := collectionArgumentResult{complete: true}
	found := false
	context := ""
	if binding != nil {
		context = binding.key
	}
	effect := walk.code.collections.effects[function]
	if effect == nil {
		return collectionArgumentResult{}
	}
	for index := range effect.Calls {
		call := &effect.Calls[index]
		if call.Site != path.Root.Site {
			continue
		}
		for _, selected := range call.Results {
			origin, applies := collectionTransfer(selected.To, selected.From, path)
			if !applies {
				continue
			}
			found = true
			child := collectionArgumentResult{}
			if !call.Dynamic && len(call.Conditions) == 0 {
				bound := &collectionArgumentBinding{function: function, call: call, parent: binding,
					key: context + "\x00" + collectionKey(struct {
						Function program.Ref
						Site     int
					}{function, call.Site})}
				child = walk.value(call.Callee, origin, bound, depth+1)
			}
			result.merge(child)
		}
	}
	result.complete = result.complete && found
	return result
}

func (walk *collectionArgumentWalk) parameter(function program.Ref, path program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	if binding != nil && binding.call.Callee == function {
		return walk.actual(binding.function, binding.call, path, binding.parent, depth+1)
	}
	if walk.code.taken[collectionRef(function)] {
		return collectionArgumentResult{}
	}
	result := collectionArgumentResult{complete: true}
	found := false
	for _, caller := range walk.code.collections.callers[function] {
		if !walk.code.collections.inProduction(caller.function.Path) {
			continue
		}
		found = true
		result.merge(walk.actual(caller.function, caller.call, path, nil, depth+1))
	}
	result.complete = result.complete && found
	return result
}

func (walk *collectionArgumentWalk) actual(function program.Ref, call *program.StorageCall, path program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	owner := walk.code.collections.effects[function]
	if depth > 32 || walk.left <= 0 || call.Dynamic || owner == nil || !walk.pin(function) {
		return collectionArgumentResult{}
	}
	walk.left--
	result := collectionArgumentResult{complete: true}
	found := false
	covered := make([]bool, len(call.Bindings))
	for _, argument := range call.Arguments {
		target := argument.To
		if target.Root.Kind == 0 {
			target = collectionStoragePath(program.RootParameter, argument.Slot)
			if argument.Slot < 0 {
				target.Root.Kind = program.RootReceiver
			}
		}
		rest, applies := collectionRemainder(target, path)
		if !applies {
			continue
		}
		found = true
		open := collectionArgumentOpen(owner, argument)
		var child collectionArgumentResult
		switch {
		case open:
			child = collectionArgumentResult{types: slices.Clone(argument.Types), complete: true}
		case argument.Complete:
			child = collectionArgumentProjection(argument.Types, rest)
		default:
			child.types = slices.Clone(argument.Types)
		}
		mapped := false
		for index, operand := range call.Bindings {
			origin, applies := collectionTransfer(operand.To, operand.From, path)
			if !applies || !slices.ContainsFunc(argument.Paths, func(source program.StoragePath) bool {
				_, contains := collectionRemainder(operand.From, source)
				_, element := collectionRemainder(source, operand.From)
				return contains || element
			}) {
				continue
			}
			covered[index], mapped = true, true
			if open {
				walk.pack(function, origin, depth)
				child.merge(walk.value(function, origin, binding, depth+1))
			}
		}
		if open && !mapped {
			child.complete = false
		}
		result.merge(child)
	}
	for index, operand := range call.Bindings {
		if covered[index] {
			continue
		}
		if origin, applies := collectionTransfer(operand.To, operand.From, path); applies {
			found = true
			walk.pack(function, origin, depth)
			result.merge(walk.value(function, origin, binding, depth+1))
		}
	}
	result.complete = result.complete && found
	return result
}
