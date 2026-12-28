package native

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

const (
	notCanonical         = "not the one text of what it holds"
	tokenAnswerScopeRule = "a canonical scope"
	tokenAnswerOwnerRule = "a session's owner"
)

// TokenAnswer is the authority of a session's token: the object that the broker writes into the
// token's answer and into its introspection. ContextID hashes all of it but ApproveOnly. Projects
// holds each project key once, in the order of their bytes. Owner is "" where the session has none,
// and its text then has no owner. BindingGeneration is 0 where the session has no binding.
//
// OnBehalfOf is who stands behind the token: person:<person>, service:<service>,
// consented:<person>:<sign-in>, or RoleServiceOnBehalfOf for a program that sends as itself. It is
// one opaque text, which a reader only compares, and personal data, which no log line, metric or
// error holds.
//
// Its text is one JSON object with no white space, with the members scope, read_only, approve_only,
// projects, owner, binding_generation and on_behalf_of in this order. One authority has one text.
type TokenAnswer struct {
	Scope             string
	ReadOnly          bool
	ApproveOnly       bool
	Projects          []string
	Owner             string
	BindingGeneration uint64
	OnBehalfOf        string
}

// Authority is the part of a that a context id binds.
func (a TokenAnswer) Authority() ContextAuthority {
	return NewContextAuthority(a.Scope, a.ReadOnly, a.Projects, a.Owner, a.BindingGeneration, a.OnBehalfOf)
}

// ContextID is the id of the authorization context that a gives session sid. ApproveOnly is no
// input of it.
func (a TokenAnswer) ContextID(sid string) (string, error) {
	return ContextID(sid, a.Authority())
}

// MarshalJSON writes a as EncodeTokenAnswer does.
func (a TokenAnswer) MarshalJSON() ([]byte, error) {
	return EncodeTokenAnswer(a)
}

// UnmarshalJSON reads the members that DecodeTokenAnswer reads, by their values: it is for an
// authority inside another text, such as the answer to a sign-in, whose escapes, white space and
// order are the matter of the program that wrote it. It refuses a missing, unknown, doubled or
// malformed member.
func (a *TokenAnswer) UnmarshalJSON(data []byte) error {
	r := readRecord("token answer", data, 0)
	read := readTokenAnswer(r)
	if r.failed() == nil {
		if name, doubled := doubledMember(data); doubled {
			r.fail("field %s stands twice", name)
		}
	}
	if err := r.failed(); err != nil {
		return err
	}
	*a = read
	return nil
}

func doubledMember(object []byte) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(object))
	_, _ = decoder.Token()
	seen := map[string]bool{}
	for decoder.More() {
		token, _ := decoder.Token()
		name, _ := token.(string)
		if seen[name] {
			return name, true
		}
		seen[name] = true
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			break
		}
	}
	return "", false
}

func appendTokenAnswer(dst []byte, a TokenAnswer) []byte {
	dst = append(dst, `{"scope":`...)
	dst = appendJSONString(dst, a.Scope)
	dst = append(dst, `,"read_only":`...)
	dst = strconv.AppendBool(dst, a.ReadOnly)
	dst = append(dst, `,"approve_only":`...)
	dst = strconv.AppendBool(dst, a.ApproveOnly)
	dst = append(dst, `,"projects":[`...)
	for i, project := range a.Projects {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendJSONString(dst, project)
	}
	dst = append(dst, ']')
	if a.Owner != "" {
		dst = append(dst, `,"owner":`...)
		dst = appendJSONString(dst, a.Owner)
	}
	dst = append(dst, `,"binding_generation":`...)
	dst = strconv.AppendUint(dst, a.BindingGeneration, 10)
	dst = append(dst, `,"on_behalf_of":`...)
	dst = appendJSONString(dst, a.OnBehalfOf)
	return append(dst, '}')
}

