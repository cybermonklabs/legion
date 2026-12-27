package storesites

// TemplateKind identifies one part of an original helper's store or subject expression.
type TemplateKind string

const (
	// TemplateLiteral is original constant text.
	TemplateLiteral TemplateKind = "literal"
	// TemplateParameter is a zero-based helper argument and optional field path.
	TemplateParameter TemplateKind = "parameter"
	// TemplateSpread repeats Each over a variadic parameter.
	TemplateSpread TemplateKind = "spread"
	// TemplateElement is the current element inside a spread.
	TemplateElement TemplateKind = "element"
	// TemplateUnknown is a value that typed discovery cannot fold.
	TemplateUnknown TemplateKind = "unknown"
)

// TemplatePart retains an original typed helper argument relation.
type TemplatePart struct {
	Kind      TemplateKind   `json:"kind"`
	Text      string         `json:"text,omitempty"`
	Parameter int            `json:"parameter"`
	Path      string         `json:"path,omitempty"`
	Each      []TemplatePart `json:"each,omitempty"`
}

// HelperEntry is one original helper argument relation with its own native operations and roles.
type HelperEntry struct {
	Source      Source         `json:"source"`
	Call        string         `json:"call"`
	Origins     []Source       `json:"origins"`
	Subject     bool           `json:"subject"`
	Template    []TemplatePart `json:"template"`
	Verbs       []Verb         `json:"verbs"`
	Role        Role           `json:"role,omitempty"`
	NativeAPI   string         `json:"native_api,omitempty"`
	NativeCalls []string       `json:"native_calls,omitempty"`
}

// InterfaceBinding retains a typed interface binding within one binary root.
type InterfaceBinding struct {
	Method          Source   `json:"method"`
	Implementations []Source `json:"implementations"`
}

// RootDescriptor keeps each root's import closure and concrete interface wiring separate.
type RootDescriptor struct {
	Root       string             `json:"root"`
	Packages   []string           `json:"packages"`
	Interfaces []InterfaceBinding `json:"interfaces"`
}

// GeneratedMapVersion identifies the generated original-source map format.
const GeneratedMapVersion = "storesites-generated-v2"

// GeneratedPosition is a compiler line-directive position, not a public site key.
type GeneratedPosition struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// ApplicationKind identifies the original expression's invocation form.
type ApplicationKind string

const (
	// ApplicationDirect is an ordinary direct call.
	ApplicationDirect ApplicationKind = "direct"
	// ApplicationValue is a transported callable invocation or origin.
	ApplicationValue ApplicationKind = "value"
	// ApplicationInterface is an interface-dispatched call.
	ApplicationInterface ApplicationKind = "interface"
	// ApplicationGo is an asynchronously launched application.
	ApplicationGo ApplicationKind = "go"
	// ApplicationDefer is a deferred application.
	ApplicationDefer ApplicationKind = "defer"
	// ApplicationCallback is an external callback entry.
	ApplicationCallback ApplicationKind = "callback"
)

// GeneratedEntry binds an instrumented callable entry to its original definition.
type GeneratedEntry struct {
	ID        string            `json:"id"`
	Source    Source            `json:"source"`
	Position  GeneratedPosition `json:"position"`
	Signature string            `json:"signature"`
}

// GeneratedApplication describes one original expression; a dynamic function value has a zero Target.
type GeneratedApplication struct {
	ID              string            `json:"id"`
	Source          Source            `json:"source"`
	Entry           string            `json:"entry"`
	Position        GeneratedPosition `json:"position"`
	Target          Source            `json:"target,omitzero"`
	Implementations []Source          `json:"implementations,omitempty"`
	Signature       string            `json:"signature,omitempty"`
	Kind            ApplicationKind   `json:"kind"`
}

// GeneratedOrigin binds a transported callable to its original expression and relay decision.
type GeneratedOrigin struct {
	ID        string          `json:"id"`
	Source    Source          `json:"source"`
	Entry     string          `json:"entry"`
	Target    Source          `json:"target"`
	Signature string          `json:"signature"`
	Kind      ApplicationKind `json:"kind"`
	Relay     bool            `json:"relay"`
	Reason    string          `json:"reason"`
}

// NativeCall binds a pinned dependency call position to its possible concrete callees.
type NativeCall struct {
	Package  string   `json:"package"`
	Function string   `json:"function"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Targets  []Source `json:"targets"`
}

// GeneratedMap binds generated positions and callable origins to one root and pre-link build.
type GeneratedMap struct {
	Version      string                 `json:"version"`
	Root         string                 `json:"root"`
	Prelink      string                 `json:"prelink"`
	Entries      []GeneratedEntry       `json:"entries"`
	Applications []GeneratedApplication `json:"applications"`
	Origins      []GeneratedOrigin      `json:"origins"`
	NativeCalls  []NativeCall           `json:"native_calls"`
}
