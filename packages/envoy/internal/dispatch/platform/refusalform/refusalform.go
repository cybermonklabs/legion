// Package refusalform holds the forms in which Dispatch writes a refusal, and the plain body. It stands apart from
// package apirefusal, whose writers read a database error, so that a route's declaration and its document name a form
// without reaching the database driver.
package refusalform

import (
	"mime"
	"net/http"
	"strconv"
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
	// body's members behind type, title, status and detail (apirefusal.ProblemOf).
	V2Problem Form = 3
	// V2Cases answers as V2Problem does, at a route that follows the cases
	// (core.ApiRoute.FollowsTheCases): a code that has a partner (apicode.Code.Partner) goes out with the
	// partner's name and status.
	V2Cases Form = 4
)

// Problem reports whether a refusal in form f is an RFC 9457 problem.
func (f Form) Problem() bool { return f == V2Problem || f == V2Cases }

// Kept is the form in which an address of form f sends a refusal that was kept for a repeat: f
// without the partners of V2Cases, since a repeat gets the code that was given first.
func (f Form) Kept() Form {
	if f == V2Cases {
		return V2Problem
	}
	return f
}

// Names is the plain form of the API whose names and statuses f answers with: V2 for each /api/v2
// form, and f itself for every other.
func (f Form) Names() Form {
	if f.Problem() {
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
	case V2Cases:
		return "v2-cases"
	}
	return "form " + strconv.Itoa(int(f))
}

// ContentType is the Content-Type of a refusal written in form f: an RFC 9457 problem's where f is
// one (Problem), and application/json for every other form.
func (f Form) ContentType() string {
	if f.Problem() {
		return ProblemContentType
	}
	return "application/json"
}

// ProblemContentType is the Content-Type of a refusal that is a problem (Form.Problem).
const ProblemContentType = "application/problem+json"

// IsProblem reports whether header names ProblemContentType, with or without parameters after it.
func IsProblem(header http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && mediaType == ProblemContentType
}

// InvocationStepsMember is the member under which the refusal of a keyed /api/v2 write in form f
// carries the steps of the request's invocation: invocation_steps in a problem, whose own steps
// member is the steps of a refused write of several (dispatchwire.ProblemStep), and steps in every
// other form.
func InvocationStepsMember(f Form) string {
	if f.Problem() {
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

// ProblemHeaderMembers is the members of an RFC 9457 problem's header, in the order
// apirefusal.ProblemOf writes them before the members of the body it is given, which may hold none of them.
func ProblemHeaderMembers() [4]string {
	return [4]string{"type", "title", "status", "detail"}
}
