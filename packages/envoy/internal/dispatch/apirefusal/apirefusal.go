// Package apirefusal constructs Dispatch's JSON refusals from declared apicode.Code values.
// HTTP writers own the response status, Content-Type and refusal access-log code; Form selects
// the version's names and response shape without reading a mount.
//
// This package imports no refusal-producing package. LogFields records an error's structured
// facts in place of its text.
// Only HTTP answers actually sent contribute a refusal code to their request's access-log line;
// a refusal inside a buffered answer or a member of another response does not.
package apirefusal

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// Form is the form a refusal is written in: the version of the API whose names and statuses it
// answers a code with (Names), and its body's shape.
type Form int

const (
	// V1 answers /api/v1's names, in an ErrorBody of application/json.
	V1 Form = 1
	// V2 answers /api/v2's names, in an ErrorBody of application/json.
	V2 Form = 2
	// V2Problem answers /api/v2's names in an RFC 9457 problem of application/problem+json: the
	// body's members behind type, title, status and detail (ProblemOf).
	V2Problem Form = 3
)

// Names is the form whose names and statuses f answers a code with: V2 for both /api/v2 forms,
// and f itself for every other.
func (f Form) Names() Form {
	if f == V2Problem {
		return V2
	}
	return f
}

// String names the form in a log line.
func (f Form) String() string {
	switch f {
	case V1:
		return "v1"
	case V2:
		return "v2"
	case V2Problem:
		return "v2-problem"
	}
	return "form " + strconv.Itoa(int(f))
}

// ProblemContentType is the Content-Type of a refusal written in the form V2Problem.
const ProblemContentType = "application/problem+json"

// IsProblem reports whether header names the Content-Type of the form V2Problem, with or without
// parameters after it.
func IsProblem(header http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && mediaType == ProblemContentType
}

// InvocationStepsMember is the member under which the refusal of a keyed /api/v2 write in form f
// carries the steps of the request's invocation: invocation_steps in a problem, whose own steps
// member is the steps of a refused write of several (dispatchwire.ProblemStep), and steps in every
// other form.
func InvocationStepsMember(f Form) string {
	if f == V2Problem {
		return "invocation_steps"
	}
	return "steps"
}

// ErrorBody is the body of a plain refusal: the code's name for the version the refusal is
// written under, and the message.
type ErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// CodeRecorder is a response writer that keeps the refusal written to it as the code and the
// call status the writer rendered (RenderCode), so a layer that answers the refusal again, as the
// status-change route's does, writes the same code at the same status without reading the code's
// name back from the body. The recording follows transparent Unwrap layers to the first recorder,
// stopping at a part, a refusal holder or an opaque writer before the refusal's first byte.
type CodeRecorder interface {
	RecordRefusalCode(code apicode.Code, callStatus int)
}

// RecordCode hands code and callStatus to the first CodeRecorder among w and the writers it
// wraps, as the writers do for each refusal they write, for a CodeRecorder that wraps another.
func RecordCode(w http.ResponseWriter, code apicode.Code, callStatus int) {
	for {
		switch layer := w.(type) {
		case CodeRecorder:
			layer.RecordRefusalCode(code, callStatus)
			return
		case accesslog.Part, accesslog.RefusalHolder:
			return
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return
		}
	}
}

const internalMessage = "internal server error"

func newBody(name, message string) ErrorBody {
	return ErrorBody{Code: name, Error: message}
}

// Write answers r with the refusal code in form, with message, as the JSON body of an ErrorBody
// (behind a problem's members in the form V2Problem) and the status the code carries under the
// form's names. A code the form's version does not answer is the server's own mistake, answered
// 500 INTERNAL with the site that wrote it logged (RenderCode); so are the zero code, a frame code
// and a code that takes its status from the call (WriteAt). message is written as it is given: a
// caller never puts the text of an error in it that is not its own. r is nil only where no request
// exists.
func Write(w http.ResponseWriter, r *http.Request, form Form, code apicode.Code, message string) {
	WriteAt(w, r, form, code, 0, message)
}

