package capabilitycensus

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

var collectionReceiverConfiguration = map[string]string{
	dispatchPath + "/store.Pool.OpenRelay":          "1ca3bae1de1478ab",
	dispatchPath + "/store.Pool.separate":           "ff1eb15957c309e3",
	dispatchPath + "/store.Pool.openSeparateLocked": "d2277a67987ca2fb",
	dispatchPath + "/store.Pool.openPoolLocked":     "719d6bcef0dce9e7",
	dispatchPath + "/store.Pool.healthPool":         "7e917b74ee51a412",
	dispatchPath + "/store.Pool.Leases":             "28b29cf6387bb16d",
	dispatchPath + "/store.Pool.Begin":              "4621020a96679c25",
	dispatchPath + "/store.Pool.BeginTx":            "d77c006cbdc989f7",
	dispatchPath + "/store.Pool.BeginCurrent":       "920c6f9be8d257e8",
	dispatchPath + "/store.Pool.begin":              "1ae93486ef6f3601",
	dispatchPath + "/store.cutTx.Begin":             "a56bdf641542ec03",
	dispatchPath + "/store.cutTx.Query":             "07acfd26b3b79588",
	dispatchPath + "/store.cutTx.QueryRow":          "bacaab4f6bd3414e",
	dispatchPath + "/store.cutTx.Exec":              "f1a6e296d21ef8cf",
}

var collectionReceiverHooks = map[string][]string{
	"AfterConnect":  {dispatchPath + "/store.PoolConfig", dispatchPath + "/store.ConnConfig"},
	"BeforeConnect": {},
	"PrepareConn":   {},
	"BeforeAcquire": {},
	"AfterRelease":  {},
	"ShouldPing":    {dispatchPath + "/store.Pool.healthPool"},
}

var collectionCloneCallers = map[string][]string{
	"Pool.openPoolLocked":     {"Pool.OpenRelay", "Pool.openSeparateLocked"},
	"Pool.openSeparateLocked": {"Pool.separate", "Pool.healthPool", "Pool.Leases"},
}

type collectionReceiverState struct {
	Function program.Ref
	Path     program.StoragePath
	Frames   []collectionCallbackFrame
}

type collectionReceiverNode struct {
	state    collectionReceiverState
	children []int
	types    []program.Ref
	source   bool
	nil      bool
	fixed    bool
}

type collectionReceiverGraph struct {
	code    *builtCode
	lines   map[string]bool
	nodes   []collectionReceiverNode
	index   map[string]int
	faults  []string
	results []collectionReceiverResult
}

type collectionReceiverResult struct {
	children []int
	receiver program.Ref
}

func (code *builtCode) collectionConfiguredReceiver(owner *program.CollectionEffect, call program.StorageCall, lines map[string]bool, frames ...collectionCallbackFrame) []string {
	_, faults := code.collectionReceiverTargets(owner, call, lines, frames...)
	return faults
}

