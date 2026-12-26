package storesites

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

// Invocation identifies a typed call site on a runtime execution path.
type Invocation struct {
	Package  string `json:"package"`
	Function string `json:"function"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Column   int    `json:"column,omitempty"`
	EndLine  int    `json:"end_line"`
}

// Boolean retains a constant or the source cell that controls a callable alternative.
type Boolean struct {
	Package    string `json:"package,omitempty"`
	Function   string `json:"function,omitempty"`
	Origin     Origin `json:"origin"`
	Parameter  int    `json:"parameter"`
	Known      bool   `json:"known,omitempty"`
	Value      bool   `json:"value,omitempty"`
	Negated    bool   `json:"negated,omitempty"`
	Evaluation string `json:"evaluation,omitempty"`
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

// Call retains a typed target, its analysis-local activation links and boolean actuals for runtime path substitution.
type Call struct {
	Root            string            `json:"root,omitempty"`
	Context         string            `json:"context,omitempty"`
	TargetContext   string            `json:"target_context,omitempty"`
	At              Invocation        `json:"at"`
	Package         string            `json:"package"`
	Function        string            `json:"function"`
	TargetOrigin    Origin            `json:"target_origin,omitempty"`
	Arguments       []BooleanArgument `json:"arguments,omitempty"`
	Guards          []Guard           `json:"guards,omitempty"`
	Implementations []Source          `json:"implementations,omitempty"`
}

// Location is a correlated runtime call span and its connected inner-to-outer call edges.
type Location struct {
	Root      string  `json:"root,omitempty"`
	Path      string  `json:"path"`
	Line      int     `json:"line"`
	EndLine   int     `json:"end_line"`
	Edges     []Call  `json:"edges,omitempty"`
	Guards    []Guard `json:"guards,omitempty"`
	Package   string  `json:"package,omitempty"`
	Function  string  `json:"function,omitempty"`
	Binding   *Source `json:"binding,omitempty"`
	Target    *Source `json:"target,omitempty"`
	Uncertain bool    `json:"uncertain,omitempty"`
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
	Function    string
	Call        string
	Store       string
	Folded      bool
	Ordinal     int
	Verbs       []Verb
	Role        Role
	NativeAPI   string
	NativeCalls []string
	Origin      Origin
	Runtime     []Location
}

// Allocate assigns source-order ordinals before concrete-store matching.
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

// Match associates independent obligations with register rows and concrete-store ordinals.
func Match(sites []Obligation, entries []Site) ([][]int, []bool, []map[string]int) {
	type class struct {
		function, call, store string
	}
	ownersByClass := make(map[class]map[int]int)
	for _, entry := range entries {
		ownersByClass[class{entry.Function, entry.Call, entry.Store}] = nil
	}
	for _, site := range sites {
		if site.Folded {
			ownersByClass[class{site.Function, site.Call, site.Store}] = nil
		}
	}
	assignments := make([]map[string]int, len(sites))
	for key := range ownersByClass {
		owners := make(map[int]int)
		for i, site := range sites {
			if site.Folded && site.Function == key.function && site.Call == key.call && site.Store == key.store {
				owners[site.Ordinal] = i
			}
		}
		for i, site := range sites {
			if site.Folded || site.Function != key.function || site.Call != key.call {
				continue
			}
			if _, reserved := owners[site.Ordinal]; !reserved {
				owners[site.Ordinal] = i
			}
		}
		next := 0
		for i, site := range sites {
			if site.Folded || site.Function != key.function || site.Call != key.call || owners[site.Ordinal] == i {
				continue
			}
			for {
				if _, reserved := owners[next]; !reserved {
					break
				}
				next++
			}
			owners[next] = i
			next++
		}
		ownersByClass[key] = owners
		for ordinal, owner := range owners {
			if assignments[owner] == nil {
				assignments[owner] = make(map[string]int)
			}
			assignments[owner][key.store] = ordinal
		}
	}
	matches := make([][]int, len(sites))
	matched := make([]bool, len(entries))
	for i, entry := range entries {
		if owner, allocated := ownersByClass[class{entry.Function, entry.Call, entry.Store}][entry.Ordinal]; allocated {
			matches[owner] = append(matches[owner], i)
			matched[i] = true
		}
	}
	return matches, matched, assignments
}
