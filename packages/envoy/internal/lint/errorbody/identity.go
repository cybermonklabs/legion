package errorbody

import (
	"go/types"
	"slices"
)

const (
	socketIdentityUnderlyingLeft uint8 = 1 << iota
	socketIdentityUnderlyingRight
)

type socketIdentityState struct {
	parameters  map[*types.TypeParam]*socketIdentityParameter
	revision    uint64
	completed   uint64
	environment *socketIdentityEnvironment
}

type socketIdentityParameter struct {
	identity types.Type
}

type socketIdentityTerm struct {
	typ   types.Type
	tilde bool
}

type socketIdentityRestriction struct {
	kind       socketIdentityRestrictionKind
	term       socketIdentityTerm
	children   []*socketIdentityRestriction
	terms      []socketIdentityTerm
	exact      []types.Type
	all        bool
	comparable bool
}

type socketIdentityRestrictionKind uint8

const (
	socketRestrictionTerm socketIdentityRestrictionKind = iota
	socketRestrictionUnion
	socketRestrictionIntersection
)

type socketIdentityTerms struct {
	terms       []socketIdentityTerm
	exact       []types.Type
	all         bool
	comparable  bool
	restriction *socketIdentityRestriction
}

type socketIdentityPair struct {
	left  types.Type
	right types.Type
}

type socketIdentityMatch uint8

const (
	socketUnknown socketIdentityMatch = iota
	socketSame
	socketDistinct
)

type socketIdentityWalk uint8

const (
	socketEquality socketIdentityWalk = iota
	socketSettlement
	socketIncomparability
	socketRawBound
	socketAdmissibleBound
	socketSingleton
	socketIdentityCycle
	socketDisjoint
	socketMethodExclusion
	socketSupportDisjoint
	socketRestrictionExclusion
	socketRestrictionCoverage
	socketCandidateContradiction
	socketSupportIncomparability
)

type socketIdentityKey struct {
	pair        socketIdentityPair
	walk        socketIdentityWalk
	tilde       bool
	mode        uint8
	restriction *socketIdentityRestriction
	root        *socketIdentityRestriction
	parameter   *types.TypeParam
}

type socketIdentityValue struct {
	match    socketIdentityMatch
	value    bool
	identity types.Type
	bound    socketIdentityTerms
}

type socketIdentityFact struct {
	key          socketIdentityKey
	environment  *socketIdentityEnvironment
	result       socketIdentityValue
	match        socketIdentityMatch
	completed    bool
	queued       bool
	dependencies map[*socketIdentityFact]struct{}
	users        map[*socketIdentityFact]struct{}
}

type socketIdentityEnvironment struct {
	bindings    map[*types.TypeParam]types.Type
	facts       map[socketIdentityKey]*socketIdentityFact
	engine      *socketIdentityEngine
	canonical   bool
	obligations []socketIdentityPair
}

type socketIdentityEngine struct {
	environments []*socketIdentityEnvironment
	queue        []*socketIdentityFact
	facts        []*socketIdentityFact
	pointers     map[types.Type]*types.Pointer
	children     map[types.Type][]types.Type
	settling     map[*socketIdentityFact]bool
	relevance    map[*socketIdentityEnvironment]map[socketIdentityKey]map[*types.TypeParam]bool
	restrictions map[types.Type]*socketIdentityRestriction
	coinductive  bool
}

func socketIdentityNormalizedKey(key socketIdentityKey) socketIdentityKey {
	if key.pair.left != nil {
		key.pair.left = types.Unalias(key.pair.left)
	}
	if key.pair.right != nil {
		key.pair.right = types.Unalias(key.pair.right)
	}
	return key
}

func socketIdentityChildren(t types.Type) []types.Type {
	var children []types.Type
	switch typ := types.Unalias(t).(type) {
	case *types.Pointer:
		children = append(children, typ.Elem())
	case *types.Slice:
		children = append(children, typ.Elem())
	case *types.Array:
		children = append(children, typ.Elem())
	case *types.Map:
		children = append(children, typ.Key(), typ.Elem())
	case *types.Chan:
		children = append(children, typ.Elem())
	case *types.Named:
		for i := range typ.TypeArgs().Len() {
			children = append(children, typ.TypeArgs().At(i))
		}
	case *types.Struct:
		for i := range typ.NumFields() {
			children = append(children, typ.Field(i).Type())
		}
	case *types.Signature:
		children = append(children, typ.Params(), typ.Results())
	case *types.Tuple:
		for i := range typ.Len() {
			children = append(children, typ.At(i).Type())
		}
	case *types.Interface:
		for i := range typ.NumMethods() {
			children = append(children, typ.Method(i).Type())
		}
	}
	return children
}

func (engine *socketIdentityEngine) reachable(environment *socketIdentityEnvironment, key socketIdentityKey) map[*types.TypeParam]bool {
	key = socketIdentityNormalizedKey(key)
	if cached := engine.relevance[environment][key]; cached != nil {
		return cached
	}
	parameters := make(map[*types.TypeParam]bool)
	seen := make(map[types.Type]bool)
	queue := []types.Type{key.pair.left}
	if key.pair.right != nil {
		queue = append(queue, key.pair.right)
	}
	if key.parameter != nil {
		queue = append(queue, key.parameter, key.parameter.Constraint())
	}
	for _, restriction := range []*socketIdentityRestriction{key.restriction, key.root} {
		if restriction != nil {
			for _, term := range restriction.terms {
				queue = append(queue, term.typ)
			}
		}
	}
	if key.walk == socketMethodExclusion {
		if parameter, ok := key.pair.right.(*types.TypeParam); ok {
			queue = append(queue, parameter.Constraint())
		}
	}
	if key.walk == socketAdmissibleBound || key.walk == socketSingleton || key.walk == socketCandidateContradiction || key.walk == socketSettlement || key.walk == socketIncomparability || key.walk == socketDisjoint {
		for _, typ := range []types.Type{key.pair.left, key.pair.right} {
			if parameter, ok := typ.(*types.TypeParam); ok {
				queue = append(queue, parameter.Constraint())
			}
		}
	}
	for len(queue) != 0 {
		t := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if t == nil {
			continue
		}
		t = types.Unalias(t)
		if seen[t] {
			continue
		}
		seen[t] = true
		if parameter, ok := t.(*types.TypeParam); ok {
			parameters[parameter] = true
			for _, obligation := range environment.obligations {
				if obligation.left == parameter {
					queue = append(queue, obligation.right)
				}
				if obligation.right == parameter {
					queue = append(queue, obligation.left)
				}
			}
			if pinned := environment.bindings[parameter]; pinned != nil {
				queue = append(queue, pinned)
			} else {
				queue = append(queue, parameter.Constraint())
			}
			continue
		}
		children, found := engine.children[t]
		if !found {
			children = socketIdentityChildren(t)
			switch typ := t.(type) {
			case *types.Named:
				if contract, ok := typ.Underlying().(*types.Interface); ok {
					children = append(children, contract)
				}
			case *types.Interface:
				for i := range typ.NumEmbeddeds() {
					children = append(children, typ.EmbeddedType(i))
				}
			case *types.Union:
				for i := range typ.Len() {
					children = append(children, typ.Term(i).Type())
				}
			}
			engine.children[t] = children
		}
		queue = append(queue, children...)
	}
	if engine.relevance == nil {
		engine.relevance = make(map[*socketIdentityEnvironment]map[socketIdentityKey]map[*types.TypeParam]bool)
	}
	if engine.relevance[environment] == nil {
		engine.relevance[environment] = make(map[socketIdentityKey]map[*types.TypeParam]bool)
	}
	engine.relevance[environment][key] = parameters
	return parameters
}

