package native

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// The fields of a session's token answer that the native library reads are one JSON object,
// fields in this order: admission_profile and admission_profile_version, the profile's name and
// version, each visible ASCII as a transfer key's target profile is; scope, the canonical scope,
// visible ASCII; read_only; approve_only, true for the token the broker mints for a person's
// approve grant, which the verifier reads as approve-only (ciphertoken.Caller.ApproveOnly);
// projects, project keys each once and in bytewise order, empty for a token of no project; owner,
// the session's owner (ValidContextOwner), left out where the session has none; and
// binding_generation, the session's binding generation, a whole number from 0 to JSONSequenceMax,
// 0 where it has no binding, in every answer. The decoder takes only the text the encoder writes
// (it encodes what it read and refuses an input that differs from that text), so an unsorted list
// and a project named twice are refused rather than read as the set they name, an answer with no
// binding_generation and one with "owner":"" are refused, and one answer has one text. The
// TypeScript twin is decodeTokenAnswer in packages/contracts/src/envoy-native-token.ts, and both
// run fixtures/envoy-native/token-answer.json.

// notCanonical is the refusal of text whose fields a decoder read but which is not the text its
// writer gives them.
const notCanonical = "not the one text of what it holds"

// TokenAnswer is the fields of a session's token answer that the native library reads: the
// admission profile its host picks a transport by, the canonical scope, ReadOnly, Projects, Owner
// and BindingGeneration that the session's context id binds (Authority), and ApproveOnly, which
// the context id does not bind. ScopePermits reads Scope, ReadOnly, ApproveOnly and Projects.
type TokenAnswer struct {
	AdmissionProfile        string
	AdmissionProfileVersion string
	Scope                   string
	ReadOnly                bool
	ApproveOnly             bool
	// Projects is the token's project keys, each once and in bytewise order.
	Projects []string
	// Owner is the session's owner, "" where it has none, which the text leaves out.
	Owner string
	// BindingGeneration is the session's binding generation, 0 where it has no binding.
	BindingGeneration uint64
}

// Authority is the authority a's context id binds: its scope, ReadOnly, Projects, Owner and
// BindingGeneration. It is the one place a token answer becomes an authority.
func (a TokenAnswer) Authority() ContextAuthority {
	return NewContextAuthority(a.Scope, a.ReadOnly, a.Projects, a.Owner, a.BindingGeneration)
}

// ContextID is the id of the authorization context a gives session sid: ContextID of its
// Authority. ApproveOnly is no input of it.
func (a TokenAnswer) ContextID(sid string) (string, error) {
	return ContextID(sid, a.Authority())
}

// appendTokenAnswer appends the text of a, whatever its values.
func appendTokenAnswer(dst []byte, a TokenAnswer) []byte {
	dst = append(dst, `{"admission_profile":`...)
	dst = AppendJSONString(dst, a.AdmissionProfile)
	dst = append(dst, `,"admission_profile_version":`...)
	dst = AppendJSONString(dst, a.AdmissionProfileVersion)
	dst = append(dst, `,"scope":`...)
	dst = AppendJSONString(dst, a.Scope)
	dst = append(dst, `,"read_only":`...)
	dst = strconv.AppendBool(dst, a.ReadOnly)
	dst = append(dst, `,"approve_only":`...)
	dst = strconv.AppendBool(dst, a.ApproveOnly)
	dst = append(dst, `,"projects":[`...)
	for i, project := range a.Projects {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = AppendJSONString(dst, project)
	}
	dst = append(dst, ']')
	if a.Owner != "" {
		dst = append(dst, `,"owner":`...)
		dst = AppendJSONString(dst, a.Owner)
	}
	dst = append(dst, `,"binding_generation":`...)
	dst = strconv.AppendUint(dst, a.BindingGeneration, 10)
	return append(dst, '}')
}

// EncodeTokenAnswer is the JSON text of a, which DecodeTokenAnswer takes back. It refuses an answer
// the decoder refuses, an unsorted project list among them.
func EncodeTokenAnswer(a TokenAnswer) ([]byte, error) {
	raw := appendTokenAnswer(nil, a)
	if _, err := DecodeTokenAnswer(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeTokenAnswer reads the fields of a token answer, refusing an answer the library must not
// act on: text CheckJSONText refuses, not a JSON object, a missing, unknown or malformed field, a
// profile, version or scope that is not visible ASCII within its bound, a project that is no
// project key, a project list out of bytewise order or naming a project twice, an owner that is no
// session owner, a binding generation that is no whole number from 0 to JSONSequenceMax, and any
// text but the one EncodeTokenAnswer writes for what it holds.
func DecodeTokenAnswer(data []byte) (TokenAnswer, error) {
	r := readRecord("token answer", data, 0)
	r.keys([]string{"admission_profile", "admission_profile_version", "scope", "read_only", "approve_only", "projects", "binding_generation"}, "owner")
	a := TokenAnswer{
		AdmissionProfile:        r.visibleText("admission_profile", TokenAnswerAdmissionProfileMaxBytes, "an admission profile's name"),
		AdmissionProfileVersion: r.visibleText("admission_profile_version", TokenAnswerAdmissionProfileVersionMaxBytes, "an admission profile's version"),
		Scope:                   r.visibleText("scope", TokenAnswerScopeMaxBytes, "a canonical scope"),
		ReadOnly:                r.boolean("read_only"),
		ApproveOnly:             r.boolean("approve_only"),
		BindingGeneration:       r.integer("binding_generation", JSONSequenceMax),
	}
	if r.has("owner") {
		a.Owner = r.matching("owner", ValidContextOwner, "a session's owner")
	}
	values := r.array("projects")
	a.Projects = make([]string, 0, len(values))
	for i, value := range values {
		var project string
		if IsJSONNull(value) || json.Unmarshal(value, &project) != nil || !projectKeyPattern.MatchString(project) {
			r.fail("projects[%d] is no project key", i)
			break
		}
		if i > 0 && project <= a.Projects[i-1] {
			r.fail("projects are not each once and in bytewise order")
			break
		}
		a.Projects = append(a.Projects, project)
	}
	if r.failed() == nil && !bytes.Equal(appendTokenAnswer(make([]byte, 0, len(data)), a), data) {
		r.fail(notCanonical)
	}
	if err := r.failed(); err != nil {
		return TokenAnswer{}, err
	}
	return a, nil
}
