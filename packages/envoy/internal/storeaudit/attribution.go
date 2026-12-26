// Package storeaudit attributes recorded requests using a verified, derived semantic index.
package storeaudit

import (
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/storesites"
)

// Frame is a recorded runtime frame, outward from the request's callee.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// Record is the attribution input of one confirmed request.
type Record struct {
	Store       string
	Verb        storesites.Verb
	Frames      []Frame
	Description string
}

type frameKey struct {
	pkg, function, file string
	line                int
}

type indexedOrigin struct {
	binding     storesites.Source
	keys        map[string]storesites.SiteKey
	verbs       []storesites.Verb
	role        storesites.Role
	nativeCalls []string
	location    storesites.Location
}

type callable struct {
	pkg, function string
}

type nativeOperation struct {
	callable
	method storesites.Method
}

// Attributor holds an immutable lookup derived once from a verified index.
type Attributor struct {
	frames     map[frameKey][]*indexedOrigin
	calls      map[frameKey][]storesites.Call
	native     map[callable]string
	wrappers   map[callable]string
	targets    map[callable]string
	operations map[string]nativeOperation
}

// LoadAttributor refuses missing or stale analysis inputs before preparing runtime lookups.
func LoadAttributor(path, root string, list storesites.List, selection storesites.Selection) (*Attributor, error) {
	index, err := storesites.ReadIndex(path, root, list, selection)
	if err != nil {
		return nil, err
	}
	return NewAttributor(index)
}

const (
	legacyAPI   = "github.com/nats-io/nats.go"
	modernAPI   = "github.com/nats-io/nats.go/jetstream"
	recorderAPI = "github.com/sjawhar/envoy/internal/siterecord"
)