func (engine *socketIdentityEngine) scope(environment *socketIdentityEnvironment, key socketIdentityKey) *socketIdentityEnvironment {
	if key.walk == socketRawBound {
		return engine.environments[0]
	}
	if len(environment.bindings) == 0 && len(environment.obligations) == 0 {
		return engine.environments[0]
	}
	relevant := engine.reachable(environment, key)
	bindings := make(map[*types.TypeParam]types.Type)
	for parameter, identity := range environment.bindings {
		if relevant[parameter] {
			bindings[parameter] = identity
		}
	}
	var obligations []socketIdentityPair
	for _, obligation := range environment.obligations {
		left, leftParameter := obligation.left.(*types.TypeParam)
		right, rightParameter := obligation.right.(*types.TypeParam)
		if leftParameter && relevant[left] || rightParameter && relevant[right] {
			obligations = append(obligations, obligation)
		}
	}
	for _, previous := range engine.environments {
		if len(previous.bindings) != len(bindings) || len(previous.obligations) != len(obligations) {
			continue
		}
		equal := true
		for parameter, identity := range bindings {
			if previous.bindings[parameter] != identity {
				equal = false
				break
			}
		}
		for _, obligation := range obligations {
			if !slices.Contains(previous.obligations, obligation) {
				equal = false
				break
			}
		}
		if equal {
			return previous
		}
	}
	result := &socketIdentityEnvironment{bindings: bindings, obligations: obligations, facts: make(map[socketIdentityKey]*socketIdentityFact), engine: engine, canonical: true}
	engine.environments = append(engine.environments, result)
	return result
}

func (environment *socketIdentityEnvironment) bind(parameter *types.TypeParam, identity types.Type) *socketIdentityEnvironment {
	if parameter == nil || environment.bindings[parameter] == identity {
		return environment
	}
	bindings := make(map[*types.TypeParam]types.Type, len(environment.bindings)+1)
	for parameter, identity := range environment.bindings {
		bindings[parameter] = identity
	}
	bindings[parameter] = identity
	return &socketIdentityEnvironment{bindings: bindings, obligations: environment.obligations, engine: environment.engine}
}

func (environment *socketIdentityEnvironment) require(obligations []socketIdentityPair) *socketIdentityEnvironment {
	var additions []socketIdentityPair
	for _, obligation := range obligations {
		if !slices.Contains(environment.obligations, obligation) && !slices.Contains(additions, obligation) {
			additions = append(additions, obligation)
		}
	}
	if len(additions) == 0 {
		return environment
	}
	return &socketIdentityEnvironment{bindings: environment.bindings, obligations: append(slices.Clone(environment.obligations), additions...), engine: environment.engine}
}

func (state *socketIdentityState) fixed(typesToResolve ...types.Type) *socketIdentityEnvironment {
	if state.environment == nil {
		engine := &socketIdentityEngine{pointers: make(map[types.Type]*types.Pointer), children: make(map[types.Type][]types.Type)}
		root := &socketIdentityEnvironment{bindings: make(map[*types.TypeParam]types.Type), facts: make(map[socketIdentityKey]*socketIdentityFact), engine: engine, canonical: true}
		engine.environments = []*socketIdentityEnvironment{root}
		state.environment = &socketIdentityEnvironment{bindings: make(map[*types.TypeParam]types.Type), facts: make(map[socketIdentityKey]*socketIdentityFact), engine: engine}
		state.parameters = make(map[*types.TypeParam]*socketIdentityParameter)
	}
	environment := state.environment
	if state.revision != 0 {
		state.synchronize()
	}
	for _, typ := range typesToResolve {
		key := socketIdentityKey{pair: socketIdentityPair{left: typ}}
		for parameter := range environment.engine.reachable(environment, key) {
			if state.parameters[parameter] == nil {
				state.parameters[parameter] = &socketIdentityParameter{}
			}
		}
	}
	return environment
}

func (state *socketIdentityState) resolve(t types.Type) types.Type {
	t = types.Unalias(t)
	if parameter, ok := t.(*types.TypeParam); ok {
		environment := state.fixed(parameter)
		fact := environment.fact(socketIdentityKey{walk: socketSingleton, pair: socketIdentityPair{left: parameter}})
		if fact.result.identity != nil {
			return fact.result.identity
		}
	}
	return t
}

func (state *socketIdentityState) match(left, right types.Type) socketIdentityMatch {
	return state.fixed(left, right).match(left, right)
}

func (state *socketIdentityState) settled(t types.Type) bool {
	return state.fixed(t).boolean(socketSettlement, t)
}

func (state *socketIdentityState) incomparable(t types.Type) bool {
	return state.fixed(t).boolean(socketIncomparability, t)
}

