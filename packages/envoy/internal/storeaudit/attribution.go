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
	source    storesites.Source
	keys      []storesites.SiteKey
	verbs     []storesites.Verb
	role      storesites.Role
	nativeAPI string
	location  storesites.Location
}

// Attributor holds an immutable lookup derived once from a verified index.
type Attributor struct {
	frames map[frameKey][]indexedOrigin
	calls  map[frameKey][]storesites.Call
}

// LoadAttributor refuses missing or stale analysis inputs before preparing runtime lookups.
func LoadAttributor(path, root string, list storesites.List, selection storesites.Selection) (*Attributor, error) {
	index, err := storesites.ReadIndex(path, root, list, selection)
	if err != nil {
		return nil, err
	}
	return NewAttributor(index)
}

// NewAttributor prepares lookups from the typed analyzer's result.
func NewAttributor(index *storesites.Index) (*Attributor, error) {
	if index == nil || index.Version != storesites.IndexVersion {
		return nil, fmt.Errorf("semantic index is missing or has an unsupported version")
	}
	out := &Attributor{frames: map[frameKey][]indexedOrigin{}, calls: map[frameKey][]storesites.Call{}}
	for _, site := range index.Sites {
		if site.Origin.Path == "" || site.Origin.Line < 1 || site.Origin.Column < 1 || len(site.Keys) == 0 || len(site.Verbs) == 0 {
			return nil, fmt.Errorf("semantic index has an incomplete obligation for %s %s %s", site.Package, site.Function, site.Call)
		}
		if site.Role != "" && site.Role != storesites.RoleObjectReceiver && site.Role != storesites.RoleObjectLink {
			return nil, fmt.Errorf("semantic index has an invalid obligation role %q", site.Role)
		}
		if site.Role != "" && site.NativeAPI != "github.com/nats-io/nats.go" && site.NativeAPI != "github.com/nats-io/nats.go/jetstream" {
			return nil, fmt.Errorf("semantic index has no native API for an object obligation")
		}
		for _, matched := range site.Keys {
			if matched.Package != site.Package || matched.Function != site.Function || matched.Call != site.Call {
				return nil, fmt.Errorf("semantic index key %s does not belong to its origin", matched)
			}
		}
		for _, location := range site.Runtime {
			if location.Path == "" || location.Line < 1 || location.EndLine < location.Line {
				return nil, fmt.Errorf("semantic index has an invalid runtime location for %s", site.Origin.Path)
			}
			for _, invocation := range append(slices.Clone(location.Invoked), location.Callers...) {
				if invocation.Package == "" || invocation.Function == "" || invocation.Path == "" || invocation.Line < 1 || invocation.EndLine < invocation.Line {
					return nil, fmt.Errorf("semantic index has an invalid callback invocation for %s", site.Origin.Path)
				}
			}
			for line := location.Line; line <= location.EndLine; line++ {
				pkg, function := location.Package, location.Function
				if pkg == "" {
					pkg, function = site.Package, site.Function
				}
				key := frameKey{pkg, function, filepath.Base(location.Path), line}
				origins := out.frames[key]
				out.frames[key] = append(origins, indexedOrigin{
					source: storesites.Source{Package: site.Package, Function: site.Function, Origin: site.Origin},
					keys:   site.Keys, verbs: site.Verbs, role: site.Role, nativeAPI: site.NativeAPI, location: location,
				})
			}
		}
	}
	for _, call := range index.Calls {
		if call.At.Package == "" || call.At.Function == "" || call.At.Path == "" || call.At.Line < 1 || call.At.EndLine < call.At.Line || call.Package == "" || call.Function == "" {
			return nil, fmt.Errorf("semantic index has an invalid typed call context")
		}
		for line := call.At.Line; line <= call.At.EndLine; line++ {
			key := frameKey{call.At.Package, call.At.Function, filepath.Base(call.At.Path), line}
			out.calls[key] = append(out.calls[key], call)
		}
	}
	return out, nil
}