func (code *builtCode) collectionReceiverTargets(owner *program.CollectionEffect, call program.StorageCall, lines map[string]bool, frames ...collectionCallbackFrame) ([]program.Ref, []string) {
	graph := &collectionReceiverGraph{code: code, lines: lines, index: map[string]int{}}
	if code.collections == nil || owner == nil {
		lines[""] = true
		return nil, []string{"collection receiver lacks its declaration facts"}
	}
	var roots []int
	for _, binding := range call.Bindings {
		if binding.To.Root.Kind == program.RootReceiver && len(collectionPath(binding.To).Steps) == 0 {
			if root := graph.add(collectionReceiverState{Function: owner.Function, Path: binding.From, Frames: frames}); root >= 0 {
				roots = append(roots, root)
			}
		}
	}
	if len(roots) == 0 {
		graph.faults = append(graph.faults, "collection call "+collectionRef(call.Callee)+" has no exact receiver operand")
	}
	for at := 0; at < len(graph.nodes); at++ {
		graph.expand(at)
	}
	graph.checkHooks()
	productive := make([]bool, len(graph.nodes))
	for at := range graph.nodes {
		productive[at] = graph.nodes[at].source
	}
	for changed := true; changed; {
		changed = false
		for at := range graph.nodes {
			node := &graph.nodes[at]
			for _, child := range node.children {
				if productive[child] && !productive[at] {
					productive[at], changed = true, true
				}
				if !node.fixed {
					for _, concrete := range graph.nodes[child].types {
						if !slices.Contains(node.types, concrete) {
							node.types = append(node.types, concrete)
							changed = true
						}
					}
				}
			}
		}
	}
	for _, result := range graph.results {
		for _, child := range result.children {
			for _, concrete := range graph.nodes[child].types {
				if concrete.Path == dispatchPath+"/store" && concrete.Name == "trackedTx" {
					concrete = program.Ref{Path: pgxModule, Name: "Tx"}
				}
				if concrete != result.receiver {
					graph.faults = append(graph.faults, "collection result transfer has a different exact receiver: "+collectionRef(concrete))
				}
			}
		}
	}
	for at, node := range graph.nodes {
		if !productive[at] && !node.nil {
			graph.faults = append(graph.faults, "collection receiver has no checked configured source for "+collectionRef(node.state.Function)+" "+collectionKey(node.state.Path))
		}
	}
	var targets []program.Ref
	method := call.Callee.Name[strings.LastIndex(call.Callee.Name, ".")+1:]
	for _, root := range roots {
		for _, concrete := range graph.nodes[root].types {
			if concrete.Path == dispatchPath+"/store" && concrete.Name == "trackedTx" {
				concrete = program.Ref{Path: pgxModule, Name: "Tx"}
			}
			concrete.Name += "." + method
			if !slices.Contains(targets, concrete) {
				targets = append(targets, concrete)
			}
		}
	}
	if len(targets) == 0 {
		graph.faults = append(graph.faults, "collection receiver lacks a finite concrete method target for "+collectionRef(call.Callee))
	}
	if len(graph.faults) != 0 {
		lines[""] = true
	}
	slices.Sort(graph.faults)
	return targets, slices.Compact(graph.faults)
}

func (graph *collectionReceiverGraph) add(state collectionReceiverState) int {
	state.Path = collectionPath(state.Path)
	key := collectionKey(struct {
		Function program.Ref
		Path     program.StoragePath
		Frames   []string
	}{state.Function, state.Path, collectionFrameKeys(state.Frames)})
	if at, ok := graph.index[key]; ok {
		return at
	}
	if len(graph.nodes) >= 1<<14 || len(state.Path.Steps) > 16 || len(state.Frames) > 32 {
		graph.faults = append(graph.faults, "collection receiver exceeds the existing storage traversal bound")
		return -1
	}
	at := len(graph.nodes)
	graph.index[key] = at
	graph.nodes = append(graph.nodes, collectionReceiverNode{state: state})
	return at
}

func (graph *collectionReceiverGraph) edge(at int, state collectionReceiverState) {
	child := graph.add(state)
	if child >= 0 {
		graph.nodes[at].children = append(graph.nodes[at].children, child)
	}
}

func (graph *collectionReceiverGraph) pin(function program.Ref) bool {
	name := collectionRef(function)
	pin := collectionConfiguration[name]
	if pin == "" {
		pin = collectionReceiverConfiguration[name]
	}
	effect := graph.code.collections.effects[function]
	if pin == "" || effect == nil || effect.Code != pin {
		graph.faults = append(graph.faults, "collection receiver requires unchanged source transfer "+name)
		return false
	}
	graph.lines["collection receiver transfer "+name+" "+pin] = true
	return true
}