func (engine *socketIdentityEngine) request(environment *socketIdentityEnvironment, key socketIdentityKey, parent *socketIdentityFact) *socketIdentityFact {
	key = socketIdentityNormalizedKey(key)
	environment = engine.scope(environment, key)
	entry := environment.facts[key]
	if entry == nil {
		entry = &socketIdentityFact{key: key, environment: environment, result: socketIdentityValue{match: socketUnknown}, match: socketUnknown, queued: true}
		if key.walk == socketRawBound || key.walk == socketAdmissibleBound {
			entry.result.bound.all = true
		}
		if key.walk == socketEquality && key.pair.left == key.pair.right {
			entry.result.match, entry.match = socketSame, socketSame
			entry.completed, entry.queued = true, false
		}
		environment.facts[key] = entry
		engine.facts = append(engine.facts, entry)
		if entry.queued {
			engine.queue = append(engine.queue, entry)
		}
	}
	if parent != nil {
		if parent.dependencies == nil {
			parent.dependencies = make(map[*socketIdentityFact]struct{})
		}
		if entry.users == nil {
			entry.users = make(map[*socketIdentityFact]struct{})
		}
		parent.dependencies[entry] = struct{}{}
		entry.users[parent] = struct{}{}
	}
	return entry
}

func (engine *socketIdentityEngine) use(parent *socketIdentityFact, environment *socketIdentityEnvironment, key socketIdentityKey) (socketIdentityValue, bool) {
	entry := engine.request(environment, key, parent)
	if entry.completed {
		return entry.result, true
	}
	if key.walk == socketEquality || key.walk == socketSettlement {
		return entry.result, engine.coinductive && engine.settling[entry]
	}
	return entry.result, entry.result.value
}

func (engine *socketIdentityEngine) enqueue(entry *socketIdentityFact) {
	if !entry.queued && !entry.completed {
		entry.queued = true
		engine.queue = append(engine.queue, entry)
	}
}

func socketIdentityValueEqual(a, b socketIdentityValue) bool {
	return a.match == b.match && a.value == b.value && a.identity == b.identity && a.bound.all == b.bound.all && a.bound.comparable == b.bound.comparable && a.bound.restriction == b.bound.restriction && slices.Equal(a.bound.terms, b.bound.terms) && slices.Equal(a.bound.exact, b.bound.exact)
}

func (engine *socketIdentityEngine) update(entry *socketIdentityFact, result socketIdentityValue) bool {
	switch entry.key.walk {
	case socketSupportDisjoint, socketRestrictionExclusion, socketRestrictionCoverage, socketCandidateContradiction, socketMethodExclusion, socketSupportIncomparability, socketIdentityCycle, socketDisjoint:
		result.value = result.value || entry.result.value
	}
	changed := !socketIdentityValueEqual(result, entry.result)
	entry.result, entry.match = result, result.match
	return changed
}

func (engine *socketIdentityEngine) drain(root *socketIdentityFact) {
	for !root.completed {
		for i := 0; i < len(engine.queue); i++ {
			entry := engine.queue[i]
			entry.queued = false
			if entry.completed {
				continue
			}
			result, ready := engine.evaluate(entry)
			changed := engine.update(entry, result)
			if ready {
				entry.completed = true
			}
			if changed || ready {
				for user := range entry.users {
					engine.enqueue(user)
				}
			}
		}
		engine.queue = engine.queue[:0]
		if root.completed {
			return
		}
		engine.settleComponent()
	}
}

func (engine *socketIdentityEngine) settleComponent() {
	type visit struct {
		index, low int
		active     bool
	}
	visits := make(map[*socketIdentityFact]*visit)
	var stack []*socketIdentityFact
	var component []*socketIdentityFact
	next := 0
	var walk func(*socketIdentityFact)
	walk = func(entry *socketIdentityFact) {
		if component != nil {
			return
		}
		current := &visit{index: next, low: next, active: true}
		next++
		visits[entry] = current
		stack = append(stack, entry)
		for dependency := range entry.dependencies {
			if dependency.completed {
				continue
			}
			other := visits[dependency]
			if other == nil {
				walk(dependency)
				if component != nil {
					return
				}
				current.low = min(current.low, visits[dependency].low)
			} else if other.active {
				current.low = min(current.low, other.index)
			}
		}
		if current.low == current.index {
			start := len(stack) - 1
			for stack[start] != entry {
				start--
			}
			component = append(component, stack[start:]...)
		}
	}
	for _, entry := range engine.facts {
		if !entry.completed && visits[entry] == nil {
			walk(entry)
			if component != nil {
				break
			}
		}
	}
	structural := true
	for _, entry := range component {
		if entry.key.walk != socketEquality && entry.key.walk != socketSettlement {
			structural = false
		}
	}
	if structural {
		engine.coinductive = true
		engine.settling = make(map[*socketIdentityFact]bool, len(component))
		for _, entry := range component {
			engine.settling[entry] = true
			entry.result.match, entry.result.value = socketSame, true
		}
		for {
			changed := false
			for _, entry := range component {
				result, _ := engine.evaluate(entry)
				for dependency := range entry.dependencies {
					if !dependency.completed && !engine.settling[dependency] {
						engine.coinductive = false
						engine.settling = nil
						for _, member := range component {
							engine.enqueue(member)
						}
						return
					}
				}
				if !socketIdentityValueEqual(result, entry.result) {
					entry.result = result
					changed = true
				}
			}
			if !changed {
				break
			}
		}
		engine.settling = nil
		engine.coinductive = false
		for _, entry := range component {
			entry.completed = true
			entry.match = entry.result.match
		}
		for _, entry := range component {
			for user := range entry.users {
				engine.enqueue(user)
			}
		}
		return
	}
	if !structural {
		engine.settling = make(map[*socketIdentityFact]bool, len(component))
		for _, entry := range component {
			engine.settling[entry] = true
		}
		for {
			changed := false
			for _, entry := range component {
				previousDependencies := len(entry.dependencies)
				result, _ := engine.evaluate(entry)
				changed = engine.update(entry, result) || changed
				for dependency := range entry.dependencies {
					if !dependency.completed && !engine.settling[dependency] {
						engine.settling = nil
						for _, member := range component {
							engine.enqueue(member)
						}
						return
					}
				}
				if len(entry.dependencies) != previousDependencies {
					changed = true
				}
			}
			if !changed {
				break
			}
		}
		engine.settling = nil
	}
	published := false
	for _, entry := range component {
		switch entry.key.walk {
		case socketEquality, socketSettlement, socketSingleton, socketIncomparability, socketIdentityCycle, socketRestrictionCoverage, socketDisjoint:
		default:
			entry.completed = true
			published = true
		}
		entry.match = entry.result.match
	}
	if !published {
		for _, entry := range component {
			entry.completed = true
			entry.match = entry.result.match
		}
	}
	for _, entry := range component {
		if !entry.completed {
			engine.enqueue(entry)
		}
	}
	for _, entry := range component {
		for user := range entry.users {
			engine.enqueue(user)
		}
	}
}