// WriteAt is Write for a code that takes its status from the call (apicode.AnswerNotKept): it
// answers that code at status. status is the call's status for a code that takes one and 0 for
// any other, as in RenderCode, so a call status given with another code, or none given with a code
// that takes one, is answered as any other code the version does not answer.
func WriteAt(w http.ResponseWriter, r *http.Request, form Form, code apicode.Code, status int, message string) {
	respond(w, r, form, code, status, func(name string) any { return newBody(name, message) }, false)
}

// WriteBody answers r with a refusal whose body has more than an ErrorBody's two members (an edit
// precondition's, a claim conflict's and the like). callStatus is the status of a code that takes
// its status from the call, and 0 for any other code, as in RenderCode. The writer renders the
// code's name and status, calls build with the name to make the body, and encodes it as Write
// does, so the bytes of every refusal end in one newline and escape alike.
//
// The body must name the code the writer rendered: before it writes a byte, the writer reads the
// encoded body's top-level member "code", spelled exactly so, and requires a JSON string equal to
// the rendered name. A body that has no such member, or whose member names another code, or that
// cannot be encoded, is not sent: the writer answers 500 INTERNAL in its place, logs the site,
// and reports a violation to the route's policy (WithRoutePolicy), so the code a client reads, the
// code the route's declared set was checked against and the code the writer records are one
// value. A struct field encoded as Code or CODE does not name the member, which clients read
// exactly as "code". In the form V2Problem a body that holds a member of the problem's header
// (ProblemHeaderMembers) is not sent either (ProblemOf).
func WriteBody(w http.ResponseWriter, r *http.Request, form Form, code apicode.Code, callStatus int, build func(name string) any) {
	respond(w, r, form, code, callStatus, build, true)
}

func respond(w http.ResponseWriter, r *http.Request, form Form, code apicode.Code, callStatus int, build func(name string) any, verify bool) {
	name, status, rendered, renderedCallStatus := RenderCode(form, code, callStatus)
	var body bytes.Buffer
	err := json.NewEncoder(&body).Encode(build(name))
	problem := ""
	switch {
	case err != nil:
		problem = "the body does not encode"
	case verify:
		problem = codeProblem(body.Bytes(), name)
	}
	sent := body.Bytes()
	if problem == "" && form == V2Problem {
		var notProblem error
		if sent, notProblem = ProblemOf(name, Title(rendered, status), status, body.Bytes()); notProblem != nil {
			problem = notProblem.Error()
		}
	}
	if problem != "" {
		refuseBody(r, form, rendered, problem, err)
		name, status, rendered, renderedCallStatus = internalPair(form)
		body.Reset()
		_ = json.NewEncoder(&body).Encode(newBody(name, internalMessage))
		sent = body.Bytes()
		if form == V2Problem {
			sent, _ = ProblemOf(name, Title(rendered, status), status, sent)
		}
	}
	checkDeclared(r, rendered)
	accesslog.NoteRefusal(w, name)
	RecordCode(w, rendered, renderedCallStatus)
	w.Header().Set("Content-Type", form.ContentType())
	w.WriteHeader(status)
	if _, err := w.Write(sent); err != nil {
		slog.Warn("dispatch: write json failed", LogFields(err)...)
	}
}

// ContentType is the Content-Type of a refusal written in form f: an RFC 9457 problem's for
// V2Problem, and application/json for every other form.
func (f Form) ContentType() string {
	if f == V2Problem {
		return ProblemContentType
	}
	return "application/json"
}

// Title is the title of a problem that answers code at status: the code's own title where it
// names one (apicode.Code.Title), and the status's text for every other code.
func Title(code apicode.Code, status int) string {
	if title := code.Title(); title != "" {
		return title
	}
	return http.StatusText(status)
}

var errProblemMember = errors.New("the body holds a member of the problem's header")

var errNoMessage = errors.New("the body has no error member that is a string")

var errNoObject = errors.New("the body is no JSON object")

var errNoCode = errors.New("the body has no code member")

var errTwoCodes = errors.New("the body has more than one code member")

var errTwoMessages = errors.New("the body has more than one error member")

// ProblemHeaderMembers is the members of an RFC 9457 problem's header, in the order ProblemOf
// writes them before the members of the body it is given, which may hold none of them.
func ProblemHeaderMembers() [4]string {
	return [4]string{"type", "title", "status", "detail"}
}