// closureSuffix is what the compiler adds to the name of a function literal, a method value or a
// go statement's wrapper inside a declared function.
var closureSuffix = regexp.MustCompile(`(\.func\d+|\.gowrap\d+|-fm|\.\d+)+$`)

func frameFunction(function, mainPackage string) (pkg, fn string) {
	function = strings.ReplaceAll(function, "[...]", "")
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
	return pkg, closureSuffix.ReplaceAllString(fn, "")
}

// Attribute resolves confirmed requests to independently matched source obligations.
func (a *Attributor) Attribute(mainPackage string, records []Record) (map[storesites.SiteKey]bool, []string, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("semantic index is required for attribution")
	}
	reached := map[storesites.SiteKey]bool{}
	var unlisted []string
	for _, record := range records {
		groups := map[int][]executionMatch{}
		for k, frame := range record.Frames {
			pkg, function := frameFunction(frame.Function, mainPackage)
			for _, origin := range a.frames[frameKey{pkg, function, filepath.Base(frame.File), frame.Line}] {
				if !slices.Contains(origin.verbs, record.Verb) {
					continue
				}
				var matched *storesites.SiteKey
				for _, key := range origin.keys {
					if key.Store != record.Store {
						continue
					}
					if matched != nil && *matched != key {
						return nil, nil, fmt.Errorf("semantic index has ambiguous obligations for %s", record.Store)
					}
					value := key
					matched = &value
				}
				if matched == nil {
					continue
				}
				terminal, path := invocationPath(origin.location.Invoked, record.Frames[:k], mainPackage)
				if !path {
					continue
				}
				if len(origin.location.Invoked) == 0 {
					terminal = k
				}
				if _, complete := invocationPath(origin.location.Callers, record.Frames[k+1:], mainPackage); !complete {
					continue
				}
				guards := a.resolveGuards(origin.location.Guards, record.Frames, terminal, mainPackage)
				if len(guards) == 0 {
					continue
				}
				if origin.location.Uncertain {
					return nil, nil, fmt.Errorf("semantic index has unresolved callable effects at %s:%d", frame.File, frame.Line)
				}
				if origin.role != "" {
					role, known := objectRole(origin.nativeAPI, record.Verb, record.Frames[:k])
					if !known {
						return nil, nil, fmt.Errorf("semantic index lacks object-link causal evidence at %s %s %s:%d", pkg, function, frame.File, frame.Line)
					}
					if role != origin.role {
						continue
					}
				}
				binding := origin.source
				if origin.location.Binding != nil {
					binding = *origin.location.Binding
				}
				for _, guard := range guards {
					groups[terminal] = append(groups[terminal], executionMatch{binding: binding, key: *matched, guards: guard})
				}
			}
		}
		paths := []executionPath{{guards: guardSet{}, keys: map[storesites.SiteKey]bool{}}}
		for _, terminal := range slices.Sorted(maps.Keys(groups)) {
			var next []executionPath
			for _, path := range paths {
				for _, candidate := range groups[terminal] {
					guards, compatible := joinGuardSets(path.guards, candidate.guards)
					if !compatible {
						continue
					}
					keys := maps.Clone(path.keys)
					keys[candidate.key] = true
					for _, equivalent := range groups[terminal] {
						if equivalent.binding == candidate.binding && maps.Equal(equivalent.guards, candidate.guards) {
							keys[equivalent.key] = true
						}
					}
					next = append(next, executionPath{guards: guards, keys: keys})
				}
			}
			paths = next
		}
		if len(paths) == 0 {
			return nil, nil, fmt.Errorf("semantic index has no compatible confirmed execution for %s", record.Store)
		}
		for _, path := range paths[1:] {
			if !maps.Equal(paths[0].keys, path.keys) {
				return nil, nil, fmt.Errorf("semantic index attribution is ambiguous for %s", record.Store)
			}
		}
		if len(paths[0].keys) == 0 {
			path := record.Description
			if path == "" {
				path = fmt.Sprintf("%s on %v", record.Store, record.Frames)
			}
			if !slices.Contains(unlisted, path) {
				unlisted = append(unlisted, path)
			}
			continue
		}
		maps.Copy(reached, paths[0].keys)
	}
	return reached, unlisted, nil
}