func (environment *socketIdentityEnvironment) fact(key socketIdentityKey) *socketIdentityFact {
	key = socketIdentityNormalizedKey(key)
	entry := environment.engine.request(environment, key, nil)
	environment.engine.drain(entry)
	if !environment.canonical {
		environment.facts[key] = entry
	}
	return entry
}

func (environment *socketIdentityEnvironment) match(left, right types.Type) socketIdentityMatch {
	return environment.fact(socketIdentityKey{walk: socketEquality, pair: socketIdentityPair{left: left, right: right}}).result.match
}

func (environment *socketIdentityEnvironment) boolean(walk socketIdentityWalk, t types.Type) bool {
	return environment.fact(socketIdentityKey{walk: walk, pair: socketIdentityPair{left: t}}).result.value
}

func (engine *socketIdentityEngine) pointer(element types.Type) *types.Pointer {
	element = types.Unalias(element)
	pointer := engine.pointers[element]
	if pointer == nil {
		pointer = types.NewPointer(element)
		engine.pointers[element] = pointer
	}
	return pointer
}

func socketIdentityMethod(receiver types.Type, required *types.Func) *types.Func {
	object, _, _ := types.LookupFieldOrMethod(receiver, false, required.Pkg(), required.Name())
	method, ok := object.(*types.Func)
	if !ok || method.Signature().TypeParams().Len() != 0 {
		return nil
	}
	return method
}

func (engine *socketIdentityEngine) equality(parent *socketIdentityFact, left, right types.Type) (socketIdentityMatch, bool) {
	result, ready := engine.use(parent, parent.environment, socketIdentityKey{walk: socketEquality, pair: socketIdentityPair{left: left, right: right}})
	return result.match, ready
}

func (engine *socketIdentityEngine) restriction(entry *socketIdentityFact, t types.Type) (*socketIdentityRestriction, bool) {
	value, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketRawBound, pair: socketIdentityPair{left: t}})
	return value.bound.restriction, ready
}

func (engine *socketIdentityEngine) raw(entry *socketIdentityFact) (socketIdentityTerms, bool) {
	t := entry.key.pair.left
	if restriction := engine.restrictions[t]; restriction != nil {
		return socketIdentityTerms{terms: restriction.terms, exact: restriction.exact, all: restriction.all, comparable: restriction.comparable, restriction: restriction}, true
	}
	result := &socketIdentityRestriction{}
	switch constraint := t.Underlying().(type) {
	case *types.Interface:
		result.kind, result.all = socketRestrictionIntersection, true
		result.comparable = constraint.NumEmbeddeds() == 0 && constraint.IsComparable()
		for i := range constraint.NumEmbeddeds() {
			part, ready := engine.restriction(entry, constraint.EmbeddedType(i))
			if !ready {
				return socketIdentityTerms{all: true}, false
			}
			result.children = append(result.children, part)
			result.all = result.all && part.all
			result.comparable = result.comparable || part.comparable
			for _, factor := range part.exact {
				if !slices.Contains(result.exact, factor) {
					result.exact = append(result.exact, factor)
				}
			}
		}
	case *types.Union:
		result.kind = socketRestrictionUnion
		for i := range constraint.Len() {
			term := constraint.Term(i)
			var part *socketIdentityRestriction
			if term.Tilde() {
				part = &socketIdentityRestriction{kind: socketRestrictionTerm, term: socketIdentityTerm{typ: term.Type(), tilde: true}, terms: []socketIdentityTerm{{typ: term.Type(), tilde: true}}}
			} else {
				var ready bool
				part, ready = engine.restriction(entry, term.Type())
				if !ready {
					return socketIdentityTerms{all: true}, false
				}
			}
			result.children = append(result.children, part)
			result.all = result.all || part.all
			if i == 0 {
				result.exact = slices.Clone(part.exact)
			} else {
				result.exact = slices.DeleteFunc(result.exact, func(factor types.Type) bool {
					return !slices.ContainsFunc(part.exact, func(other types.Type) bool { return types.Identical(other, factor) })
				})
			}
		}
	default:
		result.kind = socketRestrictionTerm
		result.term = socketIdentityTerm{typ: t}
		result.terms = []socketIdentityTerm{result.term}
		result.exact = []types.Type{t}
	}
	for _, child := range result.children {
		for _, term := range child.terms {
			if !slices.Contains(result.terms, term) {
				result.terms = append(result.terms, term)
			}
		}
	}
	if engine.restrictions == nil {
		engine.restrictions = make(map[types.Type]*socketIdentityRestriction)
	}
	engine.restrictions[t] = result
	return socketIdentityTerms{terms: result.terms, exact: result.exact, all: result.all, comparable: result.comparable, restriction: result}, true
}

func (engine *socketIdentityEngine) supportDifferent(entry *socketIdentityFact, left, right types.Type, mode uint8) (bool, bool) {
	value, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketSupportDisjoint, pair: socketIdentityPair{left: left, right: right}, mode: mode})
	return value.value, ready
}

func (engine *socketIdentityEngine) excludes(entry *socketIdentityFact, restriction *socketIdentityRestriction, term socketIdentityTerm, parameter *types.TypeParam, mode uint8) (bool, bool) {
	value, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketRestrictionExclusion, pair: socketIdentityPair{left: term.typ}, tilde: term.tilde, restriction: restriction, parameter: parameter, mode: mode})
	return value.value, ready
}