// ProblemOf is the RFC 9457 problem of a refusal body: body is the encoded JSON
// object a writer made (an ErrorBody, or a richer body), name the code's /api/v2 name, title the
// problem's title (Title) and status the HTTP status. The problem is the members of its header
// (ProblemHeaderMembers): type (dispatchwire.ProblemType of name), title, status and detail, and
// then every member of body as body has them, in their order and with their bytes, then one
// newline; detail is the bytes of the body's error member. So a plain refusal's problem is the
// bytes of dispatchwire.Problem encoded, and a rich body keeps every member it carries. It
// refuses a body that is not one JSON object, one with no code member or more than one, one with
// more than one error member or whose error member is missing or no string, and one that holds a
// member of the header already.
func ProblemOf(name, title string, status int, body []byte) ([]byte, error) {
	members, err := ObjectMembers(body)
	if err != nil {
		return nil, err
	}
	return problemOf(name, title, status, members)
}

func problemOf(name, title string, status int, members []Member) ([]byte, error) {
	header := ProblemHeaderMembers()
	typeURI, _ := json.Marshal(dispatchwire.ProblemType(name))
	titleText, _ := json.Marshal(title)
	values := [len(header)]json.RawMessage{typeURI, titleText, []byte(strconv.Itoa(status))}
	problem := make([]Member, 0, len(header)+len(members))
	for i, memberName := range header {
		problem = append(problem, Member{Name: memberName, Value: values[i]})
	}
	return problemBytes(append(problem, members...))
}

// RestatedProblem is body, a problem ProblemOf made whose members were rewritten since, with its
// detail made again from its error member as ProblemOf makes it, and every other member as body
// holds it, in its place. A body that does not begin with the members of a problem's header
// (ProblemHeaderMembers), in their order, is no problem, and is answered as it is. It refuses what
// ProblemOf refuses of the members after the header: a member of the header again, no code member
// or more than one, more than one error member, and an error member that is missing or no string.
func RestatedProblem(body []byte) ([]byte, error) {
	members, err := ObjectMembers(body)
	header := ProblemHeaderMembers()
	if err != nil || len(members) < len(header) {
		return body, nil
	}
	for i, name := range header {
		if members[i].Name != name {
			return body, nil
		}
	}
	return problemBytes(members)
}

// ProblemRepresentation holds the type's code name and title needed to restore a canonical refusal.
type ProblemRepresentation struct {
	Name  string
	Title string
}

// SplitProblem separates a problem written by ProblemOf into its canonical refusal and safe
// representation facts, preserving each refusal member's value bytes and order.
func SplitProblem(status int, body []byte) ([]byte, ProblemRepresentation, error) {
	members, err := ObjectMembers(body)
	header := ProblemHeaderMembers()
	if err != nil || len(members) < len(header) {
		return nil, ProblemRepresentation{}, errNoObject
	}
	for i, name := range header {
		if members[i].Name != name {
			return nil, ProblemRepresentation{}, errProblemMember
		}
	}
	name, message, err := problemRefusal(members[len(header):])
	if err != nil {
		return nil, ProblemRepresentation{}, err
	}
	var typeURI, title string
	var heldStatus int
	if json.Unmarshal(members[0].Value, &typeURI) != nil || typeURI != dispatchwire.ProblemType(name) ||
		len(members[1].Value) == 0 || members[1].Value[0] != '"' || json.Unmarshal(members[1].Value, &title) != nil ||
		json.Unmarshal(members[2].Value, &heldStatus) != nil || heldStatus != status ||
		status < 100 || status > 599 || !bytes.Equal(members[3].Value, message) {
		return nil, ProblemRepresentation{}, errors.New("the problem header does not match its refusal")
	}
	canonical := append(JoinMembers(members[len(header):]), '\n')
	return canonical, ProblemRepresentation{Name: name, Title: title}, nil
}

// Restore makes the problem of a canonical refusal SplitProblem split off, with the name and title
// of its representation.
func (representation ProblemRepresentation) Restore(status int, body []byte) ([]byte, error) {
	members, err := representation.members(status, body)
	if err != nil {
		return nil, err
	}
	return problemOf(representation.Name, representation.Title, status, members)
}

// Validate reports the error Restore would return for status and body, without making the problem.
func (representation ProblemRepresentation) Validate(status int, body []byte) error {
	_, err := representation.members(status, body)
	return err
}

