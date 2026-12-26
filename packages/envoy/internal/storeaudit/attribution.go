// Package storeaudit attributes recorded requests using a verified, derived semantic index.
package storeaudit

import (
	"fmt"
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
	Frames      []Frame
	Description string
}

type frameKey struct {
	pkg, function, file string
	line                int
}

type indexedOrigin struct {
	origin storesites.Origin
	call   string
	keys   []storesites.SiteKey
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
	for _, site := range index.Sites {
		if site.Origin.Path == "" || site.Origin.Line < 1 || site.Origin.Column < 1 || len(site.Keys) == 0 || len(site.Runtime) == 0 {
			return nil, fmt.Errorf("semantic index has an incomplete obligation for %s %s %s", site.Package, site.Function, site.Call)
		}
		for _, location := range site.Runtime {
			if location.Path == "" || location.Line < 1 || location.EndLine < location.Line {
				return nil, fmt.Errorf("semantic index has an invalid runtime location for %s", site.Origin.Path)
			}
			for line := location.Line; line <= location.EndLine; line++ {
				key := frameKey{site.Package, site.Function, filepath.Base(location.Path), line}
				origins := out.frames[key]
				at := slices.IndexFunc(origins, func(origin indexedOrigin) bool { return origin.origin == site.Origin && origin.call == site.Call })
				if at < 0 {
					origins = append(origins, indexedOrigin{origin: site.Origin, call: site.Call})
					at = len(origins) - 1
				}
				for _, matched := range site.Keys {
					if matched.Package != site.Package || matched.Function != site.Function || matched.Call != site.Call {
						return nil, fmt.Errorf("semantic index key %s does not belong to its origin", matched)
					}
					if !slices.Contains(origins[at].keys, matched) {
						origins[at].keys = append(origins[at].keys, matched)
					}
				}
				out.frames[key] = origins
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
	if pkg == "main" {
		pkg = mainPackage
	}
	return pkg, closureSuffix.ReplaceAllString(fn, "")
}

func calleeName(call string) string {
	call = strings.TrimSuffix(call, ")")
	return call[strings.LastIndexByte(call, '.')+1:]
}

// Attribute resolves each runtime origin, then selects its matched key for the observed store. A
// record reaches a site at each frame of its stack that holds one, since the register lists a call
// that leads to a request in the function that makes it, at each level. It answers each site found,
// and once each the description of every record none of whose frames holds a listed site: a request
// from a path the register does not list.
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
			origins := a.frames[frameKey{pkg, function, filepath.Base(frame.File), frame.Line}]
			if len(origins) > 1 {
				var selected []indexedOrigin
				for _, origin := range origins {
					if !slices.ContainsFunc(origin.keys, func(key storesites.SiteKey) bool { return key.Store == record.Store }) {
						continue
					}
					if k > 0 {
						_, inner := frameFunction(record.Frames[k-1].Function, mainPackage)
						if calleeName(origin.call) != calleeName(inner) {
							continue
						}
					}
					selected = append(selected, origin)
				}
				origins = selected
			}
			if len(origins) > 1 {
				return nil, nil, fmt.Errorf("semantic index attribution is ambiguous at %s %s %s:%d", pkg, function, frame.File, frame.Line)
			}
			if len(origins) == 0 {
				continue
			}
			var matched *storesites.SiteKey
			for _, key := range origins[0].keys {
				if key.Store != record.Store {
					continue
				}
				if matched != nil && *matched != key {
					return nil, nil, fmt.Errorf("semantic index has ambiguous obligations for %s at %s:%d", record.Store, frame.File, frame.Line)
				}
				key := key
				matched = &key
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
