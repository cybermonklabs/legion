// Package storeaudit attributes recorded requests using a verified, derived semantic index.
package storeaudit

import (
	"fmt"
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
	site    int
	call    string
	keys    []storesites.SiteKey
	verbs   []storesites.Verb
	role    storesites.Role
	invoked []storesites.Invocation
}

// Attributor holds an immutable lookup derived once from a verified index.
type Attributor struct {
	frames map[frameKey][]indexedOrigin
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
	out := &Attributor{frames: map[frameKey][]indexedOrigin{}}
	for identity, site := range index.Sites {
		if site.Origin.Path == "" || site.Origin.Line < 1 || site.Origin.Column < 1 || len(site.Keys) == 0 || len(site.Verbs) == 0 {
			return nil, fmt.Errorf("semantic index has an incomplete obligation for %s %s %s", site.Package, site.Function, site.Call)
		}
		if site.Role != "" && site.Role != storesites.RoleObjectReceiver && site.Role != storesites.RoleObjectLink {
			return nil, fmt.Errorf("semantic index has an invalid obligation role %q", site.Role)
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
			for _, invocation := range location.Invoked {
				if invocation.Package == "" || invocation.Function == "" || invocation.Path == "" || invocation.Line < 1 || invocation.EndLine < invocation.Line {
					return nil, fmt.Errorf("semantic index has an invalid callback invocation for %s", site.Origin.Path)
				}
			}
			for line := location.Line; line <= location.EndLine; line++ {
				key := frameKey{site.Package, site.Function, filepath.Base(location.Path), line}
				origins := out.frames[key]
				out.frames[key] = append(origins, indexedOrigin{
					site: identity, call: site.Call, keys: site.Keys, verbs: site.Verbs, role: site.Role, invoked: location.Invoked,
				})
			}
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

func calleeName(call string) string {
	call = strings.TrimSuffix(call, ")")
	return call[strings.LastIndexByte(call, '.')+1:]
}

// Attribute resolves confirmed requests to independently matched source obligations.
func (a *Attributor) Attribute(mainPackage string, records []Record) (map[storesites.SiteKey]bool, []string, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("semantic index is required for attribution")
	}
	reached := map[storesites.SiteKey]bool{}
	var unlisted []string
	for _, record := range records {
		listed := false
		for k, frame := range record.Frames {
			pkg, function := frameFunction(frame.Function, mainPackage)
			var origins []indexedOrigin
			for _, origin := range a.frames[frameKey{pkg, function, filepath.Base(frame.File), frame.Line}] {
				if !slices.Contains(origin.verbs, record.Verb) || !invokedWithin(origin.invoked, record.Frames[:k], mainPackage) {
					continue
				}
				if !slices.ContainsFunc(origin.keys, func(key storesites.SiteKey) bool { return key.Store == record.Store }) {
					continue
				}
				if origin.role != "" {
					role, known := objectRole(origin.call, record.Verb, record.Frames[:k])
					if !known {
						return nil, nil, fmt.Errorf("semantic index lacks object-link causal evidence at %s %s %s:%d", pkg, function, frame.File, frame.Line)
					}
					if origin.role != role {
						continue
					}
				}
				if !slices.ContainsFunc(origins, func(known indexedOrigin) bool { return known.site == origin.site }) {
					origins = append(origins, origin)
				}
			}
			if len(origins) > 1 && k > 0 {
				_, inner := frameFunction(record.Frames[k-1].Function, mainPackage)
				narrowed := slices.DeleteFunc(slices.Clone(origins), func(origin indexedOrigin) bool {
					return len(origin.invoked) == 0 && calleeName(origin.call) != calleeName(inner)
				})
				if len(narrowed) > 0 {
					origins = narrowed
				}
			}
			if len(origins) > 1 {
				return nil, nil, fmt.Errorf("semantic index attribution is ambiguous at %s %s %s:%d", pkg, function, frame.File, frame.Line)
			}
			if len(origins) == 0 {
				continue
			}
			var matched *storesites.SiteKey
			for _, key := range origins[0].keys {
				if key.Store == record.Store {
					if matched != nil && *matched != key {
						return nil, nil, fmt.Errorf("semantic index has ambiguous obligations for %s at %s:%d", record.Store, frame.File, frame.Line)
					}
					key := key
					matched = &key
				}
			}
			if matched != nil {
				reached[*matched] = true
				listed = true
			}
		}
		if !listed {
			path := record.Description
			if path == "" {
				path = fmt.Sprintf("%s on %v", record.Store, record.Frames)
			}
			if !slices.Contains(unlisted, path) {
				unlisted = append(unlisted, path)
			}
		}
	}
	return reached, unlisted, nil
}

func invokedWithin(invocations []storesites.Invocation, frames []Frame, mainPackage string) bool {
	at := 0
	for _, invocation := range invocations {
		found := false
		for at < len(frames) {
			frame := frames[at]
			at++
			pkg, function := frameFunction(frame.Function, mainPackage)
			if pkg == invocation.Package && function == invocation.Function && filepath.Base(frame.File) == filepath.Base(invocation.Path) && frame.Line >= invocation.Line && frame.Line <= invocation.EndLine {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func objectRole(call string, verb storesites.Verb, frames []Frame) (storesites.Role, bool) {
	if verb == storesites.VerbInfo {
		return storesites.RoleObjectLink, true
	}
	if verb != storesites.VerbMsgGet {
		return "", false
	}
	pkg, recursive := "github.com/nats-io/nats.go", "Get"
	if strings.Contains(call, "github.com/nats-io/nats.go/jetstream.") {
		pkg, recursive = pkg+"/jetstream", "get"
	}
	depth := 0
	for _, frame := range frames {
		actualPackage, function := frameFunction(frame.Function, "")
		if actualPackage == pkg && function == "(*obs)."+recursive {
			depth++
		}
	}
	if depth == 1 {
		return storesites.RoleObjectReceiver, true
	}
	if depth > 1 {
		return storesites.RoleObjectLink, true
	}
	return "", false
}