func (representation ProblemRepresentation) members(status int, body []byte) ([]Member, error) {
	members, err := ObjectMembers(body)
	if err != nil {
		return nil, err
	}
	name, _, err := problemRefusal(members)
	if err != nil {
		return nil, err
	}
	if name != representation.Name || status < 100 || status > 599 {
		return nil, errors.New("the problem representation does not match its refusal")
	}
	return members, nil
}

func problemRefusal(members []Member) (string, json.RawMessage, error) {
	code, message, err := refusalPart(members)
	if err != nil {
		return "", nil, err
	}
	var name string
	if json.Unmarshal(code, &name) != nil || !apicode.IsValidCodeShape(name) {
		return "", nil, errors.New("the refusal's code is no code name")
	}
	return name, message, nil
}

func refusalPart(members []Member) (code, message json.RawMessage, err error) {
	header := ProblemHeaderMembers()
	if slices.ContainsFunc(members, func(member Member) bool { return slices.Contains(header[:], member.Name) }) {
		return nil, nil, errProblemMember
	}
	code, message, err = refusalMembers(members)
	if err != nil {
		return nil, nil, err
	}
	if len(message) == 0 || message[0] != '"' {
		return nil, nil, errNoMessage
	}
	return code, message, nil
}

func refusalMembers(members []Member) (code, message json.RawMessage, err error) {
	for _, member := range members {
		switch member.Name {
		case "code":
			if code != nil {
				return nil, nil, errTwoCodes
			}
			code = member.Value
		case "error":
			if message != nil {
				return nil, nil, errTwoMessages
			}
			message = member.Value
		}
	}
	if code == nil {
		return nil, nil, errNoCode
	}
	return code, message, nil
}

func problemBytes(members []Member) ([]byte, error) {
	header := ProblemHeaderMembers()
	_, message, err := refusalPart(members[len(header):])
	if err != nil {
		return nil, err
	}
	members[slices.Index(header[:], "detail")].Value = message
	return append(JoinMembers(members), '\n'), nil
}

// Member is one member of a JSON object: its name, and its value's bytes as the object holds them.
type Member struct {
	Name  string
	Value json.RawMessage
}

// ObjectMembers is the members of the JSON object body, in their order; an error for a body that is
// not one whole JSON object, white space aside.
func ObjectMembers(body []byte) ([]Member, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errNoObject
	}
	var members []Member
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, errNoObject
		}
		name, _ := token.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errNoObject
		}
		members = append(members, Member{Name: name, Value: value})
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, errNoObject
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errNoObject
	}
	return members, nil
}

// JoinMembers is the JSON object of members, in their order, each value as its bytes are, with
// nothing between the members.
func JoinMembers(members []Member) []byte {
	var object bytes.Buffer
	object.WriteByte('{')
	for i, member := range members {
		if i > 0 {
			object.WriteByte(',')
		}
		name, _ := json.Marshal(member.Name)
		object.Write(name)
		object.WriteByte(':')
		object.Write(member.Value)
	}
	object.WriteByte('}')
	return object.Bytes()
}

func codeProblem(encoded []byte, name string) string {
	members, err := ObjectMembers(encoded)
	if err != nil {
		return err.Error()
	}
	code, _, err := refusalMembers(members)
	if err != nil {
		return err.Error()
	}
	var named string
	if err := json.Unmarshal(code, &named); err != nil || named != name {
		return "the body's code is another than the one rendered"
	}
	return ""
}

func refuseBody(r *http.Request, form Form, code apicode.Code, problem string, err error) {
	fields := []any{"code", code.String(), "form", form.String(), "problem", problem}
	if err != nil {
		fields = append(fields, LogFields(err)...)
	} else {
		fields = append(fields, "site", CallerSite())
	}
	slog.Error("dispatch: a refusal body was not sent because it does not name its code", fields...)
	if policy := policyOfRequest(r); policy != nil {
		report(r, policy, Violation{Route: policy.Route, Scope: scopeOfRequest(r), Code: code, Detail: problem})
	}
}

