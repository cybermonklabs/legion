// Package cmdtest is a recording dispatchcli.Exec for the tests of the leaves of the Go dispatch.
// A test gives each declared step its replies in order, runs a leaf's Run, and reads the steps that
// the leaf sent, with their inputs, in the order it sent them.
package cmdtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

// Reply is the answer that one step gets. A non-nil Err is returned in place of an answer.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
	Err    error
}

// JSON is a reply with status 200 and v encoded as its body.
func JSON(v any) Reply {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return Reply{Status: http.StatusOK, Body: b}
}

// Call is one step that the leaf sent.
type Call struct {
	Name string
	In   dispatchcli.StepInput
}

// RawCall is one request that the leaf sent through Raw.
type RawCall struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// Printed is one success that the leaf printed.
type Printed struct {
	Kind clikit.Kind
	Body []byte
	Text string
}

// Exec records what a leaf does. Replies maps a step name to the replies of its calls, in order.
// Files maps a path, or - for stdin, to its bytes.
type Exec struct {
	Cmd         *cobra.Command
	Identity    dispatchcli.Identity
	SessionErr  error
	Replies     map[string][]Reply
	RawReplies  []Reply
	Files       map[string][]byte
	Env         map[string]string
	Now         time.Time
	Held        []clikit.Right
	HeldKnown   bool
	Documents   map[tools.Document][]byte
	Place       dispatchcli.Origin
	Repo        string
	Topics      []string
	TopicsKnown bool
	Dry         bool
	LinkBase    string

	Calls         []Call
	RawCalls      []RawCall
	Printed       []Printed
	WrittenLines  []string
	SessionReads  int
	Warnings      []string
	DocumentReads []tools.Document
}

var _ dispatchcli.Exec = (*Exec)(nil)

// Command returns the leaf's Cobra command.
func (x *Exec) Command() *cobra.Command { return x.Cmd }

// Session returns Identity or SessionErr and counts the read.
func (x *Exec) Session(context.Context) (dispatchcli.Identity, error) {
	x.SessionReads++
	return x.Identity, x.SessionErr
}

// Step records the call and answers it with the next reply of its name. A step with no reply left
// fails the call with an error that names it.
func (x *Exec) Step(_ context.Context, name string, in dispatchcli.StepInput, answer any) (dispatchclient.Answer, error) {
	x.Calls = append(x.Calls, Call{Name: name, In: in})
	replies := x.Replies[name]
	if len(replies) == 0 {
		return dispatchclient.Answer{}, fmt.Errorf("cmdtest: no reply left for step %q", name)
	}
	r := replies[0]
	x.Replies[name] = replies[1:]
	if r.Err != nil {
		return dispatchclient.Answer{}, r.Err
	}
	if answer != nil && len(r.Body) > 0 {
		if err := json.Unmarshal(r.Body, answer); err != nil {
			return dispatchclient.Answer{}, fmt.Errorf("cmdtest: step %q: decode: %w", name, err)
		}
	}
	return dispatchclient.Answer{Status: r.Status, Header: r.Header, Body: r.Body}, nil
}

// Raw records the request and answers it with the next of RawReplies.
func (x *Exec) Raw(_ context.Context, method, path string, header http.Header, body []byte) (dispatchclient.Answer, error) {
	x.RawCalls = append(x.RawCalls, RawCall{Method: method, Path: path, Header: header, Body: body})
	if len(x.RawReplies) == 0 {
		return dispatchclient.Answer{}, fmt.Errorf("cmdtest: no raw reply left for %s %s", method, path)
	}
	r := x.RawReplies[0]
	x.RawReplies = x.RawReplies[1:]
	if r.Err != nil {
		return dispatchclient.Answer{}, r.Err
	}
	return dispatchclient.Answer{Status: r.Status, Header: r.Header, Body: r.Body}, nil
}

// OpenAPI records the read and returns Documents[doc]; a document that Documents lacks is not
// served.
func (x *Exec) OpenAPI(_ context.Context, doc tools.Document) ([]byte, bool, error) {
	x.DocumentReads = append(x.DocumentReads, doc)
	body, ok := x.Documents[doc]
	return body, ok, nil
}

// Origin returns Place.
func (x *Exec) Origin(context.Context) (dispatchcli.Origin, error) { return x.Place, nil }

// CwdRepo returns Repo, found when it is not empty.
func (x *Exec) CwdRepo(context.Context) (string, bool) { return x.Repo, x.Repo != "" }

// Subscriptions returns Topics and TopicsKnown.
func (x *Exec) Subscriptions(context.Context) ([]string, bool) { return x.Topics, x.TopicsKnown }

// DryRun returns Dry.
func (x *Exec) DryRun() bool { return x.Dry }

// ReadFile returns the bytes of Files[path] and refuses with exit 2 a file past limit or a path
// that Files lacks.
func (x *Exec) ReadFile(flag, path string, limit int64) ([]byte, error) {
	b, ok := x.Files[path]
	if !ok {
		return nil, clikit.Usage(fmt.Sprintf("--%s: cannot read %s", flag, path))
	}
	if int64(len(b)) > limit {
		return nil, clikit.Usage(fmt.Sprintf("--%s: the input is longer than %d bytes", flag, limit))
	}
	return b, nil
}

// ReadText returns inline, or the bytes of file through ReadFile with the 1,048,576-byte limit.
func (x *Exec) ReadText(flag, inline, file string) (string, error) {
	return dispatchcli.ReadTextValue(flag, inline, file, x.ReadFile)
}

// Written records the completed write line.
func (x *Exec) Written(line string) { x.WrittenLines = append(x.WrittenLines, line) }

// Print records a success.
func (x *Exec) Print(kind clikit.Kind, body []byte, text string) error {
	x.Printed = append(x.Printed, Printed{Kind: kind, Body: body, Text: text})
	return nil
}

// Warn records line.
func (x *Exec) Warn(line string) { x.Warnings = append(x.Warnings, line) }

// Link returns LinkBase followed by path.
func (x *Exec) Link(path string) string { return x.LinkBase + path }

// State returns a state that holds Held.
func (x *Exec) State() dispatchcli.State { return state{x} }

// Clock returns a clock fixed at Now whose timers fire at once.
func (x *Exec) Clock() dispatchclient.Clock { return clock{x.Now} }

// Getenv reads Env.
func (x *Exec) Getenv(name string) string { return x.Env[name] }

// Names returns the names of the recorded steps in order.
func (x *Exec) Names() []string {
	names := make([]string, len(x.Calls))
	for i, c := range x.Calls {
		names[i] = c.Name
	}
	return names
}

type state struct{ x *Exec }

func (s state) HeldRights() ([]clikit.Right, bool) { return s.x.Held, s.x.HeldKnown }

func (s state) SaveRights(rights []clikit.Right) error {
	s.x.Held, s.x.HeldKnown = rights, true
	return nil
}

type clock struct{ now time.Time }

func (c clock) Now() time.Time { return c.now }

func (c clock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}