func (graph *collectionReceiverGraph) expand(at int) {
	state := graph.nodes[at].state
	if state.Path.Root.Kind == program.RootFresh && state.Path.Root.Name == "nil" {
		graph.nodes[at].nil = true
		return
	}
	effect := graph.code.collections.effects[state.Function]
	if effect == nil || effect.Code == "" || !effect.Complete {
		graph.faults = append(graph.faults, "collection receiver lacks a complete source declaration "+collectionRef(state.Function))
		return
	}
	graph.lines["collection receiver declaration "+collectionRef(state.Function)+" "+effect.Code] = true
	if _, pinned := collectionConfiguration[collectionRef(state.Function)]; pinned {
		graph.pin(state.Function)
	}
	if _, pinned := collectionReceiverConfiguration[collectionRef(state.Function)]; pinned {
		graph.pin(state.Function)
	}
	for _, unknown := range effect.Unknown {
		if unknown.Path.Root.Kind == program.RootUnknown || receiverPathsOverlap(unknown.Path, state.Path) {
			graph.faults = append(graph.faults, "collection receiver has unknown source operation: "+unknown.Reason)
		}
	}
	found := false
	fresh := false
	for _, value := range effect.Values {
		if value.Concrete == "" || value.Path.Root != state.Path.Root || len(value.Path.Steps) != 0 {
			continue
		}
		fresh = true
		if len(state.Path.Steps) > 0 && state.Path.Steps[0].Field != "" && !strings.HasPrefix(state.Path.Steps[0].Field, value.Concrete+".") {
			graph.faults = append(graph.faults, "collection receiver projects a field outside its concrete construction "+value.Concrete)
			return
		}
	}
	for _, value := range effect.Values {
		if !receiverSamePath(value.Path, state.Path) {
			continue
		}
		if value.Complete && slices.Equal(value.Types, []string{"nil"}) {
			graph.nodes[at].nil, found = true, true
		}
		if value.Concrete != "" && state.Path.Root.Kind == program.RootFresh && len(state.Path.Steps) == 0 {
			concrete := collectionFullRef(strings.TrimPrefix(value.Concrete, "*"))
			if concrete.Path == dispatchPath+"/store" && slices.Contains([]string{"Pool", "trackedTx", "cutTx"}, concrete.Name) {
				field := "pool"
				if concrete.Name != "Pool" {
					field = "Tx"
					graph.pin(state.Function)
				}
				graph.nodes[at].types, graph.nodes[at].fixed = []program.Ref{concrete}, true
				path := state.Path
				path.Steps = []program.StorageStep{{Kind: "field", Name: field, Field: concrete.Path + "." + concrete.Name + "." + field}}
				graph.edge(at, collectionReceiverState{Function: state.Function, Path: path, Frames: state.Frames})
				found = true
			}
		}
	}
	for _, action := range effect.Actions {
		if action.Kind != program.StorageRetain && action.Kind != program.StorageReturn {
			continue
		}
		if source, ok := collectionTransfer(action.To, action.From, state.Path); ok {
			graph.edge(at, collectionReceiverState{Function: state.Function, Path: source, Frames: state.Frames})
			found = true
		}
	}
	if state.Path.Root.Kind == program.RootParameter || state.Path.Root.Kind == program.RootReceiver || state.Path.Root.Kind == program.RootCapture {
		for index := len(state.Frames) - 1; index >= 0; index-- {
			frame := state.Frames[index]
			if frame.Call.Callee != state.Function {
				continue
			}
			for _, binding := range frame.Call.Bindings {
				if path, ok := collectionTransfer(binding.To, binding.From, state.Path); ok {
					graph.edge(at, collectionReceiverState{Function: frame.Owner, Path: path, Frames: state.Frames[:index]})
					found = true
				}
			}
			if !found {
				graph.faults = append(graph.faults, "collection receiver lacks its active caller binding in "+collectionRef(state.Function))
			}
			return
		}
	}
	field, rest := receiverField(state.Path)
	if field != "" && fresh {
		graph.field(at, field, rest, true)
		found = true
		return
	}
	switch state.Path.Root.Kind {
	case program.RootCallResult:
		for _, call := range effect.Calls {
			if call.Site != state.Path.Root.Site {
				continue
			}
			if graph.external(at, effect, call) {
				found = true
				continue
			}
			for _, result := range call.Results {
				if path, ok := collectionTransfer(result.To, result.From, state.Path); ok {
					frames := append(slices.Clone(state.Frames), collectionCallbackFrame{Owner: state.Function, Call: call})
					graph.edge(at, collectionReceiverState{Function: call.Callee, Path: path, Frames: frames})
					found = true
				}
			}
		}
	case program.RootParameter, program.RootReceiver:
		callers := graph.code.collections.callers[state.Function]
		if graph.code.taken[collectionRef(state.Function)] {
			graph.faults = append(graph.faults, "collection receiver source is taken as a function value: "+collectionRef(state.Function))
		}
		for _, caller := range callers {
			if !graph.code.collections.inProduction(caller.function.Path) {
				continue
			}
			for _, binding := range caller.call.Bindings {
				if path, ok := collectionTransfer(binding.To, binding.From, state.Path); ok {
					graph.edge(at, collectionReceiverState{Function: caller.function, Path: path})
					found = true
				}
			}
		}
	case program.RootPackageVar:
		if field != "" {
			break
		}
		for _, fn := range graph.code.collections.packages[state.Path.Root.Name] {
			if fn == state.Function || !graph.code.collections.inProduction(fn.Path) {
				continue
			}
			graph.edge(at, collectionReceiverState{Function: fn, Path: state.Path})
			found = true
		}
	}
	if !found && field != "" {
		graph.field(at, field, rest, false)
		return
	}
	if !found {
		graph.faults = append(graph.faults, "collection receiver has an open or unsupported origin in "+collectionRef(state.Function)+" "+collectionKey(state.Path))
	}
}