func (engine *socketIdentityEngine) exclusion(entry *socketIdentityFact) (bool, bool) {
	restriction := entry.key.restriction
	candidate := socketIdentityTerm{typ: entry.key.pair.left, tilde: entry.key.tilde}
	excluded, ready := false, true
	switch restriction.kind {
	case socketRestrictionTerm:
		mode := entry.key.mode
		if candidate.tilde {
			mode |= socketIdentityUnderlyingLeft
		}
		if restriction.term.tilde {
			mode |= socketIdentityUnderlyingRight
		}
		excluded, ready = engine.supportDifferent(entry, restriction.term.typ, candidate.typ, mode)
	case socketRestrictionUnion:
		excluded = true
		for _, child := range restriction.children {
			rejected, done := engine.excludes(entry, child, candidate, entry.key.parameter, entry.key.mode)
			excluded = excluded && rejected
			ready = ready && done
		}
	case socketRestrictionIntersection:
		for _, child := range restriction.children {
			rejected, done := engine.excludes(entry, child, candidate, entry.key.parameter, entry.key.mode)
			excluded = excluded || rejected
			ready = ready && done
		}
	}
	if restriction.comparable {
		value, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketSupportIncomparability, pair: socketIdentityPair{left: candidate.typ}})
		excluded = excluded || value.value
		ready = ready && done
	}
	if entry.key.parameter != nil {
		value, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketMethodExclusion, pair: socketIdentityPair{left: candidate.typ, right: entry.key.parameter}, tilde: candidate.tilde})
		excluded = excluded || value.value
		ready = ready && done
		for _, obligation := range entry.environment.obligations {
			var required types.Type
			if obligation.left == entry.key.parameter {
				required = obligation.right
			} else if obligation.right == entry.key.parameter {
				required = obligation.left
			}
			if required != nil {
				mode := uint8(0)
				if candidate.tilde {
					mode = socketIdentityUnderlyingRight
				}
				different, done := engine.supportDifferent(entry, candidate.typ, required, mode)
				excluded = excluded || different
				ready = ready && done
			}
		}
	}
	return excluded, ready || excluded
}

func (engine *socketIdentityEngine) admissible(entry *socketIdentityFact) (socketIdentityTerms, bool) {
	parameter := entry.key.pair.left.(*types.TypeParam)
	restriction, ready := engine.restriction(entry, parameter.Constraint())
	if !ready {
		return socketIdentityTerms{all: true}, false
	}
	result := socketIdentityTerms{all: restriction.all, comparable: restriction.comparable, exact: restriction.exact, restriction: restriction}
	candidates := restriction.terms
	if pinned := entry.environment.bindings[parameter]; pinned != nil {
		candidates = []socketIdentityTerm{{typ: pinned}}
		result.all = false
	}
	for _, term := range candidates {
		excluded, done := engine.excludes(entry, restriction, term, parameter, 0)
		ready = ready && done
		if !excluded {
			result.terms = append(result.terms, term)
		}
	}
	return result, ready
}

func (engine *socketIdentityEngine) coverage(entry *socketIdentityFact) (bool, bool) {
	restriction := entry.key.restriction
	target := entry.key.pair.left
	if entry.key.root != restriction {
		local := entry.key
		local.root = restriction
		value, done := engine.use(entry, entry.environment, local)
		if value.value {
			return true, true
		}
		if !done {
			return false, false
		}
	}
	switch restriction.kind {
	case socketRestrictionTerm:
		excluded, ready := engine.excludes(entry, entry.key.root, restriction.term, entry.key.parameter, 0)
		if excluded {
			return true, true
		}
		if restriction.term.tilde {
			return false, ready
		}
		match, done := engine.equality(entry, restriction.term.typ, target)
		return done && match == socketSame, ready && done || done && match == socketSame
	case socketRestrictionUnion, socketRestrictionIntersection:
		covered := restriction.kind == socketRestrictionUnion
		ready := true
		for _, child := range restriction.children {
			key := entry.key
			key.restriction = child
			value, done := engine.use(entry, entry.environment, key)
			if restriction.kind == socketRestrictionUnion {
				covered = covered && value.value
			} else {
				covered = covered || value.value
			}
			ready = ready && done
		}
		return covered, ready || covered && restriction.kind == socketRestrictionIntersection
	}
	return false, true
}

func (engine *socketIdentityEngine) exact(entry *socketIdentityFact, bound socketIdentityTerms) (types.Type, bool) {
	if bound.all || len(bound.terms) == 0 {
		return nil, true
	}
	ready := true
	if len(bound.exact) != 0 {
		identity := bound.exact[0]
		for _, factor := range bound.exact[1:] {
			match, done := engine.equality(entry, identity, factor)
			ready = ready && done
			if !done || match != socketSame {
				return nil, ready
			}
		}
		return identity, ready
	}
	for _, term := range bound.terms {
		if term.tilde {
			continue
		}
		value, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketRestrictionCoverage, pair: socketIdentityPair{left: term.typ}, restriction: bound.restriction, root: bound.restriction, parameter: entry.key.pair.left.(*types.TypeParam)})
		ready = ready && done
		if done && value.value {
			return term.typ, true
		}
	}
	return nil, ready
}

func (engine *socketIdentityEngine) singleton(entry *socketIdentityFact) (types.Type, bool) {
	parameter := entry.key.pair.left.(*types.TypeParam)
	pinned := entry.environment.bindings[parameter]
	bound, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketAdmissibleBound, pair: socketIdentityPair{left: parameter}})
	if !ready {
		return nil, false
	}
	if len(bound.bound.terms) == 0 {
		return nil, true
	}
	if pinned != nil {
		return pinned, true
	}
	exact, ready := engine.exact(entry, bound.bound)
	if exact == nil || !ready {
		return nil, ready
	}
	cycle, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketIdentityCycle, pair: socketIdentityPair{left: exact, right: parameter}})
	if !done || cycle.value {
		return nil, done
	}
	return exact, true
}

func (engine *socketIdentityEngine) identityCycle(entry *socketIdentityFact) (bool, bool) {
	t, target := entry.key.pair.left, entry.key.pair.right
	if t == target {
		return true, true
	}
	if parameter, ok := t.(*types.TypeParam); ok {
		if pinned := entry.environment.bindings[parameter]; pinned != nil {
			result, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketIdentityCycle, pair: socketIdentityPair{left: pinned, right: target}})
			return result.value, ready
		}
		bound, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketAdmissibleBound, pair: socketIdentityPair{left: parameter}})
		if !ready {
			return false, false
		}
		exact, ready := engine.exact(entry, bound.bound)
		if exact == nil || !ready {
			return false, ready
		}
		result, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketIdentityCycle, pair: socketIdentityPair{left: exact, right: target}})
		return result.value, done
	}
	cyclic, ready := false, true
	for _, child := range socketIdentityChildren(t) {
		result, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketIdentityCycle, pair: socketIdentityPair{left: child, right: target}})
		cyclic = cyclic || done && result.value
		ready = ready && done
	}
	return cyclic, ready || cyclic
}