// EncodeTokenAnswer is the text of a, which DecodeTokenAnswer takes back. It refuses an answer that
// the decoder refuses, an unsorted project list among them. The broker writes one for each token of
// an introspection, so it checks the values and does not read its own text back.
func EncodeTokenAnswer(a TokenAnswer) ([]byte, error) {
	if fault := tokenAnswerFault(a); fault != "" {
		return nil, fmt.Errorf("native: token answer: %s", fault)
	}
	size := len(`{"scope":"","read_only":false,"approve_only":false,"projects":[],"owner":"","binding_generation":9007199254740991,"on_behalf_of":""}`) +
		len(a.Scope) + len(a.Owner) + len(a.OnBehalfOf)
	for _, project := range a.Projects {
		size += len(project) + len(`"",`)
	}
	return appendTokenAnswer(make([]byte, 0, size), a), nil
}

func tokenAnswerFault(a TokenAnswer) string {
	if !validTokenAnswerScope(a.Scope) {
		return "scope is not " + tokenAnswerScopeRule
	}
	for i, project := range a.Projects {
		if fault := nextProjectFault(a.Projects[:i], project); fault != "" {
			return fault
		}
	}
	switch {
	case a.BindingGeneration > JSONSequenceMax:
		return "binding_generation is not a whole number from 0 to " + strconv.FormatUint(JSONSequenceMax, 10)
	case !ValidOnBehalfOf(a.OnBehalfOf):
		return "on_behalf_of is not " + onBehalfOfRule
	case a.Owner != "" && !ValidContextOwner(a.Owner):
		return "owner is not " + tokenAnswerOwnerRule
	}
	return ""
}

func validTokenAnswerScope(scope string) bool {
	return len(scope) <= TokenAnswerScopeMaxBytes && visibleASCII.MatchString(scope)
}

func nextProjectFault(before []string, project string) string {
	switch {
	case !projectKeyPattern.MatchString(project):
		return "projects holds no project key"
	case len(before) > 0 && before[len(before)-1] >= project:
		return "projects is not sorted and unique"
	}
	return ""
}

// DecodeTokenAnswer reads a token's authority. It refuses a missing, unknown or malformed member and
// any text but the one that EncodeTokenAnswer writes for what it holds.
func DecodeTokenAnswer(data []byte) (TokenAnswer, error) {
	r := readRecord("token answer", data, 0)
	a := readTokenAnswer(r)
	if r.failed() == nil && !bytes.Equal(appendTokenAnswer(make([]byte, 0, len(data)), a), data) {
		r.fail(notCanonical)
	}
	if err := r.failed(); err != nil {
		return TokenAnswer{}, err
	}
	return a, nil
}

func readTokenAnswer(r *recordReader) TokenAnswer {
	r.keys([]string{"scope", "read_only", "approve_only", "projects", "binding_generation", "on_behalf_of"}, "owner")
	a := TokenAnswer{
		Scope:             r.matching("scope", validTokenAnswerScope, tokenAnswerScopeRule),
		ReadOnly:          r.boolean("read_only"),
		ApproveOnly:       r.boolean("approve_only"),
		Projects:          readProjects(r, math.MaxInt),
		BindingGeneration: r.integer("binding_generation", JSONSequenceMax),
		OnBehalfOf:        r.matching("on_behalf_of", ValidOnBehalfOf, onBehalfOfRule),
	}
	if r.has("owner") {
		a.Owner = r.matching("owner", ValidContextOwner, tokenAnswerOwnerRule)
	}
	return a
}

func readProjects(r *recordReader, max int) []string {
	if r.failed() != nil {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(r.fields["projects"]))
	if open, _ := decoder.Token(); open != json.Delim('[') {
		r.fail("projects is not a list")
		return nil
	}
	projects := []string{}
	for decoder.More() {
		var project string
		switch {
		case len(projects) == max:
			r.fail("projects holds more than %d keys", max)
		case decoder.Decode(&project) != nil:
			r.fail("projects holds no project key")
		default:
			if fault := nextProjectFault(projects, project); fault != "" {
				r.fail("%s", fault)
			}
		}
		if r.failed() != nil {
			return nil
		}
		projects = append(projects, project)
	}
	return projects
}