func receiverSamePath(a, b program.StoragePath) bool {
	rest, ok := collectionRemainder(a, b)
	return ok && len(rest) == 0
}

func receiverPathsOverlap(a, b program.StoragePath) bool {
	_, left := collectionRemainder(a, b)
	_, right := collectionRemainder(b, a)
	return left || right
}

func receiverField(path program.StoragePath) (string, []program.StorageStep) {
	for index := range path.Steps {
		if field := path.Steps[index].Field; field != "" {
			return field, path.Steps[index+1:]
		}
	}
	return "", nil
}

func (graph *collectionReceiverGraph) field(at int, key string, rest []program.StorageStep, fresh bool) {
	found := false
	for _, pkg := range graph.code.program.Packages {
		if !graph.code.collections.inProduction(pkg.Path) {
			continue
		}
		for _, field := range pkg.CollectionReceiverFields {
			if field.Field != key {
				continue
			}
			found = true
			state := graph.nodes[at].state
			projected := state.Path
			projected.Steps = projected.Steps[:len(projected.Steps)-len(rest)]
			graph.lines["collection receiver field "+pkg.Path+" "+collectionKey(field)] = true
			if !field.Complete {
				graph.faults = append(graph.faults, "collection receiver field has an open store or escape: "+key)
			}
			for _, store := range field.Stores {
				if fresh && store.Constructed && (store.Function != state.Function || !receiverSamePath(store.To, projected)) {
					continue
				}
				effect := graph.code.collections.effects[store.Function]
				if effect == nil || effect.Code != store.Code {
					graph.faults = append(graph.faults, "collection receiver field store has changed source: "+key)
					continue
				}
				if store.Kind == program.StorageInvoke {
					if store.Callee.Path != dispatchPath+"/store" || !slices.Contains([]string{"Pool.separate", "Pool.openSeparateLocked"}, store.Callee.Name) || store.Slot != 0 {
						graph.faults = append(graph.faults, "collection receiver field is passed to an unclosed writer: "+key)
						continue
					}
					graph.pin(store.Callee)
					graph.pin(program.Ref{Path: dispatchPath + "/store", Name: "Pool.openSeparateLocked"})
					graph.pin(program.Ref{Path: dispatchPath + "/store", Name: "Pool.openPoolLocked"})
					graph.checkCloneCallers()
					path := collectionStoragePath(program.RootReceiver, -1)
					path.Steps = []program.StorageStep{{Kind: "field", Name: "pool", Field: dispatchPath + "/store.Pool.pool"}}
					graph.edge(at, collectionReceiverState{Function: store.Function, Path: path})
					continue
				}
				if store.Kind != program.StorageRetain && store.Kind != program.StorageReturn {
					graph.faults = append(graph.faults, "collection receiver field has an unknown replacement: "+key)
					continue
				}
				path := store.From
				path.Steps = append(slices.Clone(path.Steps), rest...)
				frames := []collectionCallbackFrame(nil)
				if store.Function == state.Function && receiverSamePath(store.To, projected) {
					frames = state.Frames
				}
				graph.edge(at, collectionReceiverState{Function: store.Function, Path: path, Frames: frames})
			}
		}
	}
	if !found {
		graph.faults = append(graph.faults, "collection receiver field lacks its closed store inventory: "+key)
	}
}