// NewAttributor prepares lookups from the typed analyzer's result.
func NewAttributor(index *storesites.Index) (*Attributor, error) {
	if index == nil || index.Version != storesites.IndexVersion {
		return nil, fmt.Errorf("semantic index is missing or has an unsupported version")
	}
	out := &Attributor{
		frames: map[frameKey][]*indexedOrigin{}, calls: map[frameKey][]storesites.Call{},
		native: map[callable]string{}, wrappers: map[callable]string{}, targets: map[callable]string{}, operations: map[string]nativeOperation{},
	}
	for _, method := range storesites.Methods {
		receiver, wrapper := nativeReceiver(method)
		if receiver == "" {
			continue
		}
		call := method.Call()
		target := callable{method.Package, method.Type + "." + method.Name}
		out.operations[call] = nativeOperation{target, method}
		out.targets[target] = call
		out.native[callable{method.Package, "(*" + receiver + ")." + method.Name}] = call
		if wrapper != "" {
			out.wrappers[callable{recorderAPI, wrapper + "." + method.Name}] = call
			out.wrappers[callable{recorderAPI, "(*" + wrapper + ")." + method.Name}] = call
		}
	}
	for _, site := range index.Sites {
		if site.Package == "" || site.Function == "" || site.Call == "" || !validOrigin(site.Origin) || len(site.Keys) == 0 || len(site.Verbs) == 0 {
			return nil, fmt.Errorf("semantic index has an incomplete obligation for %s %s %s", site.Package, site.Function, site.Call)
		}
		if site.Role != "" && site.Role != storesites.RoleObjectReceiver && site.Role != storesites.RoleObjectLink {
			return nil, fmt.Errorf("semantic index has an invalid obligation role %q", site.Role)
		}
		if _, native := out.operations[site.Call]; len(site.NativeCalls) == 0 && (site.NativeAPI != "" || site.Role != "" || native) {
			return nil, fmt.Errorf("semantic index lacks native operations for %s %s", site.Package, site.Function)
		}
		for _, call := range site.NativeCalls {
			operation, ok := out.operations[call]
			if !ok || operation.method.Package != site.NativeAPI {
				return nil, fmt.Errorf("semantic index has an invalid native operation for %s %s", site.Package, site.Function)
			}
		}
		keys := make(map[string]storesites.SiteKey, len(site.Keys))
		for _, matched := range site.Keys {
			if matched.Package != site.Package || matched.Function != site.Function || matched.Call != site.Call {
				return nil, fmt.Errorf("semantic index key %s does not belong to its origin", matched)
			}
			if previous, exists := keys[matched.Store]; exists && previous != matched {
				return nil, fmt.Errorf("semantic index has ambiguous obligations for %s", matched.Store)
			}
			keys[matched.Store] = matched
		}
		for _, location := range site.Runtime {
			if location.Package == "" || location.Function == "" || location.Path == "" || location.Line < 1 || location.EndLine < location.Line {
				return nil, fmt.Errorf("semantic index has an invalid runtime location for %s", site.Origin.Path)
			}
			if !location.Uncertain && (location.Binding == nil || !validSource(*location.Binding) || location.Target == nil || location.Target.Package == "" || location.Target.Function == "" || len(location.Edges) == 0) {
				return nil, fmt.Errorf("semantic index has an incomplete execution witness for %s", site.Origin.Path)
			}
			if location.Target != nil {
				target := callable{location.Target.Package, canonicalFunction(location.Target.Function)}
				_, known := out.targets[target]
				if (target.pkg == legacyAPI || target.pkg == modernAPI) && !known && !rawTransport(target) {
					return nil, fmt.Errorf("semantic index execution has an unknown native target %s.%s for %s", location.Target.Package, location.Target.Function, site.Origin.Path)
				}
			}
			for i, edge := range location.Edges {
				if !out.validCall(edge) || edge.Root != location.Root {
					return nil, fmt.Errorf("semantic index has an invalid execution edge for %s", site.Origin.Path)
				}
				if i == 0 {
					if !sameCallable(edge.At.Package, edge.At.Function, location.Package, location.Function) || edge.At.Path != location.Path || edge.At.Line != location.Line || edge.At.EndLine != location.EndLine {
						return nil, fmt.Errorf("semantic index execution does not begin at its runtime location for %s", site.Origin.Path)
					}
					if location.Target != nil && (!sameCallable(edge.Package, edge.Function, location.Target.Package, location.Target.Function) || edge.TargetOrigin != location.Target.Origin) {
						return nil, fmt.Errorf("semantic index execution has an inconsistent target for %s", site.Origin.Path)
					}
				} else if inner := location.Edges[i-1]; !callTargetMatches(edge, inner.At.Package, inner.At.Function, inner.At.Path, inner.At.Line) {
					return nil, fmt.Errorf("semantic index has disconnected execution edges for %s", site.Origin.Path)
				}
				out.addCall(edge)
			}
			if len(site.NativeCalls) > 0 && location.Target != nil {
				target := callable{location.Target.Package, canonicalFunction(location.Target.Function)}
				if known, isNative := out.targets[target]; isNative {
					if !slices.Contains(site.NativeCalls, known) {
						continue
					}
				} else if location.Target.Package == recorderAPI && location.Target.Function == "Raw" {
					continue
				}
			}
			binding := storesites.Source{Package: site.Package, Function: site.Function, Origin: site.Origin}
			if location.Binding != nil {
				binding = *location.Binding
			}
			binding.Function = canonicalFunction(binding.Function)
			origin := &indexedOrigin{binding: binding, keys: keys, verbs: site.Verbs, role: site.Role, nativeCalls: site.NativeCalls, location: location}
			for line := location.Line; line <= location.EndLine; line++ {
				key := frameKey{location.Package, canonicalFunction(location.Function), filepath.Base(location.Path), line}
				out.frames[key] = append(out.frames[key], origin)
			}
		}
	}
	for _, call := range index.Calls {
		if !out.validCall(call) {
			return nil, fmt.Errorf("semantic index has an invalid typed call context")
		}
		out.addCall(call)
	}
	return out, nil
}

func nativeReceiver(method storesites.Method) (receiver, wrapper string) {
	switch method.Type {
	case "JetStreamManager", "JetStream", "KeyValueManager", "ObjectStoreManager", "StreamManager":
		if method.Package == legacyAPI {
			return "js", "recordedContext"
		}
		return "jetStream", "recordedJetStream"
	case "KeyValue":
		if method.Package == legacyAPI {
			return "kvs", "recordedKeyValue"
		}
		return "kvs", "recordedBucket"
	case "ObjectStore":
		return "obs", ""
	case "Stream":
		return "stream", "recordedStream"
	}
	return "", ""
}

