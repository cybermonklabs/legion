package capabilitycensus

import (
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

type collectionArgumentWalk struct {
	code         *builtCode
	lines        map[string]bool
	active       map[string]bool
	memo         map[string]collectionArgumentResult
	dependencies map[program.Ref]bool
	left         int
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

func (walk *collectionArgumentWalk) sources(function program.Ref, paths []program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	result := collectionArgumentResult{complete: len(paths) > 0}
	for _, path := range paths {
		child := walk.value(function, path, binding, depth+1)
		result.types = append(result.types, child.types...)
		result.complete = child.complete && result.complete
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
	walk.left--
	walk.active[key] = true
	defer delete(walk.active, key)
	effect := walk.code.collections.effects[function]
	if effect == nil || !effect.Complete || !walk.pin(function) {
		return collectionArgumentResult{}
	}
	result := collectionArgumentResult{complete: true}
	found := false
	for _, value := range effect.Values {
		rest, applies := collectionRemainder(value.Path, path)
		if !applies {
			continue
		}
		found = true
		var child collectionArgumentResult
		if !value.Complete && value.Type != "" && value.Type != "any" && value.Type != "interface{}" {
			pack := value.Type == "[]any" || value.Type == "[]interface{}"
			if !pack || len(rest) == 0 || rest[0].Kind != "element" {
				result.complete = false
				continue
			}
		}
		switch {
		case value.Complete:
			child = collectionArgumentProjection(value.Types, rest)
			if len(rest) == 0 && len(value.Sources) > 0 && (value.Type == "any" || value.Type == "interface{}") {
				resolved := walk.sources(function, value.Sources, binding, depth)
				child.types = append(child.types, resolved.types...)
				child.complete = child.complete && resolved.complete
			}
		case len(value.Types) > 0:
			child.types = value.Types
		case len(value.Sources) > 0:
			projected := make([]program.StoragePath, 0, len(value.Sources))
			for _, source := range value.Sources {
				if origin, ok := collectionTransfer(value.Path, source, path); ok && collectionKey(origin) != collectionKey(path) {
					projected = append(projected, origin)
				}
			}
			if len(projected) == 0 && len(rest) > 0 && (value.Type == "[]any" || value.Type == "[]interface{}") {
				child.complete = true
			} else {
				child = walk.sources(function, projected, binding, depth)
			}
		case value.Path.Root.Kind == program.RootParameter || value.Path.Root.Kind == program.RootReceiver:
			child = walk.parameter(function, path, binding, depth)
		}
		result.types = append(result.types, child.types...)
		result.complete = child.complete && result.complete
	}
	if !found {
		switch path.Root.Kind {
		case program.RootParameter, program.RootReceiver:
			result = walk.parameter(function, path, binding, depth)
			found = true
		case program.RootCallResult:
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
					result.types = append(result.types, child.types...)
					result.complete = child.complete && result.complete
				}
			}
		default:
			for _, action := range effect.Actions {
				if action.Kind != program.StorageRetain && action.Kind != program.StorageReturn {
					continue
				}
				if origin, applies := collectionTransfer(action.To, action.From, path); applies {
					found = true
					child := walk.value(function, origin, binding, depth+1)
					result.types = append(result.types, child.types...)
					result.complete = child.complete && result.complete
				}
			}
		}
	}
	result.complete = result.complete && found
	slices.Sort(result.types)
	result.types = slices.Compact(result.types)
	walk.memo[key] = result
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
		child := walk.actual(caller.function, caller.call, path, nil, depth+1)
		result.types = append(result.types, child.types...)
		result.complete = child.complete && result.complete
	}
	result.complete = result.complete && found
	return result
}

func (walk *collectionArgumentWalk) actual(function program.Ref, call *program.StorageCall, path program.StoragePath, binding *collectionArgumentBinding, depth int) collectionArgumentResult {
	if depth > 32 || walk.left <= 0 || call.Dynamic || !walk.pin(function) {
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
		var child collectionArgumentResult
		if argument.Complete {
			child = collectionArgumentProjection(argument.Types, rest)
		} else if len(argument.Types) > 0 {
			child.types = argument.Types
		} else {
			child.complete = true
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
			if !argument.Complete && len(argument.Types) == 0 {
				resolved := walk.value(function, origin, binding, depth+1)
				child.types = append(child.types, resolved.types...)
				child.complete = child.complete && resolved.complete
			}
		}
		if !argument.Complete && len(argument.Types) == 0 && !mapped {
			child.complete = false
		}
		result.types = append(result.types, child.types...)
		result.complete = child.complete && result.complete
	}
	for index, operand := range call.Bindings {
		if covered[index] {
			continue
		}
		if origin, applies := collectionTransfer(operand.To, operand.From, path); applies {
			found = true
			child := walk.value(function, origin, binding, depth+1)
			result.types = append(result.types, child.types...)
			result.complete = child.complete && result.complete
		}
	}
	result.complete = result.complete && found
	return result
}