func (engine *socketIdentityEngine) methods(entry *socketIdentityFact) (bool, bool) {
	parameter := entry.key.pair.right.(*types.TypeParam)
	constraint := parameter.Constraint().Underlying().(*types.Interface)
	if constraint.NumMethods() == 0 {
		return false, true
	}
	receiver := entry.key.pair.left
	if entry.key.tilde {
		if basic, ok := receiver.Underlying().(*types.Basic); ok && basic.Kind() == types.UnsafePointer {
			return true, true
		}
		if _, pointer := receiver.(*types.Pointer); !pointer {
			return false, true
		}
	}
	if pointer, ok := receiver.(*types.Pointer); ok {
		element := types.Unalias(pointer.Elem())
		if open, ok := element.(*types.TypeParam); ok {
			if pinned := entry.environment.bindings[open]; pinned != nil {
				receiver = engine.pointer(pinned)
			} else {
				bound, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketAdmissibleBound, pair: socketIdentityPair{left: open}})
				if bound.bound.restriction != nil && len(bound.bound.exact) == 1 {
					alternative := engine.pointer(bound.bound.exact[0])
					environment := entry.environment.bind(open, bound.bound.exact[0])
					value, done := engine.use(entry, environment, socketIdentityKey{walk: socketMethodExclusion, pair: socketIdentityPair{left: alternative, right: parameter}})
					if value.value {
						return true, true
					}
					if !done {
						return false, false
					}
				}
				if bound.bound.restriction == nil || bound.bound.all {
					return false, ready
				}
				excluded, complete := len(bound.bound.terms) != 0, ready
				for _, term := range bound.bound.terms {
					if term.tilde {
						switch typ := term.typ.Underlying().(type) {
						case *types.Pointer, *types.Interface:
						case *types.Basic:
							excluded = excluded && typ.Kind() == types.UnsafePointer
						default:
							excluded = false
						}
						continue
					}
					alternative := engine.pointer(term.typ)
					environment := entry.environment.bind(open, term.typ)
					value, done := engine.use(entry, environment, socketIdentityKey{walk: socketMethodExclusion, pair: socketIdentityPair{left: alternative, right: parameter}})
					excluded = excluded && value.value
					complete = complete && done
				}
				return excluded, complete || excluded
			}
		}
	}
	if _, open := receiver.(*types.TypeParam); open {
		return false, true
	}
	environment := entry.environment
	if pinned := environment.bindings[parameter]; pinned == nil {
		environment = environment.bind(parameter, receiver)
	} else {
		different, ready := engine.supportDifferent(entry, pinned, receiver, 0)
		if different {
			return true, true
		}
		if !ready {
			return false, false
		}
	}
	var pairs []socketIdentityPair
	for i := range constraint.NumMethods() {
		required := constraint.Method(i)
		method := socketIdentityMethod(receiver, required)
		if method == nil {
			return true, true
		}
		pairs = append(pairs, socketIdentityPair{left: method.Type(), right: required.Type()})
	}
	obligations, mismatch := socketIdentityObligations(pairs)
	if mismatch {
		return true, true
	}
	var shared []socketIdentityPair
	for _, obligation := range obligations {
		key := socketIdentityKey{walk: socketSupportDisjoint, pair: obligation}
		relevant := engine.reachable(environment, key)
		for _, other := range obligations {
			if other == obligation {
				continue
			}
			left, _ := other.left.(*types.TypeParam)
			right, _ := other.right.(*types.TypeParam)
			if relevant[left] || relevant[right] {
				shared = append(shared, other)
			}
		}
	}
	environment = environment.require(shared)
	ready := true
	for _, obligation := range obligations {
		if open, ok := obligation.left.(*types.TypeParam); ok {
			value, done := engine.use(entry, environment, socketIdentityKey{walk: socketCandidateContradiction, pair: socketIdentityPair{left: open, right: obligation.right}})
			if value.value {
				return true, true
			}
			ready = ready && done
		}
	}
	for _, pair := range pairs {
		value, done := engine.use(entry, environment, socketIdentityKey{walk: socketSupportDisjoint, pair: pair})
		if value.value {
			return true, true
		}
		ready = ready && done
	}
	return false, ready
}

func socketIdentityObligations(pairs []socketIdentityPair) ([]socketIdentityPair, bool) {
	queue := slices.Clone(pairs)
	seen := make(map[socketIdentityPair]bool)
	var obligations []socketIdentityPair
	for len(queue) != 0 {
		pair := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		pair.left, pair.right = types.Unalias(pair.left), types.Unalias(pair.right)
		if seen[pair] || pair.left == pair.right {
			continue
		}
		seen[pair] = true
		if _, open := pair.left.(*types.TypeParam); open {
			obligations = append(obligations, pair)
			continue
		}
		if _, open := pair.right.(*types.TypeParam); open {
			obligations = append(obligations, socketIdentityPair{left: pair.right, right: pair.left})
			continue
		}
		match := socketIdentityStructure(pair.left, pair.right, func(left, right types.Type) socketIdentityMatch {
			queue = append(queue, socketIdentityPair{left: left, right: right})
			return socketUnknown
		})
		if match == socketDistinct {
			return nil, true
		}
	}
	return obligations, false
}

func (engine *socketIdentityEngine) contradiction(entry *socketIdentityFact) (bool, bool) {
	parameter := entry.key.pair.left.(*types.TypeParam)
	restriction, ready := engine.restriction(entry, parameter.Constraint())
	if !ready {
		return false, false
	}
	var obligations []types.Type
	if entry.key.pair.right != nil {
		obligations = append(obligations, entry.key.pair.right)
	}
	if pinned := entry.environment.bindings[parameter]; pinned != nil {
		obligations = append(obligations, pinned)
	}
	for _, obligation := range entry.environment.obligations {
		if obligation.left == parameter {
			obligations = append(obligations, obligation.right)
		}
		if obligation.right == parameter {
			obligations = append(obligations, obligation.left)
		}
	}
	for i, candidate := range obligations {
		excluded, done := engine.excludes(entry, restriction, socketIdentityTerm{typ: candidate}, parameter, 0)
		if excluded {
			return true, true
		}
		ready = ready && done
		for _, previous := range obligations[:i] {
			different, done := engine.supportDifferent(entry, previous, candidate, 0)
			if different {
				return true, true
			}
			ready = ready && done
		}
	}
	return false, ready
}

