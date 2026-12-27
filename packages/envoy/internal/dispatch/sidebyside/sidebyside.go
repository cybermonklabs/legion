// Package sidebyside holds the files that the side-by-side run (cmd/dispatch-side-by-side) and the
// list, record and serve modes of package api's test binary exchange.
//
// The run builds that test binary at a pull request's base and at its head. The base's binary
// lists the mounts (ListTest), then records the requests of the drives for the mounts the run
// selected, on worlds whose databases are the seed (RecordTest), and keeps the worlds' fakes up
// while the run sends. Each side's binary then serves the worlds on clones of the seed
// (ServeTest). Each mode runs only when its flag names its file.
package sidebyside

import (
	"encoding/json"
	"net/http"
)

// Form is the version of the files. A binary refuses a file of another form.
const Form = 1

// The flags and tests of package api's test binary.
const (
	ListFlag   = "side-by-side-list"
	RecordFlag = "side-by-side-record"
	ServeFlag  = "side-by-side-serve"

	ListTest   = "TestSideBySideList"
	RecordTest = "TestSideBySideRecord"
	ServeTest  = "TestSideBySideServe"
)

// The files of a recording directory. The run writes Selection before the recorder starts; the
// recorder writes RequestsFile, then RecordFile once every world is seeded and its fakes serve.
const (
	SelectionFile = "selection.json"
	RequestsFile  = "requests.jsonl"
	RecordFile    = "record.json"
)

// Mount is one route of the route table, or one of the two sockets.
type Mount struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	// Hook is a test hook's route, which only a server with the test hooks on mounts.
	Hook bool `json:"hook,omitempty"`
	// Writes is a route whose request may change a stored row.
	Writes bool `json:"writes,omitempty"`
	Socket bool `json:"socket,omitempty"`
	// Driven is a route a drive holds a request for.
	Driven bool `json:"driven"`
}

// Name is the mount's "METHOD pattern".
func (m Mount) Name() string { return m.Method + " " + m.Pattern }

// List is the list mode's file.
type List struct {
	Form   int     `json:"form"`
	Mounts []Mount `json:"mounts"`
}

// Selection names the mounts the recorder records, by Mount.Name.
type Selection struct {
	Form   int      `json:"form"`
	Mounts []string `json:"mounts"`
}

// Request is one line of RequestsFile: one request, as the recorder built it.
type Request struct {
	World  string `json:"world"`
	Mount  string `json:"mount"`
	Caller string `json:"caller"`
	// Server names the sign-in server of the world that answers the request: "" for the world's
	// own, or SignInCookie or SignInIAP.
	Server string      `json:"server,omitempty"`
	Method string      `json:"method"`
	Target string      `json:"target"`
	Host   string      `json:"host,omitempty"`
	Header http.Header `json:"header,omitempty"`
	Body   []byte      `json:"body,omitempty"`
	Writes bool        `json:"writes,omitempty"`
	Socket bool        `json:"socket,omitempty"`
	// DPoP is a broker token's request: the run signs its proof when it sends it, with the
	// world's DPoPKey, for Method and Origin plus Target's path.
	DPoP bool `json:"dpop,omitempty"`
}

// The sign-in servers of a world.
const (
	SignInCookie = "cookie"
	SignInIAP    = "iap"
)

// World is one world of the recording: its server's settings, its seed and its fakes.
type World struct {
	Name             string `json:"name"`
	Writes           bool   `json:"writes"`
	Hooks            bool   `json:"hooks"`
	IssueCreateScope bool   `json:"issue_create_scope"`
	Public           bool   `json:"public"`
	// Database is the name of the recorder's database, the world's seed, on the recorder's server.
	Database string `json:"database"`
	// Fakes is the URL of each fake the world's server calls, by the name the serve mode reads.
	Fakes map[string]string `json:"fakes"`
	// AppKey is the PEM of the GitHub App key the world's server signs with.
	AppKey string `json:"app_key"`
	// DPoPKey is the PKCS #8 PEM of the key the world's broker tokens are bound to.
	DPoPKey string `json:"dpop_key"`
	// Origin is the server's own origin, which a DPoP proof names.
	Origin string `json:"origin"`
}

// Record is RecordFile.
type Record struct {
	Form   int     `json:"form"`
	Worlds []World `json:"worlds"`
	// Unbuilt is each mount of a world whose drive failed to build its request.
	Unbuilt []Unbuilt `json:"unbuilt,omitempty"`
}

// Unbuilt is a mount the recorder built no request for, on one world, and why.
type Unbuilt struct {
	World  string `json:"world"`
	Mount  string `json:"mount"`
	Reason string `json:"reason"`
}

// Serve is the serve mode's file.
type Serve struct {
	Form   int          `json:"form"`
	Worlds []ServeWorld `json:"worlds"`
	// Ready is the file the serve mode writes once every world serves.
	Ready string `json:"ready"`
}

// ServeWorld is a world and the clone of its seed that a server serves.
type ServeWorld struct {
	World       World  `json:"world"`
	DatabaseURL string `json:"database_url"`
}

// Ready is the serve mode's ready file.
type Ready struct {
	Form int `json:"form"`
	// Control is the control server's URL: POST /settle?world=<name>, GET /published?world=<name>.
	Control string `json:"control"`
	// Worlds holds the URL of each world's servers, by world name and then by Request.Server.
	Worlds map[string]map[string]string `json:"worlds"`
}

// Published is the control server's answer to GET /published: each envelope the world's server
// published on the bus since the last read, in order: the outbox relay's, and the agent
// publisher's.
type Published struct {
	Outbox []json.RawMessage `json:"outbox"`
	Agents []json.RawMessage `json:"agents"`
}
