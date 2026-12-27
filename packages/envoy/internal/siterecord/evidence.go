package siterecord

// EvidenceVersion identifies the generated request-evidence protocol.
const EvidenceVersion = 1

// Binding identifies the source map selected for one linked binary.
type Binding struct {
	Root    string `json:"root"`
	Prelink string `json:"prelink"`
}

// RequestCaller is a mapped native request application in generated source.
type RequestCaller struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Method string `json:"method"`
}

// LogicalFrame retains one ordered runtime frame, including inlined calls.
type LogicalFrame struct {
	Index    int    `json:"index"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// FrameSegment is one immutable live or captured logical stack.
type FrameSegment struct {
	ID       uint64         `json:"id"`
	Kind     string         `json:"kind"`
	Complete bool           `json:"complete"`
	Frames   []LogicalFrame `json:"frames"`
}

// Application identifies one executed entry or callable-origin invocation.
type Application struct {
	ID      uint64 `json:"id"`
	Parent  uint64 `json:"parent,omitempty"`
	Entry   string `json:"entry,omitempty"`
	Origin  string `json:"origin,omitempty"`
	Segment uint64 `json:"segment"`
	Native  uint64 `json:"native,omitempty"`
	Root    string `json:"root"`
	Prelink string `json:"prelink"`
}

// AncestryJoin connects a live application to immutable captured ancestry.
type AncestryJoin struct {
	ID          uint64 `json:"id"`
	Kind        string `json:"kind"`
	From        uint64 `json:"from"`
	To          uint64 `json:"to"`
	Application uint64 `json:"application,omitempty"`
	Ancestor    uint64 `json:"ancestor,omitempty"`
}

// Publication snapshots the operands at an actual native application.
type Publication struct {
	ID          uint64 `json:"id"`
	Attempt     uint64 `json:"attempt"`
	Native      uint64 `json:"native"`
	Segment     uint64 `json:"segment"`
	Application uint64 `json:"application,omitempty"`
	Subject     string `json:"subject"`
	Method      string `json:"method"`
	Connection  uint64 `json:"connection"`
	Matched     bool   `json:"matched"`
	Refusal     string `json:"refusal,omitempty"`
}

// Evidence binds a candidate to its ordered executed path and native publication.
// Updates retain existing records and append the publication's inward path.
type Evidence struct {
	Version        int            `json:"version"`
	Root           string         `json:"root"`
	Prelink        string         `json:"prelink"`
	Valid          bool           `json:"valid"`
	Native         uint64         `json:"native"`
	PreviousNative uint64         `json:"previous_native,omitempty"`
	Segment        uint64         `json:"segment"`
	Application    uint64         `json:"application,omitempty"`
	Applications   []Application  `json:"applications"`
	Segments       []FrameSegment `json:"segments"`
	Joins          []AncestryJoin `json:"joins"`
	Attempt        uint64         `json:"attempt,omitempty"`
	Connection     uint64         `json:"connection,omitempty"`
	Publication    *Publication   `json:"publication,omitempty"`
}