func rawTransport(target callable) bool {
	if target.pkg != legacyAPI {
		return false
	}
	switch target.function {
	case "(*Conn).Request", "(*Conn).RequestWithContext", "(*Conn).RequestMsg", "(*Conn).RequestMsgWithContext",
		"(*Conn).Publish", "(*Conn).PublishRequest", "(*Conn).PublishMsg":
		return true
	}
	return false
}

func validOrigin(origin storesites.Origin) bool {
	return origin.Path != "" && origin.Line > 0 && origin.Column > 0
}

func validSource(source storesites.Source) bool {
	return source.Package != "" && source.Function != "" && validOrigin(source.Origin)
}

func (a *Attributor) validCall(call storesites.Call) bool {
	at := call.At
	return at.Package != "" && at.Function != "" && at.Path != "" && at.Line > 0 && at.Column >= 0 && at.EndLine >= at.Line && call.Package != "" && call.Function != "" &&
		!slices.ContainsFunc(call.Implementations, func(source storesites.Source) bool {
			if source.Origin == (storesites.Origin{}) {
				_, native := a.targets[callable{source.Package, canonicalFunction(source.Function)}]
				return !native
			}
			return !validSource(source)
		})
}

func (a *Attributor) addCall(call storesites.Call) {
	for line := call.At.Line; line <= call.At.EndLine; line++ {
		key := frameKey{call.At.Package, canonicalFunction(call.At.Function), filepath.Base(call.At.Path), line}
		if !slices.ContainsFunc(a.calls[key], func(known storesites.Call) bool { return sameCall(known, call) }) {
			a.calls[key] = append(a.calls[key], call)
		}
	}
}

var literalSuffix = regexp.MustCompile(`\.func([0-9]+)\b`)
var compilerWrapper = regexp.MustCompile(`\.(gowrap|deferwrap)[0-9]+$`)

func canonicalFunction(function string) string {
	if strings.Contains(function, "[") {
		var out strings.Builder
		depth := 0
		for _, ch := range function {
			switch ch {
			case '[':
				depth++
			case ']':
				if depth > 0 {
					depth--
				}
			default:
				if depth == 0 {
					out.WriteRune(ch)
				}
			}
		}
		function = out.String()
	}
	return literalSuffix.ReplaceAllString(function, ".$1")
}

func frameFunction(function, mainPackage string) (pkg, fn string) {
	slash := strings.LastIndexByte(function, '/')
	dot := strings.IndexByte(function[slash+1:], '.')
	if dot < 0 {
		return "", ""
	}
	pkg, fn = function[:slash+1+dot], function[slash+1+dot+1:]
	pkg, err := url.PathUnescape(pkg)
	if err != nil {
		return "", ""
	}
	if pkg == "main" {
		pkg = mainPackage
	}
	return pkg, canonicalFunction(fn)
}

func sameCallable(firstPackage, firstFunction, secondPackage, secondFunction string) bool {
	return firstPackage == secondPackage && canonicalFunction(firstFunction) == canonicalFunction(secondFunction)
}

func sameCall(first, second storesites.Call) bool {
	return first.Root == second.Root && first.Context == second.Context && first.TargetContext == second.TargetContext &&
		first.At == second.At && first.Package == second.Package && first.Function == second.Function &&
		first.TargetOrigin == second.TargetOrigin && slices.Equal(first.Arguments, second.Arguments) && slices.Equal(first.Guards, second.Guards) &&
		slices.Equal(first.Implementations, second.Implementations)
}

type runtimeFrame struct {
	Frame
	callable
}

type requestPath struct {
	prefix []runtimeFrame
	frames []runtimeFrame
	native string
	raw    bool
}

func (a *Attributor) requestPath(mainPackage string, frames []Frame) requestPath {
	var path requestPath
	application := false
	for _, frame := range frames {
		pkg, function := frameFunction(frame.Function, mainPackage)
		current := runtimeFrame{frame, callable{pkg, function}}
		if pkg == legacyAPI || pkg == modernAPI {
			if application {
				break
			}
			path.prefix = append(path.prefix, current)
			if call := a.native[callable{pkg, nativeEntry(function)}]; call != "" {
				path.native = call
			}
			continue
		}
		if pkg == recorderAPI {
			if application && (strings.HasPrefix(function, "withLegacyTrace.") || strings.HasPrefix(function, "typedTrace.")) {
				break
			}
			if !application {
				path.prefix = append(path.prefix, current)
				path.raw = path.raw || function == "Raw"
				if call := a.wrappers[current.callable]; call != "" && path.native != "" && a.operations[call].method.Package == a.operations[path.native].method.Package {
					path.native = call
				}
			}
			continue
		}
		if strings.HasSuffix(function, "-fm") || compilerWrapper.MatchString(function) {
			continue
		}
		application = true
		path.frames = append(path.frames, current)
	}
	return path
}

