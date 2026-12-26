package storesites

import "slices"

// Origin identifies the source expression that creates an obligation.
type Origin struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Source identifies a callable's source origin without changing its register key.
type Source struct {
	Package  string `json:"package"`
	Function string `json:"function"`
	Origin   Origin `json:"origin"`
}

// Invocation identifies a typed call that must appear inward of a forwarding frame.
type Invocation struct {
	Package  string `json:"package"`
	Function string `json:"function"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	EndLine  int    `json:"end_line"`
}

// Boolean retains a constant or the source cell that controls a callable alternative.
type Boolean struct {
	Package   string `json:"package,omitempty"`
	Function  string `json:"function,omitempty"`
	Origin    Origin `json:"origin"`
	Parameter int    `json:"parameter"`
	Known     bool   `json:"known,omitempty"`
	Value     bool   `json:"value,omitempty"`
	Negated   bool   `json:"negated,omitempty"`
}

// Guard is one condition on a reaching callable alternative.
type Guard struct {
	Boolean Boolean `json:"boolean"`
	Value   bool    `json:"value"`
}

// BooleanArgument binds a callee's boolean parameter to its reaching actual value.
type BooleanArgument struct {
	Parameter int     `json:"parameter"`
	Boolean   Boolean `json:"boolean"`
}

// Call retains a typed call target and its boolean actuals for runtime path substitution.
type Call struct {
	At        Invocation        `json:"at"`
	Package   string            `json:"package"`
	Function  string            `json:"function"`
	Arguments []BooleanArgument `json:"arguments,omitempty"`
	Guards    []Guard           `json:"guards,omitempty"`
}

// Location is a runtime call span and its required inner callback invocations.
type Location struct {
	Path      string       `json:"path"`
	Line      int          `json:"line"`
	EndLine   int          `json:"end_line"`
	Invoked   []Invocation `json:"invoked,omitempty"`
	Callers   []Invocation `json:"callers,omitempty"`
	Guards    []Guard      `json:"guards,omitempty"`
	Package   string       `json:"package,omitempty"`
	Function  string       `json:"function,omitempty"`
	Binding   *Source      `json:"binding,omitempty"`
	Uncertain bool         `json:"uncertain,omitempty"`
}

// Role distinguishes the receiver metadata read from a server-selected linked target.
type Role string

const (
	// RoleObjectReceiver is the metadata read on the original object handle.
	RoleObjectReceiver Role = "object-receiver"
	// RoleObjectLink is an open or metadata read reached by following an object link.
	RoleObjectLink Role = "object-link"
)

// Obligation is one typed discovery, before or after ordinal allocation.
type Obligation struct {
	Function  string
	Call      string
	Store     string
	Folded    bool
	Ordinal   int
	Verbs     []Verb
	Role      Role
	NativeAPI string
	Origin    Origin
	Runtime   []Location
}

// Allocate assigns register ordinals to discoveries in source order.
func Allocate(sites []Obligation) {
	type class struct {
		function, call, store string
		folded                bool
	}
	ordinals := make(map[class]int)
	for i := range sites {
		site := &sites[i]
		key := class{site.Function, site.Call, site.Store, site.Folded}
		site.Ordinal = ordinals[key]
		ordinals[key]++
	}
}

// Match associates each independent obligation with its register rows.
func Match(sites []Obligation, entries []Site) ([][]int, []bool) {
	matches := make([][]int, len(sites))
	matched := make([]bool, len(entries))
	match := func(site Obligation, entry Site) bool {
		return entry.Function == site.Function && entry.Call == site.Call && entry.Ordinal == site.Ordinal && (!site.Folded || entry.Store == site.Store)
	}
	for i, site := range sites {
		if !site.Folded {
			continue
		}
		index := slices.IndexFunc(entries, func(entry Site) bool { return match(site, entry) })
		if index >= 0 {
			matched[index] = true
			matches[i] = []int{index}
		}
	}
	for i, site := range sites {
		if site.Folded {
			continue
		}
		for index, entry := range entries {
			if matched[index] || !match(site, entry) {
				continue
			}
			folded := slices.ContainsFunc(sites, func(known Obligation) bool {
				return known.Folded && known.Function == entry.Function && known.Call == entry.Call && known.Store == entry.Store && known.Ordinal == entry.Ordinal
			})
			if folded {
				continue
			}
			matched[index] = true
			matches[i] = append(matches[i], index)
		}
	}
	return matches, matched
}
