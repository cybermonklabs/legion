package native

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// CanonicalScope is the authority that a verified credential grants, in the form that a context
// id hashes.
type CanonicalScope struct {
	Scope             string   `json:"scope"`
	ReadOnly          bool     `json:"read_only"`
	ApproveOnly       bool     `json:"approve_only"`
	Projects          []string `json:"projects"`
	Owner             string   `json:"owner"`
	BindingGeneration uint64   `json:"binding_generation"`
}

// MaySend reports whether the scope permits a role send; a read-only, approve-only, none or
// results scope reads a role but sends nothing. Authentication does not imply it.
func (s CanonicalScope) MaySend() bool {
	return slices.Contains([]string{RoleScopeNamed, RoleScopePerson, RoleScopeConsented, RoleScopePublic, RoleScopeAll}, s.Scope) && !s.ReadOnly && !s.ApproveOnly
}

// VerifiedDelegatedCaller holds the selected verified fields of a caller, and never a whole
// credential or an embedded caller, so a delegation cannot delegate again.
type VerifiedDelegatedCaller struct {
	Kind     string         `json:"kind"`
	Identity string         `json:"identity"`
	Session  string         `json:"session"`
	Process  string         `json:"process"`
	Scope    CanonicalScope `json:"scope"`
}

// RoleRequestAuthority is the scope metadata of a role service request: a direct caller's scope,
// or a listener's ceiling with the session that it delegates, if any.
type RoleRequestAuthority struct {
	Scope     *CanonicalScope          `json:"scope,omitempty"`
	Ceiling   *CanonicalScope          `json:"ceiling,omitempty"`
	Delegated *VerifiedDelegatedCaller `json:"delegated,omitempty"`
}

// RoleServiceCaller is the identity that a request subject states. ContextID is set exactly for a
// session or a listener.
type RoleServiceCaller struct {
	Kind      string
	Identity  string
	ContextID string
}

// RoleActionHolder is the holder that a legacy action observed before its execution.
type RoleActionHolder struct {
	Session     string
	Process     string
	HolderState string
}

// RoleSendHolder is the holder that a send answer names, with its epoch pair.
type RoleSendHolder struct {
	Session          string
	Process          string
	HolderGeneration uint64
	HolderEpoch      uint64
	HolderState      string
}

// RoleSendRequest is a role send. Its envelope bytes are carried unchanged.
type RoleSendRequest struct {
	PublicationID string
	Role          string
	Project       string
	Envelope      []byte
	DeliveryMode  string
	Authority     RoleRequestAuthority
}

// RoleSendAnswer is a role send's answer.
type RoleSendAnswer struct {
	PublicationID string
	Outcome       string
	Reason        string
	Sequence      uint64
	Holder        *RoleSendHolder
	RetryAfterMS  uint64
}

// RoleExecuteRequest asks a trusted listener to run one recorded legacy action. Every field is
// immutable across the action's attempts, apart from NonceSuffix and so MsgID after a
// pre-emption. MessageID is the recorded id, and MsgID the id to publish under.
type RoleExecuteRequest struct {
	AdmissionKey      string
	Generation        uint64
	PublicationID     string
	Role              string
	Project           string
	OriginSubject     string
	PublicationDigest string
	StatedSender      string
	SenderKind        string
	CreatedAt         time.Time
	Deadline          time.Time
	Kind              string
	Target            string
	Envelope          []byte
	MessageID         string
	MsgID             string
	DeliveryMode      string
	Holder            *RoleActionHolder
	IDForm            string
	NonceSuffix       string
}

// RoleExecutionCopy names the stored copy that settles an action.
type RoleExecutionCopy struct {
	StreamID  string
	Sequence  uint64
	StoredAt  time.Time
	KeepUntil time.Time
}

// RoleCompletionRequest is a listener's evidence about one execution. Binding holds the bytes of
// rolelease.EncodeFenceBinding, which the service decodes with the core's own codec.
type RoleCompletionRequest struct {
	Action      RoleExecuteRequest
	Outcome     string
	Copy        *RoleExecutionCopy
	Binding     []byte
	DuplicateAt time.Time
	Nonce       string
	Authority   RoleRequestAuthority
}

// RoleCompletionAnswer is the service's answer to a completion.
type RoleCompletionAnswer struct {
	Outcome string
}

var roleServiceVerbPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

var roleOwnerPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

var roleScopeFields = []string{"scope", "read_only", "approve_only", "projects", "owner", "binding_generation"}

var roleHolderStates = []string{"live", "unresponsive", "gone"}

var roleActionHolderStates = []string{"live", "unresponsive", "gone", "stopped"}