func nativeEntry(function string) string {
	if dot := strings.Index(function, ")."); dot >= 0 {
		method := dot + 2
		if end := strings.IndexByte(function[method:], '.'); end >= 0 {
			return function[:method+end]
		}
	}
	return function
}

func sourcePathMatches(source, recorded string) bool {
	source, recorded = filepath.ToSlash(source), filepath.ToSlash(recorded)
	return source == recorded || strings.HasSuffix(recorded, "/"+source) || !strings.Contains(recorded, "/") && filepath.Base(source) == recorded
}

func invocationMatches(invocation storesites.Invocation, frame runtimeFrame) bool {
	return sameCallable(invocation.Package, invocation.Function, frame.pkg, frame.function) &&
		sourcePathMatches(invocation.Path, frame.File) && frame.Line >= invocation.Line && frame.Line <= invocation.EndLine
}

func implementationMatches(implementations []storesites.Source, pkg, function, path string, line int) bool {
	return slices.ContainsFunc(implementations, func(source storesites.Source) bool {
		return sameCallable(source.Package, source.Function, pkg, function) &&
			sourcePathMatches(source.Origin.Path, path) && source.Origin.Line <= line
	})
}

func callTargetMatches(call storesites.Call, pkg, function, path string, line int) bool {
	return sameCallable(call.Package, call.Function, pkg, function) &&
		(call.TargetOrigin.Path == "" || sourcePathMatches(call.TargetOrigin.Path, path) && call.TargetOrigin.Line <= line) ||
		implementationMatches(call.Implementations, pkg, function, path, line)
}

func prefixMatches(edges []storesites.Call, frames []runtimeFrame) bool {
	if len(edges) > len(frames) {
		return false
	}
	for i, edge := range edges {
		if !invocationMatches(edge.At, frames[i]) {
			return false
		}
		if i > 0 && (!callTargetMatches(edge, frames[i-1].pkg, frames[i-1].function, frames[i-1].File, frames[i-1].Line) ||
			edge.TargetContext != "" && edges[i-1].Context != "" && edge.TargetContext != edges[i-1].Context) {
			return false
		}
	}
	return true
}

func (a *Attributor) nativeMatch(origin *indexedOrigin, path requestPath, verb storesites.Verb, frame int) (matches, complete bool) {
	target := origin.location.Target
	if target != nil && target.Package == recorderAPI && target.Function == "Raw" {
		if path.raw {
			return true, true
		}
		if path.native != "" {
			return false, true
		}
		return true, false
	}
	if target != nil && rawTransport(callable{target.Package, canonicalFunction(target.Function)}) {
		if path.native != "" {
			return false, true
		}
		return true, false
	}
	call := ""
	if target != nil {
		call = a.targets[callable{target.Package, canonicalFunction(target.Function)}]
	}
	if path.native == "" {
		if path.raw && (call != "" || len(origin.nativeCalls) > 0) {
			return false, true
		}
		return true, frame > 0 && target != nil && path.raw
	}
	if call != "" && call != path.native ||
		len(origin.nativeCalls) > 0 && !slices.Contains(origin.nativeCalls, path.native) ||
		!slices.Contains(a.operations[path.native].method.Verbs, verb) {
		return false, true
	}
	if frame == 0 && call == "" {
		if len(origin.location.Edges) == 0 || !slices.ContainsFunc(origin.location.Edges[0].Implementations, func(source storesites.Source) bool {
			return a.targets[callable{source.Package, canonicalFunction(source.Function)}] == path.native
		}) {
			return true, false
		}
	}
	if origin.role == "" {
		return true, true
	}
	role, known := objectRole(a.operations[path.native].method.Package, verb, path.prefix)
	return !known || role == origin.role, known
}