func (engine *socketIdentityEngine) property(entry *socketIdentityFact) (bool, bool) {
	t := entry.key.pair.left
	walk := entry.key.walk
	if parameter, ok := t.(*types.TypeParam); ok {
		if pinned := entry.environment.bindings[parameter]; pinned != nil {
			if walk != socketSupportIncomparability {
				bound, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketAdmissibleBound, pair: socketIdentityPair{left: parameter}})
				if !ready || !bound.bound.all && len(bound.bound.terms) == 0 {
					return false, ready
				}
			}
			result, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: walk, pair: socketIdentityPair{left: pinned}})
			return result.value, ready
		}
		if walk == socketSettlement {
			identity, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketSingleton, pair: socketIdentityPair{left: parameter}})
			if !ready || identity.identity == nil {
				return false, ready
			}
			result, done := engine.use(entry, entry.environment, socketIdentityKey{walk: walk, pair: socketIdentityPair{left: identity.identity}})
			return result.value, done
		}
		bound, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketAdmissibleBound, pair: socketIdentityPair{left: parameter}})
		if walk == socketSupportIncomparability {
			if bound.bound.restriction == nil {
				return false, ready
			}
		} else if !ready {
			return false, false
		}
		incomparable := !bound.bound.all && len(bound.bound.terms) != 0
		for _, term := range bound.bound.terms {
			result, done := engine.use(entry, entry.environment, socketIdentityKey{walk: walk, pair: socketIdentityPair{left: term.typ}})
			incomparable = incomparable && done && result.value
			ready = ready && done
		}
		return incomparable, ready
	}
	if walk == socketSettlement {
		settled, ready := true, true
		for _, child := range socketIdentityChildren(t) {
			result, done := engine.use(entry, entry.environment, socketIdentityKey{walk: walk, pair: socketIdentityPair{left: child}})
			settled = settled && result.value
			ready = ready && done
		}
		return settled, ready
	}
	switch typ := t.Underlying().(type) {
	case *types.Slice, *types.Map, *types.Signature:
		return true, true
	case *types.Array:
		result, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: walk, pair: socketIdentityPair{left: typ.Elem()}})
		return result.value, ready
	case *types.Struct:
		incomparable, ready := false, true
		for i := range typ.NumFields() {
			result, done := engine.use(entry, entry.environment, socketIdentityKey{walk: walk, pair: socketIdentityPair{left: typ.Field(i).Type()}})
			incomparable = incomparable || done && result.value
			ready = ready && done
		}
		return incomparable, ready || incomparable
	case *types.Interface:
		return !types.Implements(t, types.Universe.Lookup("comparable").Type().Underlying().(*types.Interface)), true
	}
	return false, true
}

func socketCombineIdentity(left, right socketIdentityMatch) socketIdentityMatch {
	if left == socketDistinct || right == socketDistinct {
		return socketDistinct
	}
	if left == socketUnknown || right == socketUnknown {
		return socketUnknown
	}
	return socketSame
}

func (engine *socketIdentityEngine) compare(entry *socketIdentityFact) (socketIdentityMatch, bool) {
	left, right := entry.key.pair.left, entry.key.pair.right
	if left == right {
		return socketSame, true
	}
	if parameter, ok := left.(*types.TypeParam); ok {
		identity, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketSingleton, pair: socketIdentityPair{left: parameter}})
		if !ready || identity.identity == nil {
			return socketUnknown, ready
		}
		return engine.equality(entry, identity.identity, right)
	}
	if parameter, ok := right.(*types.TypeParam); ok {
		identity, ready := engine.use(entry, entry.environment, socketIdentityKey{walk: socketSingleton, pair: socketIdentityPair{left: parameter}})
		if !ready || identity.identity == nil {
			return socketUnknown, ready
		}
		return engine.equality(entry, left, identity.identity)
	}
	return engine.structural(entry)
}

func (engine *socketIdentityEngine) disjoint(entry *socketIdentityFact) (bool, bool) {
	left, right := entry.key.pair.left, entry.key.pair.right
	if left == right {
		return false, true
	}
	if entry.key.walk == socketDisjoint {
		ready := true
		parameterPair := false
		for _, typ := range []types.Type{left, right} {
			if parameter, open := typ.(*types.TypeParam); open {
				parameterPair = true
				bound, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketAdmissibleBound, pair: socketIdentityPair{left: parameter}})
				ready = ready && done
				if !done || !bound.bound.all && len(bound.bound.terms) == 0 {
					return false, ready
				}
			}
		}
		if parameterPair {
			different, done := engine.supportDifferent(entry, left, right, entry.key.mode)
			return different, ready && done
		}
		if entry.key.mode&socketIdentityUnderlyingLeft != 0 {
			left = left.Underlying()
		}
		if entry.key.mode&socketIdentityUnderlyingRight != 0 {
			right = right.Underlying()
		}
		match := socketIdentityStructure(left, right, func(left, right types.Type) socketIdentityMatch {
			value, done := engine.use(entry, entry.environment, socketIdentityKey{walk: socketDisjoint, pair: socketIdentityPair{left: left, right: right}})
			ready = ready && done
			if value.value {
				return socketDistinct
			}
			return socketUnknown
		})
		return match == socketDistinct, ready || match == socketDistinct
	}
	ready := true
	for _, reverse := range []bool{false, true} {
		if parameter, open := left.(*types.TypeParam); open {
			mode := entry.key.mode
			if reverse {
				mode = mode>>1 | (mode&socketIdentityUnderlyingLeft)<<1
			}
			if pinned := entry.environment.bindings[parameter]; pinned != nil {
				return engine.supportDifferent(entry, pinned, right, mode)
			}
			for _, obligation := range entry.environment.obligations {
				var target types.Type
				if obligation.left == parameter {
					target = obligation.right
				} else if obligation.right == parameter {
					target = obligation.left
				}
				if target != nil && target != parameter {
					different, done := engine.supportDifferent(entry, target, right, mode)
					if different {
						return true, true
					}
					ready = ready && done
				}
			}
			restriction, done := engine.restriction(entry, parameter.Constraint())
			if !done {
				return false, false
			}
			for _, factor := range restriction.exact {
				different, done := engine.supportDifferent(entry, factor, right, mode)
				if different {
					return true, true
				}
				ready = ready && done
			}
			excluded, done := engine.excludes(entry, restriction, socketIdentityTerm{typ: right}, parameter, mode)
			return excluded, ready && done || excluded
		}
		if !reverse {
			left, right = right, left
		}
	}
	left, right = entry.key.pair.left, entry.key.pair.right
	if entry.key.mode&socketIdentityUnderlyingLeft != 0 {
		left = left.Underlying()
	}
	if entry.key.mode&socketIdentityUnderlyingRight != 0 {
		right = right.Underlying()
	}
	match := socketIdentityStructure(left, right, func(left, right types.Type) socketIdentityMatch {
		different, done := engine.supportDifferent(entry, left, right, 0)
		ready = ready && done
		if different {
			return socketDistinct
		}
		return socketUnknown
	})
	return match == socketDistinct, ready || match == socketDistinct
}