func (graph *collectionReceiverGraph) external(at int, owner *program.CollectionEffect, call program.StorageCall) bool {
	state := graph.nodes[at].state
	name := collectionRef(call.Callee)
	if call.Callee.Path == dispatchPath+"/store" {
		if _, pinned := collectionReceiverConfiguration[name]; pinned {
			graph.pin(call.Callee)
		}
		if _, pinned := collectionConfiguration[name]; pinned {
			graph.pin(call.Callee)
		}
	}
	if call.Callee.Path == pgxModule+"/pgxpool" && call.Callee.Name == "NewWithConfig" && state.Path.Root.Slot == 0 && len(state.Path.Steps) == 0 {
		switch owner.Function {
		case program.Ref{Path: dispatchPath + "/store", Name: "open"}:
			if graph.pin(owner.Function) {
				graph.nodes[at].source, graph.nodes[at].fixed = true, true
				graph.nodes[at].types = []program.Ref{{Path: pgxModule + "/pgxpool", Name: "Pool"}}
			}
			return true
		case program.Ref{Path: dispatchPath + "/store", Name: "Pool.openPoolLocked"}:
			graph.pin(owner.Function)
			graph.checkCloneCallers()
			path := collectionStoragePath(program.RootReceiver, -1, "pool")
			path.Steps[0].Field = dispatchPath + "/store.Pool.pool"
			graph.edge(at, collectionReceiverState{Function: owner.Function, Path: path, Frames: state.Frames})
			graph.nodes[at].types, graph.nodes[at].fixed = []program.Ref{{Path: pgxModule + "/pgxpool", Name: "Pool"}}, true
			return true
		}
	}
	if call.Callee.Path == "sync/atomic" && strings.HasSuffix(call.Callee.Name, ".Load") && owner.Function == (program.Ref{Path: dispatchPath + "/store", Name: "Pool.pgxFor"}) {
		graph.pin(owner.Function)
		path := collectionStoragePath(program.RootReceiver, -1, "relay")
		path.Steps[0].Field = dispatchPath + "/store.Pool.relay"
		graph.edge(at, collectionReceiverState{Function: owner.Function, Path: path, Frames: state.Frames})
		graph.nodes[at].types, graph.nodes[at].fixed = []program.Ref{{Path: pgxModule + "/pgxpool", Name: "Pool"}}, true
		return true
	}
	if call.Callee.Path != pgxModule && call.Callee.Path != pgxModule+"/pgxpool" {
		return false
	}
	if state.Path.Root.Slot != 0 || len(state.Path.Steps) != 0 {
		return false
	}
	var concrete program.Ref
	switch call.Callee {
	case program.Ref{Path: pgxModule, Name: "Tx.Begin"}, program.Ref{Path: pgxModule, Name: "Conn.Begin"}, program.Ref{Path: pgxModule, Name: "Conn.BeginTx"},
		program.Ref{Path: pgxModule + "/pgxpool", Name: "Pool.Begin"}, program.Ref{Path: pgxModule + "/pgxpool", Name: "Pool.BeginTx"},
		program.Ref{Path: pgxModule + "/pgxpool", Name: "Conn.Begin"}, program.Ref{Path: pgxModule + "/pgxpool", Name: "Conn.BeginTx"}:
		concrete = program.Ref{Path: pgxModule, Name: "Tx"}
	case program.Ref{Path: pgxModule + "/pgxpool", Name: "Pool.Acquire"}:
		concrete = program.Ref{Path: pgxModule + "/pgxpool", Name: "Conn"}
	case program.Ref{Path: pgxModule, Name: "Tx.Conn"}, program.Ref{Path: pgxModule + "/pgxpool", Name: "Conn.Conn"}, program.Ref{Path: pgxModule + "/pgxpool", Name: "Tx.Conn"}:
		concrete = program.Ref{Path: pgxModule, Name: "Conn"}
	case program.Ref{Path: pgxModule, Name: "Conn.SendBatch"}, program.Ref{Path: pgxModule, Name: "Tx.SendBatch"},
		program.Ref{Path: pgxModule + "/pgxpool", Name: "Pool.SendBatch"}, program.Ref{Path: pgxModule + "/pgxpool", Name: "Conn.SendBatch"},
		program.Ref{Path: pgxModule + "/pgxpool", Name: "Tx.SendBatch"}:
		boundary, declared := graph.code.collections.boundaries[name]
		if !declared || !boundary.RequiresConfiguredReceiver || boundary.Module != pgxModule || boundary.Version != pgxVersion || boundary.Reason == "" ||
			!slices.ContainsFunc(boundary.Transfers, func(transfer program.StorageBinding) bool {
				return receiverSamePath(transfer.From, collectionStoragePath(program.RootParameter, 1)) &&
					receiverSamePath(transfer.To, collectionStoragePath(program.RootResult, 0, "batch"))
			}) {
			graph.faults = append(graph.faults, "collection batch result lacks its declared configured-receiver transfer: "+name)
			return true
		}
		graph.lines["collection receiver result "+name+" "+collectionKey(boundary)] = true
		concrete = program.Ref{Path: pgxModule, Name: "BatchResults"}
	default:
		return false
	}
	bound := false
	for _, binding := range call.Bindings {
		if binding.To.Root.Kind == program.RootReceiver && len(binding.To.Steps) == 0 {
			graph.edge(at, collectionReceiverState{Function: owner.Function, Path: binding.From, Frames: state.Frames})
			bound = true
		}
	}
	if !bound {
		graph.faults = append(graph.faults, "collection receiver transfer lacks its actual receiver: "+name)
	}
	graph.nodes[at].types, graph.nodes[at].fixed = []program.Ref{concrete}, true
	if concrete.Name == "BatchResults" {
		graph.results = append(graph.results, collectionReceiverResult{children: slices.Clone(graph.nodes[at].children),
			receiver: program.Ref{Path: call.Callee.Path, Name: strings.TrimSuffix(call.Callee.Name, ".SendBatch")}})
	}
	return true
}