type executionMatch struct {
	origin     *indexedOrigin
	key        storesites.SiteKey
	frame      int
	incomplete bool
}

type booleanCell struct {
	value storesites.Boolean
	frame int
}

type guardSet map[booleanCell]bool

type executionPath struct {
	guards guardSet
	keys   map[storesites.SiteKey]bool
}

// Attribute resolves confirmed requests to independently matched source obligations.
func (a *Attributor) Attribute(mainPackage string, records []Record) (map[storesites.SiteKey]bool, []string, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("semantic index is required for attribution")
	}
	reached := map[storesites.SiteKey]bool{}
	var unlisted []string
	for _, record := range records {
		path := a.requestPath(mainPackage, record.Frames)
		var matches []executionMatch
		foreign := false
		composed := false
		for i, frame := range path.frames {
			for _, origin := range a.frames[frameKey{frame.pkg, frame.function, filepath.Base(frame.File), frame.Line}] {
				key, listed := origin.keys[record.Store]
				if origin.location.Root != "" && origin.location.Root != mainPackage || !listed || !slices.Contains(origin.verbs, record.Verb) || !sourcePathMatches(origin.location.Path, frame.File) || !prefixMatches(origin.location.Edges, path.frames[i:]) {
					continue
				}
				if i > 0 {
					if len(origin.location.Edges) == 0 || len(origin.location.Edges[0].Implementations) == 0 {
						continue
					}
					callee := path.frames[i-1]
					if !implementationMatches(origin.location.Edges[0].Implementations, callee.pkg, callee.function, callee.File, callee.Line) {
						continue
					}
				}
				selected, complete := a.nativeMatch(origin, path, record.Verb, i)
				if !selected {
					foreign = true
					continue
				}
				matches = append(matches, executionMatch{origin: origin, key: key, frame: i, incomplete: !complete || origin.location.Uncertain})
				composed = composed || i > 0
			}
		}
		var agreed map[storesites.SiteKey]bool
		evaluate := func(seed *executionMatch, prefix []storesites.Call) error {
			var failure error
			a.executions(path, prefix, func(edges []storesites.Call) {
				if failure != nil {
					return
				}
				var seedGuards []storesites.Guard
				if seed != nil {
					seedGuards = seed.origin.location.Guards
				}
				condition, possible := executionGuards(edges, path.frames, seedGuards)
				if !possible {
					return
				}
				states := []executionPath{{condition, map[storesites.SiteKey]bool{}}}
				for _, match := range matches {
					if seed == nil || match.frame != 0 || match.origin.location.Root != edges[0].Root || match.origin.binding != seed.origin.binding || !sameTarget(match.origin.location.Target, seed.origin.location.Target) || !edgePrefix(match.origin.location.Edges, edges) {
						continue
					}
					guards := guardSet{}
					if !addGuards(guards, match.origin.location.Guards, edges, path.frames, 0) {
						continue
					}
					var err error
					states, err = applyMatch(states, guards, match)
					if err != nil {
						failure = err
						return
					}
				}
				var err error
				states, err = composeMatches(states, matches, edges, path.frames)
				if err != nil {
					failure = err
					return
				}
				for _, state := range states {
					if len(state.keys) == 0 {
						failure = fmt.Errorf("semantic index has an unresolved confirmed execution for %s", record.Store)
						return
					}
					if agreed != nil && !maps.Equal(agreed, state.keys) {
						failure = fmt.Errorf("semantic index attribution is ambiguous for %s", record.Store)
						return
					}
					agreed = state.keys
				}
			})
			return failure
		}
		rooted := false
		for i := range matches {
			seed := &matches[i]
			if seed.frame != 0 {
				continue
			}
			rooted = true
			prefix := seed.origin.location.Edges
			if len(prefix) == 0 {
				prefix = []storesites.Call{{Root: seed.origin.location.Root, At: storesites.Invocation{
					Package: seed.origin.location.Package, Function: seed.origin.location.Function,
					Path: seed.origin.location.Path, Line: seed.origin.location.Line, EndLine: seed.origin.location.EndLine,
				}}}
			}
			if err := evaluate(seed, prefix); err != nil {
				return nil, nil, err
			}
		}
		if !rooted && composed {
			frame := path.frames[0]
			for _, call := range a.calls[frameKey{frame.pkg, frame.function, filepath.Base(frame.File), frame.Line}] {
				if call.Root != "" && call.Root != mainPackage || !invocationMatches(call.At, frame) {
					continue
				}
				native := a.targets[callable{call.Package, canonicalFunction(call.Function)}]
				raw := call.Package == recorderAPI && call.Function == "Raw"
				if !(native != "" && native == path.native || raw && path.raw) {
					continue
				}
				if err := evaluate(nil, []storesites.Call{call}); err != nil {
					return nil, nil, err
				}
			}
		}
		if agreed == nil {
			if len(matches) > 0 || foreign {
				return nil, nil, fmt.Errorf("semantic index has no compatible confirmed execution for %s", record.Store)
			}
			if len(path.frames) > 0 && path.native == "" && !path.raw {
				frame := path.frames[0]
				if slices.ContainsFunc(a.calls[frameKey{frame.pkg, frame.function, filepath.Base(frame.File), frame.Line}], func(call storesites.Call) bool {
					return call.Root == "" || call.Root == mainPackage
				}) {
					return nil, nil, fmt.Errorf("semantic index lacks request causal evidence for %s at %s:%d", record.Store, frame.File, frame.Line)
				}
			}
			description := record.Description
			if description == "" {
				description = fmt.Sprintf("%s on %v", record.Store, record.Frames)
			}
			if !slices.Contains(unlisted, description) {
				unlisted = append(unlisted, description)
			}
			continue
		}
		maps.Copy(reached, agreed)
	}
	return reached, unlisted, nil
}

