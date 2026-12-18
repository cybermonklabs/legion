//go:build unix

// Package wirerecord is the record and the comparison of the real-stack wire capture
// (packages/envoy/scripts/wire-capture). A Recorder records, through each program's own testnats
// proxy, what the program sends NATS and what it receives; Normalize writes a capture with every
// run-local token in a placeholder, and Compare answers how two captures differ, less the
// differences a deltas file declares. Snapshot preserves each stream's and durable's complete
// response; CompareStore checks the head restart against a base restart on a copy of the same state.
package wirerecord

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/testnats"
)

// Operation is one operation a program sent NATS or received from it, as a capture holds it: a
// testnats.ProxyOperation with its header block as lines and its payload as text.
type Operation struct {
	Step string `json:"step,omitempty"`
	// Connection is the number the program's proxy gave the connection the operation crossed.
	Connection int `json:"connection"`
	// Direction is "client" for what the program sent and "server" for what it received.
	Direction string `json:"direction"`
	Verb      string `json:"verb"`
	Subject   string `json:"subject,omitempty"`
	Reply     string `json:"reply,omitempty"`
	Queue     string `json:"queue,omitempty"`
	SID       string `json:"sid,omitempty"`
	Max       string `json:"max,omitempty"`
	// Header is an HPUB's or an HMSG's header block, a line each, its NATS/1.0 line first, without
	// the empty line that ends it.
	Header []string `json:"header,omitempty"`
	// Payload is the message's payload, or a CONNECT's JSON object, where it is UTF-8, and
	// PayloadBase64 the payload in standard base64 where it is not.
	Payload       string `json:"payload,omitempty"`
	PayloadBase64 string `json:"payload_base64,omitempty"`
}

// Capture is one run's record: each program's operations, by the program's name, in the order its
// proxy handed them over, each naming the connection it crossed. A program whose proxy recorded
// nothing has an empty list, and a program that was not run is not there. KeptExpiryCursor and
// StoredMessages are evidence read outside the recorded programs for comparisons that need state
// the wire alone cannot prove.
type Capture struct {
	Programs         map[string][]Operation `json:"programs"`
	FixedValues      []string               `json:"fixed_values,omitempty"`
	KeptExpiryCursor *CursorObservation     `json:"kept_expiry_cursor,omitempty"`
	StoredMessages   *LeaderReads           `json:"stored_messages,omitempty"`
}

// credentialFields are the fields of a CONNECT that carry a credential, which the Recorder drops:
// a capture is written to a run's output, which holds no credential.
var credentialFields = []string{"user", "pass", "auth_token", "jwt", "nkey", "sig"}

// Recorder records the operations of each program whose proxy it records (Record), each program's
// in the order its proxy hands them over.
type Recorder struct {
	mu       sync.Mutex
	programs map[string][]Operation
	step     string
}

// NewRecorder is a Recorder that has recorded nothing.
func NewRecorder() *Recorder {
	return &Recorder{programs: map[string][]Operation{}}
}

// Record is the option of the proxy program reaches NATS through (testnats.StartProxy): from it on
// the capture holds program, and each operation the proxy hands over is recorded as program's,
// a CONNECT without its credential fields.
func (r *Recorder) Record(program string) testnats.ProxyOption {
	r.mu.Lock()
	if _, ok := r.programs[program]; !ok {
		r.programs[program] = []Operation{}
	}
	r.mu.Unlock()
	return testnats.WithOperationRecorder(func(operation testnats.ProxyOperation) {
		recorded := fromProxy(operation)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.programs[program] = append(r.programs[program], recorded)
		r.programs[program][len(r.programs[program])-1].Step = r.step
	})
}

// Capture is what r has recorded so far, a copy the caller may keep.
func (r *Recorder) Capture() Capture {
	r.mu.Lock()
	defer r.mu.Unlock()
	programs := make(map[string][]Operation, len(r.programs))
	for program, operations := range r.programs {
		programs[program] = slices.Clone(operations)
	}
	return Capture{Programs: programs}
}

func (r *Recorder) Step(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.step = name
}

// Count is how many of program's operations recorded so far match says are what the caller waits
// for.
func (r *Recorder) Count(program string, match func(Operation) bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, operation := range r.programs[program] {
		if match(operation) {
			count++
		}
	}
	return count
}

// fromProxy is operation as a capture holds it.
func fromProxy(operation testnats.ProxyOperation) Operation {
	recorded := Operation{
		Connection: operation.Connection,
		Direction:  string(operation.Direction),
		Verb:       operation.Verb,
		Subject:    operation.Subject,
		Reply:      operation.Reply,
		Queue:      operation.Queue,
		SID:        operation.SID,
		Max:        operation.Max,
	}
	if operation.Header != nil {
		recorded.Header = strings.Split(strings.TrimRight(string(operation.Header), "\r\n"), "\r\n")
	}
	payload := operation.Payload
	if operation.Verb == "CONNECT" {
		payload = withoutCredentials(payload)
	}
	if utf8.Valid(payload) {
		recorded.Payload = string(payload)
	} else {
		recorded.PayloadBase64 = base64.StdEncoding.EncodeToString(payload)
	}
	return recorded
}

// withoutCredentials is connect, a CONNECT's JSON object, without its credential fields, written
// with its names in order, or connect as it is where it is no JSON object.
func withoutCredentials(connect []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(connect, &fields) != nil {
		return connect
	}
	for _, field := range credentialFields {
		delete(fields, field)
	}
	written, err := json.Marshal(fields)
	if err != nil {
		return connect
	}
	return written
}

// programNames are the names of programs, in order.
func programNames(programs ...map[string][]Operation) []string {
	names := map[string]bool{}
	for _, each := range programs {
		for name := range each {
			names[name] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}