func (engine *socketIdentityEngine) structural(entry *socketIdentityFact) (socketIdentityMatch, bool) {
	left, right := entry.key.pair.left, entry.key.pair.right
	ready := true
	result := socketIdentityStructure(left, right, func(left, right types.Type) socketIdentityMatch {
		match, done := engine.equality(entry, left, right)
		ready = ready && done
		return match
	})
	return result, ready || result == socketDistinct
}

func socketIdentityStructure(left, right types.Type, child func(types.Type, types.Type) socketIdentityMatch) socketIdentityMatch {
	result := socketDistinct
	switch a := left.(type) {
	case *types.Basic:
		if b, ok := right.(*types.Basic); ok && a.Kind() == b.Kind() {
			result = socketSame
		}
	case *types.Pointer:
		if b, ok := right.(*types.Pointer); ok {
			result = child(a.Elem(), b.Elem())
		}
	case *types.Slice:
		if b, ok := right.(*types.Slice); ok {
			result = child(a.Elem(), b.Elem())
		}
	case *types.Array:
		if b, ok := right.(*types.Array); ok && a.Len() == b.Len() {
			result = child(a.Elem(), b.Elem())
		}
	case *types.Map:
		if b, ok := right.(*types.Map); ok {
			result = socketCombineIdentity(child(a.Key(), b.Key()), child(a.Elem(), b.Elem()))
		}
	case *types.Chan:
		if b, ok := right.(*types.Chan); ok && a.Dir() == b.Dir() {
			result = child(a.Elem(), b.Elem())
		}
	case *types.Named:
		if b, ok := right.(*types.Named); ok && a.Origin().Obj() == b.Origin().Obj() && a.TypeArgs().Len() == b.TypeArgs().Len() {
			result = socketSame
			for i := range a.TypeArgs().Len() {
				result = socketCombineIdentity(result, child(a.TypeArgs().At(i), b.TypeArgs().At(i)))
			}
		}
	case *types.Struct:
		if b, ok := right.(*types.Struct); ok && a.NumFields() == b.NumFields() {
			result = socketSame
			for i := range a.NumFields() {
				x, y := a.Field(i), b.Field(i)
				if x.Id() != y.Id() || x.Embedded() != y.Embedded() || a.Tag(i) != b.Tag(i) {
					return socketDistinct
				}
				result = socketCombineIdentity(result, child(x.Type(), y.Type()))
			}
		}
	case *types.Tuple:
		if b, ok := right.(*types.Tuple); ok && a.Len() == b.Len() {
			result = socketSame
			for i := range a.Len() {
				result = socketCombineIdentity(result, child(a.At(i).Type(), b.At(i).Type()))
			}
		}
	case *types.Signature:
		if b, ok := right.(*types.Signature); ok && a.Variadic() == b.Variadic() {
			if a.TypeParams().Len() != 0 || b.TypeParams().Len() != 0 {
				if types.Identical(a, b) {
					return socketSame
				}
				return socketDistinct
			}
			result = socketCombineIdentity(child(a.Params(), b.Params()), child(a.Results(), b.Results()))
		}
	case *types.Interface:
		if b, ok := right.(*types.Interface); ok && a.NumMethods() == b.NumMethods() && a.IsMethodSet() && b.IsMethodSet() {
			result = socketSame
			for i := range a.NumMethods() {
				x, y := a.Method(i), b.Method(i)
				if x.Id() != y.Id() {
					return socketDistinct
				}
				result = socketCombineIdentity(result, child(x.Type(), y.Type()))
			}
		} else if types.Identical(left, right) {
			result = socketSame
		}
	}
	return result
}

func (state *socketIdentityState) synchronize() {
	environment := state.environment
	changed := make(map[*types.TypeParam]bool)
	for parameter, record := range state.parameters {
		if environment.bindings[parameter] != record.identity {
			changed[parameter] = true
		}
		if record.identity != nil {
			environment.bindings[parameter] = record.identity
		} else {
			delete(environment.bindings, parameter)
		}
	}
	if len(changed) != 0 {
		delete(environment.engine.relevance, environment)
		for key := range environment.facts {
			for parameter := range environment.engine.reachable(environment, key) {
				if changed[parameter] {
					delete(environment.facts, key)
					break
				}
			}
		}
	}
	state.completed = state.revision
}

func (engine *socketIdentityEngine) evaluate(entry *socketIdentityFact) (socketIdentityValue, bool) {
	result := socketIdentityValue{match: socketUnknown}
	var ready bool
	switch entry.key.walk {
	case socketEquality:
		result.match, ready = engine.compare(entry)
	case socketSettlement, socketIncomparability, socketSupportIncomparability:
		result.value, ready = engine.property(entry)
	case socketRawBound:
		result.bound, ready = engine.raw(entry)
	case socketAdmissibleBound:
		result.bound, ready = engine.admissible(entry)
	case socketSingleton:
		result.identity, ready = engine.singleton(entry)
	case socketIdentityCycle:
		result.value, ready = engine.identityCycle(entry)
	case socketDisjoint, socketSupportDisjoint:
		result.value, ready = engine.disjoint(entry)
	case socketMethodExclusion:
		result.value, ready = engine.methods(entry)
	case socketRestrictionExclusion:
		result.value, ready = engine.exclusion(entry)
	case socketRestrictionCoverage:
		result.value, ready = engine.coverage(entry)
	case socketCandidateContradiction:
		result.value, ready = engine.contradiction(entry)
	}
	return result, ready
}