func sameTarget(first, second *storesites.Source) bool {
	if first == nil || second == nil {
		return first == second
	}
	return first.Origin == second.Origin && sameCallable(first.Package, first.Function, second.Package, second.Function)
}

func edgePrefix(prefix, edges []storesites.Call) bool {
	if len(prefix) > len(edges) {
		return false
	}
	for i := range prefix {
		if !sameCall(prefix[i], edges[i]) {
			return false
		}
	}
	return true
}

func (a *Attributor) executions(path requestPath, prefix []storesites.Call, visit func([]storesites.Call)) {
	edges := slices.Clone(prefix)
	var extend func()
	extend = func() {
		i := len(edges)
		if i == 0 || i == len(path.frames) {
			visit(edges)
			return
		}
		frame, callee := path.frames[i], path.frames[i-1]
		continued, applicable := false, false
		for _, call := range a.calls[frameKey{frame.pkg, frame.function, filepath.Base(frame.File), frame.Line}] {
			if call.Root != edges[0].Root || !invocationMatches(call.At, frame) || !callTargetMatches(call, callee.pkg, callee.function, callee.File, callee.Line) {
				continue
			}
			applicable = true
			if call.TargetContext != "" && edges[i-1].Context != "" && call.TargetContext != edges[i-1].Context {
				continue
			}
			continued = true
			edges = append(edges, call)
			extend()
			edges = edges[:i]
		}
		if !continued && !applicable {
			visit(edges)
		}
	}
	extend()
}

func joinGuardSets(first, second guardSet) (guardSet, bool) {
	for cell, value := range second {
		if previous, exists := first[cell]; exists && previous != value {
			return nil, false
		}
	}
	out := maps.Clone(first)
	if out == nil {
		out = guardSet{}
	}
	maps.Copy(out, second)
	return out, true
}

func executionGuards(edges []storesites.Call, frames []runtimeFrame, guards []storesites.Guard) (guardSet, bool) {
	out := guardSet{}
	if !addGuards(out, guards, edges, frames, 0) {
		return nil, false
	}
	for i, edge := range edges {
		if !addGuards(out, edge.Guards, edges, frames, i) {
			return nil, false
		}
	}
	return out, true
}

func addGuards(dst guardSet, guards []storesites.Guard, edges []storesites.Call, frames []runtimeFrame, start int) bool {
	for _, guard := range guards {
		cell, want, constrained, ok := resolveBoolean(guard.Boolean, guard.Value, edges, frames, start)
		if !ok {
			return false
		}
		if !constrained {
			continue
		}
		if previous, exists := dst[cell]; exists && previous != want {
			return false
		}
		dst[cell] = want
	}
	return true
}

