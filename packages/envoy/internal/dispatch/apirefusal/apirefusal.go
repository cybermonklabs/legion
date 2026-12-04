// Package apirefusal is the one writer of Dispatch's JSON refusals: the name and status of a
// refusal's code, its Content-Type, its body and the bytes it sends are made here, from an
// apicode.Code the caller names, so a refusal that names a code which is declared nowhere cannot
// be written, and a refusal's log line can hold no error's text (LogFields). The errorbody
// analyzer (internal/lint/errorbody) holds every other package of internal/dispatch to it: a JSON
// body with a code and an error member is written through Write, WriteAt or WriteBody, and
// ErrorBody has one literal, in this package.
//
// It is a leaf: it imports the standard library, apicode and accesslog alone, so packages that
// cannot call into package api (identity, docs, githubapi, routes) write their refusals through
// it too. Each writer that answers a request notes the name it wrote on the request's access-log
// line (accesslog.NoteRefusal), before it writes a byte. The version of the API a refusal is
// written under is the caller's to name (Version), since this package reads no mount.
package apirefusal

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Version is the version of the API a refusal is written under, which decides the name and the
// status a code answers with. Its values are the numbers of the versions.
type Version int

const (
	V1 Version = 1
	V2 Version = 2
)

// ErrorBody is the body of every plain refusal: the code's name for the version the refusal is
// written under, and the message. It is the one body of the API that the OpenAPI documents name
// as a schema, ErrorBody.
type ErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// CodeRecorder is a response writer that keeps the refusal written to it as the code and the
// call status the writer rendered (RenderCode), so a layer that answers the refusal again, as the
// status-change route's does, writes the same code at the same status without reading the code's
// name back from the body. A writer hands the recording to the writer it was given, if that
// implements this interface, before it writes the refusal's first byte.
type CodeRecorder interface {
	RecordRefusalCode(code apicode.Code, callStatus int)
}

// internalMessage is the message of a refusal the writer replaces with INTERNAL, which names no
// part of what it replaces.
const internalMessage = "internal server error"

// newBody is the one place an ErrorBody is made.
func newBody(name, message string) ErrorBody {
	return ErrorBody{Code: name, Error: message}
}

// Write answers r with the refusal code under version, with message, as the JSON body of an
// ErrorBody and the status the code carries under that version. A code the version does not
// answer is the server's own mistake, answered 500 INTERNAL with the site that wrote it logged
// (RenderCode); so are the zero code, a frame code and a code that takes its status from the call
// (WriteAt). message is written as it is given: a caller never puts the text of an error in it
// that is not its own (the errortext analyzer holds this). r is nil only where no request
// exists.
func Write(w http.ResponseWriter, r *http.Request, version Version, code apicode.Code, message string) {
	WriteAt(w, r, version, code, 0, message)
}

// WriteAt is Write for a code that takes its status from the call (apicode.AnswerNotKept): it
// answers that code at status. status is the call's status for a code that takes one and 0 for
// any other, as in RenderCode, so a call status given with another code, or none given with a code
// that takes one, is answered as any other code the version does not answer.
func WriteAt(w http.ResponseWriter, r *http.Request, version Version, code apicode.Code, status int, message string) {
	respond(w, r, version, code, status, func(name string) any { return newBody(name, message) }, false)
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
// exactly as "code".
func WriteBody(w http.ResponseWriter, r *http.Request, version Version, code apicode.Code, callStatus int, build func(name string) any) {
	respond(w, r, version, code, callStatus, build, true)
}

// respond is WriteBody, and Write's and WriteAt's with no check of the body they build
// themselves, which names the rendered name by construction.
func respond(w http.ResponseWriter, r *http.Request, version Version, code apicode.Code, callStatus int, build func(name string) any, verify bool) {
	name, status, rendered, renderedCallStatus := RenderCode(version, code, callStatus)
	var body bytes.Buffer
	err := json.NewEncoder(&body).Encode(build(name))
	problem := ""
	switch {
	case err != nil:
		problem = "the body does not encode"
	case verify:
		problem = codeProblem(body.Bytes(), name)
	}
	if problem != "" {
		refuseBody(r, version, rendered, problem, err)
		name, status, rendered, renderedCallStatus = internalPair(version)
		body.Reset()
		_ = json.NewEncoder(&body).Encode(newBody(name, internalMessage)) // two strings always encode
	}
	checkDeclared(r, rendered)
	if r != nil {
		accesslog.NoteRefusal(r.Context(), name)
	}
	if recorder, ok := w.(CodeRecorder); ok {
		recorder.RecordRefusalCode(rendered, renderedCallStatus)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body.Bytes()); err != nil {
		slog.Warn("dispatch: write json failed", LogFields(err)...)
	}
}

// codeProblem is why the encoded body does not name the code name, and "" where it does.
func codeProblem(encoded []byte, name string) string {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		return "the body is no JSON object"
	}
	raw, ok := members["code"]
	if !ok {
		return "the body has no code member"
	}
	var named string
	if err := json.Unmarshal(raw, &named); err != nil || named != name {
		return "the body's code is another than the one rendered"
	}
	return ""
}