// Render is the status and the bytes Write would answer in the form V1 or V2, without a response
// writer, and with no trailing newline: json.Marshal's bytes, for a body that travels inside
// another message, where no request exists. It records and checks nothing, and notes nothing on
// an access-log line, since no request carries a route's policy or a line, and a code the form
// does not answer is rendered as RenderCode renders it.
func Render(form Form, code apicode.Code, message string) (int, []byte) {
	name, status, _, _ := RenderCode(form, code, 0)
	body, _ := json.Marshal(newBody(name, message))
	return status, body
}

// Relay answers with a body another process rendered (Render) and the status it rendered it with,
// as it is: the bytes are written unchanged under a JSON Content-Type. It takes no code, so no
// declared set can check what it writes. The access-log line of the request w answers names the
// body's top-level code string, read once and ignored when the body holds none.
func Relay(w http.ResponseWriter, status int, body []byte) {
	NoteBodyCode(w, body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write json failed", LogFields(err)...)
	}
}

// NoteBodyCode names the code body carries on the access-log line of the request w answers, as a
// writer of this package notes the code it writes (accesslog.NoteRefusal), for an answer sent to w
// from bytes another writer made, as Relay sends. The code is body's one top-level member named
// exactly code, read as every reader of this package reads it (refusalMembers), when it is a string
// that is not empty; a body that is no JSON object or that refusalMembers refuses, or whose code is
// no string or is empty, is noted as no refusal.
func NoteBodyCode(w http.ResponseWriter, body []byte) {
	members, err := ObjectMembers(body)
	if err != nil {
		return
	}
	code, _, err := refusalMembers(members)
	if err != nil {
		return
	}
	var name string
	if json.Unmarshal(code, &name) == nil && name != "" {
		accesslog.NoteRefusal(w, name)
	}
}

// RenderCode is the name and the status code answers with in form, and the code and the call
// status the refusal is written as, which a CodeRecorder keeps. callStatus is the status of a
// code that takes its status from the call, and 0 for any other.
//
// A server code answers its own name and status in any form, and a relayed code the name and
// status it carries, when the name has a code's shape and the status is an HTTP status
// (apicode.IsValidCodeShape). A code the form's version does not answer, the zero code, a frame
// code, a relayed code that fails those checks, and a code given a call status it does not take
// (or not given the one it does) render as INTERNAL 500, as the code apicode.InternalError, and
// the site that wrote it, the first caller outside the writers, is logged, since only the
// server's own code can be at fault.
func RenderCode(form Form, code apicode.Code, callStatus int) (name string, status int, rendered apicode.Code, renderedCallStatus int) {
	name, status, answers := codePair(form, code, callStatus)
	if answers {
		return name, status, code, callStatus
	}
	slog.Error("dispatch: a refusal was written with a code its API version does not answer",
		"code", code.String(), "form", form.String(), "call_status", callStatus, "site", CallerSite())
	return internalPair(form)
}

func codePair(form Form, code apicode.Code, callStatus int) (name string, status int, answers bool) {
	switch {
	case code.IsServer():
		return code.ServerName(), code.ServerStatus(), callStatus == 0
	case code.IsRelayed():
		name, status = code.RelayedName(), code.RelayedStatus()
		return name, status, callStatus == 0 && apicode.IsValidCodeShape(name) && status >= 100 && status <= 599
	case code.IsFrame() || code.IsZero():
		return "", 0, false
	}
	name, status, answers = VersionPair(form, code)
	if code.StatusFromCall() {
		status = callStatus
	}
	return name, status, answers && code.StatusFromCall() == (callStatus != 0)
}

// VersionPair is the name and status the version whose names form answers (Names) gives code in
// apicode's table, and whether that version answers it. A code whose status is the call's answers
// with status 0; a server, relayed or frame code, which no version's table holds, and every code of
// a form this package does not know, are answered by none (RenderCode answers a server or relayed
// code in every form).
func VersionPair(form Form, code apicode.Code) (name string, status int, answers bool) {
	switch form.Names() {
	case V1:
		return code.V1Name(), code.V1Status(), code.InV1()
	case V2:
		return code.Name(), code.Status(), code.InV2()
	}
	return "", 0, false
}

func internalPair(form Form) (name string, status int, rendered apicode.Code, renderedCallStatus int) {
	internal := apicode.InternalError
	if form.Names() == V2 {
		return internal.Name(), internal.Status(), internal, 0
	}
	return internal.V1Name(), internal.V1Status(), internal, 0
}