type booleanCell struct {
	value storesites.Boolean
	frame int
}

type guardSet map[booleanCell]bool

type executionMatch struct {
	binding storesites.Source
	key     storesites.SiteKey
	guards  guardSet
}

type executionPath struct {
	guards guardSet
	keys   map[storesites.SiteKey]bool
}

func joinGuardSets(first, second guardSet) (guardSet, bool) {
	out := maps.Clone(first)
	for cell, value := range second {
		if previous, exists := out[cell]; exists && previous != value {
			return nil, false
		}
		out[cell] = value
	}
	return out, true
}

func (a *Attributor) resolveGuards(guards []storesites.Guard, frames []Frame, start int, mainPackage string) []guardSet {
	states := []guardSet{{}}
	for _, guard := range guards {
		values := a.resolveBoolean(guard.Boolean, guard.Value, frames, start, mainPackage)
		var next []guardSet
		for _, state := range states {
			for _, value := range values {
				if joined, ok := joinGuardSets(state, value); ok {
					next = append(next, joined)
				}
			}
		}
		states = next
	}
	return states
}

func (a *Attributor) resolveBoolean(value storesites.Boolean, want bool, frames []Frame, start int, mainPackage string) []guardSet {
	if value.Negated {
		value.Negated, want = false, !want
	}
	if value.Known {
		if value.Value == want {
			return []guardSet{{}}
		}
		return nil
	}
	owner := start
	for i := start; i < len(frames); i++ {
		pkg, function := frameFunction(frames[i].Function, mainPackage)
		if pkg == value.Package && function == value.Function {
			owner = i
			break
		}
	}
	if value.Parameter >= 0 {
		for i := owner + 1; i < len(frames); i++ {
			frame := frames[i]
			pkg, function := frameFunction(frame.Function, mainPackage)
			var contexts []storesites.Call
			for _, context := range a.calls[frameKey{pkg, function, filepath.Base(frame.File), frame.Line}] {
				if context.Package == value.Package && context.Function == value.Function {
					contexts = append(contexts, context)
				}
			}
			if len(contexts) == 0 {
				continue
			}
			var out []guardSet
			for _, context := range contexts {
				for _, argument := range context.Arguments {
					if argument.Parameter != value.Parameter {
						continue
					}
					for _, actual := range a.resolveBoolean(argument.Boolean, want, frames, i, mainPackage) {
						for _, guard := range a.resolveGuards(context.Guards, frames, i, mainPackage) {
							if joined, ok := joinGuardSets(actual, guard); ok {
								out = append(out, joined)
							}
						}
					}
				}
			}
			return out
		}
	}
	return []guardSet{{booleanCell{value: value, frame: owner}: want}}
}

func invocationPath(invocations []storesites.Invocation, frames []Frame, mainPackage string) (int, bool) {
	at, first := 0, -1
	for _, invocation := range invocations {
		found := false
		for at < len(frames) {
			index := at
			frame := frames[at]
			at++
			pkg, function := frameFunction(frame.Function, mainPackage)
			if pkg == invocation.Package && function == invocation.Function && filepath.Base(frame.File) == filepath.Base(invocation.Path) && frame.Line >= invocation.Line && frame.Line <= invocation.EndLine {
				if first < 0 {
					first = index
				}
				found = true
				break
			}
		}
		if !found {
			return 0, false
		}
	}
	return first, true
}

func objectRole(nativeAPI string, verb storesites.Verb, frames []Frame) (storesites.Role, bool) {
	if verb != storesites.VerbInfo && verb != storesites.VerbMsgGet {
		return "", false
	}
	recursive := "Get"
	if nativeAPI == "github.com/nats-io/nats.go/jetstream" {
		recursive = "get"
	}
	depth := 0
	for _, frame := range frames {
		pkg, function := frameFunction(frame.Function, "")
		if pkg == nativeAPI && function == "(*obs)."+recursive {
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