func resolveBoolean(value storesites.Boolean, want bool, edges []storesites.Call, frames []runtimeFrame, start int) (booleanCell, bool, bool, bool) {
	if value.Negated {
		value.Negated, want = false, !want
	}
	if value.Known {
		return booleanCell{}, false, false, value.Value == want
	}
	value.Function = canonicalFunction(value.Function)
	owner := -1
	for i := start; i < len(edges); i++ {
		if sameCallable(value.Package, value.Function, frames[i].pkg, frames[i].function) {
			owner = i
			break
		}
	}
	if value.Parameter >= 0 && owner >= 0 && owner+1 < len(edges) {
		for _, argument := range edges[owner+1].Arguments {
			if argument.Parameter == value.Parameter {
				return resolveBoolean(argument.Boolean, want, edges, frames, owner+1)
			}
		}
	}
	return booleanCell{value, owner}, want, true, true
}

func composeMatches(states []executionPath, matches []executionMatch, edges []storesites.Call, frames []runtimeFrame) ([]executionPath, error) {
	for frame := 1; frame < len(edges); frame++ {
		var candidates []executionMatch
		for _, match := range matches {
			if match.frame == frame && match.origin.location.Root == edges[0].Root && edgePrefix(match.origin.location.Edges, edges[frame:]) {
				candidates = append(candidates, match)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		var next []executionPath
		remaining := states
		for _, seed := range candidates {
			condition := guardSet{}
			if !addGuards(condition, seed.origin.location.Guards, edges, frames, frame) {
				continue
			}
			for _, state := range states {
				joined, possible := joinGuardSets(state.guards, condition)
				if !possible {
					continue
				}
				branch := []executionPath{{joined, state.keys}}
				for _, match := range candidates {
					if match.origin.binding != seed.origin.binding || !sameTarget(match.origin.location.Target, seed.origin.location.Target) {
						continue
					}
					guards := guardSet{}
					if !addGuards(guards, match.origin.location.Guards, edges, frames, frame) {
						continue
					}
					var err error
					branch, err = applyMatch(branch, guards, match)
					if err != nil {
						return nil, err
					}
				}
				next = append(next, branch...)
			}
			var unmatched []executionPath
			for _, state := range remaining {
				unmatched = append(unmatched, withoutGuards(state, condition)...)
			}
			remaining = unmatched
		}
		states = append(next, remaining...)
	}
	return states, nil
}

func withoutGuards(state executionPath, condition guardSet) []executionPath {
	for cell, value := range condition {
		if previous, exists := state.guards[cell]; exists && previous != value {
			return []executionPath{state}
		}
	}
	var out []executionPath
	remaining := state.guards
	for cell, value := range condition {
		if _, known := remaining[cell]; known {
			continue
		}
		opposite := maps.Clone(remaining)
		opposite[cell] = !value
		out = append(out, executionPath{opposite, state.keys})
		remaining = maps.Clone(remaining)
		remaining[cell] = value
	}
	return out
}

func applyMatch(states []executionPath, condition guardSet, match executionMatch) ([]executionPath, error) {
	var next []executionPath
	for _, state := range states {
		joined, compatible := joinGuardSets(state.guards, condition)
		if !compatible {
			next = append(next, state)
			continue
		}
		if match.incomplete {
			return nil, fmt.Errorf("semantic index lacks complete request execution evidence at %s:%d", match.origin.location.Path, match.origin.location.Line)
		}
		keys := state.keys
		if !keys[match.key] {
			keys = maps.Clone(keys)
			keys[match.key] = true
		}
		next = append(next, executionPath{joined, keys})
		next = append(next, withoutGuards(state, condition)...)
	}
	return next, nil
}

func objectRole(nativeAPI string, verb storesites.Verb, frames []runtimeFrame) (storesites.Role, bool) {
	if verb != storesites.VerbInfo && verb != storesites.VerbMsgGet {
		return "", false
	}
	recursive := "(*obs).Get"
	if nativeAPI == modernAPI {
		recursive = "(*obs).get"
	}
	depth := 0
	for _, frame := range frames {
		if frame.pkg == nativeAPI && frame.function == recursive {
			depth++
		}
	}
	if depth == 0 {
		return "", false
	}
	if verb == storesites.VerbInfo || depth > 1 {
		return storesites.RoleObjectLink, true
	}
	return storesites.RoleObjectReceiver, true
}
