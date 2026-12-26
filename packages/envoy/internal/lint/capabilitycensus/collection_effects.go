package capabilitycensus

import (
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type collectionCaller struct {
	function program.Ref
	call     *program.StorageCall
}

type collectionCapture struct {
	function program.Ref
	bindings []program.StorageBinding
}

type collectionProofs struct {
	program    *program.Program
	effects    map[program.Ref]*program.CollectionEffect
	callers    map[program.Ref][]collectionCaller
	captures   map[program.Ref][]collectionCapture
	packages   map[string][]program.Ref
	owners     map[program.Ref]*program.Package
	production map[string]bool
	hooks      []program.CollectionHook
	boundaries map[string]CollectionBoundary
	memo       map[string]collectionProofResult
}

type collectionProofResult struct {
	lines   map[string]bool
	faults  []string
	exits   []program.StoragePath
	builtin bool
}

type collectionRoot struct {
	function program.Ref
	path     program.StoragePath
	modeled  []program.StoragePath
	argument bool
	depth    int
}

type collectionWalk struct {
	code            *builtCode
	conditions      []program.ProofCondition
	active          map[string]bool
	memo            map[string]collectionProofResult
	left            int
	callbackFrames  []collectionCallbackFrame
	argumentStorage bool
	argumentAppends map[program.Ref]map[int]bool
	arguments       map[collectionArgumentKey]collectionArgumentEvidence
	pending         []collectionRoot
}

func newCollectionProofs(prog *program.Program, boundaries map[string]CollectionBoundary) *collectionProofs {
	proofs := &collectionProofs{program: prog, effects: map[program.Ref]*program.CollectionEffect{}, callers: map[program.Ref][]collectionCaller{},
		packages: map[string][]program.Ref{}, owners: map[program.Ref]*program.Package{}, captures: map[program.Ref][]collectionCapture{}, boundaries: boundaries, memo: map[string]collectionProofResult{}}
	for _, pkg := range prog.Packages {
		proofs.hooks = append(proofs.hooks, pkg.CollectionHooks...)
		for index := range pkg.CollectionEffects {
			effect := &pkg.CollectionEffects[index]
			proofs.effects[effect.Function], proofs.owners[effect.Function] = effect, pkg
			for _, value := range effect.CallbackValues {
				if value.Function.Path != "" && len(value.Captures) > 0 {
					proofs.captures[value.Function] = append(proofs.captures[value.Function], collectionCapture{function: effect.Function, bindings: value.Captures})
				}
			}
			roots := map[string]bool{}
			for _, action := range effect.Actions {
				for _, path := range []program.StoragePath{action.From, action.To} {
					if path.Root.Kind == program.RootPackageVar {
						roots[path.Root.Name] = true
					}
				}
			}
			for index := range effect.Calls {
				call := &effect.Calls[index]
				proofs.callers[call.Callee] = append(proofs.callers[call.Callee], collectionCaller{function: effect.Function, call: call})
				for _, binding := range call.Bindings {
					if binding.From.Root.Kind == program.RootPackageVar {
						roots[binding.From.Root.Name] = true
					}
				}
			}
			for name := range roots {
				proofs.packages[name] = append(proofs.packages[name], effect.Function)
			}
		}
	}
	return proofs
}

func collectionRef(ref program.Ref) string { return ref.Path + "." + ref.Name }

func collectionKey(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func collectionPath(path program.StoragePath) program.StoragePath {
	steps := make([]program.StorageStep, 0, len(path.Steps))
	for _, step := range path.Steps {
		if step.Kind != "box" && step.Kind != "deref" {
			steps = append(steps, step)
		}
	}
	path.Steps = steps
	return path
}

func collectionRemainder(prefix, path program.StoragePath) ([]program.StorageStep, bool) {
	prefix, path = collectionPath(prefix), collectionPath(path)
	if prefix.Root != path.Root || len(prefix.Steps) > len(path.Steps) {
		return nil, false
	}
	for index, step := range prefix.Steps {
		other := path.Steps[index]
		if step.Kind != other.Kind || step.Name != other.Name && !(step.Kind == "element" && (step.Name == "*" || other.Name == "*")) {
			return nil, false
		}
	}
	return path.Steps[len(prefix.Steps):], true
}

func collectionTransfer(from, to, held program.StoragePath) (program.StoragePath, bool) {
	rest, ok := collectionRemainder(from, held)
	if !ok {
		return program.StoragePath{}, false
	}
	to.Steps = append(slices.Clone(to.Steps), rest...)
	return collectionPath(to), true
}

func (code *builtCode) checkCollectionObligations(obligations []program.CollectionObligation, conditions []program.ProofCondition, lines map[string]bool) []string {
	if len(obligations) == 0 {
		return nil
	}
	if code.collections == nil {
		lines[""] = true
		return []string{"collection effects whose package facts the census does not hold"}
	}
	var faults []string
	for _, obligation := range obligations {
		key := collectionKey(struct {
			Obligation program.CollectionObligation
			Conditions []program.ProofCondition
		}{obligation, conditions})
		result, held := code.collections.memo[key]
		if !held {
			walk := &collectionWalk{code: code, conditions: conditions, active: map[string]bool{}, memo: map[string]collectionProofResult{}, left: 1 << 16,
				arguments: map[collectionArgumentKey]collectionArgumentEvidence{}, argumentAppends: map[program.Ref]map[int]bool{}}
			result = walk.close(obligation)
			code.collections.memo[key] = result
		}
		maps.Copy(lines, result.lines)
		faults = append(faults, result.faults...)
	}
	if len(faults) > 0 {
		lines[""] = true
	}
	slices.Sort(faults)
	return slices.Compact(faults)
}

func (code *builtCode) packageVarCallFaults(name string, conditions []program.ProofCondition, lines map[string]bool) []string {
	if code.collections == nil {
		return nil
	}
	var obligations []program.CollectionObligation
	for _, function := range code.collections.packages[name] {
		if code.collections.inProduction(function.Path) {
			obligations = append(obligations, program.CollectionObligation{Function: function, Storage: program.StoragePath{Root: program.StorageRoot{Kind: program.RootPackageVar, Name: name}}, Role: "package storage"})
		}
	}
	return code.checkCollectionObligations(obligations, conditions, lines)
}

func (proofs *collectionProofs) inProduction(path string) bool {
	if proofs.production == nil {
		proofs.production = map[string]bool{}
		for _, root := range []string{serverPath, apiPath} {
			queue := []string{root}
			for len(queue) > 0 {
				path := queue[0]
				queue = queue[1:]
				if proofs.production[path] {
					continue
				}
				proofs.production[path] = true
				if pkg := proofs.program.Package(path); pkg != nil {
					for _, imported := range pkg.Imports {
						queue = append(queue, imported.Path)
					}
				}
			}
		}
	}
	if proofs.program.Package(apiPath) == nil && proofs.program.Package(serverPath) == nil {
		return true
	}
	return proofs.production[path]
}

func (code *builtCode) collectionSuppliers(function program.Ref) (iter.Seq[collectionCaller], bool) {
	return func(yield func(collectionCaller) bool) {
		for _, caller := range code.collections.callers[function] {
			if code.collections.inProduction(caller.function.Path) && !yield(caller) {
				return
			}
		}
	}, code.taken[collectionRef(function)]
}

func (proofs *collectionProofs) captureOrigins(function program.Ref, path program.StoragePath) iter.Seq2[program.Ref, program.StoragePath] {
	return func(yield func(program.Ref, program.StoragePath) bool) {
		for _, capture := range proofs.captures[function] {
			for _, binding := range capture.bindings {
				if origin, applies := collectionTransfer(binding.To, binding.From, path); applies && !yield(capture.function, origin) {
					return
				}
			}
		}
	}
}

func mergeCollection(result *collectionProofResult, child collectionProofResult) {
	maps.Copy(result.lines, child.lines)
	result.faults = append(result.faults, child.faults...)
}

func (walk *collectionWalk) close(obligation program.CollectionObligation) collectionProofResult {
	queue := []collectionRoot{{function: obligation.Function, path: obligation.Storage, modeled: obligation.Modeled}}
	seen := map[string]bool{}
	result := collectionProofResult{lines: map[string]bool{}}
	for len(queue) > 0 || len(walk.pending) > 0 {
		queue = append(queue, walk.pending...)
		walk.pending = nil
		each := queue[0]
		queue = queue[1:]
		key := collectionKey(struct {
			Function program.Ref
			Path     program.StoragePath
			Modeled  []program.StoragePath
			Argument bool
		}{each.function, each.path, each.modeled, each.argument})
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(seen) > 1<<16 {
			result.faults = append(result.faults, "collection root-caller closure exceeds the existing traversal bound")
			break
		}
		walk.argumentStorage = each.argument
		closed := walk.function(each.function, each.path, each.modeled, false, each.depth)
		mergeCollection(&result, closed)
		for _, exit := range closed.exits {
			if same, identical := collectionRemainder(exit, each.path); identical && len(same) == 0 && (exit.Root.Kind == program.RootParameter || exit.Root.Kind == program.RootReceiver) {
				continue
			}
			switch exit.Root.Kind {
			case program.RootPackageVar:
				if each.argument || obligation.Storage.Root.Kind != program.RootPackageVar || exit.Root.Name != obligation.Storage.Root.Name {
					result.faults = append(result.faults, "collection alias retained in package storage "+exit.Root.Name)
				}
			case program.RootResult, program.RootParameter, program.RootReceiver:
				callers, taken := walk.code.collectionSuppliers(each.function)
				if taken {
					result.faults = append(result.faults, "collection supplier "+collectionRef(each.function)+" is taken as a function value")
				}
				for caller := range callers {
					bindings := caller.call.Bindings
					if exit.Root.Kind == program.RootResult {
						bindings = caller.call.Results
					}
					for _, binding := range bindings {
						from, to := binding.To, binding.From
						if exit.Root.Kind == program.RootResult {
							from, to = binding.From, binding.To
						}
						if path, ok := collectionTransfer(from, to, exit); ok {
							queue = append(queue, collectionRoot{function: caller.function, path: path, argument: each.argument, depth: each.depth})
						}
					}
				}
			case program.RootCapture:
				found := false
				for function, path := range walk.code.collections.captureOrigins(each.function, exit) {
					found = true
					queue = append(queue, collectionRoot{function: function, path: path, argument: each.argument, depth: each.depth})
				}
				if !found {
					result.faults = append(result.faults, "collection alias has unresolved lexical storage in "+collectionRef(each.function))
				}
			}
		}
	}
	slices.Sort(result.faults)
	result.faults = slices.Compact(result.faults)
	if len(result.faults) > 0 {
		result.lines[""] = true
	}
	return result
}

func collectionFrameKeys(frames []collectionCallbackFrame) []string {
	keys := make([]string, 0, len(frames))
	for _, frame := range frames {
		keys = append(keys, fmt.Sprintf("%s#%d>%s", collectionRef(frame.Owner), frame.Call.Site, collectionRef(frame.Call.Callee)))
	}
	return keys
}

func (walk *collectionWalk) function(function program.Ref, storage program.StoragePath, modeled []program.StoragePath, builtin bool, depth int) collectionProofResult {
	key := collectionKey(struct {
		Function        program.Ref
		Storage         program.StoragePath
		Modeled         []program.StoragePath
		Builtin         bool
		Conditions      []program.ProofCondition
		ArgumentStorage bool
		CallbackFrames  []string
	}{function, collectionPath(storage), modeled, builtin, walk.conditions, walk.argumentStorage, collectionFrameKeys(walk.callbackFrames)})
	result := collectionProofResult{lines: map[string]bool{}, builtin: builtin}
	fault := func(why string) {
		result.faults = append(result.faults, "collection storage in "+collectionRef(function)+": "+why)
	}
	if held, ok := walk.memo[key]; ok {
		return held
	}
	if walk.active[key] {
		fault("an unresolved recursive storage obligation")
		return result
	}
	if depth > 32 || walk.left <= 0 {
		fault("its obligation exceeds the existing traversal or call-depth bound")
		return result
	}
	walk.active[key] = true
	defer delete(walk.active, key)
	effect := walk.code.collections.effects[function]
	if effect == nil {
		fault("no declaration effect fact")
		return result
	}
	result.lines["collection "+collectionRef(function)+" "+effect.Code] = true
	if !effect.Complete || effect.Code == "" {
		fault("its declaration effect is incomplete")
	}
	walk.dependencies(function, result.lines, map[program.Ref]bool{})
	queue := []program.StoragePath{storage}
	seen := map[string]bool{}
	for len(queue) > 0 {
		path := collectionPath(queue[0])
		queue = queue[1:]
		pathKey := collectionKey(path)
		if seen[pathKey] {
			continue
		}
		seen[pathKey] = true
		walk.left--
		if walk.left < 0 || len(path.Steps) > 16 {
			fault("its storage paths exceed the existing traversal bound")
			break
		}
		if path.Root.Kind == program.RootUnknown {
			fault("unsupported storage origin " + path.Root.Name)
		}
		for _, unknown := range effect.Unknown {
			if _, ok := collectionRemainder(unknown.Path, path); ok || unknown.Path.Root.Kind == program.RootUnknown {
				fault(unknown.Reason)
			}
		}
		captures := walk.collectionCallbackCaptures(effect, path, builtin, depth)
		mergeCollection(&result, captures)
		queue = append(queue, captures.exits...)
		for _, action := range effect.Actions {
			switch action.Kind {
			case program.StorageWrite:
				if rest, writes := collectionRemainder(path, action.From); writes {
					wholePackage := action.From.Root.Kind == program.RootPackageVar && len(action.From.Steps) == 0
					deref := slices.ContainsFunc(action.From.Steps[len(path.Steps):], func(step program.StorageStep) bool { return step.Kind == "deref" })
					if len(rest) == 0 && !wholePackage && !deref {
						continue
					}
					covered := wholePackage && walk.code.coveredCollectionStore(effect, action, action.From.Root.Name)
					modeledWrite := (action.Reason == "builtin append" || action.Reason == "ordered sort") &&
						slices.ContainsFunc(modeled, func(known program.StoragePath) bool { return known.Root == action.From.Root && len(path.Steps) == 0 })
					if walk.argumentStorage && action.Reason == "builtin append" && walk.argumentAppends[function][action.Site] {
						modeledWrite = true
					}
					if !covered && !modeledWrite {
						fault("a backing write at source operation " + fmt.Sprint(action.Site))
					}
				}
			case program.StorageEscape:
				_, container := collectionRemainder(action.From, path)
				_, element := collectionRemainder(path, action.From)
				if container || element {
					fault(action.Reason)
				}
			case program.StorageRetain, program.StorageReturn:
				if transferred, ok := collectionTransfer(action.From, action.To, path); ok {
					queue = append(queue, transferred)
				}
				if transferred, ok := collectionTransfer(action.To, action.From, path); ok {
					queue = append(queue, transferred)
				}
			}
		}
		for _, call := range effect.Calls {
			for _, binding := range call.Bindings {
				bound, applies := collectionTransfer(binding.From, binding.To, path)
				if !applies {
					continue
				}
				child := walk.call(effect, call, bound, builtin, depth+1)
				mergeCollection(&result, child)
				result.builtin = result.builtin || child.builtin
				for _, exit := range child.exits {
					queue = append(queue, collectionCallExit(call, exit)...)
				}
			}
			for _, binding := range call.Results {
				if origin, applies := collectionTransfer(binding.To, binding.From, path); applies {
					if walk.code.collections.effects[call.Callee] == nil {
						continue
					}
					child := walk.collectionFunctionCall(effect, call, origin, builtin, depth+1)
					mergeCollection(&result, child)
					for _, exit := range child.exits {
						queue = append(queue, collectionCallExit(call, exit)...)
					}
				}
			}
		}
		switch path.Root.Kind {
		case program.RootParameter, program.RootReceiver, program.RootResult, program.RootPackageVar, program.RootCapture:
			result.exits = append(result.exits, path)
		}
	}
	slices.Sort(result.faults)
	result.faults = slices.Compact(result.faults)
	walk.memo[key] = result
	return result
}

func collectionCallExit(call program.StorageCall, exit program.StoragePath) []program.StoragePath {
	if exit.Root.Kind == program.RootPackageVar {
		return []program.StoragePath{exit}
	}
	var paths []program.StoragePath
	bindings := call.Bindings
	if exit.Root.Kind == program.RootResult {
		bindings = call.Results
	}
	for _, binding := range bindings {
		from, to := binding.To, binding.From
		if exit.Root.Kind == program.RootResult {
			from, to = binding.From, binding.To
		}
		if path, ok := collectionTransfer(from, to, exit); ok {
			paths = append(paths, path)
		}
	}
	if exit.Root.Kind == program.RootResult && len(paths) == 0 {
		return []program.StoragePath{{Root: program.StorageRoot{Kind: program.RootUnknown, Name: "missing selected collection result mapping for " + collectionRef(call.Callee)}}}
	}
	return paths
}

func (walk *collectionWalk) dependencies(function program.Ref, lines map[string]bool, seen map[program.Ref]bool) {
	if seen[function] || walk.left <= 0 {
		return
	}
	seen[function] = true
	walk.left--
	effect := walk.code.collections.effects[function]
	if effect == nil {
		return
	}
	lines["collection "+collectionRef(function)+" "+effect.Code] = true
	for _, dependency := range effect.Dependencies {
		walk.dependencies(dependency.Declaration, lines, seen)
	}
}

func (walk *collectionWalk) call(owner *program.CollectionEffect, call program.StorageCall, storage program.StoragePath, builtin bool, depth int) collectionProofResult {
	result := collectionProofResult{lines: map[string]bool{}, builtin: builtin}
	if len(call.Conditions) > 0 {
		if !walk.code.collectionCallCondition(call, walk.conditions, result.lines) {
			result.faults = append(result.faults, "a conditional callback lacks its verified applicable Uncalled condition")
		}
		return result
	}
	if !call.Dynamic && walk.code.collections.effects[call.Callee] != nil {
		return walk.collectionFunctionCall(owner, call, storage, builtin, depth)
	}
	if callback, applies := walk.collectionCallbackCall(owner, call, storage, builtin, depth); applies {
		return callback
	}
	if call.Dynamic && call.Interface > 0 {
		targets, receiverFaults := walk.code.collectionReceiverTargets(owner, call, result.lines, walk.callbackFrames...)
		if len(receiverFaults) == 0 && len(targets) > 0 {
			for _, target := range targets {
				concrete := call
				concrete.Callee, concrete.Dynamic, concrete.Interface = target, false, 0
				child := walk.call(owner, concrete, storage, builtin, depth)
				mergeCollection(&result, child)
				result.exits = append(result.exits, child.exits...)
			}
			return result
		}
		result.faults = append(result.faults, receiverFaults...)
		pkg := walk.code.collections.owners[owner.Function]
		implementers := 0
		if pkg != nil {
			for fn := range walk.code.collections.program.Implementers(pkg, call.Interface, call.Method) {
				if !walk.code.collections.inProduction(fn.Package.Path) {
					continue
				}
				implementers++
				concrete := call
				concrete.Callee = program.Ref{Path: fn.Package.Path, Name: fn.Function.Name}
				concrete.Dynamic, concrete.Interface = false, 0
				child := walk.collectionFunctionCall(owner, concrete, storage, builtin, depth)
				mergeCollection(&result, child)
				result.exits = append(result.exits, child.exits...)
			}
		}
		if report.InModule(call.Callee.Path) {
			external, faults := walk.interfaceOutside(owner, call)
			result.faults = append(result.faults, faults...)
			for _, target := range external {
				other := call
				other.Callee, other.Dynamic, other.Interface = target, false, 0
				child := walk.call(owner, other, storage, builtin, depth)
				mergeCollection(&result, child)
				result.exits = append(result.exits, child.exits...)
			}
			if implementers == 0 && len(external) == 0 {
				result.faults = append(result.faults, "an interface storage consumer lacks a closed receiver: "+collectionRef(call.Callee))
			}
			return result
		}
	}
	if call.Dynamic && call.StoredKey != "" {
		stored := call
		stored.Callee = collectionFullRef(call.StoredKey)
		transfers, faults, guarded := walk.collectionBoundary(owner, stored, storage, builtin, result.lines, depth)
		result.exits, result.faults, result.builtin = transfers, append(result.faults, faults...), builtin || guarded
		return result
	}
	transfers, faults, guarded := walk.collectionBoundary(owner, call, storage, builtin, result.lines, depth)
	result.exits, result.faults, result.builtin = transfers, append(result.faults, faults...), builtin || guarded
	return result
}

func (walk *collectionWalk) interfaceOutside(owner *program.CollectionEffect, call program.StorageCall) ([]program.Ref, []string) {
	pkg := walk.code.collections.owners[owner.Function]
	if pkg == nil || call.Interface < 1 || call.Interface > len(pkg.Interfaces) {
		return nil, []string{"missing interface declaration slots for " + collectionRef(call.Callee)}
	}
	iface := pkg.Interfaces[call.Interface-1]
	method := call.Callee.Name[strings.LastIndex(call.Callee.Name, ".")+1:]
	queue := []string{iface.Key}
	seen := map[string]bool{}
	var targets []program.Ref
	var faults []string
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if seen[key] {
			continue
		}
		seen[key] = true
		for _, source := range walk.code.collections.program.Packages {
			if !walk.code.collections.inProduction(source.Path) {
				continue
			}
			for _, conversion := range source.Conversions {
				if source.Strings[conversion.Interface] != key {
					continue
				}
				from := source.Strings[conversion.From]
				if conversion.Via {
					queue = append(queue, from)
					continue
				}
				if !conversion.Outside && !conversion.Promoted {
					continue
				}
				ref := collectionFullRef(strings.TrimPrefix(from, "*"))
				ref.Name += "." + method
				if _, declared := walk.code.collections.boundaries[collectionRef(ref)]; declared {
					targets = append(targets, ref)
				} else {
					faults = append(faults, "interface collection receiver "+from+" has no closed method contract for "+method)
				}
			}
		}
	}
	return targets, faults
}

func (code *builtCode) coveredCollectionStore(effect *program.CollectionEffect, action program.StorageAction, name string) bool {
	if name == "" || len(action.From.Steps) > 0 || action.From.Root.Kind != program.RootPackageVar {
		return false
	}
	held, exists := code.initializations[name]
	if !exists || len(held.failures) > 0 {
		return false
	}
	for _, pkg := range code.collections.program.Packages {
		for _, initialization := range pkg.TextInitializations {
			if initialization.Name != name || !initialization.Complete {
				continue
			}
			for _, write := range initialization.Writes {
				if write.Covered && write.Body == effect.Code && write.Code == action.Code && write.ID.Target == action.Target &&
					strings.HasSuffix(write.ID.Statement, "/"+action.SourceFile+"/"+action.SourcePath) {
					return true
				}
			}
		}
	}
	return false
}

func (code *builtCode) collectionConditions(uncalled []string, seams map[string]string) []program.ProofCondition {
	if code.collections == nil {
		return nil
	}
	var conditions []program.ProofCondition
	for _, effect := range code.collections.effects {
		for _, condition := range effect.Conditions {
			if seams[shortName(condition.Key)] == "" && seams[condition.Key] == "" {
				continue
			}
			funcs, setters, open, written := code.collections.program.StoredIn(condition.Key)
			if !written || open || len(funcs) != 0 || len(setters) != 1 || code.collections.program.StoredInert(condition.Key) ||
				len(code.collections.program.StoredRefs(condition.Key)) > 0 || len(code.collections.program.StoredCopies(condition.Key)) > 0 ||
				len(code.collections.program.StoredResults(condition.Key)) > 0 || len(code.collections.program.StoredPassed(condition.Key)) > 0 {
				continue
			}
			setter := setters[0].Func
			if setter == nil || setter.Function.Name == "" {
				continue
			}
			condition.Setter = program.Ref{Path: setter.Package.Path, Name: setter.Function.Name}
			name := collectionRef(condition.Setter)
			if !slices.Contains(uncalled, name) || code.called[name] || code.taken[name] {
				continue
			}
			conditions = append(conditions, condition)
		}
	}
	slices.SortFunc(conditions, func(a, b program.ProofCondition) int { return strings.Compare(collectionKey(a), collectionKey(b)) })
	return slices.Compact(conditions)
}

func (code *builtCode) collectionCallCondition(call program.StorageCall, conditions []program.ProofCondition, lines map[string]bool) bool {
	if len(call.Conditions) == 0 {
		return false
	}
	for _, required := range call.Conditions {
		matched := false
		for _, held := range conditions {
			if held.Key != required.Key || held.Function != required.Function || held.Site != required.Site || held.Code != required.Code || held.Setter.Path == "" {
				continue
			}
			verified := code.collectionConditions([]string{collectionRef(held.Setter)}, map[string]string{held.Key: "explicit collection condition"})
			if !slices.Contains(verified, held) {
				continue
			}
			lines["collection condition "+collectionKey(held)] = true
			if effect := code.collections.effects[held.Setter]; effect != nil {
				lines["collection setter "+collectionRef(held.Setter)+" "+effect.Code] = true
			}
			matched = true
			break
		}
		if !matched {
			return false
		}
	}
	return true
}