// refuseBody logs a body the writer will not send, and reports it to the route's policy. It logs
// the code the body should have named and the site, and holds no part of the body, whose members
// a builder chose. err is the encoder's, nil for a body that encoded.
func refuseBody(r *http.Request, version Version, code apicode.Code, problem string, err error) {
	fields := []any{"code", code.String(), "version", int(version), "problem", problem}
	if err != nil {
		fields = append(fields, LogFields(err)...)
	} else {
		fields = append(fields, "site", CallerSite())
	}
	slog.Error("dispatch: a refusal body was not sent because it does not name its code", fields...)
	if policy := policyOfRequest(r); policy != nil && policy.Report != nil {
		policy.Report(Violation{Route: policy.Route, Scope: scopeOfRequest(r), Code: code, Detail: problem})
	}
}

// Render is the status and the bytes Write would answer, without a response writer, and with no
// trailing newline: json.Marshal's bytes, for a body that travels inside another message, such as
// a test hook's acknowledgement from a peer process, where no request exists. It records and
// checks nothing, and notes nothing on an access-log line, since no request carries a route's
// policy or a line, and a code the version does not answer is rendered as RenderCode renders it.
func Render(version Version, code apicode.Code, message string) (int, []byte) {
	name, status, _, _ := RenderCode(version, code, 0)
	body, _ := json.Marshal(newBody(name, message)) // two strings always encode
	return status, body
}

// Relay answers r with a body another process rendered (Render) and the status it rendered it
// with, as it is: the bytes are written unchanged under a JSON Content-Type. It takes no code, so
// no declared set can check what it writes; the errorbody analyzer allows it in the one function
// that forwards a peer's acknowledgement of a test hook. The request's access-log line names the
// body's top-level code string, read once and ignored when the body holds none.
func Relay(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	if r != nil {
		NoteBodyCode(r, body)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write json failed", LogFields(err)...)
	}
}

// NoteBodyCode names on r's access-log line the code body carries, for an answer sent from bytes
// another writer made: a body relayed from a peer process (Relay) or a kept refusal replayed from
// its idempotency key. The code is the top-level code string of body; a body with no code string,
// or none that decodes, is noted as no refusal.
func NoteBodyCode(r *http.Request, body []byte) {
	var stored struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &stored) == nil && stored.Code != "" {
		accesslog.NoteRefusal(r.Context(), stored.Code)
	}
}

// RenderCode is the name and the status code answers with under version, and the code and the
// call status the refusal is written as, which a CodeRecorder keeps. callStatus is the status of a
// code that takes its status from the call, and 0 for any other.
//
// A server code answers its own name and status under either version, and a relayed code the
// name and status it carries, when the name has a code's shape and the status is an HTTP status
// (apicode.IsValidCodeShape). A code the version does not answer, the zero code, a frame code, a
// relayed code that fails those checks, and a code given a call status it does not take (or
// not given the one it does) render as INTERNAL 500, as the code apicode.InternalError, and the
// site that wrote it, the first caller outside the writers, is logged, since only the server's own
// code can be at fault.
func RenderCode(version Version, code apicode.Code, callStatus int) (name string, status int, rendered apicode.Code, renderedCallStatus int) {
	name, status, answers := codePair(version, code, callStatus)
	if answers {
		return name, status, code, callStatus
	}
	slog.Error("dispatch: a refusal was written with a code its API version does not answer",
		"code", code.String(), "version", int(version), "call_status", callStatus, "site", CallerSite())
	return internalPair(version)
}

// codePair is the name and status code answers with under version for a call that gives it
// callStatus, and whether the writer answers it so.
func codePair(version Version, code apicode.Code, callStatus int) (name string, status int, answers bool) {
	switch {
	case code.IsServer():
		return code.ServerName(), code.ServerStatus(), callStatus == 0
	case code.IsRelayed():
		name, status = code.RelayedName(), code.RelayedStatus()
		return name, status, callStatus == 0 && apicode.IsValidCodeShape(name) && status >= 100 && status <= 599
	case code.IsFrame() || code.IsZero():
		return "", 0, false
	}
	switch version {
	case V1:
		name, status, answers = code.V1Name(), code.V1Status(), code.InV1()
	case V2:
		name, status, answers = code.Name(), code.Status(), code.InV2()
	}
	if code.StatusFromCall() {
		status = callStatus
	}
	return name, status, answers && code.StatusFromCall() == (callStatus != 0)
}

// internalPair is what a refusal the writer cannot send as asked is written as: INTERNAL 500 of
// the version (a version this package does not know answers as /api/v1 does), the code
// apicode.InternalError and no call status.
func internalPair(version Version) (name string, status int, rendered apicode.Code, renderedCallStatus int) {
	internal := apicode.InternalError
	if version == V2 {
		return internal.Name(), internal.Status(), internal, 0
	}
	return internal.V1Name(), internal.V1Status(), internal, 0
}