var roleSendingKinds = []string{RoleCallerSession, RoleCallerDispatch, RoleCallerDaemon, RoleCallerOperator}

var roleExecuteFields = []string{
	"protocol", "admission_key", "generation", "publication_id", "role", "project",
	"origin_subject", "publication_digest", "stated_sender", "sender_kind", "created_at",
	"deadline", "kind", "target", "envelope", "message_id", "msg_id", "delivery_mode",
	"holder", "id_form", "nonce_suffix",
}

func roleCallerSuffix(kind, identity, contextID string) (string, error) {
	if !slices.Contains(roleCallerKinds, kind) || !ValidSubjectToken(identity) ||
		kind == RoleCallerSession && !ValidNativeSessionID(identity) {
		return "", fmt.Errorf("native: %q %q is no role service caller", kind, identity)
	}
	if kind == RoleCallerSession || kind == RoleCallerListener {
		if !ValidContextID(contextID) {
			return "", fmt.Errorf("native: a %s caller's subject ends in its context id", kind)
		}
		return kind + "." + identity + "." + contextID, nil
	}
	if contextID != "" {
		return "", fmt.Errorf("native: a %s caller's subject has no context id", kind)
	}
	return kind + "." + identity, nil
}

// RoleServiceSubject is envoy.roles.v1.<verb>.<kind>.<identity>, followed by the context id of a
// session or a listener.
func RoleServiceSubject(verb, kind, identity, contextID string) (string, error) {
	if !roleServiceVerbPattern.MatchString(verb) {
		return "", fmt.Errorf("native: %q is no role service verb", verb)
	}
	suffix, err := roleCallerSuffix(kind, identity, contextID)
	if err != nil {
		return "", err
	}
	return bounded(RoleServicePrefix + verb + "." + suffix)
}

// RoleReadSubject is a caller's lease read subject.
func RoleReadSubject(kind, identity, contextID string) (string, error) {
	return RoleServiceSubject(RoleReadVerb, kind, identity, contextID)
}

// RoleSendSubject is a caller's role send subject.
func RoleSendSubject(kind, identity, contextID string) (string, error) {
	return RoleServiceSubject(RoleSendVerb, kind, identity, contextID)
}

// RoleCompletionSubject is the subject on which a listener reports an execution.
func RoleCompletionSubject(listenerID, cctx string) (string, error) {
	return RoleServiceSubject(RoleCompleteVerb, RoleCallerListener, listenerID, cctx)
}

// RoleServiceReplyPrefix is a caller's own reply prefix, which each of its replies extends.
func RoleServiceReplyPrefix(kind, identity, contextID string) (string, error) {
	suffix, err := roleCallerSuffix(kind, identity, contextID)
	if err != nil {
		return "", err
	}
	return bounded(inboxRoot + suffix)
}