func (graph *collectionReceiverGraph) checkCloneCallers() {
	for name, allowed := range collectionCloneCallers {
		callee := program.Ref{Path: dispatchPath + "/store", Name: name}
		if graph.code.taken[collectionRef(callee)] {
			graph.faults = append(graph.faults, "the pool clone "+collectionRef(callee)+" is taken as a function value")
		}
		for _, caller := range graph.code.collections.callers[callee] {
			if !graph.code.collections.inProduction(caller.function.Path) {
				continue
			}
			if caller.function.Path != callee.Path || !slices.Contains(allowed, caller.function.Name) {
				graph.faults = append(graph.faults, "the pool clone "+collectionRef(callee)+" has an unpinned configuration caller "+collectionRef(caller.function))
				continue
			}
			graph.pin(caller.function)
		}
	}
}

func (graph *collectionReceiverGraph) checkHooks() {
	for _, hook := range graph.code.collections.hooks {
		if !graph.code.collections.inProduction(hook.Function.Path) {
			continue
		}
		allowed, controlled := collectionReceiverHooks[hook.Kind]
		if !controlled {
			continue
		}
		if !slices.Contains(allowed, collectionRef(hook.Function)) || !graph.pin(hook.Function) {
			graph.faults = append(graph.faults, "collection receiver has an unpinned "+hook.Kind+" hook in "+collectionRef(hook.Function))
		}
		graph.lines[fmt.Sprintf("collection receiver hook %s %s %d %s", hook.Kind, collectionRef(hook.Function), hook.Site, hook.Code)] = true
	}
}
