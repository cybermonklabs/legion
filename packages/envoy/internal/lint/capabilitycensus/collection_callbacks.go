package capabilitycensus

import (
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// CollectionCallbackWrapper describes an audited queued callback adapter.
type CollectionCallbackWrapper struct {
	Slot          int
	Field, Method string
}

type collectionCallbackFrame struct {
	Owner program.Ref
	Call  program.StorageCall
}

type collectionCallbackSource struct {
	Function program.Ref
	Path     program.StoragePath
	Frames   []collectionCallbackFrame
}

type collectionCallbackTarget struct {
	Owner   program.Ref
	Value   program.CollectionCallbackValue
	Frames  []collectionCallbackFrame
	Wrapper *CollectionCallbackWrapper
}

type collectionCallbackSources struct {
	targets []collectionCallbackTarget
	faults  []string
	found   bool
}

func (walk *collectionWalk) collectionFunctionCall(owner *program.CollectionEffect, call program.StorageCall, storage program.StoragePath, builtin bool, depth int) collectionProofResult {
	walk.callbackFrames = append(walk.callbackFrames, collectionCallbackFrame{Owner: owner.Function, Call: call})
	defer func() { walk.callbackFrames = walk.callbackFrames[:len(walk.callbackFrames)-1] }()
	return walk.function(call.Callee, storage, nil, builtin, depth)
}

func collectionCallbackStep(path program.StoragePath, kind, name string) program.StoragePath {
	path.Steps = append(slices.Clone(path.Steps), program.StorageStep{Kind: kind, Name: name})
	return path
}

func collectionCallbackBindings(call program.StorageCall, kind program.StorageRootKind, slot int) []program.StoragePath {
	var paths []program.StoragePath
	for _, binding := range call.Bindings {
		if binding.To.Root.Kind == kind && (kind != program.RootParameter || binding.To.Root.Slot == slot) && len(binding.To.Steps) == 0 {
			paths = append(paths, binding.From)
		}
	}
	return paths
}

func (walk *collectionWalk) collectionCallbackBoundary(call program.StorageCall, lines map[string]bool) (CollectionBoundary, bool) {
	entry, ok := walk.code.collections.boundaries[collectionRef(call.Callee)]
	if !ok || entry.Module == "" || entry.Reason == "" || entry.Module == pgxModule && entry.Version != pgxVersion {
		return CollectionBoundary{}, false
	}
	lines["collection callback boundary "+collectionRef(call.Callee)+" "+collectionKey(entry)] = true
	for name, pin := range entry.Configuration {
		effect := walk.code.collections.effects[collectionFullRef(name)]
		if effect == nil || effect.Code != pin {
			return CollectionBoundary{}, false
		}
		lines["collection configuration "+name+" "+pin] = true
	}
	for _, hook := range walk.code.collections.hooks {
		if walk.code.collections.inProduction(hook.Function.Path) && !slices.Contains(entry.Hooks[hook.Kind], collectionRef(hook.Function)) {
			return CollectionBoundary{}, false
		}
	}
	return entry, true
}

func collectionCallbackObjectBindings(entry CollectionBoundary) []program.StorageBinding {
	var bindings []program.StorageBinding
	for _, from := range entry.Transfers {
		for _, to := range entry.Transfers {
			if from.To.Root.Kind == to.To.Root.Kind || collectionKey(collectionPath(from.From)) != collectionKey(collectionPath(to.From)) {
				continue
			}
			left, right := collectionPath(from.To), collectionPath(to.To)
			n := 0
			for n < len(left.Steps) && n < len(right.Steps) {
				a, b := left.Steps[len(left.Steps)-n-1], right.Steps[len(right.Steps)-n-1]
				if a.Kind != b.Kind || a.Name != b.Name {
					break
				}
				n++
			}
			if n == 0 {
				continue
			}
			left.Steps, right.Steps = left.Steps[:len(left.Steps)-n], right.Steps[:len(right.Steps)-n]
			bindings = append(bindings, program.StorageBinding{From: left, To: right})
		}
	}
	return bindings
}

func collectionCallbackCallerPaths(call program.StorageCall, path program.StoragePath) []program.StoragePath {
	return collectionCallExit(call, path)
}

func (walk *collectionWalk) collectionCallbackAliases(effect *program.CollectionEffect, path program.StoragePath, lines map[string]bool) []program.StoragePath {
	var paths []program.StoragePath
	for _, call := range effect.Calls {
		entry, ok := walk.collectionCallbackBoundary(call, lines)
		if !ok {
			continue
		}
		for _, binding := range collectionCallbackObjectBindings(entry) {
			for _, source := range collectionCallbackCallerPaths(call, binding.From) {
				bound, applies := collectionTransfer(source, binding.To, path)
				if applies {
					paths = append(paths, collectionCallbackCallerPaths(call, bound)...)
				}
			}
		}
	}
	return paths
}

func (walk *collectionWalk) collectionCallbackSources(source collectionCallbackSource, lines map[string]bool, active map[string]bool, depth int) collectionCallbackSources {
	result := collectionCallbackSources{}
	source.Path = collectionPath(source.Path)
	key := collectionKey(struct {
		Function program.Ref
		Path     program.StoragePath
	}{source.Function, source.Path})
	if active[key] {
		return result
	}
	if depth > 32 || walk.left <= 0 || len(source.Path.Steps) > 16 {
		result.found = true
		result.faults = append(result.faults, "callback provenance exceeds the existing collection traversal bound")
		return result
	}
	walk.left--
	active[key] = true
	defer delete(active, key)
	effect := walk.code.collections.effects[source.Function]
	if effect == nil {
		result.found = true
		result.faults = append(result.faults, "callback provenance lacks its declaration effect: "+collectionRef(source.Function))
		return result
	}
	lines["collection callback source "+collectionRef(source.Function)+" "+effect.Code] = true
	if !effect.Complete || effect.Code == "" {
		result.faults = append(result.faults, "callback provenance has an incomplete declaration: "+collectionRef(source.Function))
		result.found = true
	}
	edges := 0
	follow := func(next collectionCallbackSource) {
		edges++
		child := walk.collectionCallbackSources(next, lines, active, depth+1)
		result.targets = append(result.targets, child.targets...)
		result.faults = append(result.faults, child.faults...)
		result.found = result.found || child.found
	}
	for _, value := range effect.CallbackValues {
		if rest, ok := collectionRemainder(value.Path, source.Path); ok && len(rest) == 0 {
			result.found = true
			if !value.Complete || !value.Nil && value.Function.Path == "" {
				result.faults = append(result.faults, "a callback value has unknown target provenance")
			} else {
				result.targets = append(result.targets, collectionCallbackTarget{Owner: source.Function, Value: value, Frames: source.Frames})
			}
		}
	}
	for _, call := range effect.Calls {
		for _, callback := range call.Callbacks {
			for _, path := range callback.Storage {
				if rest, ok := collectionRemainder(path, source.Path); ok && len(rest) == 0 {
					result.targets = append(result.targets, collectionCallbackTarget{Owner: source.Function, Value: program.CollectionCallbackValue{Path: path, Function: callback.Function, Complete: true}, Frames: source.Frames})
					result.found = true
				}
			}
		}
	}
	for _, action := range effect.Actions {
		if action.Kind != program.StorageRetain && action.Kind != program.StorageReturn {
			continue
		}
		if path, ok := collectionTransfer(action.To, action.From, source.Path); ok {
			follow(collectionCallbackSource{Function: source.Function, Path: path, Frames: source.Frames})
		}
	}
	for _, path := range walk.collectionCallbackAliases(effect, source.Path, lines) {
		follow(collectionCallbackSource{Function: source.Function, Path: path, Frames: source.Frames})
	}
	for _, call := range effect.Calls {
		if call.Site == source.Path.Root.Site && source.Path.Root.Kind == program.RootCallResult && walk.code.collections.effects[call.Callee] != nil {
			for _, binding := range call.Results {
				if path, ok := collectionTransfer(binding.To, binding.From, source.Path); ok {
					frames := append(slices.Clone(source.Frames), collectionCallbackFrame{Owner: source.Function, Call: call})
					follow(collectionCallbackSource{Function: call.Callee, Path: path, Frames: frames})
				}
			}
		}
		if entry, ok := walk.collectionCallbackBoundary(call, lines); ok && entry.CallbackWrapper != nil {
			wrapper := entry.CallbackWrapper
			for _, receiver := range collectionCallbackBindings(call, program.RootReceiver, -1) {
				field := collectionCallbackStep(receiver, "field", wrapper.Field)
				if rest, applies := collectionRemainder(field, source.Path); applies && len(rest) == 0 {
					result.found = true
					arguments := collectionCallbackBindings(call, program.RootParameter, wrapper.Slot)
					if len(arguments) == 0 {
						result.faults = append(result.faults, "an audited queued callback wrapper lacks its exact callback binding")
					}
					for _, argument := range arguments {
						child := walk.collectionCallbackSources(collectionCallbackSource{Function: source.Function, Path: argument, Frames: source.Frames}, lines, active, depth+1)
						if !child.found {
							child.faults = append(child.faults, "a queued callback has unknown supplier provenance")
						}
						for _, target := range child.targets {
							target.Wrapper = wrapper
							result.targets = append(result.targets, target)
						}
						result.faults = append(result.faults, child.faults...)
					}
				}
			}
		}
		if walk.code.collections.effects[call.Callee] != nil && !call.Dynamic {
			for _, binding := range call.Bindings {
				if path, ok := collectionTransfer(binding.From, binding.To, source.Path); ok && len(path.Steps) > 0 {
					frames := append(slices.Clone(source.Frames), collectionCallbackFrame{Owner: source.Function, Call: call})
					follow(collectionCallbackSource{Function: call.Callee, Path: path, Frames: frames})
				}
			}
		}
	}
	if source.Path.Root.Kind == program.RootParameter || source.Path.Root.Kind == program.RootReceiver || source.Path.Root.Kind == program.RootCapture {
		framed := false
		for index := len(source.Frames) - 1; index >= 0; index-- {
			frame := source.Frames[index]
			if frame.Call.Callee != source.Function {
				continue
			}
			framed = true
			for _, binding := range frame.Call.Bindings {
				if path, ok := collectionTransfer(binding.To, binding.From, source.Path); ok {
					follow(collectionCallbackSource{Function: frame.Owner, Path: path, Frames: source.Frames[:index]})
				}
			}
			break
		}
		if !framed {
			if walk.code.taken[collectionRef(source.Function)] {
				result.found = true
				result.faults = append(result.faults, "callback supplier "+collectionRef(source.Function)+" is taken as a function value")
			}
			for _, caller := range walk.code.collections.callers[source.Function] {
				if !walk.code.collections.inProduction(caller.function.Path) {
					continue
				}
				for _, binding := range caller.call.Bindings {
					if path, ok := collectionTransfer(binding.To, binding.From, source.Path); ok {
						follow(collectionCallbackSource{Function: caller.function, Path: path})
					}
				}
			}
		}
	}
	if !result.found && edges == 0 {
		switch source.Path.Root.Kind {
		case program.RootUnknown, program.RootPackageVar, program.RootParameter, program.RootReceiver, program.RootCapture, program.RootCallResult:
			result.found = true
			result.faults = append(result.faults, "a callback supplier has unresolved storage provenance in "+collectionRef(source.Function))
		}
	}
	return result
}

func (walk *collectionWalk) collectionCallbackInvoke(target collectionCallbackTarget, storage program.StoragePath, builtin bool, depth int) collectionProofResult {
	result := collectionProofResult{lines: map[string]bool{}, builtin: builtin}
	if target.Value.Nil {
		return result
	}
	if !target.Value.Complete || target.Value.Function.Path == "" {
		result.faults = append(result.faults, "an invoked callback lacks a complete target")
		return result
	}
	previous := walk.callbackFrames
	bindings := slices.Clone(target.Value.Captures)
	walk.callbackFrames = append(slices.Clone(target.Frames), collectionCallbackFrame{Owner: target.Owner, Call: program.StorageCall{Callee: target.Value.Function, Bindings: bindings}})
	defer func() { walk.callbackFrames = previous }()
	checked := walk.function(target.Value.Function, storage, nil, builtin, depth+1)
	mergeCollection(&result, checked)
	for _, exit := range checked.exits {
		if exit.Root.Kind == program.RootParameter || exit.Root.Kind == program.RootReceiver {
			result.exits = append(result.exits, exit)
		} else if exit.Root.Kind == program.RootPackageVar {
			result.faults = append(result.faults, "a callback retains tracked storage in package storage "+exit.Root.Name)
		} else if exit.Root.Kind == program.RootResult {
			result.exits = append(result.exits, exit)
		} else if exit.Root.Kind == program.RootCapture {
			result.faults = append(result.faults, "a callback retains its invocation storage in a lexical capture")
		}
	}
	return result
}

func (walk *collectionWalk) collectionCallbackCall(owner *program.CollectionEffect, call program.StorageCall, storage program.StoragePath, builtin bool, depth int) (collectionProofResult, bool) {
	result := collectionProofResult{lines: map[string]bool{}, builtin: builtin}
	if !call.Dynamic || call.Interface > 0 {
		return result, false
	}
	if len(call.FuncStorage) == 0 {
		result.faults = append(result.faults, "a dynamic callback lacks its exact function storage")
		return result, true
	}
	for _, path := range call.FuncStorage {
		sources := walk.collectionCallbackSources(collectionCallbackSource{Function: owner.Function, Path: path, Frames: slices.Clone(walk.callbackFrames)}, result.lines, map[string]bool{}, depth)
		result.faults = append(result.faults, sources.faults...)
		if !sources.found || len(sources.targets) == 0 {
			result.faults = append(result.faults, "an invoked stored callback has unknown, open or unresolved copy/result provenance")
		}
		for _, target := range sources.targets {
			bound := storage
			if target.Wrapper != nil {
				if storage.Root.Kind != program.RootParameter || storage.Root.Slot != 0 {
					result.faults = append(result.faults, "a queued callback wrapper lacks its batch-results invocation binding")
					continue
				}
				bound.Root = program.StorageRoot{Kind: program.RootParameter, Slot: 0}
			}
			checked := walk.collectionCallbackInvoke(target, bound, builtin, depth)
			mergeCollection(&result, checked)
			if target.Wrapper == nil {
				result.exits = append(result.exits, checked.exits...)
			}
			for _, exit := range checked.exits {
				if target.Wrapper != nil && !receiverSamePath(exit, bound) {
					result.faults = append(result.faults, "a queued callback exposes retained batch storage through its result")
				}
			}
		}
	}
	return result, true
}

func (walk *collectionWalk) collectionCallbackCaptures(effect *program.CollectionEffect, storage program.StoragePath, builtin bool, depth int) collectionProofResult {
	result := collectionProofResult{lines: map[string]bool{}, builtin: builtin}
	result.exits = append(result.exits, walk.collectionCallbackAliases(effect, storage, result.lines)...)
	for _, value := range effect.CallbackValues {
		if rest, applies := collectionRemainder(value.Path, storage); applies && len(rest) == 0 {
			if !value.Complete || !value.Nil && value.Function.Path == "" {
				result.faults = append(result.faults, "callback identity lacks a complete collection effect target")
			} else if !value.Nil {
				target := walk.code.collections.effects[value.Function]
				if target == nil || !target.Complete || target.Code == "" {
					result.faults = append(result.faults, "callback identity lacks its checked declaration body")
				} else {
					walk.dependencies(value.Function, result.lines, map[program.Ref]bool{})
					for _, capture := range value.Captures {
						result.exits = append(result.exits, capture.From)
					}
				}
			}
		}
		for _, capture := range value.Captures {
			bound, applies := collectionTransfer(capture.From, capture.To, storage)
			if !applies {
				continue
			}
			if !value.Complete || value.Function.Path == "" {
				result.faults = append(result.faults, "retained callback capture lacks a checked literal target")
				continue
			}
			previous := walk.callbackFrames
			walk.callbackFrames = append(slices.Clone(previous), collectionCallbackFrame{Owner: effect.Function, Call: program.StorageCall{Callee: value.Function, Bindings: slices.Clone(value.Captures)}})
			checked := walk.function(value.Function, bound, nil, builtin, depth+1)
			walk.callbackFrames = previous
			mergeCollection(&result, checked)
			for _, exit := range checked.exits {
				if exit.Root.Kind == program.RootPackageVar {
					result.exits = append(result.exits, exit)
					continue
				}
				if exit.Root.Kind == program.RootCapture {
					for _, binding := range value.Captures {
						if path, ok := collectionTransfer(binding.To, binding.From, exit); ok {
							result.exits = append(result.exits, path)
						}
					}
					continue
				}
				result.faults = append(result.faults, "a retained callback returns or exposes its captured collection storage")
			}
		}
	}
	return result
}

func (walk *collectionWalk) collectionBoundaryCallbacks(owner *program.CollectionEffect, call program.StorageCall, storage program.StoragePath, builtin bool, lines map[string]bool, depth int) ([]program.StoragePath, []string) {
	entry, found := walk.code.collections.boundaries[collectionRef(call.Callee)]
	if !found || entry.CallbackWrapper == nil {
		return nil, nil
	}
	wrapper := entry.CallbackWrapper
	var faults []string
	arguments := collectionCallbackBindings(call, program.RootParameter, wrapper.Slot)
	if len(arguments) == 0 {
		faults = append(faults, "a declared queued wrapper has no callback argument binding")
	}
	for _, path := range arguments {
		sources := walk.collectionCallbackSources(collectionCallbackSource{Function: owner.Function, Path: path, Frames: slices.Clone(walk.callbackFrames)}, lines, map[string]bool{}, depth)
		faults = append(faults, sources.faults...)
		if !sources.found || len(sources.targets) == 0 {
			faults = append(faults, "a queued callback has unknown, open or unresolved result provenance")
		}
		for _, target := range sources.targets {
			if target.Value.Nil {
				continue
			}
			bound := program.StoragePath{Root: program.StorageRoot{Kind: program.RootParameter, Slot: 0}}
			if storage.Root.Kind == program.RootReceiver {
				bound.Steps = slices.Clone(storage.Steps)
			}
			checked := walk.collectionCallbackInvoke(target, bound, builtin, depth)
			mapsCopyCollection(lines, checked.lines)
			faults = append(faults, checked.faults...)
			for _, exit := range checked.exits {
				if !receiverSamePath(exit, bound) {
					faults = append(faults, "a queued callback retains or returns its rows argument storage")
				}
			}
		}
	}
	var exits []program.StoragePath
	if storage.Root.Kind == program.RootParameter && storage.Root.Slot == wrapper.Slot {
		path := collectionCallbackStep(collectionStoragePath(program.RootReceiver, -1), "field", wrapper.Field)
		path.Steps = append(path.Steps, storage.Steps...)
		exits = append(exits, path)
	}
	return exits, faults
}