// ParseRoleServiceSubject reads the verb and caller of a subject that RoleServiceSubject builds.
func ParseRoleServiceSubject(subject string) (verb string, caller RoleServiceCaller, ok bool) {
	rest, ok := strings.CutPrefix(subject, RoleServicePrefix)
	if !ok {
		return "", RoleServiceCaller{}, false
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 && len(parts) != 4 {
		return "", RoleServiceCaller{}, false
	}
	caller = RoleServiceCaller{Kind: parts[1], Identity: parts[2]}
	if len(parts) == 4 {
		caller.ContextID = parts[3]
	}
	built, err := RoleServiceSubject(parts[0], caller.Kind, caller.Identity, caller.ContextID)
	if err != nil || built != subject {
		return "", RoleServiceCaller{}, false
	}
	return parts[0], caller, true
}

// ValidRoleServiceReply reports whether reply is a literal subject under caller's own reply prefix.
// It applies where the original reply is visible, before any import rewrites it.
func ValidRoleServiceReply(reply string, caller RoleServiceCaller) bool {
	prefix, err := RoleServiceReplyPrefix(caller.Kind, caller.Identity, caller.ContextID)
	return err == nil && strings.HasPrefix(reply, prefix+".") && roleLiteralSubject(reply)
}

func roleLiteralSubject(subject string) bool {
	if subject == "" || len(subject) > SubjectMaxBytes {
		return false
	}
	for token := range strings.SplitSeq(subject, ".") {
		if !ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

func readRoleScope(r *recordReader) CanonicalScope {
	r.keys(roleScopeFields)
	scope := CanonicalScope{
		Scope:       r.word("scope", roleScopeKinds),
		ReadOnly:    r.boolean("read_only"),
		ApproveOnly: r.boolean("approve_only"),
		Owner: r.matching("owner", func(value string) bool {
			return value == "" || roleOwnerPattern.MatchString(value)
		}, "an owner"),
		BindingGeneration: r.integer("binding_generation", JSONSequenceMax),
	}
	values := r.array("projects")
	scope.Projects = make([]string, 0, len(values))
	for _, value := range values {
		var project string
		if json.Unmarshal(value, &project) != nil || !projectKeyPattern.MatchString(project) {
			r.fail("projects holds no project key")
		}
		if n := len(scope.Projects); n > 0 && scope.Projects[n-1] >= project {
			r.fail("projects is not sorted and unique")
		}
		scope.Projects = append(scope.Projects, project)
	}
	return scope
}

func readRoleDelegated(r *recordReader) VerifiedDelegatedCaller {
	r.keys([]string{"kind", "identity", "session", "process", "scope"})
	caller := VerifiedDelegatedCaller{
		Kind:     r.word("kind", roleSendingKinds),
		Identity: r.matching("identity", ValidSubjectToken, "one identity token"),
		Session:  r.text("session", LegacySessionIDMaxBytes, false),
		Process:  r.text("process", PresenceClientInstanceIDMaxBytes, false),
		Scope:    readRoleScope(r.object("scope", r.fields["scope"])),
	}
	switch {
	case caller.Kind == RoleCallerSession && (!ValidNativeSessionID(caller.Session) || caller.Identity != caller.Session):
		r.fail("the session does not match the caller's identity")
	case caller.Kind != RoleCallerSession && caller.Session != "":
		r.fail("a %s caller names a session", caller.Kind)
	}
	return caller
}

func readRoleAuthority(r *recordReader) RoleRequestAuthority {
	r.keys(nil, "scope", "ceiling", "delegated")
	var authority RoleRequestAuthority
	if r.has("scope") {
		if r.has("ceiling") || r.has("delegated") {
			r.fail("a direct scope beside a listener's authority")
		}
		scope := readRoleScope(r.object("scope", r.fields["scope"]))
		authority.Scope = &scope
		return authority
	}
	if !r.has("ceiling") {
		r.fail("missing field scope or ceiling")
	}
	ceiling := readRoleScope(r.object("ceiling", r.fields["ceiling"]))
	authority.Ceiling = &ceiling
	if r.has("delegated") {
		delegated := readRoleDelegated(r.object("delegated", r.fields["delegated"]))
		authority.Delegated = &delegated
	}
	return authority
}

// DecodeRoleRequestAuthority strictly decodes scope metadata, such as a read's HeaderRoleAuthority.
func DecodeRoleRequestAuthority(raw []byte) (RoleRequestAuthority, error) {
	r := readRecord("role authority", raw, RoleAuthorityMaxBytes)
	authority := readRoleAuthority(r)
	if err := r.failed(); err != nil {
		return RoleRequestAuthority{}, err
	}
	return authority, nil
}

func canonicalRoleScope(scope *CanonicalScope) (*CanonicalScope, error) {
	if scope == nil {
		return nil, nil
	}
	if !utf8.ValidString(scope.Scope) || !utf8.ValidString(scope.Owner) {
		return nil, fmt.Errorf("native: role authority text is not UTF-8")
	}
	for _, project := range scope.Projects {
		if !utf8.ValidString(project) {
			return nil, fmt.Errorf("native: role authority project is not UTF-8")
		}
	}
	if scope.Projects != nil {
		return scope, nil
	}
	out := *scope
	out.Projects = []string{}
	return &out, nil
}

// EncodeRoleRequestAuthority encodes scope metadata that DecodeRoleRequestAuthority takes back.
func EncodeRoleRequestAuthority(authority RoleRequestAuthority) ([]byte, error) {
	var err error
	if authority.Scope, err = canonicalRoleScope(authority.Scope); err != nil {
		return nil, err
	}
	if authority.Ceiling, err = canonicalRoleScope(authority.Ceiling); err != nil {
		return nil, err
	}
	texts := []string(nil)
	if d := authority.Delegated; d != nil {
		scope, err := canonicalRoleScope(&d.Scope)
		if err != nil {
			return nil, err
		}
		delegated := *d
		delegated.Scope = *scope
		authority.Delegated = &delegated
		texts = []string{d.Kind, d.Identity, d.Session, d.Process}
	}
	body, err := encodeRecord(authority, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRoleRequestAuthority(body); err != nil {
		return nil, err
	}
	return body, nil
}

// ListenerContextID is a listener's cctx: the lowercase hex SHA-256 of the JSON array
// [RoleListenerContextDomain, id, scope, read_only, approve_only, projects, owner,
// binding_generation], whose domain keeps it apart from every session context id.
func ListenerContextID(identity string, ceiling CanonicalScope) (string, error) {
	if !ValidSubjectToken(identity) {
		return "", fmt.Errorf("native: listener identity %q is not one subject token", identity)
	}
	if _, err := EncodeRoleRequestAuthority(RoleRequestAuthority{Ceiling: &ceiling}); err != nil {
		return "", err
	}
	text := []byte{'['}
	text = appendJSONString(text, RoleListenerContextDomain)
	text = appendJSONString(append(text, ','), identity)
	text = appendJSONString(append(text, ','), ceiling.Scope)
	text = strconv.AppendBool(append(text, ','), ceiling.ReadOnly)
	text = strconv.AppendBool(append(text, ','), ceiling.ApproveOnly)
	text = append(text, ',', '[')
	for i, project := range ceiling.Projects {
		if i > 0 {
			text = append(text, ',')
		}
		text = appendJSONString(text, project)
	}
	text = appendJSONString(append(text, ']', ','), ceiling.Owner)
	text = strconv.AppendUint(append(text, ','), ceiling.BindingGeneration, 10)
	return plainDigest(string(append(text, ']'))), nil
}

// ValidateRoleAuthority proves the scope that a request states against the caller of its subject.
// A session's scope hashes to its context id and a listener's ceiling to its cctx. A trusted
// service's scope equals trustedScope, its configured authority. It proves authority only: the
// caller checks CanonicalScope.MaySend before an operation that writes. A delegation never
// exceeds its listener's ceiling.
func ValidateRoleAuthority(caller RoleServiceCaller, authority RoleRequestAuthority, trustedScope *CanonicalScope) (VerifiedDelegatedCaller, error) {
	refuse := func() (VerifiedDelegatedCaller, error) {
		return VerifiedDelegatedCaller{}, fmt.Errorf("native: the authority of %s %s does not match its verified context or configured scope", caller.Kind, caller.Identity)
	}
	if _, err := roleCallerSuffix(caller.Kind, caller.Identity, caller.ContextID); err != nil {
		return refuse()
	}
	body, err := EncodeRoleRequestAuthority(authority)
	if err != nil {
		return VerifiedDelegatedCaller{}, err
	}
	authority, err = DecodeRoleRequestAuthority(body)
	if err != nil {
		return VerifiedDelegatedCaller{}, err
	}
	if caller.Kind == RoleCallerListener {
		if authority.Ceiling == nil {
			return refuse()
		}
		ceiling := *authority.Ceiling
		if cctx, err := ListenerContextID(caller.Identity, ceiling); err != nil || cctx != caller.ContextID {
			return refuse()
		}
		if authority.Delegated == nil {
			return VerifiedDelegatedCaller{Kind: caller.Kind, Identity: caller.Identity, Scope: ceiling}, nil
		}
		delegated := *authority.Delegated
		if delegated.Scope.Scope == RoleScopeAll || delegated.Scope.MaySend() && !ceiling.MaySend() {
			return refuse()
		}
		for _, project := range delegated.Scope.Projects {
			if ceiling.Scope != RoleScopeAll && !slices.Contains(ceiling.Projects, project) {
				return refuse()
			}
		}
		return delegated, nil
	}
	if authority.Scope == nil {
		return refuse()
	}
	out := VerifiedDelegatedCaller{Kind: caller.Kind, Identity: caller.Identity, Scope: *authority.Scope}
	if caller.Kind == RoleCallerSession {
		scope := out.Scope
		ctx, err := ContextID(caller.Identity, scope.Scope, scope.ReadOnly, scope.Projects, scope.Owner, scope.BindingGeneration)
		if scope.Scope == RoleScopeAll || err != nil || ctx != caller.ContextID {
			return refuse()
		}
		out.Session = caller.Identity
		return out, nil
	}
	if trustedScope == nil {
		return refuse()
	}
	configured, err := EncodeRoleRequestAuthority(RoleRequestAuthority{Scope: trustedScope})
	if err != nil || !bytes.Equal(configured, body) {
		return refuse()
	}
	return out, nil
}

func readRoleEnvelope(r *recordReader) []byte {
	var body string
	if !r.decode("envelope", &body, "an envelope string") {
		return nil
	}
	raw := []byte(body)
	if statedEnvelopeFields(raw) == nil {
		r.fail("envelope is not a supported envelope")
	}
	return raw
}

func readRoleProject(r *recordReader) (string, string) {
	var role, project string
	r.decode("role", &role, "a role")
	r.decode("project", &project, "a project")
	if _, err := RoleMailboxSubject(project, role); err != nil {
		r.fail("%v", err)
	}
	return role, project
}

var roleClaimNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func roleClaimOwnProject(name string) string {
	rest, found := strings.CutPrefix(name, "legion-")
	if !found {
		return noProject
	}
	token, after, found := strings.Cut(rest, "-")
	if !found || after == "" {
		return noProject
	}
	if project, ok := legionTokenProject(token); ok {
		return project
	}
	return noProject
}

func validRoleClaimKey(project, key string) bool {
	if project != noProject && !projectKeyPattern.MatchString(project) {
		return false
	}
	name := key
	if prefix, rest, found := strings.Cut(key, "."); found {
		if (prefix != noProject && !projectKeyPattern.MatchString(prefix)) || rest == "" || strings.Contains(rest, ".") || prefix != project {
			return false
		}
		name = rest
	}
	if !roleClaimNamePattern.MatchString(name) {
		return false
	}
	own := roleClaimOwnProject(name)
	if own != noProject && own != project {
		return false
	}
	wantKey := name
	if project != own {
		wantKey = project + "." + name
	}
	if key != wantKey {
		return false
	}
	_, err := RoleMailboxSubject(project, name)
	return err == nil
}

func readExecuteRoleProject(r *recordReader) (string, string) {
	var role, project string
	r.decode("role", &role, "a role claim key")
	r.decode("project", &project, "a project")
	if r.failed() == nil && !validRoleClaimKey(project, role) {
		r.fail("role %q is not a canonical role claim key of project %q", role, project)
	}
	return role, project
}

// DecodeRoleSendRequest strictly decodes a role send.
func DecodeRoleSendRequest(raw []byte) (RoleSendRequest, error) {
	r := readRecord("role send request", raw, RoleServiceRequestMaxBytes)
	r.keys([]string{"publication_id", "role", "project", "envelope", "delivery_mode", "authority"})
	request := RoleSendRequest{
		PublicationID: r.text("publication_id", RoleServiceTextMaxBytes, true),
		Envelope:      readRoleEnvelope(r),
		DeliveryMode:  r.word("delivery_mode", roleDeliveryModes),
		Authority:     readRoleAuthority(r.object("authority", r.fields["authority"])),
	}
	request.Role, request.Project = readRoleProject(r)
	if err := r.failed(); err != nil {
		return RoleSendRequest{}, err
	}
	return request, nil
}

// EncodeRoleSendRequest encodes a role send that DecodeRoleSendRequest takes back.
func EncodeRoleSendRequest(request RoleSendRequest) ([]byte, error) {
	authority, err := EncodeRoleRequestAuthority(request.Authority)
	if err != nil {
		return nil, err
	}
	body, err := encodeRecord(map[string]any{
		"publication_id": request.PublicationID,
		"role":           request.Role,
		"project":        request.Project,
		"envelope":       string(request.Envelope),
		"delivery_mode":  request.DeliveryMode,
		"authority":      json.RawMessage(authority),
	}, request.PublicationID, request.Role, request.Project, string(request.Envelope), request.DeliveryMode)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRoleSendRequest(body); err != nil {
		return nil, err
	}
	return body, nil
}

func readRoleActionHolder(r *recordReader) RoleActionHolder {
	r.keys([]string{"session", "process", "holder_state"})
	return RoleActionHolder{
		Session:     r.session("session"),
		Process:     r.text("process", PresenceClientInstanceIDMaxBytes, false),
		HolderState: r.word("holder_state", roleActionHolderStates),
	}
}

func readRoleSendHolder(r *recordReader) *RoleSendHolder {
	r.keys([]string{"session", "process", "holder_state", "holder_generation", "holder_epoch"})
	return &RoleSendHolder{
		Session:          r.session("session"),
		Process:          r.text("process", PresenceClientInstanceIDMaxBytes, false),
		HolderState:      r.word("holder_state", roleHolderStates),
		HolderGeneration: r.integer("holder_generation", JSONSequenceMax),
		HolderEpoch:      r.integer("holder_epoch", JSONSequenceMax),
	}
}

// DecodeRoleSendAnswer strictly decodes a send answer. A refusal keeps a reason that this build
// does not know, since it stays a refusal.
func DecodeRoleSendAnswer(raw []byte) (RoleSendAnswer, error) {
	r := readRecord("role send answer", raw, RoleServiceAnswerMaxBytes)
	answer := RoleSendAnswer{
		PublicationID: r.text("publication_id", RoleServiceTextMaxBytes, true),
		Outcome:       r.word("outcome", roleSendOutcomes),
	}
	required := []string{"publication_id", "outcome"}
	switch answer.Outcome {
	case RoleSendOutcomeDelivered, RoleSendOutcomeStored:
		required = append(required, "sequence")
		if answer.Outcome == RoleSendOutcomeDelivered {
			required = append(required, "holder")
			answer.Holder = readRoleSendHolder(r.object("holder", r.fields["holder"]))
		}
		r.keys(required)
		answer.Sequence = r.integerWithin("sequence", 1, JSONSequenceMax)
	case RoleSendOutcomeRefused:
		answer.Reason = r.text("reason", RoleServiceTextMaxBytes, true)
		required = append(required, "reason")
		if answer.Reason == RoleSendRefusalSessionStopped || answer.Reason == RoleSendRefusalHolderLapsed {
			required = append(required, "holder")
			answer.Holder = readRoleSendHolder(r.object("holder", r.fields["holder"]))
		}
		r.keys(required)
	case RoleSendOutcomeUnavailable:
		r.keys(append(required, "retry_after_ms"), "reason")
		if r.has("reason") {
			answer.Reason = r.word("reason", roleUnavailableReasons)
		}
		answer.RetryAfterMS = r.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		if answer.Reason != RoleUnavailableSenderRateLimited && answer.RetryAfterMS != 1000 {
			r.fail("retry_after_ms is not 1000")
		}
	}
	if err := r.failed(); err != nil {
		return RoleSendAnswer{}, err
	}
	return answer, nil
}

// EncodeRoleSendAnswer encodes a send answer. It refuses a refusal reason outside the contract.
func EncodeRoleSendAnswer(answer RoleSendAnswer) ([]byte, error) {
	if answer.Outcome == RoleSendOutcomeRefused && !slices.Contains(roleSendRefusals, answer.Reason) {
		return nil, fmt.Errorf("native: role send answer: %q is no refusal reason", answer.Reason)
	}
	wire := map[string]any{"publication_id": answer.PublicationID, "outcome": answer.Outcome}
	if answer.Reason != "" {
		wire["reason"] = answer.Reason
	}
	if answer.Sequence != 0 {
		wire["sequence"] = answer.Sequence
	}
	if answer.RetryAfterMS != 0 {
		wire["retry_after_ms"] = answer.RetryAfterMS
	}
	texts := []string{answer.PublicationID}
	if h := answer.Holder; h != nil {
		wire["holder"] = map[string]any{
			"session":           h.Session,
			"process":           h.Process,
			"holder_generation": h.HolderGeneration,
			"holder_epoch":      h.HolderEpoch,
			"holder_state":      h.HolderState,
		}
		texts = append(texts, h.Process)
	}
	body, err := encodeRecord(wire, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRoleSendAnswer(body); err != nil {
		return nil, err
	}
	return body, nil
}

func readRoleExecute(r *recordReader) RoleExecuteRequest {
	r.keys(roleExecuteFields)
	r.protocol(RoleServiceProtocol)
	request := RoleExecuteRequest{
		Generation:        r.integerWithin("generation", 1, JSONSequenceMax),
		PublicationID:     r.text("publication_id", RoleServiceTextMaxBytes, true),
		PublicationDigest: r.matching("publication_digest", isDigestHex, "a publication digest"),
		StatedSender:      r.text("stated_sender", RoleServiceTextMaxBytes, false),
		SenderKind:        r.word("sender_kind", roleSendingKinds),
		CreatedAt:         r.time("created_at"),
		Deadline:          r.time("deadline"),
		Kind:              r.word("kind", roleActionKinds),
		Target:            r.matching("target", roleLiteralSubject, "a literal subject"),
		Envelope:          readRoleEnvelope(r),
		MessageID:         r.text("message_id", RoleServiceTextMaxBytes, true),
		MsgID:             r.text("msg_id", RoleServiceTextMaxBytes, true),
		DeliveryMode:      r.word("delivery_mode", roleDeliveryModes),
	}
	request.Role, request.Project = readExecuteRoleProject(r)
	request.AdmissionKey = r.matching("admission_key", func(value string) bool {
		hash, ok := strings.CutPrefix(value, "adm."+strconv.FormatUint(request.Generation, 10)+".")
		return ok && isDigestHex(hash)
	}, "an admission key of its generation")
	request.OriginSubject = r.matching("origin_subject", func(value string) bool {
		verb, _, ok := ParseRoleServiceSubject(value)
		return ok && verb == RoleSendVerb
	}, "a role send origin subject")
	r.decode("id_form", &request.IDForm, "an id form")
	r.decode("nonce_suffix", &request.NonceSuffix, "a nonce suffix")
	if !isJSONNull(r.fields["holder"]) {
		holder := readRoleActionHolder(r.object("holder", r.fields["holder"]))
		request.Holder = &holder
	}
	checkRoleExecute(r, request)
	return request
}

func checkRoleExecute(r *recordReader, request RoleExecuteRequest) {
	if r.failed() != nil {
		return
	}
	if !request.Deadline.Equal(request.CreatedAt.Add(RoleActionWindowMS * time.Millisecond)) {
		r.fail("deadline is not created_at plus the action window")
	}
	switch request.Kind {
	case RoleActionKeep:
		if request.IDForm != "" || request.NonceSuffix != "" {
			r.fail("a keep records no forward id form or nonce")
		}
	case RoleActionForward:
		if request.IDForm != "legacy" && request.IDForm != "prefixed" {
			r.fail("a forward records its id form")
		}
		if request.NonceSuffix != "" && !isRandomID(request.NonceSuffix) {
			r.fail("nonce_suffix is not a 128-bit nonce")
		}
		if request.Holder == nil {
			r.fail("a forward names its holder")
		}
	}
	msgID := request.MessageID
	if request.NonceSuffix != "" {
		msgID += ":" + request.NonceSuffix
	}
	if request.MsgID != msgID {
		r.fail("msg_id is not the recorded id with its nonce")
	}
	digest, err := ComputePublicationDigest(request.StatedSender, MsgIDPublicationID(request.PublicationID), request.OriginSubject)
	if err != nil || digest.String() != request.PublicationDigest || StatedSender(request.Envelope) != request.StatedSender {
		r.fail("publication_digest does not match the envelope's sender, publication id and origin")
	}
}

// DecodeRoleExecuteRequest strictly decodes an execution request and checks that its identity
// fields agree with each other.
func DecodeRoleExecuteRequest(raw []byte) (RoleExecuteRequest, error) {
	r := readRecord("role execute request", raw, RoleServiceRequestMaxBytes)
	request := readRoleExecute(r)
	if err := r.failed(); err != nil {
		return RoleExecuteRequest{}, err
	}
	return request, nil
}

func roleExecuteWire(request RoleExecuteRequest) map[string]any {
	var holder any
	if h := request.Holder; h != nil {
		holder = map[string]any{"session": h.Session, "process": h.Process, "holder_state": h.HolderState}
	}
	return map[string]any{
		"protocol":           RoleServiceProtocol,
		"admission_key":      request.AdmissionKey,
		"generation":         request.Generation,
		"publication_id":     request.PublicationID,
		"role":               request.Role,
		"project":            request.Project,
		"origin_subject":     request.OriginSubject,
		"publication_digest": request.PublicationDigest,
		"stated_sender":      request.StatedSender,
		"sender_kind":        request.SenderKind,
		"created_at":         canonicalTime(request.CreatedAt),
		"deadline":           canonicalTime(request.Deadline),
		"kind":               request.Kind,
		"target":             request.Target,
		"envelope":           string(request.Envelope),
		"message_id":         request.MessageID,
		"msg_id":             request.MsgID,
		"delivery_mode":      request.DeliveryMode,
		"holder":             holder,
		"id_form":            request.IDForm,
		"nonce_suffix":       request.NonceSuffix,
	}
}

func roleExecuteTexts(request RoleExecuteRequest) []string {
	texts := []string{
		request.PublicationID, request.Role, request.Target, string(request.Envelope),
		request.MessageID, request.MsgID, request.StatedSender,
	}
	if h := request.Holder; h != nil {
		texts = append(texts, h.Process)
	}
	return texts
}

// EncodeRoleExecuteRequest encodes an execution request that DecodeRoleExecuteRequest takes back.
func EncodeRoleExecuteRequest(request RoleExecuteRequest) ([]byte, error) {
	body, err := encodeRecord(roleExecuteWire(request), roleExecuteTexts(request)...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRoleExecuteRequest(body); err != nil {
		return nil, err
	}
	return body, nil
}

// RoleExecuteIdentityEqual reports whether two actions encode identically, as a completion's
// echoed action must to the one the service recorded.
func RoleExecuteIdentityEqual(left, right RoleExecuteRequest) bool {
	a, errLeft := EncodeRoleExecuteRequest(left)
	b, errRight := EncodeRoleExecuteRequest(right)
	return errLeft == nil && errRight == nil && bytes.Equal(a, b)
}

func readRoleExecutionCopy(r *recordReader) *RoleExecutionCopy {
	r.keys([]string{"stream_id", "sequence", "stored_at"}, "keep_until")
	stored := &RoleExecutionCopy{
		StreamID: r.streamIdentity("stream_id"),
		Sequence: r.integerWithin("sequence", 1, JSONSequenceMax),
		StoredAt: r.time("stored_at"),
	}
	if r.has("keep_until") {
		stored.KeepUntil = r.time("keep_until")
	}
	return stored
}

// DecodeRoleCompletionRequest strictly decodes a completion. It checks only that a binding names
// the action's digest: the service decodes the binding with rolelease.DecodeFenceBinding.
func DecodeRoleCompletionRequest(raw []byte) (RoleCompletionRequest, error) {
	r := readRecord("role completion request", raw, RoleServiceRequestMaxBytes)
	r.protocol(RoleServiceProtocol)
	request := RoleCompletionRequest{Outcome: r.word("outcome", roleCompletionOutcomes)}
	required := []string{"protocol", "action", "outcome", "authority"}
	var optional []string
	switch request.Outcome {
	case RoleCompletionOwnCopy:
		required, optional = append(required, "copy"), []string{"duplicate_at"}
		request.Copy = readRoleExecutionCopy(r.object("copy", r.fields["copy"]))
	case RoleCompletionBinding:
		required, optional = append(required, "binding"), []string{"duplicate_at"}
		var binding string
		r.decode("binding", &binding, "a binding string")
		request.Binding = []byte(binding)
	case RoleCompletionPreempt:
		required = append(required, "nonce")
		request.Nonce = r.matching("nonce", isRandomID, "a 128-bit nonce")
	}
	r.keys(required, optional...)
	request.Action = readRoleExecute(r.object("action", r.fields["action"]))
	request.Authority = readRoleAuthority(r.object("authority", r.fields["authority"]))
	if request.Authority.Ceiling == nil || request.Authority.Delegated != nil {
		r.fail("a completion states its listener's ceiling and no delegation")
	}
	if request.Outcome == RoleCompletionBinding && r.failed() == nil {
		binding := readRecord("role execution binding", request.Binding, RoleServiceAnswerMaxBytes)
		if digest := binding.matching("digest", isDigestHex, "a digest"); binding.failed() != nil || digest != request.Action.PublicationDigest {
			r.fail("binding does not name the action's publication digest")
		}
	}
	if r.has("duplicate_at") {
		request.DuplicateAt = r.time("duplicate_at")
	}
	if err := r.failed(); err != nil {
		return RoleCompletionRequest{}, err
	}
	return request, nil
}

// EncodeRoleCompletionRequest encodes a completion that DecodeRoleCompletionRequest takes back.
func EncodeRoleCompletionRequest(request RoleCompletionRequest) ([]byte, error) {
	authority, err := EncodeRoleRequestAuthority(request.Authority)
	if err != nil {
		return nil, err
	}
	wire := map[string]any{
		"protocol":  RoleServiceProtocol,
		"action":    roleExecuteWire(request.Action),
		"outcome":   request.Outcome,
		"authority": json.RawMessage(authority),
	}
	if c := request.Copy; c != nil {
		stored := map[string]any{"stream_id": c.StreamID, "sequence": c.Sequence, "stored_at": canonicalTime(c.StoredAt)}
		if !c.KeepUntil.IsZero() {
			stored["keep_until"] = canonicalTime(c.KeepUntil)
		}
		wire["copy"] = stored
	}
	if request.Binding != nil {
		wire["binding"] = string(request.Binding)
	}
	if !request.DuplicateAt.IsZero() {
		wire["duplicate_at"] = canonicalTime(request.DuplicateAt)
	}
	if request.Nonce != "" {
		wire["nonce"] = request.Nonce
	}
	texts := append(roleExecuteTexts(request.Action), string(request.Binding), request.Nonce)
	body, err := encodeRecord(wire, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRoleCompletionRequest(body); err != nil {
		return nil, err
	}
	return body, nil
}

// DecodeRoleCompletionAnswer strictly decodes a completion's answer.
func DecodeRoleCompletionAnswer(raw []byte) (RoleCompletionAnswer, error) {
	r := readRecord("role completion answer", raw, RoleServiceAnswerMaxBytes)
	r.keys([]string{"protocol", "outcome"})
	r.protocol(RoleServiceProtocol)
	answer := RoleCompletionAnswer{Outcome: r.word("outcome", roleCompletionAnswers)}
	if err := r.failed(); err != nil {
		return RoleCompletionAnswer{}, err
	}
	return answer, nil
}

// EncodeRoleCompletionAnswer encodes a completion's answer.
func EncodeRoleCompletionAnswer(answer RoleCompletionAnswer) ([]byte, error) {
	body, err := encodeRecord(map[string]any{"protocol": RoleServiceProtocol, "outcome": answer.Outcome})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRoleCompletionAnswer(body); err != nil {
		return nil, err
	}
	return body, nil
}

// RolePublisherSourceStatus is the status that the service answers a send's envelope source
// with, before it admits or stores anything: 403 for dispatch from another kind of caller, 400 for
// another publisher's source, and 0 for a source that it takes.
func RolePublisherSourceStatus(kind, source string) int {
	switch source {
	case "dispatch":
		if kind != RoleCallerDispatch {
			return 403
		}
	case "github", "legion-daemon":
		return 400
	}
	return 0
}
