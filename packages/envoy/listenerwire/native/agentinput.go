package native

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// The daemon's agent-input family, notifications.legion.<token>.input.v1.<sid>.<kind>, and the
// origin a library gives its host for each copy: the twins of agentInputSubject,
// parseAgentInputSubject and readNativeOrigin in packages/contracts
// (src/envoy-native-subjects.ts), which fixtures/envoy-native/agent-input.json holds both to. The
// family's project reads from the notifications.legion.> row of contracts.SubjectProject, which
// gains no row for it.

// AgentInput is one agent input's subject read back: the daemon's project token and the project
// it names, the addressed session, the kind and the version.
type AgentInput struct {
	Token   string
	Project string
	Session string
	Kind    string
	Version string
}

// AgentInputParse is what ParseAgentInputSubject read: Class is AgentInputInFamily, with Input the
// input; AgentInputMalformed, with Reason the first AgentInputMalformed* reason found; or
// AgentInputOutside.
type AgentInputParse struct {
	Class  string
	Input  AgentInput
	Reason string
}

// AgentInputSubject is the subject of one daemon instruction or control. The token must name a
// project (the daemon's LegionProjectToken of a project key), sid must be a session id of the
// native path and kind one of AgentInputInstruction and AgentInputControl.
func AgentInputSubject(token, sid, kind string) (string, error) {
	if _, ok := legionTokenProject(token); !ok {
		return "", fmt.Errorf("native: %q is not a token that names a project", token)
	}
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	if !slices.Contains(agentInputKinds, kind) {
		return "", fmt.Errorf("native: %q is not an agent-input kind", kind)
	}
	return legionTopicPrefix + token + "." + subjectspec.AgentInputSegment + "." + subjectspec.AgentInputVersion + "." + sid + "." + kind, nil
}

// ParseAgentInputSubject reads subject against the agent-input family. A subject under the
// family's prefix, notifications.legion.<token>.input. followed by at least one more token, is one
// of the family only when it is exactly <token>.input.v1.<sid>.<kind> with a token that names a
// project, a session id and a known kind; any other subject under the prefix is malformed, with the
// first reason found, in the order of the AgentInputMalformed* constants. Every other subject is
// outside the family, notifications.legion.infra.state among them.
func ParseAgentInputSubject(subject string) AgentInputParse {
	if !strings.HasPrefix(subject, legionTopicPrefix) {
		return AgentInputParse{Class: subjectspec.AgentInputOutside}
	}
	// The prefix is two tokens, which hold no dot, so the split's first two are its own.
	tokens := strings.Split(subject, ".")
	if len(tokens) < 5 || tokens[3] != subjectspec.AgentInputSegment {
		return AgentInputParse{Class: subjectspec.AgentInputOutside}
	}
	malformed := func(reason string) AgentInputParse {
		return AgentInputParse{Class: subjectspec.AgentInputMalformed, Reason: reason}
	}
	token := tokens[2]
	switch token {
	case "":
		return malformed(subjectspec.AgentInputMalformedEmptyToken)
	case "*", ">":
		return malformed(subjectspec.AgentInputMalformedWildcardToken)
	case noProject:
		return malformed(subjectspec.AgentInputMalformedProjectLessToken)
	}
	project, ok := legionTokenProject(token)
	if !ok {
		return malformed(subjectspec.AgentInputMalformedTokenNamesNoProject)
	}
	rest := tokens[4:]
	if len(rest) != 3 {
		return malformed(subjectspec.AgentInputMalformedTokenCount)
	}
	version, session, kind := rest[0], rest[1], rest[2]
	switch {
	case version != subjectspec.AgentInputVersion:
		return malformed(subjectspec.AgentInputMalformedUnsupportedVersion)
	case !ValidNativeSessionID(session):
		return malformed(subjectspec.AgentInputMalformedInvalidSession)
	case !slices.Contains(agentInputKinds, kind):
		return malformed(subjectspec.AgentInputMalformedUnknownKind)
	}
	return AgentInputParse{Class: subjectspec.AgentInputInFamily, Input: AgentInput{
		Token: token, Project: project, Session: session, Kind: kind, Version: version,
	}}
}

// Origin is the verified origin a library gives the host for one copy: the origin subject and
// project fan-out wrote (Envoy-Origin-Subject and Envoy-Origin-Project), and, for the agent-input
// family alone, the parsed input; AgentInput is nil for every other family.
type Origin struct {
	Subject    string
	Project    string
	AgentInput *AgentInput
}

// AgentInputRefusal is the permanent refusal, AgentInputRefused, of a family copy the host must not
// handle, with its case: one of the AgentInputRefusal* constants.
type AgentInputRefusal struct {
	Case string
}

func (r *AgentInputRefusal) Error() string {
	return subjectspec.AgentInputRefused + ": " + r.Case
}

// ReadOrigin is the origin of one accepted copy, read from the mailbox subject its frame names,
// its origin subject and project, and the session receiving it; or an *AgentInputRefusal for a
// family copy the host must not handle. A subject outside the family is ordinary input whatever
// its body says. A subject under the family's prefix is refused when it comes from a role mailbox,
// when it does not parse (an unsupported version or kind, or any other malformed subject), when it
// addresses another session and when its origin project is not its token's, in that order.
func ReadOrigin(mailboxSubject, originSubject, originProject, session string) (Origin, error) {
	parsed := ParseAgentInputSubject(originSubject)
	refused := func(refusal string) (Origin, error) {
		return Origin{}, &AgentInputRefusal{Case: refusal}
	}
	switch {
	case parsed.Class == subjectspec.AgentInputOutside:
		return Origin{Subject: originSubject, Project: originProject}, nil
	case strings.HasPrefix(mailboxSubject, subjectspec.RoleMailboxPrefix):
		return refused(subjectspec.AgentInputRefusalRoleMailbox)
	case parsed.Class == subjectspec.AgentInputMalformed:
		if parsed.Reason == subjectspec.AgentInputMalformedUnsupportedVersion || parsed.Reason == subjectspec.AgentInputMalformedUnknownKind {
			return refused(subjectspec.AgentInputRefusalUnsupportedVersionOrKind)
		}
		return refused(subjectspec.AgentInputRefusalMalformed)
	case parsed.Input.Session != session:
		return refused(subjectspec.AgentInputRefusalOtherSession)
	case parsed.Input.Project != originProject:
		return refused(subjectspec.AgentInputRefusalProjectMismatch)
	}
	input := parsed.Input
	return Origin{Subject: originSubject, Project: originProject, AgentInput: &input}, nil
}
